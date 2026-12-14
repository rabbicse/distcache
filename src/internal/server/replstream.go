// Shared block stream for replication fan-out: one chain of 64 KiB blocks
// that every consumer reads through its own cursor.

package server

import (
	"net"
	"sync"
	"sync/atomic"
)

// streamBlockSize is the size of one stream block.
const streamBlockSize = 64 << 10

// streamBlock is one link of the stream. The fields are ordered so the
// garbage collector's pointer scan covers only the header. start is the
// stream position of data[0]; every block except the tail holds exactly
// streamBlockSize bytes.
type streamBlock struct {
	next  atomic.Pointer[streamBlock]
	start int64
	data  [streamBlockSize]byte
}

// replStream is an append-only byte stream kept as a chain of blocks. One
// writer appends under the propagator's mutex; any number of cursors read
// without locks up to end. Trimmed blocks stay readable by cursors that
// still reference them, because the chain is linked through next.
type replStream struct {
	// Guarded by propagator.mu.
	on     bool
	tail   *streamBlock
	tailN  int
	window []*streamBlock // retained history, oldest first

	// end is the position after the last published byte. Storing it
	// publishes the bytes written before it.
	end atomic.Int64
	// waiters counts parked readers; wakes counts broadcasts (for tests).
	waiters atomic.Int32
	wakes   atomic.Int64
	// signaled is set by the wake that broadcasts and cleared by a waiter
	// before each look at end, so the appends that follow a broadcast do not
	// broadcast again while the woken readers have yet to run (they still
	// count in waiters until they do).
	signaled atomic.Bool
	wakeMu   sync.Mutex
	cond     sync.Cond
}

// newReplStream returns a stream with its condition variable wired to its
// own wake mutex.
func newReplStream() *replStream {
	s := &replStream{}
	s.cond.L = &s.wakeMu
	return s
}

// reset starts (or restarts) the stream at pos with one empty block. The
// caller holds propagator.mu and has closed every cursor of the old stream.
func (s *replStream) reset(pos int64) {
	b := &streamBlock{start: pos}
	s.on = true
	s.tail = b
	s.tailN = 0
	clear(s.window[:cap(s.window)])
	s.window = append(s.window[:0], b)
	s.end.Store(pos)
}

// drop turns the stream off and releases its blocks. The caller holds
// propagator.mu.
func (s *replStream) drop() {
	s.on = false
	s.tail = nil
	s.tailN = 0
	s.window = nil
}

// append copies b into the stream, chaining new blocks as needed, publishes
// the new end once, then trims history older than limit bytes (always
// keeping at least one block). The caller holds propagator.mu.
func (s *replStream) append(b []byte, limit int64) {
	tail, n := s.tail, s.tailN
	for len(b) > 0 {
		if n == streamBlockSize {
			nb := &streamBlock{start: tail.start + streamBlockSize}
			tail.next.Store(nb)
			s.window = append(s.window, nb)
			tail, n = nb, 0
		}
		c := copy(tail.data[n:], b)
		n += c
		b = b[c:]
	}
	s.tail, s.tailN = tail, n
	end := tail.start + int64(n)
	s.end.Store(end)
	w := s.window
	drop := 0
	for len(w)-drop > 1 && end-w[drop+1].start >= limit {
		w[drop] = nil
		drop++
	}
	if drop > 0 {
		s.window = w[drop:]
	}
}

// first returns the oldest retained position. The caller holds
// propagator.mu and the stream is on.
func (s *replStream) first() int64 { return s.window[0].start }

// cursorAt returns a cursor at pos, which must lie within [first, end]. The
// caller holds propagator.mu.
func (s *replStream) cursorAt(pos int64) (replCursor, bool) {
	if pos < s.first() || pos > s.end.Load() {
		return replCursor{}, false
	}
	i := int((pos - s.window[0].start) / streamBlockSize)
	if i >= len(s.window) {
		i = len(s.window) - 1
	}
	return replCursor{blk: s.window[i], pos: pos}, true
}

// wake broadcasts to parked readers if there are any and no broadcast is
// already on its way to them. Call it after propagator.mu is released.
//
// Without the signaled check, every append made between a broadcast and the
// moment the woken reader gets a CPU would take wakeMu and broadcast again,
// which on a loaded machine is one broadcast per command.
func (s *replStream) wake() {
	if s.waiters.Load() > 0 && s.signaled.CompareAndSwap(false, true) {
		s.wakeAll()
	}
}

// wakeAll broadcasts unconditionally (close paths).
func (s *replStream) wakeAll() {
	s.wakeMu.Lock()
	s.wakes.Add(1)
	s.cond.Broadcast()
	s.wakeMu.Unlock()
}

// wait parks until end moves past pos or dead is set. The atomics are
// sequentially consistent: either the waiter sees the new end or the
// appender sees the waiter. The waiter clears signaled before it loads end,
// so an appender whose end it did not see finds signaled clear (or set by a
// later appender) and one of them broadcasts once it can take wakeMu, which
// is only after the waiter is inside cond.Wait. No wake-up is lost.
func (s *replStream) wait(pos int64, dead *atomic.Bool) {
	s.wakeMu.Lock()
	s.waiters.Add(1)
	for {
		s.signaled.Store(false)
		if s.end.Load() != pos || dead.Load() {
			break
		}
		s.cond.Wait()
	}
	s.waiters.Add(-1)
	s.wakeMu.Unlock()
}

// replCursor is a reader's position in a replStream.
type replCursor struct {
	blk *streamBlock
	pos int64
}

// appendBuffers appends sub-slices of the stream from pos up to
// min(end, pos+maxBytes), using at most maxSlices slices, following next.
// It does not move the cursor.
func (c *replCursor) appendBuffers(bufs net.Buffers, end int64, maxBytes, maxSlices int) net.Buffers {
	limit := c.pos + int64(maxBytes)
	if end < limit {
		limit = end
	}
	blk, p := c.blk, c.pos
	for slices := 0; p < limit && slices < maxSlices; slices++ {
		off := int(p - blk.start)
		if off == streamBlockSize {
			blk = blk.next.Load()
			if blk == nil {
				break
			}
			off = 0
		}
		n := int64(streamBlockSize - off)
		if r := limit - p; r < n {
			n = r
		}
		bufs = append(bufs, blk.data[off:off+int(n)])
		p += n
	}
	return bufs
}

// advance moves the cursor forward by n bytes, following next.
func (c *replCursor) advance(n int64) {
	c.pos += n
	for c.pos-c.blk.start >= streamBlockSize {
		nb := c.blk.next.Load()
		if nb == nil {
			return
		}
		c.blk = nb
	}
}
