// The server's client of the distcache-gpu helper, a separate process that
// mirrors large vector sets in GPU memory and answers exact searches over a
// unix socket (wire format in src/gpuproto). The client costs nothing while no
// helper runs: connected is one atomic load, and a manager goroutine dials
// every gpuRetry, logging the first failure of an outage only.
//
// Per connection one reader goroutine dispatches replies by request id to
// the waiting callers, and one writer goroutine sends the frames callers
// queue, in queue order. Callers never wait on the socket, so a search waits
// at most until its context ends even behind a large upload or a helper that
// stopped reading. When the connection ends every waiting caller fails at
// once and the onDisconnect hook runs, so the mirrors can be marked stale.

package server

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rabbicse/distcache/src/gpuproto"
	"github.com/rabbicse/distcache/src/internal/config"
)

// gpuRetry is how often the client dials while no helper is connected; it
// also paces the helper statistics refresh while one is.
const gpuRetry = 5 * time.Second

// gpuDialTimeout bounds one connection attempt, gpuHandshakeTimeout the wait
// for HelloAck and gpuStatsTimeout the wait for a StatsReply.
const (
	gpuDialTimeout      = time.Second
	gpuHandshakeTimeout = 2 * time.Second
	gpuStatsTimeout     = time.Second
)

// gpuWriteStall is how long the writer waits for a write to make progress
// before it gives up on the helper and closes the connection.
const gpuWriteStall = 2 * time.Second

// gpuMaxQueued is the most frame bytes a connection holds unsent; a frame
// that would go past it closes the connection instead.
const gpuMaxQueued = 64 << 20

// gpuMaxKeptBuf is the largest read or write buffer kept between frames.
const gpuMaxKeptBuf = 1 << 20

// Errors of requests to the helper.
var (
	// errGPUNotConnected is returned when no helper is connected.
	errGPUNotConnected = errors.New("gpu helper not connected")
	// errGPUDisconnected is returned to requests whose connection ended
	// before the reply came.
	errGPUDisconnected = errors.New("gpu helper connection lost")
	// errGPUUnexpected is returned when the helper answers with a frame of
	// the wrong kind.
	errGPUUnexpected = errors.New("gpu helper sent an unexpected reply")
	// errGPUQueueFull is returned, and the connection closed, when a frame
	// would take the unsent bytes past gpuMaxQueued.
	errGPUQueueFull = errors.New("gpu helper is not reading; connection closed")
)

// gpuRemoteError is an Error frame from the helper.
type gpuRemoteError struct {
	Code uint16
	Text string
}

// Error implements error.
func (e *gpuRemoteError) Error() string {
	return fmt.Sprintf("gpu helper error %d: %s", e.Code, e.Text)
}

// Fallback reasons: why a search meant for the helper ran on the CPU.
const (
	gpuFallbackStale    = iota // the mirror is not current
	gpuFallbackVersion         // the set changed while the helper searched
	gpuFallbackTimeout         // the helper did not answer in time
	gpuFallbackError           // the helper failed or went away
	gpuFallbackNoMirror        // the helper has no such mirror
	gpuFallbackReasons         // number of reasons
)

// gpuFallbackNames are the reasons' names in gpuStats.Fallback and INFO.
var gpuFallbackNames = [gpuFallbackReasons]string{"stale", "version", "timeout", "error", "nomirror"}

// gpuStats is a snapshot of the client's state and counters.
type gpuStats struct {
	Connected               bool
	Device                  string
	CC                      uint16
	MemUsed, MemTotal       uint64
	Mirrors                 int
	RoutedTruth, RoutedBusy uint64
	// Fallback counts searches sent back to the CPU, by reason name.
	Fallback                   map[string]uint64
	Batches, Queries, GPUNanos uint64
}

// gpuClient connects the server to its helper.
type gpuClient struct {
	cfg   *config.Config
	log   *slog.Logger
	runID [16]byte // sent in every Hello; mirrors of another run are dropped

	// onDisconnect, when set (setOnDisconnect), runs once each time a
	// connection ends, after its waiting requests have failed.
	onDisconnect atomic.Pointer[func()]

	cur    atomic.Pointer[gpuConn]   // the connection in use, nil when none
	target atomic.Pointer[gpuTarget] // socket to dial
	reqID  atomic.Uint64             // last request id

	wake    chan struct{} // buffered: asks the manager to look at the config again
	quit    chan struct{} // closed by stop
	done    chan struct{} // closed when the manager returns
	started atomic.Bool
	stopped sync.Once
	conns   sync.WaitGroup // connection reader and writer goroutines

	mu        sync.Mutex // guards dialing and failClass
	dialing   net.Conn   // the connection in its handshake, closed by stop
	failClass string     // class of the last failure logged in this outage

	routedTruth, routedBusy atomic.Uint64
	fallback                [gpuFallbackReasons]atomic.Uint64
}

// gpuConn is one connection to the helper.
type gpuConn struct {
	g    *gpuClient
	nc   net.Conn
	path string
	ack  gpuproto.HelloAck

	qmu      sync.Mutex    // guards queue, inflight and qclosed
	queue    []byte        // encoded frames waiting for the writer
	inflight int           // bytes the writer took and has not finished
	qclosed  bool          // the connection is closing; nothing is queued
	qwake    chan struct{} // buffered: the queue gained a frame
	finished chan struct{} // closed when the reader has torn down

	pmu     sync.Mutex // guards pending and closed
	pending map[uint64]chan gpuReply
	closed  bool

	// deliberate is set when the server closes the connection itself
	// (vset-gpu off, a new socket, shutdown), so its end is not a failure.
	deliberate atomic.Bool
	// helperStats is the last StatsReply, nil before the first.
	helperStats atomic.Pointer[gpuproto.StatsReply]
}

// gpuReply is the answer to one request.
type gpuReply struct {
	msg gpuproto.Message
	err error
}

// gpuTarget is the socket the client dials. explicit is false for the
// default path in dir, whose absence is not worth more than a debug line.
type gpuTarget struct {
	path     string
	explicit bool
}

// newGPUClient returns a client with a fresh random run ID; start runs it.
func newGPUClient(cfg *config.Config, log *slog.Logger) *gpuClient {
	g := &gpuClient{
		cfg:  cfg,
		log:  log,
		wake: make(chan struct{}, 1),
		quit: make(chan struct{}),
		done: make(chan struct{}),
	}
	_, _ = rand.Read(g.runID[:])
	g.target.Store(&gpuTarget{})
	return g
}

// setOnDisconnect sets the hook run after each connection ends; nil removes
// it. It may be called at any time.
func (g *gpuClient) setOnDisconnect(fn func()) {
	if fn == nil {
		g.onDisconnect.Store(nil)
		return
	}
	g.onDisconnect.Store(&fn)
}

// start begins dialling t. Call it once. After stop, run returns without
// dialling.
func (g *gpuClient) start(t gpuTarget) {
	g.target.Store(&t)
	g.started.Store(true)
	go g.run()
}

// stopping reports whether stop has been called.
func (g *gpuClient) stopping() bool {
	select {
	case <-g.quit:
		return true
	default:
		return false
	}
}

// stop closes the connection, ends the manager and waits for every goroutine
// of the client. It is safe to call more than once, and without start.
func (g *gpuClient) stop() {
	g.stopped.Do(func() {
		close(g.quit)
		g.mu.Lock()
		if g.dialing != nil {
			_ = g.dialing.Close() // best-effort: abort the handshake
		}
		g.mu.Unlock()
		if g.started.Load() {
			<-g.done
		}
		g.conns.Wait()
	})
}

// reconfigure makes the client apply vset-gpu and the socket t now.
func (g *gpuClient) reconfigure(t gpuTarget) {
	g.target.Store(&t)
	select {
	case g.wake <- struct{}{}:
	default:
	}
}

// connected reports whether a helper is connected.
func (g *gpuClient) connected() bool { return g.cur.Load() != nil }

// run is the manager: it dials while no helper is connected and the mode
// allows it, refreshes the helper's statistics while one is, and closes the
// connection when the mode or the socket changes.
func (g *gpuClient) run() {
	defer close(g.done)
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-g.quit:
			if c := g.cur.Load(); c != nil {
				c.closeDeliberately()
			}
			return
		case <-g.wake:
		case <-timer.C:
		}
		if g.stopping() {
			continue // the next select takes quit
		}
		g.tick()
		timer.Reset(gpuRetry)
	}
}

// tick is one pass of the manager.
func (g *gpuClient) tick() {
	t := *g.target.Load()
	path := t.path
	c := g.cur.Load()
	if vsetGPU.Get(g.cfg) == gpuModeOff {
		if c != nil {
			c.closeDeliberately()
			g.log.Info("distcache-gpu helper disconnected: vset-gpu is off")
		}
		g.setFailClass("")
		return
	}
	if c != nil && c.path != path {
		c.closeDeliberately()
		g.log.Info("distcache-gpu helper socket changed, reconnecting", "socket", path)
		g.setFailClass("")
		c = nil
	}
	if c == nil {
		g.dial(t)
		return
	}
	g.refreshStats(c)
}

// setFailClass sets the class of the last logged failure.
func (g *gpuClient) setFailClass(class string) {
	g.mu.Lock()
	g.failClass = class
	g.mu.Unlock()
}

// fail logs a failure at level unless one of the same class was already
// logged in this outage.
func (g *gpuClient) fail(class string, level slog.Level, msg string, args ...any) {
	g.mu.Lock()
	same := g.failClass == class
	g.failClass = class
	g.mu.Unlock()
	if !same {
		g.log.Log(context.Background(), level, msg, args...)
	}
}

// dial connects to the helper at t and runs the handshake. On success the
// connection becomes current and its reader and writer start.
//
// A missing socket is the normal state of a server without a GPU: it is an
// info line when the operator named the socket, and a debug line for the
// default path in dir, as is a dir too long for a socket path.
func (g *gpuClient) dial(t gpuTarget) {
	path := t.path
	if path == "" {
		return
	}
	nc, err := net.DialTimeout("unix", path, gpuDialTimeout)
	if err != nil {
		if g.stopping() {
			return // shutting down; not a failure
		}
		absent := errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
		badPath := errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENAMETOOLONG)
		switch {
		case !t.explicit && (absent || badPath):
			g.fail("absent", slog.LevelDebug, "distcache-gpu helper not available; vector searches stay on the CPU",
				"socket", path, "err", err)
		case absent:
			g.fail("absent", slog.LevelInfo, "distcache-gpu helper not available; vector searches stay on the CPU",
				"socket", path)
		default:
			g.fail("dial", slog.LevelWarn, "distcache-gpu helper connection failed", "socket", path, "err", err)
		}
		return
	}
	g.mu.Lock()
	if g.stopping() {
		g.mu.Unlock()
		_ = nc.Close() // shutting down
		return
	}
	g.dialing = nc
	g.mu.Unlock()
	r := bufio.NewReaderSize(nc, 64<<10)
	ack, err := g.handshake(nc, r)
	g.mu.Lock()
	g.dialing = nil
	quitting := g.stopping()
	g.mu.Unlock()
	if quitting {
		_ = nc.Close() // stop came during the handshake
		return
	}
	if err != nil {
		_ = nc.Close() // not usable
		var remote *gpuRemoteError
		if errors.As(err, &remote) || errors.Is(err, errGPUProto) {
			g.fail("proto", slog.LevelWarn, "distcache-gpu helper speaks another protocol version; not using it",
				"socket", path, "want", gpuproto.ProtoVersion, "err", err)
		} else {
			g.fail("handshake", slog.LevelWarn, "distcache-gpu helper handshake failed", "socket", path, "err", err)
		}
		return
	}
	c := &gpuConn{g: g, nc: nc, path: path, ack: *ack, pending: map[uint64]chan gpuReply{},
		qwake: make(chan struct{}, 1), finished: make(chan struct{})}
	g.setFailClass("")
	g.conns.Add(2)
	g.cur.Store(c)
	go c.read(r)
	go c.writeLoop()
	g.log.Info("distcache-gpu helper connected", "socket", path, "device", ack.Device, "cc", ack.CC,
		"mem_total", ack.MemTotal, "mem_limit", ack.MemLimit, "mem_used", ack.MemUsed,
		"run_id", hex.EncodeToString(g.runID[:]))
}

// errGPUProto is a HelloAck of another protocol version.
var errGPUProto = errors.New("protocol version mismatch")

// handshake sends Hello and reads the HelloAck.
func (g *gpuClient) handshake(nc net.Conn, r *bufio.Reader) (*gpuproto.HelloAck, error) {
	id := g.reqID.Add(1)
	_ = nc.SetDeadline(time.Now().Add(gpuHandshakeTimeout))
	if _, err := nc.Write(gpuproto.AppendFrame(nil, gpuproto.KindHello, id,
		&gpuproto.Hello{Proto: gpuproto.ProtoVersion, RunID: g.runID})); err != nil {
		return nil, err
	}
	kind, _, body, err := gpuproto.ReadFrame(r, nil)
	if err != nil {
		return nil, err
	}
	_ = nc.SetDeadline(time.Time{})
	switch kind {
	case gpuproto.KindHelloAck:
		ack := new(gpuproto.HelloAck)
		if err := ack.Decode(body); err != nil {
			return nil, err
		}
		if ack.Proto != gpuproto.ProtoVersion {
			return nil, fmt.Errorf("%w: helper has %d", errGPUProto, ack.Proto)
		}
		return ack, nil
	case gpuproto.KindError:
		e := new(gpuproto.Error)
		if err := e.Decode(body); err != nil {
			return nil, err
		}
		return nil, &gpuRemoteError{Code: e.Code, Text: e.Text}
	}
	return nil, fmt.Errorf("%w: kind %d to hello", errGPUUnexpected, kind)
}

// refreshStats asks the helper for its counters and keeps the reply.
func (g *gpuClient) refreshStats(c *gpuConn) {
	ctx, cancel := context.WithTimeout(context.Background(), gpuStatsTimeout)
	defer cancel()
	msg, err := c.call(ctx, gpuproto.KindStats, &gpuproto.Stats{})
	if st, ok := msg.(*gpuproto.StatsReply); err == nil && ok {
		c.helperStats.Store(st)
	}
}

// read dispatches the helper's replies until the connection ends, then fails
// the waiting requests and reports the disconnect.
func (c *gpuConn) read(r *bufio.Reader) {
	g := c.g
	defer g.conns.Done()
	var buf []byte
	var err error
	for {
		var kind gpuproto.Kind
		var reqID uint64
		var body []byte
		kind, reqID, body, err = gpuproto.ReadFrame(r, buf)
		if err != nil {
			break
		}
		if cap(body) > cap(buf) && cap(body) <= gpuMaxKeptBuf {
			buf = body
		}
		var msg gpuproto.Message
		if msg, err = gpuproto.NewMessage(kind); err == nil {
			err = msg.Decode(body)
		}
		if err != nil {
			err = fmt.Errorf("bad frame from helper: %w", err)
			break
		}
		c.pmu.Lock()
		ch, ok := c.pending[reqID]
		delete(c.pending, reqID)
		c.pmu.Unlock()
		if ok { // else a reply nobody waits for any more
			ch <- gpuReply{msg: msg}
		}
	}
	_ = c.nc.Close() // the connection is over
	c.qmu.Lock()
	c.qclosed, c.queue = true, nil
	c.qmu.Unlock()
	close(c.finished) // the writer exits
	c.pmu.Lock()
	c.closed = true
	for id, ch := range c.pending {
		ch <- gpuReply{err: errGPUDisconnected}
		delete(c.pending, id)
	}
	c.pmu.Unlock()
	g.cur.CompareAndSwap(c, nil)
	if !c.deliberate.Load() {
		if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
			err = errGPUDisconnected
		}
		// The retries of this outage stay silent.
		g.setFailClass("absent")
		g.log.Warn("distcache-gpu helper connection lost; vector searches stay on the CPU, retrying every 5s",
			"socket", c.path, "err", err)
	}
	if fn := g.onDisconnect.Load(); fn != nil {
		(*fn)()
	}
}

// closeDeliberately closes the connection without it counting as a failure.
func (c *gpuConn) closeDeliberately() {
	c.deliberate.Store(true)
	c.g.cur.CompareAndSwap(c, nil)
	_ = c.nc.Close() // the reader finishes the teardown
}

// enqueue queues one frame for the writer without waiting on the socket. A
// frame that would take the unsent bytes past gpuMaxQueued closes the
// connection: the helper is not keeping up, and reconnecting re-uploads the
// mirrors.
func (c *gpuConn) enqueue(kind gpuproto.Kind, reqID uint64, msg interface{ AppendTo([]byte) []byte }) error {
	c.qmu.Lock()
	if c.qclosed {
		c.qmu.Unlock()
		return errGPUDisconnected
	}
	n := len(c.queue)
	// Large frames are sized before they are encoded, so a refused one is
	// never encoded; the rest are small and checked after.
	if n+c.inflight+gpuFrameLen(msg) <= gpuMaxQueued {
		c.queue = gpuproto.AppendFrame(c.queue, kind, reqID, msg)
	}
	if len(c.queue) == n || len(c.queue)+c.inflight > gpuMaxQueued {
		c.queue = c.queue[:n]
		c.qclosed = true
		c.qmu.Unlock()
		_ = c.nc.Close() // the reader tears down
		return errGPUQueueFull
	}
	c.qmu.Unlock()
	select {
	case c.qwake <- struct{}{}:
	default:
	}
	return nil
}

// unsent returns the bytes queued or being written, and whether the
// connection is closing.
func (c *gpuConn) unsent() (n int, closed bool) {
	c.qmu.Lock()
	defer c.qmu.Unlock()
	return len(c.queue) + c.inflight, c.qclosed
}

// gpuFrameHeader is the size of a frame header: body length, kind, reqID.
const gpuFrameHeader = 4 + 1 + 8

// gpuFrameLen returns the encoded frame size of the messages that can be
// large (MirrorPut, MirrorFree, Search), and 0 for the others, which are
// small.
func gpuFrameLen(msg interface{ AppendTo([]byte) []byte }) int {
	switch m := msg.(type) {
	case *gpuproto.MirrorPut:
		return gpuFrameHeader + 8 + 4 + 4*len(m.Slots) + len(m.Live) + 4 + len(m.Vecs) + 4 + 4*len(m.Ranges)
	case *gpuproto.Search:
		return gpuFrameHeader + 8 + 4 + 4 + len(m.Query) + 4
	case *gpuproto.MirrorFree:
		return gpuFrameHeader + 8 + 4 + 4*len(m.Slots)
	}
	return 0
}

// writeLoop sends queued frames until the connection ends. Each write must
// make progress within gpuWriteStall; a stalled or failed write closes the
// connection, since a partial frame may be on the wire.
func (c *gpuConn) writeLoop() {
	defer c.g.conns.Done()
	var spare []byte
	for {
		// The queue and the batch being written swap arrays only when the
		// queue holds frames, so spare is never the queue's own array and
		// an enqueue during the write cannot touch out.
		c.qmu.Lock()
		closed := c.qclosed
		var out []byte
		if !closed && len(c.queue) > 0 {
			out = c.queue
			c.queue = spare[:0]
			c.inflight = len(out)
		}
		c.qmu.Unlock()
		if closed {
			return
		}
		if len(out) == 0 {
			select {
			case <-c.qwake:
				continue
			case <-c.finished:
				return
			}
		}
		for rest := out; len(rest) > 0; {
			_ = c.nc.SetWriteDeadline(time.Now().Add(gpuWriteStall))
			n, err := c.nc.Write(rest)
			rest = rest[n:]
			if err != nil && !(n > 0 && errors.Is(err, os.ErrDeadlineExceeded)) {
				_ = c.nc.Close() // the reader tears down
				return
			}
		}
		c.qmu.Lock()
		c.inflight = 0
		c.qmu.Unlock()
		spare = nil
		if cap(out) <= gpuMaxKeptBuf {
			spare = out[:0]
		}
	}
}

// call sends a request and waits for its reply or the end of ctx. A reply
// that comes after ctx ends is discarded.
func (c *gpuConn) call(ctx context.Context, kind gpuproto.Kind, msg interface{ AppendTo([]byte) []byte }) (gpuproto.Message, error) {
	id := c.g.reqID.Add(1)
	ch := make(chan gpuReply, 1)
	c.pmu.Lock()
	if c.closed {
		c.pmu.Unlock()
		return nil, errGPUDisconnected
	}
	c.pending[id] = ch
	c.pmu.Unlock()
	if err := c.enqueue(kind, id, msg); err != nil {
		c.forget(id)
		return nil, err
	}
	select {
	case r := <-ch:
		return r.msg, r.err
	case <-ctx.Done():
		c.forget(id)
		return nil, ctx.Err()
	}
}

// forget stops waiting for request id.
func (c *gpuConn) forget(id uint64) {
	c.pmu.Lock()
	delete(c.pending, id)
	c.pmu.Unlock()
}

// call sends a request to the connected helper and waits for its reply or
// the end of ctx.
func (g *gpuClient) call(ctx context.Context, kind gpuproto.Kind, msg interface{ AppendTo([]byte) []byte }) (gpuproto.Message, error) {
	c := g.cur.Load()
	if c == nil {
		return nil, errGPUNotConnected
	}
	return c.call(ctx, kind, msg)
}

// send queues a frame that has no reply (MirrorPut, MirrorFree, MirrorDrop)
// without waiting on the socket. Frames go out in the order send and call
// queue them.
func (g *gpuClient) send(kind gpuproto.Kind, msg interface{ AppendTo([]byte) []byte }) error {
	c := g.cur.Load()
	if c == nil {
		return errGPUNotConnected
	}
	return c.enqueue(kind, g.reqID.Add(1), msg)
}

// search asks the helper for the k nearest slots of mirror to the quantized
// query q (Q8 range qr). It returns when the reply comes, the connection
// ends or ctx ends, whichever is first. An Error from the helper is returned
// as a *gpuRemoteError.
func (g *gpuClient) search(ctx context.Context, mirror uint64, k int, q []byte, qr float32) ([]uint32, []float32, error) {
	msg, err := g.call(ctx, gpuproto.KindSearch, &gpuproto.Search{Mirror: mirror, K: uint32(max(k, 0)), Query: q, QRange: qr})
	if err != nil {
		return nil, nil, err
	}
	switch m := msg.(type) {
	case *gpuproto.Results:
		return m.Slots, m.Dists, nil
	case *gpuproto.Error:
		return nil, nil, &gpuRemoteError{Code: m.Code, Text: m.Text}
	}
	return nil, nil, errGPUUnexpected
}

// pendingCount returns how many requests on the current connection await a
// reply.
func (g *gpuClient) pendingCount() int {
	c := g.cur.Load()
	if c == nil {
		return 0
	}
	c.pmu.Lock()
	defer c.pmu.Unlock()
	return len(c.pending)
}

// noteRouted counts a search sent to the helper, for TRUTH or a busy CPU.
func (g *gpuClient) noteRouted(truth bool) {
	if truth {
		g.routedTruth.Add(1)
	} else {
		g.routedBusy.Add(1)
	}
}

// noteFallback counts a search that went back to the CPU for reason, one of
// the gpuFallback constants.
func (g *gpuClient) noteFallback(reason int) { g.fallback[reason].Add(1) }

// stats returns the client's state and counters.
func (g *gpuClient) stats() gpuStats {
	st := gpuStats{
		RoutedTruth: g.routedTruth.Load(),
		RoutedBusy:  g.routedBusy.Load(),
		Fallback:    make(map[string]uint64, gpuFallbackReasons),
	}
	for i, n := range gpuFallbackNames {
		st.Fallback[n] = g.fallback[i].Load()
	}
	c := g.cur.Load()
	if c == nil {
		return st
	}
	st.Connected = true
	st.Device, st.CC = c.ack.Device, c.ack.CC
	st.MemTotal, st.MemUsed = c.ack.MemTotal, c.ack.MemUsed
	if hs := c.helperStats.Load(); hs != nil {
		st.MemUsed, st.Mirrors = hs.MemUsed, int(hs.Mirrors)
		st.Batches, st.Queries, st.GPUNanos = hs.Batches, hs.Queries, hs.GPUNanos
	}
	return st
}
