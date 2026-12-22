// Tests for the per-replica writer goroutine (writeLoop) and the cron's
// replica output limit check, over real loopback TCP connections.

package server

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
)

// tcpPair returns the two ends of a loopback TCP connection.
func tcpPair(t *testing.T, ln net.Listener) (local, far net.Conn) {
	t.Helper()
	acc := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			acc <- nil
			return
		}
		acc <- c
	}()
	local, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	far = <-acc
	if far == nil {
		t.Fatal("accept failed")
	}
	return local, far
}

// listen opens a loopback listener closed at the end of the test.
func listen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

// writerFixture is a stream, a replica writing it to a TCP connection, and a
// goroutine collecting what the far end receives.
type writerFixture struct {
	stream *replStream
	rc     *replicaConn
	mu     sync.Mutex
	got    bytes.Buffer
	gotAt  []time.Time // arrival time of each read
	done   chan struct{}
}

// newWriterFixture starts a stream at pos 0 and a running writer on it.
func newWriterFixture(t *testing.T) *writerFixture { return newWriterFixtureOn(t, nil) }

// newWriterFixtureOn is newWriterFixture with the writer's client on server
// s, whose config the writer then reads; nil means no server.
func newWriterFixtureOn(t *testing.T, s *Server) *writerFixture {
	t.Helper()
	ln := listen(t)
	local, far := tcpPair(t, ln)
	f := &writerFixture{stream: newTestStream(0), done: make(chan struct{})}
	f.rc = newReplicaConn(&Client{s: s, conn: local}, f.stream)
	f.rc.cur, _ = f.stream.cursorAt(0)
	f.rc.sent.Store(0)
	go func() {
		defer close(f.done)
		buf := make([]byte, 64<<10)
		for {
			n, err := far.Read(buf)
			if n > 0 {
				f.mu.Lock()
				f.got.Write(buf[:n])
				f.gotAt = append(f.gotAt, time.Now())
				f.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	go f.rc.writeLoop()
	close(f.rc.ready)
	t.Cleanup(func() {
		f.rc.close()
		_ = far.Close()
		<-f.done
	})
	return f
}

// received returns the byte count received so far.
func (f *writerFixture) received() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.got.Len()
}

// waitReceived waits up to d for n bytes and returns the count reached.
func (f *writerFixture) waitReceived(n int, d time.Duration) int {
	deadline := time.Now().Add(d)
	for {
		got := f.received()
		if got >= n || time.Now().After(deadline) {
			return got
		}
		time.Sleep(time.Millisecond)
	}
}

// TestShouldHold checks the writer's coalescing decision at and around
// coalesceBytes and coalesceWait, held or not.
func TestShouldHold(t *testing.T) {
	cases := []struct {
		pending int64
		held    bool
		since   time.Duration
		want    bool
	}{
		{1, false, 0, true},
		{coalesceBytes - 1, false, coalesceWait - 1, true},
		{coalesceBytes, false, 0, false},
		{coalesceBytes + 1, false, 0, false},
		{1, true, 0, false},
		{coalesceBytes - 1, true, coalesceWait - 1, false},
		{1, false, coalesceWait, false},
		{1, false, coalesceWait + 1, false},
		{1, false, time.Hour, false}, // idle: never hold
		{coalesceBytes + 1, true, time.Hour, false},
	}
	for _, c := range cases {
		if got := shouldHold(c.pending, c.held, c.since); got != c.want {
			t.Errorf("shouldHold(%d, %v, %v) = %v, want %v", c.pending, c.held, c.since, got, c.want)
		}
	}
}

// spin busy-waits for d, which is finer than time.Sleep allows.
func spin(d time.Duration) {
	for t0 := time.Now(); time.Since(t0) < d; {
	}
}

// TestReplicaWriter_Coalesces checks that small appends paced faster than
// coalesceWait but slower than one write reach the replica complete and in
// order, in far fewer writes than appends: without the hold the writer
// would write about once per append.
func TestReplicaWriter_Coalesces(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the 7µs pacing needs a fine clock; Windows' advances once per timer tick")
	}
	f := newWriterFixture(t)
	const frames = 10_000
	frame := []byte("*3\r\n$8\r\nREPLCONF\r\n$6\r\nGETACK\r\n$1\r\n*\r\n")
	if len(frame) != 37 {
		t.Fatalf("frame is %d bytes", len(frame))
	}
	var want bytes.Buffer
	for i := 0; i < frames; i++ {
		// Vary one byte so a reordering shows up.
		fr := append([]byte(nil), frame...)
		fr[len(fr)-3] = byte('A' + i%26)
		want.Write(fr)
		f.stream.append(fr, 1<<30)
		f.stream.wake()
		spin(7 * time.Microsecond)
	}
	if got := f.waitReceived(want.Len(), 10*time.Second); got != want.Len() {
		t.Fatalf("received %d bytes, want %d", got, want.Len())
	}
	f.mu.Lock()
	ok := bytes.Equal(f.got.Bytes(), want.Bytes())
	f.mu.Unlock()
	if !ok {
		t.Fatal("received bytes differ from the appended frames")
	}
	w := f.rc.writes.Load()
	t.Logf("%d writes for %d paced appends", w, frames)
	if w >= frames/4 {
		t.Fatalf("writer made %d writes for %d paced appends, want < %d", w, frames, frames/4)
	}
}

// TestReplicaWriter_IdleWriteIsImmediate checks that an append after an idle
// period goes out in exactly one write, without being held, and that the
// parked writer is woken for it.
func TestReplicaWriter_IdleWriteIsImmediate(t *testing.T) {
	f := newWriterFixture(t)
	f.stream.append([]byte("*1\r\n$4\r\nPING\r\n"), 1<<30)
	f.stream.wake()
	if got := f.waitReceived(14, 5*time.Second); got != 14 {
		t.Fatalf("warm-up: received %d bytes, want 14", got)
	}
	time.Sleep(200 * time.Millisecond)
	before := f.rc.writes.Load()
	frame := []byte("*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$1\r\nv\r\n")
	start := time.Now()
	f.stream.append(frame, 1<<30)
	f.stream.wake()
	want := 14 + len(frame)
	if got := f.waitReceived(want, time.Second); got != want {
		t.Fatalf("received %d bytes, want %d", got, want)
	}
	f.mu.Lock()
	arrived := f.gotAt[len(f.gotAt)-1]
	f.mu.Unlock()
	if d := arrived.Sub(start); d > 50*time.Millisecond {
		t.Fatalf("idle append arrived after %v, want within 50ms", d)
	}
	// The writer counts a write after WriteTo returns, which can be after
	// the reader has the bytes: wait briefly for the count.
	for deadline := time.Now().Add(50 * time.Millisecond); f.rc.writes.Load()-before < 1 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if n := f.rc.writes.Load() - before; n != 1 {
		t.Fatalf("idle append took %d writes, want exactly 1", n)
	}
}

// limitServer returns a server with the given replica output limit and an
// active stream at 0.
func limitServer(t *testing.T, limit string) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.Dir = t.TempDir()
	if err := cfg.Set("client-output-buffer-limit", limit, false); err != nil {
		t.Fatal(err)
	}
	s := New(cfg, nil)
	p := s.propagator
	p.mu.Lock()
	p.everActive.Store(true)
	p.stream.reset(0)
	p.mu.Unlock()
	return s
}

// attachTestReplica registers a replica (on one end of a net.Pipe) at
// stream position pos, without a writer goroutine.
func attachTestReplica(t *testing.T, s *Server, pos int64, state string) *replicaConn {
	t.Helper()
	local, far := net.Pipe()
	t.Cleanup(func() { _ = far.Close() })
	c := &Client{s: s, conn: local}
	rc := newReplicaConn(c, &s.propagator.stream)
	rc.state.Store(state)
	c.replica = rc
	c.replicaLink.Store(rc)
	c.setFixedClass(config.ClassReplica)
	p := s.propagator
	p.mu.Lock()
	rc.cur, _ = p.stream.cursorAt(pos)
	rc.sent.Store(pos)
	p.addReplicaLocked(rc)
	p.mu.Unlock()
	return rc
}

// isAttached reports whether rc is in the propagator's replica set.
func isAttached(s *Server, rc *replicaConn) bool {
	p := s.propagator
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.replicas[rc]
	return ok
}

// TestReplicaLimits_HardSoftAndCleared checks the hard limit, the soft limit
// timer, and that dropping under the soft limit clears the timer.
func TestReplicaLimits_HardSoftAndCleared(t *testing.T) {
	s := limitServer(t, "replica 1000 500 2")
	end := &s.propagator.stream.end

	// Hard: 1001 pending closes at once.
	hard := attachTestReplica(t, s, 0, "online")
	end.Store(1001)
	s.checkReplicaLimits(100)
	if !hard.dead.Load() || isAttached(s, hard) {
		t.Fatalf("hard: dead=%v attached=%v, want closed and removed", hard.dead.Load(), isAttached(s, hard))
	}
	if n := s.obufDisconnections.Load(); n != 1 {
		t.Fatalf("obufDisconnections = %d, want 1", n)
	}

	// Soft: 600 pending for more than 2 s.
	soft := attachTestReplica(t, s, 1001, "online")
	end.Store(1601)
	for _, now := range []int64{100, 102} {
		s.checkReplicaLimits(now)
		if soft.dead.Load() {
			t.Fatalf("soft: closed at now=%d (pending %d), want open until 103", now, end.Load()-soft.sent.Load())
		}
	}
	s.checkReplicaLimits(103)
	if !soft.dead.Load() || isAttached(s, soft) {
		t.Fatalf("soft: at now=103 dead=%v attached=%v, want closed and removed", soft.dead.Load(), isAttached(s, soft))
	}

	// Cleared: 600, then 400 (timer cleared), then 600 again.
	cl := attachTestReplica(t, s, 1000, "online")
	end.Store(1600)
	s.checkReplicaLimits(100)
	cl.sent.Store(1200) // pending 400
	s.checkReplicaLimits(101)
	if since := cl.limit.softSince.Load(); since != 0 {
		t.Fatalf("cleared: softSince = %d after dropping to 400, want 0", since)
	}
	cl.sent.Store(1000) // pending 600
	s.checkReplicaLimits(102)
	s.checkReplicaLimits(104)
	if cl.dead.Load() {
		t.Fatalf("cleared: closed at now=104 with softSince %d, want open", cl.limit.softSince.Load())
	}
	if n := s.obufDisconnections.Load(); n != 2 {
		t.Fatalf("obufDisconnections = %d, want 2", n)
	}
}

// TestReplicaLimits_WaitBgsave checks that a replica still waiting for its
// snapshot, with its cursor pinned at the sync start, is limited too.
func TestReplicaLimits_WaitBgsave(t *testing.T) {
	s := limitServer(t, "replica 1000 0 0")
	p := s.propagator
	p.mu.Lock()
	p.stream.append(bytes.Repeat([]byte("x"), 500), 1<<30)
	startOff := p.stream.end.Load()
	p.mu.Unlock()
	rc := attachTestReplica(t, s, startOff, "wait_bgsave")
	p.mu.Lock()
	p.stream.append(bytes.Repeat([]byte("y"), 1001), 1<<30)
	p.mu.Unlock()
	s.checkReplicaLimits(100)
	if !rc.dead.Load() || isAttached(s, rc) {
		t.Fatalf("pending %d: dead=%v attached=%v, want closed and removed",
			p.stream.end.Load()-startOff, rc.dead.Load(), isAttached(s, rc))
	}
}

// TestReplicaWriter_NoGoroutineLeak checks that writers exit when their
// replica closes, both parked and in the middle of a large write.
func TestReplicaWriter_NoGoroutineLeak(t *testing.T) {
	ln := listen(t)
	runtime.GC()
	base := runtime.NumGoroutine()
	stream := newTestStream(0)
	const n = 50
	type link struct {
		rc   *replicaConn
		far  net.Conn
		done chan struct{}
	}
	links := make([]link, n)
	for i := range links {
		local, far := tcpPair(t, ln)
		rc := newReplicaConn(&Client{conn: local}, stream)
		rc.cur, _ = stream.cursorAt(stream.end.Load())
		rc.sent.Store(rc.cur.pos)
		done := make(chan struct{})
		go func() {
			defer close(done)
			// The far end reads slowly so a large write blocks.
			buf := make([]byte, 4096)
			for {
				if _, err := far.Read(buf); err != nil {
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
		go rc.writeLoop()
		close(rc.ready)
		links[i] = link{rc, far, done}
	}
	time.Sleep(20 * time.Millisecond) // let every writer park
	for i := 0; i < n/2; i++ {
		links[i].rc.close()
	}
	stream.append(bytes.Repeat([]byte("z"), 4<<20), 1<<30)
	stream.wake()
	time.Sleep(20 * time.Millisecond) // writers are now in writev
	for i := n / 2; i < n; i++ {
		links[i].rc.close()
	}
	for _, l := range links {
		_ = l.far.Close()
		<-l.done
	}
	deadline := time.Now().Add(2 * time.Second)
	var got int
	for {
		got = runtime.NumGoroutine()
		if got <= base+5 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got > base+5 {
		buf := make([]byte, 1<<20)
		buf = buf[:runtime.Stack(buf, true)]
		t.Fatalf("goroutines = %d, baseline %d\n%s", got, base, buf)
	}
}

// TestPropagate_PooledBuffersNotReusedWithReplica checks that a replica
// reading the stream never sees a pooled encode buffer's poison bytes, and
// receives exactly one SET frame per write.
func TestPropagate_PooledBuffersNotReusedWithReplica(t *testing.T) {
	poisonEncodeBufs.Store(true)
	t.Cleanup(func() { poisonEncodeBufs.Store(false) })
	cfg := config.Default()
	cfg.Dir = t.TempDir()
	s := New(cfg, nil)
	ln := listen(t)
	local, far := tcpPair(t, ln)
	var got bytes.Buffer
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		_, _ = io.Copy(&got, far) // best-effort: ends when the replica closes
	}()
	p := s.propagator
	rc := newReplicaConn(&Client{s: s, conn: local}, &p.stream)
	p.mu.Lock()
	p.everActive.Store(true)
	p.stream.reset(p.offset)
	p.lastDB = -1
	start := p.offset
	rc.cur, _ = p.stream.cursorAt(start)
	rc.sent.Store(start)
	p.addReplicaLocked(rc)
	p.mu.Unlock()
	go rc.writeLoop()
	close(rc.ready)

	const workers, per = 8, 2000
	var wg sync.WaitGroup
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ss := s.NewSession()
			defer ss.Close()
			for i := 0; i < per; i++ {
				if _, err := ss.Exec("SET", fmt.Sprintf("k:%d:%d", g, i), fmt.Sprintf("v:%d:%d", g, i)); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	end := p.offsetValue()
	deadline := time.Now().Add(10 * time.Second)
	for rc.sent.Load() < end && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if sent := rc.sent.Load(); sent != end {
		t.Fatalf("replica sent to %d, want %d", sent, end)
	}
	rc.close()
	<-readDone
	raw := got.Bytes()
	if int64(len(raw)) != end-start {
		t.Fatalf("replica received %d bytes, want %d", len(raw), end-start)
	}
	if i := bytes.IndexByte(raw, 0xEE); i >= 0 {
		t.Fatalf("replica bytes contain a poison byte at %d: a pooled buffer was reused while still read", i)
	}
	sets := bytes.Count(raw, []byte("*3\r\n$3\r\nSET\r\n"))
	if sets != workers*per {
		t.Fatalf("replica received %d SET frames, want %d", sets, workers*per)
	}
}

// TestReplBuffers_CountedOnce checks that replBuffers counts the stream bytes
// two replicas share once, and that the total shrinks only when the slowest
// live replica advances.
func TestReplBuffers_CountedOnce(t *testing.T) {
	p := &propagator{replicas: map[*replicaConn]struct{}{}}
	p.stream.cond.L = &p.stream.wakeMu
	p.stream.reset(0)
	mk := func() *replicaConn {
		rc := &replicaConn{stream: &p.stream}
		rc.sent.Store(0)
		p.replicas[rc] = struct{}{}
		return rc
	}
	a, b := mk(), mk()
	p.stream.append(make([]byte, 3*streamBlockSize), streamBlockSize)
	end := p.stream.end.Load()
	first := p.stream.first()
	if first == 0 {
		t.Fatal("window did not trim; the test needs a lagging replica")
	}
	total, lagging := p.replBuffers()
	if total != end || lagging != first {
		t.Fatalf("total %d lagging %d, want %d and %d", total, lagging, end, first)
	}
	a.sent.Store(end)
	if total, _ := p.replBuffers(); total != end {
		t.Fatalf("total %d with one replica still at 0, want %d", total, end)
	}
	b.sent.Store(end)
	total, lagging = p.replBuffers()
	if total != end-first || lagging != 0 {
		t.Fatalf("total %d lagging %d, want %d and 0", total, lagging, end-first)
	}
}

// memoryStatsBacklog returns MEMORY STATS replication.backlog on s.
func memoryStatsBacklog(t *testing.T, s *Server) int64 {
	t.Helper()
	v, err := s.Exec("MEMORY", "STATS")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(v.Elems); i += 2 {
		if string(v.Elems[i].Str) == "replication.backlog" {
			return v.Elems[i+1].Int
		}
	}
	t.Fatal("MEMORY STATS has no replication.backlog")
	return 0
}

// TestMemoryStats_BacklogIsRetainedBytes checks that MEMORY STATS
// replication.backlog is the history the backlog holds (0 with no stream and
// right after it starts), not the configured repl-backlog-size.
func TestMemoryStats_BacklogIsRetainedBytes(t *testing.T) {
	cfg := config.Default()
	cfg.Dir = t.TempDir()
	if err := cfg.Set("repl-backlog-size", "16384", false); err != nil {
		t.Fatal(err)
	}
	s := New(cfg, nil)
	p := s.propagator
	if got := memoryStatsBacklog(t, s); got != 0 {
		t.Fatalf("no stream: replication.backlog %d, want 0", got)
	}
	p.mu.Lock()
	p.everActive.Store(true)
	p.stream.reset(0)
	p.mu.Unlock()
	if got := memoryStatsBacklog(t, s); got != 0 {
		t.Fatalf("stream just started: replication.backlog %d, want 0", got)
	}
	p.mu.Lock()
	p.appendReplicasLocked(pingFrame)
	p.mu.Unlock()
	if got := memoryStatsBacklog(t, s); got != int64(len(pingFrame)) {
		t.Fatalf("after one PING: replication.backlog %d, want %d", got, len(pingFrame))
	}
	p.mu.Lock()
	p.appendReplicasLocked(make([]byte, 3*streamBlockSize))
	want := p.stream.end.Load() - p.stream.first()
	p.mu.Unlock()
	if got := memoryStatsBacklog(t, s); got != want || want >= 3*streamBlockSize {
		t.Fatalf("after trimming: replication.backlog %d, want %d (end - first)", got, want)
	}
}
