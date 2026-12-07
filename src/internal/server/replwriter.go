// The master-side replica link: a cursor into the shared replication stream
// and one writer goroutine per replica that sends the stream with writev,
// coalescing small appends.

package server

import (
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Writer coalescing and batching. They are fixed, not configurable.
const (
	// coalesceWait is how long a writer holds a small batch for more data
	// when it wrote recently.
	coalesceWait = 50 * time.Microsecond
	// coalesceBytes is the batch size below which a writer may hold.
	coalesceBytes = 16 << 10
	// maxWriteBytes and maxWriteSlices bound one writev call.
	maxWriteBytes  = 1 << 20
	maxWriteSlices = 64
)

// shouldHold reports whether a writer with pending bytes ready should wait
// coalesceWait for more before writing: only a small batch (under
// coalesceBytes), not already held once, when the last write was less than
// coalesceWait ago. An idle writer never holds.
func shouldHold(pending int64, held bool, sinceLastWrite time.Duration) bool {
	return pending < coalesceBytes && !held && sinceLastWrite < coalesceWait
}

// replicaConn is the master-side view of a connected replica. Its output is
// the shared stream from its cursor on: nothing is queued per replica.
type replicaConn struct {
	c      *Client
	stream *replStream
	// cur is set under propagator.mu before ready is closed and owned by
	// the writer goroutine afterwards.
	cur replCursor
	// sent mirrors cur.pos for other goroutines; -1 until the replica is
	// attached to the stream.
	sent atomic.Int64
	// preamble is written before the stream (+CONTINUE on a partial resync).
	preamble []byte
	dead     atomic.Bool
	// limit runs the output limit state machine; only its soft timer and
	// check are used, on the pending byte count.
	limit     outputMeter
	ready     chan struct{}
	closed    chan struct{}
	closeOnce sync.Once
	ackOffset atomic.Int64
	ackTime   atomic.Int64
	port      string
	state     atomic.Value // "wait_bgsave", "send_bulk", "online"
	// writes counts writev calls (for tests).
	writes atomic.Int64
}

// newReplicaConn returns a replica link for c reading stream s, in state
// wait_bgsave and not yet attached.
func newReplicaConn(c *Client, s *replStream) *replicaConn {
	r := &replicaConn{c: c, stream: s, ready: make(chan struct{}), closed: make(chan struct{}), port: c.replPort}
	r.sent.Store(-1)
	r.state.Store("wait_bgsave")
	return r
}

// pending returns the stream bytes not yet written to the replica, or 0 once
// it is closed or before it is attached.
func (r *replicaConn) pending() int64 {
	if r.dead.Load() {
		return 0
	}
	sent := r.sent.Load()
	if sent < 0 {
		return 0
	}
	return max(r.stream.end.Load()-sent, 0)
}

// recordAck stores an acknowledged offset (REPLCONF ACK) and wakes any
// WAIT that is counting acknowledgements.
func (r *replicaConn) recordAck(off int64) {
	r.ackOffset.Store(off)
	r.ackTime.Store(time.Now().Unix())
	if r.c.s != nil { // test fixtures run a link without a server
		r.c.s.replication.notifyAck()
	}
}

// close ends the replica link once: it marks it dead, wakes its writer and
// closes the socket.
func (r *replicaConn) close() {
	r.closeOnce.Do(func() {
		r.dead.Store(true)
		r.stream.wakeAll()
		close(r.closed)
		_ = r.c.conn.Close() // best-effort: cleanup after failure or teardown
	})
}

// applyReplicaNoDelay sets TCP_NODELAY on a replica link: on unless disable
// (repl-disable-tcp-nodelay) is set. It does nothing for a non-TCP conn.
func applyReplicaNoDelay(conn net.Conn, disable bool) {
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(!disable) // best-effort: a failed tuning must not drop the link
	}
}

// writeLoop sends the stream to the replica once it is ready: the preamble,
// then everything from the cursor on, in writev batches of at most
// maxWriteBytes or maxWriteSlices. A batch under coalesceBytes is held once
// for coalesceWait when the previous write was less than coalesceWait ago, so
// a burst of small appends goes out in few writes while an append after an
// idle period goes out at once. It takes only the stream's wake mutex and the
// client's write mutex.
func (r *replicaConn) writeLoop() {
	select {
	case <-r.ready:
	case <-r.closed:
		return
	}
	// The cursor is ours from here on; drop it on exit so a closed link
	// does not keep the stream's blocks alive.
	defer func() { r.cur = replCursor{} }()
	c := r.c
	if c.s != nil { // test fixtures run a writer without a server
		applyReplicaNoDelay(c.conn, c.s.cfg.ReplDisableTCPNoDelay.Load())
	}
	if len(r.preamble) > 0 {
		c.writeMu.Lock()
		_, err := c.conn.Write(r.preamble)
		c.writeMu.Unlock()
		if err != nil {
			r.close()
			return
		}
	}
	bufs := make(net.Buffers, 0, maxWriteSlices)
	var lastWrite time.Time
	held := false
	for !r.dead.Load() {
		e := r.stream.end.Load()
		// A close precedes every stream reset: re-checking dead after the
		// load keeps a writer from reading a reset stream's end.
		if r.dead.Load() {
			return
		}
		if e < r.cur.pos {
			r.close() // the stream was reset under this cursor
			return
		}
		if e == r.cur.pos {
			r.stream.wait(r.cur.pos, &r.dead)
			continue
		}
		if shouldHold(e-r.cur.pos, held, time.Since(lastWrite)) {
			time.Sleep(coalesceWait)
			held = true
			continue
		}
		held = false
		bufs = r.cur.appendBuffers(bufs[:0], e, maxWriteBytes, maxWriteSlices)
		v := bufs // WriteTo consumes v
		c.writeMu.Lock()
		n, err := v.WriteTo(c.conn)
		c.writeMu.Unlock()
		clear(bufs) // do not pin trimmed blocks
		r.writes.Add(1)
		r.cur.advance(n)
		r.sent.Store(r.cur.pos)
		lastWrite = time.Now()
		if err != nil {
			r.close()
			return
		}
	}
}
