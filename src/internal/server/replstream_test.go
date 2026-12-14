// Tests for replStream and replCursor, the shared replication block stream.

package server

import (
	"bytes"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// patternBytes returns n bytes whose value depends on the absolute stream
// position, so a misplaced read shows up as a mismatch.
func patternBytes(from int64, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte((from+int64(i))*31 + (from+int64(i))>>8)
	}
	return b
}

// readStream drains everything between the cursor and end.
func readStream(c replCursor, end int64) []byte {
	var out []byte
	for c.pos < end {
		bufs := c.appendBuffers(nil, end, 1<<30, 1<<20)
		n := int64(0)
		for _, b := range bufs {
			out = append(out, b...)
			n += int64(len(b))
		}
		if n == 0 {
			break
		}
		c.advance(n)
	}
	return out
}

// newTestStream returns a started stream positioned at pos.
func newTestStream(pos int64) *replStream {
	s := newReplStream()
	s.reset(pos)
	return s
}

// TestReplStream_AppendAcrossBlocks checks that appends spanning several blocks read back exactly.
func TestReplStream_AppendAcrossBlocks(t *testing.T) {
	s := newTestStream(1000)
	total := 2*streamBlockSize + 10
	want := patternBytes(1000, total)
	s.append(want[:5], 1<<30)
	s.append(want[5:streamBlockSize+3], 1<<30)
	s.append(want[streamBlockSize+3:], 1<<30)
	if got := s.end.Load(); got != 1000+int64(total) {
		t.Fatalf("end = %d", got)
	}
	if len(s.window) != 3 {
		t.Fatalf("window = %d blocks", len(s.window))
	}
	c, ok := s.cursorAt(1000)
	if !ok {
		t.Fatal("cursorAt(1000) not ok")
	}
	if got := readStream(c, s.end.Load()); !bytes.Equal(got, want) {
		t.Fatal("read mismatch")
	}
	start := s.end.Load()
	big := patternBytes(start, 300<<10)
	s.append(big, 1<<30)
	c, ok = s.cursorAt(start)
	if !ok {
		t.Fatal("cursorAt(start) not ok")
	}
	if got := readStream(c, s.end.Load()); !bytes.Equal(got, big) {
		t.Fatal("big read mismatch")
	}
}

// TestReplStream_TrimAtExactLimit checks that history is trimmed exactly when it reaches the limit.
func TestReplStream_TrimAtExactLimit(t *testing.T) {
	s := newTestStream(0)
	limit := int64(2 * streamBlockSize)
	s.append(make([]byte, 3*streamBlockSize), limit)
	if len(s.window) != 2 || s.first() != streamBlockSize || s.end.Load()-s.first() != limit {
		t.Fatalf("window=%d first=%d end=%d", len(s.window), s.first(), s.end.Load())
	}
	s.append([]byte{1}, limit)
	if len(s.window) != 3 || s.end.Load()-s.first() != limit+1 {
		t.Fatalf("window=%d first=%d end=%d", len(s.window), s.first(), s.end.Load())
	}
}

// TestReplStream_CursorLookup checks that cursorAt accepts [first, end] and lands in the right block.
func TestReplStream_CursorLookup(t *testing.T) {
	s := newTestStream(0)
	s.append(patternBytes(0, 2*streamBlockSize), 1<<30)
	if _, ok := s.cursorAt(s.first()); !ok {
		t.Fatal("first not ok")
	}
	if _, ok := s.cursorAt(s.end.Load()); !ok {
		t.Fatal("end not ok")
	}
	if _, ok := s.cursorAt(s.first() - 1); ok {
		t.Fatal("first-1 ok")
	}
	if _, ok := s.cursorAt(s.end.Load() + 1); ok {
		t.Fatal("end+1 ok")
	}
	c, _ := s.cursorAt(streamBlockSize - 1)
	if c.blk != s.window[0] {
		t.Fatal("pos size-1 not in window[0]")
	}
	c, _ = s.cursorAt(streamBlockSize)
	if c.blk != s.window[1] {
		t.Fatal("pos size not in window[1]")
	}
	// end is exactly 2 blocks: a cursor at end must read the next bytes.
	c, _ = s.cursorAt(s.end.Load())
	next := patternBytes(s.end.Load(), 100)
	pos := s.end.Load()
	s.append(next, 1<<30)
	if got := readStream(c, s.end.Load()); !bytes.Equal(got, next) {
		t.Fatalf("cursor at end of full tail read wrong bytes (pos %d)", pos)
	}
}

// TestReplStream_TrimmedBlockStaysReadable checks that a cursor still reads blocks trimmed from the window.
func TestReplStream_TrimmedBlockStaysReadable(t *testing.T) {
	s := newTestStream(0)
	c, _ := s.cursorAt(0)
	want := patternBytes(0, 5*streamBlockSize)
	s.append(want, streamBlockSize)
	if s.first() == 0 {
		t.Fatal("block 0 still in window")
	}
	if got := readStream(c, s.end.Load()); !bytes.Equal(got, want) {
		t.Fatal("old cursor read mismatch")
	}
}

// TestReplStream_LimitChangesLive checks that the retention limit may change between appends.
func TestReplStream_LimitChangesLive(t *testing.T) {
	s := newTestStream(0)
	eight := int64(8 * streamBlockSize)
	want := patternBytes(0, 8*streamBlockSize)
	s.append(want, eight)
	c, _ := s.cursorAt(0)
	more := patternBytes(s.end.Load(), 10)
	want = append(want, more...)
	s.append(more, 2*streamBlockSize)
	if n := len(s.window); n < 2 || n > 3 {
		t.Fatalf("window after shrink = %d", n)
	}
	if got := readStream(c, s.end.Load()); !bytes.Equal(got, want) {
		t.Fatal("pre-shrink cursor read mismatch")
	}
	before := len(s.window)
	s.append([]byte{1}, eight)
	if len(s.window) < before {
		t.Fatal("trimmed under a larger limit")
	}
	prev := len(s.window)
	for i := 0; i < 7*streamBlockSize; i += 1000 {
		s.append(make([]byte, 1000), eight)
		if len(s.window) < prev && s.end.Load()-s.first() < eight-1000 {
			t.Fatalf("trimmed early: history %d", s.end.Load()-s.first())
		}
		prev = len(s.window)
	}
	if s.end.Load()-s.first() >= eight+streamBlockSize {
		t.Fatalf("history %d exceeds limit plus a block", s.end.Load()-s.first())
	}
}

// TestReplStream_AppendBuffersLimits checks that appendBuffers honors its byte and slice caps.
func TestReplStream_AppendBuffersLimits(t *testing.T) {
	s := newTestStream(0)
	s.append(make([]byte, 3<<20), 1<<40)
	c, _ := s.cursorAt(0)
	bufs := c.appendBuffers(nil, s.end.Load(), 1<<20, 64)
	total := 0
	for _, b := range bufs {
		total += len(b)
	}
	if total > 1<<20 || len(bufs) > 64 || total == 0 {
		t.Fatalf("total=%d slices=%d", total, len(bufs))
	}
	s2 := newTestStream(0)
	s2.append(make([]byte, 100*streamBlockSize), 1<<40)
	c2, _ := s2.cursorAt(0)
	bufs = c2.appendBuffers(nil, s2.end.Load(), 1<<40, 64)
	if len(bufs) != 64 {
		t.Fatalf("slices = %d", len(bufs))
	}
}

// TestReplStream_NoLostWakeup checks that a parked reader is never left asleep behind published bytes.
func TestReplStream_NoLostWakeup(t *testing.T) {
	n := 1_000_000
	if testing.Short() {
		n = 100_000
	}
	s := newTestStream(0)
	var dead atomic.Bool
	var seen atomic.Int64
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		pos := int64(0)
		for !dead.Load() {
			s.wait(pos, &dead)
			pos = s.end.Load()
			seen.Store(pos)
		}
	}()
	one := []byte{1}
	for i := 0; i < n; i++ {
		s.append(one, 1<<20)
		s.wake()
	}
	deadline := time.Now().Add(5 * time.Second)
	for seen.Load() != int64(n) {
		if time.Now().After(deadline) {
			stuck := seen.Load()
			dead.Store(true)
			s.wakeAll()
			<-exited
			t.Fatalf("lost wake-up at pos %d", stuck)
		}
		time.Sleep(time.Millisecond)
	}
	dead.Store(true)
	s.wakeAll()
	<-exited
}

// TestReplStream_WakeOnlyWithWaiters checks that wake does not broadcast when nobody is parked.
func TestReplStream_WakeOnlyWithWaiters(t *testing.T) {
	s := newTestStream(0)
	for i := 0; i < 1000; i++ {
		s.append([]byte{1}, 1<<20)
		s.wake()
	}
	if s.wakes.Load() != 0 {
		t.Fatalf("wakes = %d", s.wakes.Load())
	}
}

// TestReplStream_OneWakePerPark checks that the appends made after a
// broadcast, while the woken reader has not run yet and so still counts as
// parked, do not broadcast again; once the reader has looked at the stream
// and parked again, the next append broadcasts.
func TestReplStream_OneWakePerPark(t *testing.T) {
	s := newTestStream(0)
	s.waiters.Store(1) // a reader that was woken but has not been scheduled
	for i := 0; i < 1000; i++ {
		s.append([]byte{1}, 1<<20)
		s.wake()
	}
	if got := s.wakes.Load(); got != 1 {
		t.Fatalf("wakes = %d for 1000 appends to a reader that has not run, want 1", got)
	}
	s.waiters.Store(0)

	// A real reader parks at the end, with signaled still set by the
	// broadcast above; the next append must still reach it.
	var dead atomic.Bool
	pos := s.end.Load()
	parked := make(chan struct{})
	go func() {
		s.wait(pos, &dead)
		close(parked)
	}()
	for s.waiters.Load() == 0 {
		runtime.Gosched()
	}
	s.append([]byte{1}, 1<<20)
	s.wake()
	select {
	case <-parked:
	case <-time.After(10 * time.Second):
		dead.Store(true)
		s.wakeAll()
		t.Fatal("the reader that parked after a broadcast was not woken")
	}
}

// TestReplStream_ResetReleasesOldBlocks checks that reset leaves no old block
// reachable through the reused window array.
func TestReplStream_ResetReleasesOldBlocks(t *testing.T) {
	s := newTestStream(0)
	s.append(make([]byte, 5*streamBlockSize), 1<<40)
	old := map[*streamBlock]bool{}
	for _, b := range s.window {
		old[b] = true
	}
	s.reset(99)
	for _, b := range s.window[:cap(s.window)] {
		if b != nil && old[b] {
			t.Fatal("old block still reachable after reset")
		}
	}
}
