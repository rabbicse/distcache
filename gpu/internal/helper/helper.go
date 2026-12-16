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

	mu    sync.Mutex
	cur   *conn          // the connection being served, if any
	conns sync.WaitGroup // serving goroutines
}

// New returns a helper that keeps mirrors in st, allocated on b.
func New(cfg Config, st *store.Store, b backend.Backend, log *slog.Logger) *Helper {
	cfg.BatchMax = max(cfg.BatchMax, 1)
	cfg.BatchWait = max(cfg.BatchWait, 0)
	if log == nil {
		log = slog.Default()
	}
	return &Helper{cfg: cfg, st: st, b: b, log: log}
}

// Serve listens on the socket until ctx is done, then closes the connection,
// waits for its goroutines and removes the socket file. A stale socket file
// is removed first; one another process still answers on is an error.
func (h *Helper) Serve(ctx context.Context) error {
	path := h.cfg.Socket
	if path == "" {
		return errors.New("helper: no socket path")
	}
	if err := removeStale(path); err != nil {
		return err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return fmt.Errorf("helper: listen: %w", err)
	}
	defer os.Remove(path)
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return fmt.Errorf("helper: chmod socket: %w", err)
	}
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
		h.replace(nc)
	}
	h.mu.Lock()
	if h.cur != nil {
		h.cur.nc.Close()
	}
	h.mu.Unlock()
	h.conns.Wait()
	return nil
}

// removeStale deletes whatever is left at path from an earlier run, unless it
// is a directory or a socket another process is still listening on.
func removeStale(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("helper: socket path: %w", err)
	}
	if fi.IsDir() {
		return fmt.Errorf("helper: socket path %s is a directory", path)
	}
	if fi.Mode()&os.ModeSocket != 0 {
		if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
			c.Close()
			return fmt.Errorf("helper: socket %s is in use", path)
		}
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("helper: remove stale socket: %w", err)
	}
	return nil
}

// replace makes nc the served connection, closing the one before it. The old
// connection's goroutines wind down on their own.
func (h *Helper) replace(nc net.Conn) {
	c := &conn{h: h, nc: nc, done: make(chan struct{}), workers: map[uint64]*worker{}}
	h.mu.Lock()
	if h.cur != nil {
		h.log.Info("new connection replaces the open one")
		h.cur.nc.Close()
	}
	h.cur = c
	h.mu.Unlock()
	h.conns.Add(1)
	go func() {
		defer h.conns.Done()
		c.serve()
		h.mu.Lock()
		if h.cur == c {
			h.cur = nil
		}
		h.mu.Unlock()
	}()
}

// conn is one server connection.
type conn struct {
	h    *Helper
	nc   net.Conn
	out  *writer
	done chan struct{} // closed when the reader stops

	mu      sync.Mutex         // guards workers and every worker's queue
	workers map[uint64]*worker // by mirror id
	wg      sync.WaitGroup     // worker goroutines
}

// maxKeptBuf is the largest read buffer kept between frames.
const maxKeptBuf = 1 << 20

// serve runs the connection: the handshake, then frames until the peer goes
// away or breaks the protocol.
func (c *conn) serve() {
	r := bufio.NewReaderSize(c.nc, 64<<10)
	if !c.handshake(r) {
		c.nc.Close()
		return
	}
	c.out = newWriter(c.nc)
	go c.out.run()
	defer c.teardown()
	var buf []byte
	for {
		kind, reqID, body, err := gpuproto.ReadFrame(r, buf)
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

// teardown stops the workers, sends what replies are queued and closes the
// socket.
func (c *conn) teardown() {
	close(c.done)
	c.wg.Wait()
	c.out.close()
	c.nc.Close()
}

// protocolError is the Error a broken handshake or frame gets before the
// connection closes.
var protocolError = &gpuproto.Error{Code: gpuproto.ErrInternal, Text: "protocol"}

// handshake reads the first frame, which must be a Hello of this protocol
// version, and answers it. It reports whether the connection may go on.
func (c *conn) handshake(r *bufio.Reader) bool {
	kind, reqID, body, err := gpuproto.ReadFrame(r, nil)
	if err != nil {
		return false
	}
	var hello gpuproto.Hello
	if kind != gpuproto.KindHello || hello.Decode(body) != nil || hello.Proto != gpuproto.ProtoVersion {
		c.h.log.Warn("protocol mismatch on hello", "kind", kind, "proto", hello.Proto, "want", gpuproto.ProtoVersion)
		c.nc.Write(gpuproto.AppendFrame(nil, gpuproto.KindError, reqID, protocolError))
		return false
	}
	ack := c.h.hello(&hello)
	_, err = c.nc.Write(gpuproto.AppendFrame(nil, gpuproto.KindHelloAck, reqID, ack))
	return err == nil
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

// newWriter returns a writer for nc; the caller starts run.
func newWriter(nc net.Conn) *writer {
	return &writer{nc: nc, wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
}

// send queues one frame.
func (w *writer) send(kind gpuproto.Kind, reqID uint64, msg interface{ AppendTo([]byte) []byte }) {
	w.mu.Lock()
	if !w.broken {
		w.buf = gpuproto.AppendFrame(w.buf, kind, reqID, msg)
	}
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
