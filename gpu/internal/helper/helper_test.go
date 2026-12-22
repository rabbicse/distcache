package helper

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/rabbicse/distcache/gpu/internal/backend"
	"github.com/rabbicse/distcache/gpu/internal/store"
	"github.com/rabbicse/distcache/src/gpuproto"
)

// testBackend returns the backend named by HELPER_BACKEND: cpu (the default)
// or cuda, which skips the test in a build without the cuda tag.
func testBackend(t *testing.T) backend.Backend {
	t.Helper()
	switch name := os.Getenv("HELPER_BACKEND"); name {
	case "", "cpu":
		return backend.NewCPU(4)
	case "cuda":
		return cudaBackend(t)
	default:
		t.Fatalf("unknown HELPER_BACKEND %q", name)
		return nil
	}
}

// countingBackend wraps a backend and counts the Search calls its mirrors get.
type countingBackend struct {
	backend.Backend
	searches atomic.Int64
}

// Alloc implements backend.Backend.
func (b *countingBackend) Alloc(q gpuproto.Quant, dim, capacity int) (backend.Mirror, error) {
	m, err := b.Backend.Alloc(q, dim, capacity)
	if err != nil {
		return nil, err
	}
	return &countingMirror{Mirror: m, n: &b.searches}, nil
}

// countingMirror is the mirror countingBackend hands out.
type countingMirror struct {
	backend.Mirror
	n *atomic.Int64
}

// Search implements backend.Mirror.
func (m *countingMirror) Search(q [][]byte, r []float32, k int) ([][]uint32, [][]float32, error) {
	m.n.Add(1)
	return m.Mirror.Search(q, r, k)
}

// running is a helper serving on a temporary socket.
type running struct {
	h    *Helper
	st   *store.Store
	sock string
	stop func()
}

// start runs a helper over b until the test ends.
func start(t *testing.T, b backend.Backend, cfg Config) *running {
	t.Helper()
	dir, err := os.MkdirTemp("", "dgpu")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if cfg.Socket == "" {
		cfg.Socket = filepath.Join(dir, "h.sock")
	}
	if cfg.BatchMax == 0 {
		cfg.BatchMax = 256
	}
	st := store.New(b, 0)
	h := New(cfg, st, b, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Serve(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if fi, err := os.Stat(cfg.Socket); err == nil && fi.Mode()&os.ModeSocket != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("socket never appeared")
		}
		time.Sleep(5 * time.Millisecond)
	}
	r := &running{h: h, st: st, sock: cfg.Socket}
	var stopped bool
	r.stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	}
	t.Cleanup(r.stop)
	return r
}

// client is a test connection to the helper.
type client struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
}

// dial connects to the helper without sending Hello.
func (r *running) dial(t *testing.T) *client {
	t.Helper()
	conn, err := net.Dial("unix", r.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	return &client{t: t, conn: conn, r: bufio.NewReader(conn)}
}

// hello connects and completes the handshake.
func (r *running) hello(t *testing.T) *client {
	t.Helper()
	c := r.dial(t)
	c.send(gpuproto.KindHello, 1, &gpuproto.Hello{Proto: gpuproto.ProtoVersion})
	kind, _, msg := c.recv()
	ack, ok := msg.(*gpuproto.HelloAck)
	if kind != gpuproto.KindHelloAck || !ok || ack.Proto != gpuproto.ProtoVersion {
		t.Fatalf("hello answered with %v %#v", kind, msg)
	}
	return c
}

// send writes one frame.
func (c *client) send(kind gpuproto.Kind, reqID uint64, msg gpuproto.Message) {
	c.t.Helper()
	if _, err := c.conn.Write(gpuproto.AppendFrame(nil, kind, reqID, msg)); err != nil {
		c.t.Fatal(err)
	}
}

// recv reads and decodes one frame.
func (c *client) recv() (gpuproto.Kind, uint64, gpuproto.Message) {
	c.t.Helper()
	kind, reqID, body, err := gpuproto.ReadFrame(c.r, nil)
	if err != nil {
		c.t.Fatalf("read: %v", err)
	}
	msg, err := gpuproto.NewMessage(kind)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := msg.Decode(body); err != nil {
		c.t.Fatalf("decode %v: %v", kind, err)
	}
	return kind, reqID, msg
}

// create makes a mirror and checks it was acknowledged.
func (c *client) create(reqID, mirror uint64, q gpuproto.Quant, dim uint32) {
	c.t.Helper()
	c.send(gpuproto.KindMirrorCreate, reqID, &gpuproto.MirrorCreate{Mirror: mirror, Quant: q, Dim: dim, Capacity: 16})
	kind, id, msg := c.recv()
	ack, ok := msg.(*gpuproto.MirrorAck)
	if kind != gpuproto.KindMirrorAck || id != reqID || !ok || !ack.OK || ack.Mirror != mirror {
		c.t.Fatalf("create answered with %v %d %#v", kind, id, msg)
	}
}

// expectError reads a frame and checks it is an Error with code for reqID.
func (c *client) expectError(reqID uint64, code uint16) *gpuproto.Error {
	c.t.Helper()
	kind, id, msg := c.recv()
	e, ok := msg.(*gpuproto.Error)
	if kind != gpuproto.KindError || !ok || id != reqID || e.Code != code {
		c.t.Fatalf("want error %d for %d, got %v %d %#v", code, reqID, kind, id, msg)
	}
	return e
}

// expectResults reads a frame and checks it is Results for reqID.
func (c *client) expectResults(reqID uint64) *gpuproto.Results {
	c.t.Helper()
	kind, id, msg := c.recv()
	res, ok := msg.(*gpuproto.Results)
	if kind != gpuproto.KindResults || !ok || id != reqID {
		c.t.Fatalf("want results for %d, got %v %d %#v", reqID, kind, id, msg)
	}
	return res
}

// expectClosed checks the helper closed the connection.
func (c *client) expectClosed() {
	c.t.Helper()
	if _, _, _, err := gpuproto.ReadFrame(c.r, nil); err == nil {
		c.t.Fatal("connection still open")
	}
}

// f32vec encodes float32 components little-endian.
func f32vec(v ...float32) []byte {
	var b []byte
	for _, x := range v {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(x))
	}
	return b
}

// TestHelloDropsMirrors checks every Hello drops all mirrors and that a new
// connection replaces the open one.
func TestHelloDropsMirrors(t *testing.T) {
	r := start(t, testBackend(t), Config{BatchWait: 200 * time.Microsecond})
	c1 := r.hello(t)
	c1.create(2, 7, gpuproto.QuantQ8, 4)
	if r.st.Count() != 1 {
		t.Fatalf("count %d after create", r.st.Count())
	}
	c2 := r.hello(t)
	if r.st.Count() != 0 || r.st.Used() != 0 {
		t.Fatalf("count %d used %d after second hello", r.st.Count(), r.st.Used())
	}
	c1.expectClosed()
	c2.send(gpuproto.KindSearch, 3, &gpuproto.Search{Mirror: 7, K: 1, Query: []byte{1, 2, 3, 4}, QRange: 1})
	c2.expectError(3, gpuproto.ErrNoMirror)
}

// TestSearchSeesEarlierPuts checks a put then a search on the same connection,
// sent back to back, finds the new vector, and that free, K 0 and a query of
// the wrong length behave.
func TestSearchSeesEarlierPuts(t *testing.T) {
	r := start(t, testBackend(t), Config{BatchWait: 200 * time.Microsecond})
	c := r.hello(t)
	c.create(2, 1, gpuproto.QuantF32, 3)
	c.create(3, 2, gpuproto.QuantQ8, 4)
	for i := 0; i < 20; i++ {
		slot := uint32(100 + i)
		c.send(gpuproto.KindMirrorPut, 0, &gpuproto.MirrorPut{Mirror: 1, Slots: []uint32{slot}, Live: []bool{true}, Vecs: f32vec(float32(i), 1, 0)})
		c.send(gpuproto.KindSearch, uint64(10+i), &gpuproto.Search{Mirror: 1, K: 1, Query: f32vec(float32(i), 1, 0)})
		if res := c.expectResults(uint64(10 + i)); len(res.Slots) != 1 || res.Slots[0] != slot {
			t.Fatalf("search %d got %v", i, res.Slots)
		}
	}
	c.send(gpuproto.KindMirrorPut, 0, &gpuproto.MirrorPut{Mirror: 2, Slots: []uint32{3}, Live: []bool{true}, Vecs: []byte{1, 2, 3, 4}, Ranges: []float32{1}})
	c.send(gpuproto.KindSearch, 40, &gpuproto.Search{Mirror: 2, K: 5, Query: []byte{1, 2, 3, 4}, QRange: 1})
	if res := c.expectResults(40); len(res.Slots) != 1 || res.Slots[0] != 3 {
		t.Fatalf("q8 search got %v", res.Slots)
	}
	c.send(gpuproto.KindMirrorFree, 0, &gpuproto.MirrorFree{Mirror: 2, Slots: []uint32{3}})
	c.send(gpuproto.KindSearch, 41, &gpuproto.Search{Mirror: 2, K: 5, Query: []byte{1, 2, 3, 4}, QRange: 1})
	if res := c.expectResults(41); len(res.Slots) != 0 {
		t.Fatalf("search after free got %v", res.Slots)
	}
	c.send(gpuproto.KindSearch, 42, &gpuproto.Search{Mirror: 1, K: 0, Query: f32vec(1, 1, 0)})
	if res := c.expectResults(42); len(res.Slots) != 0 {
		t.Fatalf("K 0 got %v", res.Slots)
	}
	c.send(gpuproto.KindSearch, 43, &gpuproto.Search{Mirror: 1, K: 1, Query: f32vec(1, 1)})
	c.expectError(43, gpuproto.ErrInternal)
	c.send(gpuproto.KindStats, 44, &gpuproto.Stats{})
	kind, id, msg := c.recv()
	if sr, ok := msg.(*gpuproto.StatsReply); kind != gpuproto.KindStatsReply || id != 44 || !ok || sr.Mirrors != 2 || sr.Queries < 22 || sr.Batches == 0 {
		t.Fatalf("stats answered with %v %d %#v", kind, id, msg)
	}
}

// TestBadPutDropsMirror checks a put that does not match the mirror's shape
// drops the mirror, so the next search reports ErrNoMirror.
func TestBadPutDropsMirror(t *testing.T) {
	r := start(t, testBackend(t), Config{BatchWait: 200 * time.Microsecond})
	c := r.hello(t)
	c.create(2, 1, gpuproto.QuantF32, 3)
	c.send(gpuproto.KindMirrorPut, 0, &gpuproto.MirrorPut{Mirror: 1, Slots: []uint32{0}, Live: []bool{true}, Vecs: f32vec(1, 2)})
	c.send(gpuproto.KindSearch, 3, &gpuproto.Search{Mirror: 1, K: 1, Query: f32vec(1, 2, 3)})
	c.expectError(3, gpuproto.ErrNoMirror)
	if r.st.Count() != 0 {
		t.Fatalf("count %d", r.st.Count())
	}
	// The id can be created again.
	c.create(4, 1, gpuproto.QuantF32, 3)
}

// TestBatching checks 200 searches sent at once reach the backend in at most
// ceil(200/BatchMax)+1 calls, each truncated to its own K and equal to a
// search of that query alone.
func TestBatching(t *testing.T) {
	cb := &countingBackend{Backend: testBackend(t)}
	const batchMax, n, dim, vecs = 64, 200, 8, 300
	r := start(t, cb, Config{BatchWait: 50 * time.Millisecond, BatchMax: batchMax})
	c := r.hello(t)
	c.create(2, 1, gpuproto.QuantQ8, dim)

	rng := rand.New(rand.NewSource(1))
	put := &gpuproto.MirrorPut{Mirror: 1}
	for i := 0; i < vecs; i++ {
		put.Slots = append(put.Slots, uint32(i))
		put.Live = append(put.Live, true)
		for j := 0; j < dim; j++ {
			put.Vecs = append(put.Vecs, byte(rng.Intn(256)))
		}
		put.Ranges = append(put.Ranges, rng.Float32()+0.1)
	}
	c.send(gpuproto.KindMirrorPut, 0, put)
	ref, err := backend.NewCPU(1).Alloc(gpuproto.QuantQ8, dim, vecs)
	if err != nil {
		t.Fatal(err)
	}
	if err := ref.Put(put); err != nil {
		t.Fatal(err)
	}

	searches := make([]*gpuproto.Search, n)
	var buf []byte
	for i := range searches {
		q := make([]byte, dim)
		for j := range q {
			q[j] = byte(rng.Intn(256))
		}
		searches[i] = &gpuproto.Search{Mirror: 1, K: uint32(1 + i%7), Query: q, QRange: 1}
		buf = gpuproto.AppendFrame(buf, gpuproto.KindSearch, uint64(1000+i), searches[i])
	}
	before := cb.searches.Load()
	if _, err := c.conn.Write(buf); err != nil {
		t.Fatal(err)
	}
	seen := map[uint64]bool{}
	for range searches {
		kind, id, msg := c.recv()
		res, ok := msg.(*gpuproto.Results)
		i := int(id) - 1000
		if kind != gpuproto.KindResults || !ok || i < 0 || i >= n || seen[id] {
			t.Fatalf("unexpected reply %v %d %#v", kind, id, msg)
		}
		seen[id] = true
		s := searches[i]
		wantSlots, wantDists, err := ref.Search([][]byte{s.Query}, []float32{s.QRange}, int(s.K))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Slots) != int(s.K) || len(res.Dists) != int(s.K) {
			t.Fatalf("query %d: %d results for K %d", i, len(res.Slots), s.K)
		}
		for j := range res.Slots {
			if res.Slots[j] != wantSlots[0][j] || res.Dists[j] != wantDists[0][j] {
				t.Fatalf("query %d result %d: got %d/%v want %d/%v", i, j, res.Slots[j], res.Dists[j], wantSlots[0][j], wantDists[0][j])
			}
		}
	}
	calls := cb.searches.Load() - before
	if limit := int64((n+batchMax-1)/batchMax + 1); calls > limit {
		t.Fatalf("%d backend searches for %d queries, want at most %d", calls, n, limit)
	}
}

// TestBadProtoVersion checks a Hello with another protocol version, and a
// first frame that is not Hello, get Error{ErrInternal, "protocol"} and a
// closed connection.
func TestBadProtoVersion(t *testing.T) {
	r := start(t, testBackend(t), Config{BatchWait: 200 * time.Microsecond})
	c := r.dial(t)
	c.send(gpuproto.KindHello, 9, &gpuproto.Hello{Proto: gpuproto.ProtoVersion + 1})
	if e := c.expectError(9, gpuproto.ErrInternal); e.Text != "protocol" {
		t.Fatalf("text %q", e.Text)
	}
	c.expectClosed()

	c = r.dial(t)
	c.send(gpuproto.KindStats, 5, &gpuproto.Stats{})
	if e := c.expectError(5, gpuproto.ErrInternal); e.Text != "protocol" {
		t.Fatalf("text %q", e.Text)
	}
	c.expectClosed()
}

// TestSocketMode checks a file at the socket path that is not a socket stops
// the helper from starting, a stale socket is replaced, the socket has mode
// 0600, and stopping removes it.
func TestSocketMode(t *testing.T) {
	dir, err := os.MkdirTemp("", "dgpu")
	if err != nil {
		t.Fatal(err)
	}
	// Registered before start, so it runs after the helper has stopped.
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")

	if err := os.WriteFile(sock, []byte("not a socket"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := testBackend(t)
	h := New(Config{Socket: sock}, store.New(b, 0), b, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := h.Serve(context.Background()); err == nil {
		t.Fatal("Serve started over a regular file")
	}
	if data, err := os.ReadFile(sock); err != nil || string(data) != "not a socket" {
		t.Fatalf("regular file touched: %q %v", data, err)
	}
	os.Remove(sock)

	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()
	r := start(t, b, Config{Socket: sock, BatchWait: 200 * time.Microsecond})
	// start returns once any socket exists at the path, which may still be
	// the stale one with no listener, so dial until the helper answers; a
	// completed Hello proves the socket is the helper's own.
	var conn net.Conn
	for deadline := time.Now().Add(5 * time.Second); ; {
		conn, err = net.Dial("unix", sock)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, syscall.ENOENT) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("helper never answered: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	c := &client{t: t, conn: conn, r: bufio.NewReader(conn)}
	c.send(gpuproto.KindHello, 1, &gpuproto.Hello{Proto: gpuproto.ProtoVersion})
	if kind, _, _ := c.recv(); kind != gpuproto.KindHelloAck {
		t.Fatalf("hello answered with %v", kind)
	}
	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v", fi.Mode())
	}
	r.stop()
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left behind: %v", err)
	}
}

// TestProbeKeepsConnection checks a connection that never sends a valid
// Hello does not replace the one being served.
func TestProbeKeepsConnection(t *testing.T) {
	r := start(t, testBackend(t), Config{BatchWait: 200 * time.Microsecond})
	c1 := r.hello(t)
	c1.create(2, 1, gpuproto.QuantF32, 3)
	c1.send(gpuproto.KindMirrorPut, 0, &gpuproto.MirrorPut{Mirror: 1, Slots: []uint32{4}, Live: []bool{true}, Vecs: f32vec(1, 0, 0)})

	probe := r.dial(t)
	probe.send(gpuproto.KindStats, 9, &gpuproto.Stats{})
	probe.expectError(9, gpuproto.ErrInternal)
	probe.expectClosed()
	r.dial(t).conn.Close() // connects and leaves without a frame

	c1.send(gpuproto.KindSearch, 3, &gpuproto.Search{Mirror: 1, K: 1, Query: f32vec(1, 0, 0)})
	if res := c1.expectResults(3); len(res.Slots) != 1 || res.Slots[0] != 4 {
		t.Fatalf("search after probe got %v", res.Slots)
	}
	if r.st.Count() != 1 {
		t.Fatalf("count %d", r.st.Count())
	}
}

// gateBackend wraps a backend so that, once armed, the next Put waits until
// the test opens the gate.
type gateBackend struct {
	backend.Backend
	arm     atomic.Bool
	entered chan struct{} // receives when the armed Put is waiting
	release chan struct{} // closed to let it go on
}

// Alloc implements backend.Backend.
func (b *gateBackend) Alloc(q gpuproto.Quant, dim, capacity int) (backend.Mirror, error) {
	m, err := b.Backend.Alloc(q, dim, capacity)
	if err != nil {
		return nil, err
	}
	return &gateMirror{Mirror: m, b: b}, nil
}

// gateMirror is the mirror gateBackend hands out.
type gateMirror struct {
	backend.Mirror
	b *gateBackend
}

// Put implements backend.Mirror, holding the armed Put at the gate.
func (m *gateMirror) Put(p *gpuproto.MirrorPut) error {
	if m.b.arm.CompareAndSwap(true, false) {
		m.b.entered <- struct{}{}
		<-m.b.release
	}
	return m.Mirror.Put(p)
}

// TestTakeoverWaitsForOldConnection checks frames of a replaced connection
// never reach the store after the new connection's Hello: a put held open in
// the old connection, and a drop, create and put queued behind it, leave the
// new connection's mirror with the same id untouched.
func TestTakeoverWaitsForOldConnection(t *testing.T) {
	gb := &gateBackend{Backend: testBackend(t), entered: make(chan struct{}, 1), release: make(chan struct{})}
	r := start(t, gb, Config{BatchWait: 200 * time.Microsecond})
	const x = 5
	c1 := r.hello(t)
	c1.create(2, x, gpuproto.QuantF32, 3)
	gb.arm.Store(true)
	c1.send(gpuproto.KindMirrorPut, 0, &gpuproto.MirrorPut{Mirror: x, Slots: []uint32{1}, Live: []bool{true}, Vecs: f32vec(0, 1, 0)})
	select {
	case <-gb.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("put never reached the backend")
	}
	c1.send(gpuproto.KindMirrorDrop, 0, &gpuproto.MirrorDrop{Mirror: x})
	c1.send(gpuproto.KindMirrorCreate, 3, &gpuproto.MirrorCreate{Mirror: x, Quant: gpuproto.QuantF32, Dim: 3, Capacity: 4})
	c1.send(gpuproto.KindMirrorPut, 0, &gpuproto.MirrorPut{Mirror: x, Slots: []uint32{2}, Live: []bool{true}, Vecs: f32vec(0, 1, 0)})

	c2 := r.dial(t)
	c2.send(gpuproto.KindHello, 1, &gpuproto.Hello{Proto: gpuproto.ProtoVersion})
	c2.send(gpuproto.KindMirrorCreate, 2, &gpuproto.MirrorCreate{Mirror: x, Quant: gpuproto.QuantF32, Dim: 3, Capacity: 16})
	c2.send(gpuproto.KindMirrorPut, 0, &gpuproto.MirrorPut{Mirror: x, Slots: []uint32{9}, Live: []bool{true}, Vecs: f32vec(0, 1, 0)})
	time.Sleep(50 * time.Millisecond)
	close(gb.release)

	if kind, _, _ := c2.recv(); kind != gpuproto.KindHelloAck {
		t.Fatalf("hello answered with %v", kind)
	}
	kind, id, msg := c2.recv()
	if ack, ok := msg.(*gpuproto.MirrorAck); kind != gpuproto.KindMirrorAck || id != 2 || !ok || !ack.OK {
		t.Fatalf("create answered with %v %d %#v", kind, id, msg)
	}
	c1.expectClosed()
	time.Sleep(50 * time.Millisecond) // anything the old connection still did would land now
	c2.send(gpuproto.KindSearch, 3, &gpuproto.Search{Mirror: x, K: 10, Query: f32vec(0, 1, 0)})
	if res := c2.expectResults(3); len(res.Slots) != 1 || res.Slots[0] != 9 {
		t.Fatalf("mirror %d holds %v, want only the new connection's slot 9", x, res.Slots)
	}
	if r.st.Count() != 1 {
		t.Fatalf("count %d", r.st.Count())
	}
}

// TestSearchUnknownMirror checks a search on a mirror that was never created
// gets ErrNoMirror.
func TestSearchUnknownMirror(t *testing.T) {
	r := start(t, testBackend(t), Config{BatchWait: 200 * time.Microsecond})
	c := r.hello(t)
	c.send(gpuproto.KindSearch, 77, &gpuproto.Search{Mirror: 123, K: 3, Query: []byte{1}})
	c.expectError(77, gpuproto.ErrNoMirror)
}

// TestParseMemLimit checks the --gpu-mem-limit forms and defaults.
func TestParseMemLimit(t *testing.T) {
	const gb = 1 << 30
	for _, tc := range []struct {
		in             string
		memTotal, free uint64
		want           uint64
		wantErr        bool
	}{
		{"", 0, 0, 0, false},
		{"", 8 * gb, 4 * gb, 4 * gb * 9 / 10, false},
		{"3gb", 8 * gb, 4 * gb, 3 * gb, false},
		{"512mb", 0, 0, 512 << 20, false},
		{"100kb", 0, 0, 100 << 10, false},
		{"2g", 0, 0, 2e9, false},
		{"12345", 0, 0, 12345, false},
		{"80%", 8 * gb, 4 * gb, 4 * gb * 80 / 100, false},
		{"0", 8 * gb, 4 * gb, 0, false},
		{"80%", 0, 0, 0, true},
		{"101%", 8 * gb, 4 * gb, 0, true},
		{"lots", 0, 0, 0, true},
		{"-5mb", 0, 0, 0, true},
	} {
		got, err := ParseMemLimit(tc.in, tc.memTotal, tc.free)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("ParseMemLimit(%q, %d, %d) = %d, %v; want %d, err %v", tc.in, tc.memTotal, tc.free, got, err, tc.want, tc.wantErr)
		}
	}
}
