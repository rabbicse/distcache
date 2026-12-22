// Package helper is the distcache-gpu process minus its flags: it listens on
// a unix socket, serves one DistCache server connection at a time, applies
// mirror frames to the store and batches searches per mirror (batch.go).
//
// Each connection has a reader (the serving goroutine), one worker goroutine
// per mirror that applies that mirror's frames in arrival order and batches
// its searches, and one writer goroutine that sends replies. The reader never
// waits on the backend and nobody but the writer waits on the peer.
package helper

import (
	"bufio"
	"context"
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

	"github.com/rabbicse/distcache/gpu/internal/backend"
	"github.com/rabbicse/distcache/gpu/internal/store"
	"github.com/rabbicse/distcache/src/gpuproto"
)

// Config holds the helper's socket path and batching knobs.
type Config struct {
	// Socket is the unix socket path the helper listens on.
	Socket string
	// BatchWait is how long a batch waits for more searches after its first.
	BatchWait time.Duration
	// BatchMax is the most searches one backend call takes.
	BatchMax int
}

// Helper serves the DistCache server over a unix socket.
type Helper struct {
	cfg Config
	st  *store.Store
	b   backend.Backend
	log *slog.Logger

	batches  atomic.Uint64 // backend Search calls
	queries  atomic.Uint64 // searches answered by those calls
	gpuNanos atomic.Uint64 // time spent in backend Search

	handover sync.Mutex // serializes connections taking over from each other

	mu      sync.Mutex
	cur     *conn             // the connection being served, if any
	live    map[net.Conn]bool // every accepted socket not yet finished
	closing bool              // Serve is shutting down
	conns   sync.WaitGroup    // per-connection goroutines
}

// handshakeTimeout bounds how long an accepted connection may take to send
// its Hello before it is dropped.
const handshakeTimeout = 10 * time.Second

// replyTimeout bounds a direct write during the handshake and the final
// flush at teardown, so a peer that stopped reading cannot hold either.
const replyTimeout = time.Second

// New returns a helper that keeps mirrors in st, allocated on b.
func New(cfg Config, st *store.Store, b backend.Backend, log *slog.Logger) *Helper {
	cfg.BatchMax = max(cfg.BatchMax, 1)
	cfg.BatchWait = max(cfg.BatchWait, 0)
	if log == nil {
		log = slog.Default()
	}
	return &Helper{cfg: cfg, st: st, b: b, log: log, live: map[net.Conn]bool{}}
}

// Serve listens on the socket until ctx is done, then closes every
// connection, waits for their goroutines and removes the socket file. A stale
// socket at the path is removed first; a socket another process still
// answers on, or any other file, is an error.
func (h *Helper) Serve(ctx context.Context) error {
	path := h.cfg.Socket
	if path == "" {
		return errors.New("helper: no socket path")
	}
	if err := removeStale(path); err != nil {
		return err
	}
	// The socket must never exist with wider permissions than 0600, so it is
	// created under a umask that clears everything else. The umask is
	// process-wide; this runs once at startup, before the helper creates any
	// other file, and it is restored straight after.
	old := syscall.Umask(0o177)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	syscall.Umask(old)
	if err != nil {
		return fmt.Errorf("helper: listen: %w", err)
	}
	defer os.Remove(path)
	h.log.Info("listening", "socket", path)

	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
		case <-stop:
		}
		ln.Close()
	}()

	for {
		nc, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				break
			}
			h.log.Warn("accept failed", "err", err)
			time.Sleep(50 * time.Millisecond)
			continue
		}
		h.mu.Lock()
		h.live[nc] = true
		h.mu.Unlock()
		h.conns.Add(1)
		go h.accept(nc)
	}
	h.mu.Lock()
	h.closing = true
	if h.cur != nil {
		h.cur.stop()
	}
	for nc := range h.live {
		nc.Close()
	}
	h.mu.Unlock()
	h.conns.Wait()
	return nil
}

// removeStale deletes a socket left at path by an earlier run. Any other file
// there is an error, as is a socket another process still listens on.
func removeStale(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("helper: socket path: %w", err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("helper: %s exists and is not a socket", path)
	}
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		c.Close()
		return fmt.Errorf("helper: socket %s is in use", path)
	}
	// A socket that vanished since the Lstat is as good as removed.
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("helper: remove stale socket: %w", err)
	}
	return nil
}

// accept runs one accepted socket: the handshake, the takeover from the
// connection being served, then the connection itself. A socket that never
// completes a valid Hello leaves the served connection alone.
func (h *Helper) accept(nc net.Conn) {
	defer h.conns.Done()
	c := &conn{h: h, nc: nc, quit: make(chan struct{}), finished: make(chan struct{}), workers: map[uint64]*worker{}}
	defer func() {
		nc.Close()
		h.mu.Lock()
		delete(h.live, nc)
		if h.cur == c {
			h.cur = nil
		}
		h.mu.Unlock()
	}()
	r := bufio.NewReaderSize(nc, 64<<10)
	hello, reqID, ok := c.readHello(r)
	if !ok || !h.takeOver(c, hello, reqID) {
		close(c.finished)
		return
	}
	c.serve(r)
}

// takeOver makes c the served connection. It stops the connection before it
// and waits until that one has fully finished (reader, workers and writer),
// so none of its frames reach the store afterwards; only then does it drop
// every mirror and answer c's Hello. It reports false when c cannot be
// served.
func (h *Helper) takeOver(c *conn, hello *gpuproto.Hello, reqID uint64) bool {
	h.handover.Lock()
	defer h.handover.Unlock()
	h.mu.Lock()
	old, closing := h.cur, h.closing
	h.mu.Unlock()
	if closing {
		return false
	}
	if old != nil {
		h.log.Info("new connection replaces the open one")
		old.stop()
		<-old.finished
	}
	ack := h.hello(hello)
	c.nc.SetWriteDeadline(time.Now().Add(replyTimeout))
	_, err := c.nc.Write(gpuproto.AppendFrame(nil, gpuproto.KindHelloAck, reqID, ack))
	c.nc.SetWriteDeadline(time.Time{})
	if err != nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closing {
		return false
	}
	h.cur = c
	return true
}

// conn is one server connection.
type conn struct {
	h        *Helper
	nc       net.Conn
	out      *writer
	quit     chan struct{} // closed when the connection must stop applying frames
	quitOnce sync.Once
	finished chan struct{} // closed when every goroutine of the connection is done

	mu      sync.Mutex         // guards workers and every worker's queue
	workers map[uint64]*worker // by mirror id
	wg      sync.WaitGroup     // worker goroutines
}

// stop makes the connection stop applying frames and closes its socket. Its
// goroutines then finish and close finished.
func (c *conn) stop() {
	c.quitOnce.Do(func() { close(c.quit) })
	c.nc.Close()
}

// stopped reports whether the connection has been told to stop.
func (c *conn) stopped() bool {
	select {
	case <-c.quit:
		return true
	default:
		return false
	}
}

// maxKeptBuf is the largest read buffer kept between frames.
const maxKeptBuf = 1 << 20

// serve runs the connection after its handshake, until the peer goes away,
// breaks the protocol or is replaced.
func (c *conn) serve(r *bufio.Reader) {
	c.out = newWriter(c.nc)
	go c.out.run()
	defer c.teardown()
	var buf []byte
	for {
		kind, reqID, body, err := gpuproto.ReadFrame(r, buf)
		if c.stopped() {
			// Frames still buffered after a takeover must not be applied.
			return
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				c.h.log.Warn("connection read failed", "err", err)
			}
			return
		}
		if cap(body) > cap(buf) && cap(body) <= maxKeptBuf {
			buf = body
		}
		if !c.handle(kind, reqID, body) {
			return
		}
	}
}

// teardown stops the workers, sends what replies are queued (for at most
// replyTimeout) and closes the socket.
func (c *conn) teardown() {
	c.quitOnce.Do(func() { close(c.quit) })
	c.wg.Wait()
	c.nc.SetWriteDeadline(time.Now().Add(replyTimeout))
	c.out.close()
	c.nc.Close()
	close(c.finished)
}

// protocolError is the Error a broken handshake or frame gets before the
// connection closes.
var protocolError = &gpuproto.Error{Code: gpuproto.ErrInternal, Text: "protocol"}

// readHello reads the first frame, which must arrive within handshakeTimeout
// and be a Hello of this protocol version. Anything else gets protocolError.
func (c *conn) readHello(r *bufio.Reader) (*gpuproto.Hello, uint64, bool) {
	c.nc.SetReadDeadline(time.Now().Add(handshakeTimeout))
	kind, reqID, body, err := gpuproto.ReadFrame(r, nil)
	if err != nil {
		return nil, 0, false
	}
	c.nc.SetReadDeadline(time.Time{})
	hello := new(gpuproto.Hello)
	if kind != gpuproto.KindHello || hello.Decode(body) != nil || hello.Proto != gpuproto.ProtoVersion {
		c.h.log.Warn("protocol mismatch on hello", "kind", kind, "proto", hello.Proto, "want", gpuproto.ProtoVersion)
		c.nc.SetWriteDeadline(time.Now().Add(replyTimeout))
		c.nc.Write(gpuproto.AppendFrame(nil, gpuproto.KindError, reqID, protocolError))
		return nil, 0, false
	}
	return hello, reqID, true
}

// hello drops every mirror, since one helper serves one server and nothing
// survives a reconnect, and returns the HelloAck describing the device.
func (h *Helper) hello(m *gpuproto.Hello) *gpuproto.HelloAck {
	h.st.DropAll()
	name, cc, total, _ := h.b.Device()
	h.log.Info("server connected", "run_id", hex.EncodeToString(m.RunID[:]))
	return &gpuproto.HelloAck{
		Proto:    gpuproto.ProtoVersion,
		Device:   name,
		CC:       cc,
		MemTotal: total,
		MemLimit: h.st.Limit(),
		MemUsed:  h.st.Used(),
	}
}

// handle decodes and dispatches one frame after the handshake. It reports
// false when the connection must close.
func (c *conn) handle(kind gpuproto.Kind, reqID uint64, body []byte) bool {
	msg, err := gpuproto.NewMessage(kind)
	if err == nil {
		err = msg.Decode(body)
	}
	if err != nil {
		c.h.log.Warn("bad frame", "kind", kind, "err", err)
		c.out.send(gpuproto.KindError, reqID, protocolError)
		return false
	}
	switch m := msg.(type) {
	case *gpuproto.Hello:
		if m.Proto != gpuproto.ProtoVersion {
			c.h.log.Warn("protocol mismatch on hello", "proto", m.Proto, "want", gpuproto.ProtoVersion)
			c.out.send(gpuproto.KindError, reqID, protocolError)
			return false
		}
		// A second Hello on the live connection. The server only sends Hello
		// first, so this is not expected; it drops every mirror at once, not
		// in order with ops this connection's workers still have queued.
		c.out.send(gpuproto.KindHelloAck, reqID, c.h.hello(m))
	case *gpuproto.Stats:
		c.out.send(gpuproto.KindStatsReply, reqID, &gpuproto.StatsReply{
			Mirrors:  uint32(c.h.st.Count()),
			MemUsed:  c.h.st.Used(),
			Batches:  c.h.batches.Load(),
			Queries:  c.h.queries.Load(),
			GPUNanos: c.h.gpuNanos.Load(),
		})
	case *gpuproto.MirrorCreate:
		c.enqueue(m.Mirror, op{kind: kind, reqID: reqID, msg: msg})
	case *gpuproto.MirrorPut:
		c.enqueue(m.Mirror, op{kind: kind, reqID: reqID, msg: msg})
	case *gpuproto.MirrorFree:
		c.enqueue(m.Mirror, op{kind: kind, reqID: reqID, msg: msg})
	case *gpuproto.MirrorDrop:
		c.enqueue(m.Mirror, op{kind: kind, reqID: reqID, msg: msg})
	case *gpuproto.Search:
		c.enqueue(m.Mirror, op{kind: kind, reqID: reqID, msg: msg, at: time.Now()})
	default:
		c.h.log.Warn("unexpected frame from server", "kind", kind)
		c.out.send(gpuproto.KindError, reqID, protocolError)
		return false
	}
	return true
}

// writer sends replies from one goroutine. Senders append encoded frames to
// a buffer and never wait on the socket; the writer swaps the buffer out and
// writes it whole, so replies that pile up go out in one write.
type writer struct {
	nc   net.Conn
	wake chan struct{} // signalled when buf gains a frame
	stop chan struct{} // closed to drain and exit
	done chan struct{} // closed when run returns

	mu     sync.Mutex
	buf    []byte // frames waiting to be written
	broken bool   // a write failed; frames are discarded
}

// maxKeptOut is the largest write buffer kept between writes.
const maxKeptOut = 4 << 20

// maxPendingOut is the most reply bytes allowed to wait for a peer that is
// not reading; past it the connection is closed.
const maxPendingOut = 64 << 20

// newWriter returns a writer for nc; the caller starts run.
func newWriter(nc net.Conn) *writer {
	return &writer{nc: nc, wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
}

// send queues one frame. When more than maxPendingOut bytes are already
// waiting, the peer is not reading: the frame is dropped and the connection
// closed.
func (w *writer) send(kind gpuproto.Kind, reqID uint64, msg interface{ AppendTo([]byte) []byte }) {
	w.mu.Lock()
	if w.broken {
		w.mu.Unlock()
		return
	}
	if len(w.buf) > maxPendingOut {
		w.broken, w.buf = true, nil
		w.mu.Unlock()
		w.nc.Close()
		return
	}
	w.buf = gpuproto.AppendFrame(w.buf, kind, reqID, msg)
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// run writes queued frames until close, sending whatever is queued then.
func (w *writer) run() {
	defer close(w.done)
	var spare []byte
	stopping := false
	for {
		w.mu.Lock()
		out := w.buf
		w.buf = spare[:0]
		w.mu.Unlock()
		if len(out) > 0 {
			if _, err := w.nc.Write(out); err != nil {
				w.mu.Lock()
				w.broken, w.buf = true, nil
				w.mu.Unlock()
				w.nc.Close()
				return
			}
			if cap(out) <= maxKeptOut {
				spare = out[:0]
			} else {
				spare = nil
			}
			continue
		}
		spare = out[:0]
		if stopping {
			return
		}
		select {
		case <-w.wake:
		case <-w.stop:
			stopping = true
		}
	}
}

// close sends what is queued and stops the writer.
func (w *writer) close() {
	close(w.stop)
	<-w.done
}
