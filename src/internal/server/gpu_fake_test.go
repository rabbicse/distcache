// An in-process fake of the distcache-gpu helper for the server's tests, and
// the test-only exports that let the server_test package drive the helper
// client (gpu_client.go). The fake speaks gpuproto over a unix socket like the
// real helper (gpu/internal/helper): Hello first, HelloAck or a protocol Error
// back, mirrors dropped on every Hello, frames applied in arrival order,
// MirrorCreate answered by MirrorAck, Search by Results or Error. It answers
// searches by brute force with gpuproto.DistQ8 and DistF32 over the live
// slots, nearest first and ties by slot, and has hooks to delay, drop, fail
// or cut off searches. It is shared by the GPU tests of later tasks, as are
// the exports that inspect the server's mirrors (gpu_mirror.go).
//
// Use:
//
//	f := server.StartFakeGPU(t)          // listening on f.Path
//	f.SetHelloAck(gpuproto.HelloAck{...}) // optional, before the server dials
//	f.SetSearchAction(server.FakeSearchBlock)
//	f.Release()                           // let blocked searches answer
//	f.PauseReading(); f.ResumeReading()   // back up the server's writes
//	f.Stop(); f.Restart()
//	f.Count(gpuproto.KindSearch); m, ok := f.Mirror(id)

package server

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/rabbicse/distcache/src/gpuproto"
	"github.com/rabbicse/distcache/src/internal/ds/vectorset"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// FakeSearchAction is what the fake does with each Search it receives.
type FakeSearchAction int

// Search actions.
const (
	// FakeSearchAnswer replies at once with the brute-force results.
	FakeSearchAnswer FakeSearchAction = iota
	// FakeSearchBlock computes the results on arrival and sends them only
	// once Release is called; a connection that closes first drops them.
	FakeSearchBlock
	// FakeSearchNoReply never replies.
	FakeSearchNoReply
	// FakeSearchError replies with the Error set by SetSearchError.
	FakeSearchError
	// FakeSearchClose closes the connection instead of replying.
	FakeSearchClose
)

// FakeMirror is a copy of one mirror held by the fake.
type FakeMirror struct {
	Quant    gpuproto.Quant
	Dim      int
	Capacity int
	// Live, Vecs and Ranges have Capacity entries. Vecs[s] is slot s's raw
	// vector bytes as sent (Dim int8 for Q8, Dim little-endian float32 for
	// F32); Ranges[s] is its Q8 range (always 0 for F32).
	Live   []bool
	Vecs   [][]byte
	Ranges []float32
}

// fakeMirror is the fake's state for one mirror.
type fakeMirror struct {
	quant  gpuproto.Quant
	dim    int
	live   []bool
	vecs   []byte // capacity*vecBytes
	ranges []float32
}

// FakeGPU is an in-process distcache-gpu helper listening on Path.
type FakeGPU struct {
	// Path is the unix socket the fake listens on.
	Path string
	t    testing.TB

	mu       sync.Mutex
	ln       net.Listener
	conns    map[net.Conn]bool
	ack      gpuproto.HelloAck
	refuse   string // MirrorCreate refusal reason; "" accepts
	action   FakeSearchAction
	errCode  uint16
	errText  string
	release  chan struct{} // closed by Release; replaced after
	gate     chan struct{} // non-nil while reading is paused; closed to resume
	counts   map[gpuproto.Kind]int
	runIDs   [][16]byte // RunID of every Hello received
	mirrors  map[uint64]*fakeMirror
	wg       sync.WaitGroup // listener and connection goroutines
	stopping bool
}

// StartFakeGPU starts a fake helper on a fresh socket path, short enough for
// the unix socket limit, and stops it on cleanup. It answers HelloAck with
// device "fake", CC 75, 8 GiB total, 4 GiB limit and 0 used until
// SetHelloAck changes that.
func StartFakeGPU(t testing.TB) *FakeGPU {
	t.Helper()
	dir, err := os.MkdirTemp("", "dcgpu")
	if err != nil {
		t.Fatalf("fake gpu: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := &FakeGPU{
		Path:    filepath.Join(dir, "gpu.sock"),
		t:       t,
		conns:   map[net.Conn]bool{},
		ack:     gpuproto.HelloAck{Proto: gpuproto.ProtoVersion, Device: "fake", CC: 75, MemTotal: 8 << 30, MemLimit: 4 << 30},
		release: make(chan struct{}),
		counts:  map[gpuproto.Kind]int{},
		mirrors: map[uint64]*fakeMirror{},
	}
	f.Restart()
	t.Cleanup(f.Stop)
	return f
}

// Restart starts listening again after Stop with no mirrors, like a new
// helper process. Counters, run IDs and hooks are kept.
func (f *FakeGPU) Restart() {
	f.t.Helper()
	ln, err := net.Listen("unix", f.Path)
	if err != nil {
		f.t.Fatalf("fake gpu listen: %v", err)
	}
	f.mu.Lock()
	clear(f.mirrors)
	f.ln, f.stopping = ln, false
	f.mu.Unlock()
	f.wg.Add(1)
	go f.accept(ln)
}

// Stop closes the listener and every connection, removes the socket and waits
// for the fake's goroutines. Blocked searches are dropped. It is idempotent.
func (f *FakeGPU) Stop() {
	f.mu.Lock()
	f.stopping = true
	f.resumeLocked()
	if f.ln != nil {
		_ = f.ln.Close()
		f.ln = nil
	}
	for c := range f.conns {
		_ = c.Close()
	}
	f.mu.Unlock()
	f.wg.Wait()
}

// CloseConns closes every open connection but keeps listening, so the server
// sees its helper go away and can reconnect at once.
func (f *FakeGPU) CloseConns() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resumeLocked()
	for c := range f.conns {
		_ = c.Close()
	}
}

// PauseReading makes every connection stop reading frames once it has
// finished the frame it is reading, so the server's writes back up. Stop,
// CloseConns and ResumeReading end the pause.
func (f *FakeGPU) PauseReading() {
	f.mu.Lock()
	if f.gate == nil {
		f.gate = make(chan struct{})
	}
	f.mu.Unlock()
}

// ResumeReading ends PauseReading.
func (f *FakeGPU) ResumeReading() {
	f.mu.Lock()
	f.resumeLocked()
	f.mu.Unlock()
}

// resumeLocked ends a pause; f.mu is held.
func (f *FakeGPU) resumeLocked() {
	if f.gate != nil {
		close(f.gate)
		f.gate = nil
	}
}

// SetHelloAck sets the HelloAck sent to the next connections.
func (f *FakeGPU) SetHelloAck(a gpuproto.HelloAck) {
	f.mu.Lock()
	f.ack = a
	f.mu.Unlock()
}

// RefuseCreate makes every MirrorCreate fail with reason; "" accepts again.
func (f *FakeGPU) RefuseCreate(reason string) {
	f.mu.Lock()
	f.refuse = reason
	f.mu.Unlock()
}

// SetSearchAction sets what happens to the searches that arrive from now on.
func (f *FakeGPU) SetSearchAction(a FakeSearchAction) {
	f.mu.Lock()
	f.action = a
	f.mu.Unlock()
}

// SetSearchError makes every search from now on fail with an Error carrying
// code and text.
func (f *FakeGPU) SetSearchError(code uint16, text string) {
	f.mu.Lock()
	f.action, f.errCode, f.errText = FakeSearchError, code, text
	f.mu.Unlock()
}

// Release sends the results of every search blocked by FakeSearchBlock.
// Searches that arrive later block again while the action stays Block.
func (f *FakeGPU) Release() {
	f.mu.Lock()
	close(f.release)
	f.release = make(chan struct{})
	f.mu.Unlock()
}

// Count returns how many frames of kind the fake has received.
func (f *FakeGPU) Count(k gpuproto.Kind) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[k]
}

// RunIDs returns the run ID of every Hello received, oldest first.
func (f *FakeGPU) RunIDs() [][16]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.runIDs)
}

// Mirror returns a copy of mirror id.
func (f *FakeGPU) Mirror(id uint64) (FakeMirror, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.mirrors[id]
	if !ok {
		return FakeMirror{}, false
	}
	vb := fakeVecBytes(m.quant, m.dim)
	out := FakeMirror{Quant: m.quant, Dim: m.dim, Capacity: len(m.live),
		Live: slices.Clone(m.live), Vecs: make([][]byte, len(m.live)), Ranges: slices.Clone(m.ranges)}
	if out.Ranges == nil {
		out.Ranges = make([]float32, len(m.live))
	}
	for s := range out.Vecs {
		out.Vecs[s] = slices.Clone(m.vecs[s*vb : (s+1)*vb])
	}
	return out, true
}

// Mirrors returns the ids of the mirrors the fake holds, ascending.
func (f *FakeGPU) Mirrors() []uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]uint64, 0, len(f.mirrors))
	for id := range f.mirrors {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// WaitCount waits up to d for at least n frames of kind, failing the test
// otherwise.
func (f *FakeGPU) WaitCount(k gpuproto.Kind, n int, d time.Duration) {
	f.t.Helper()
	deadline := time.Now().Add(d)
	for f.Count(k) < n {
		if time.Now().After(deadline) {
			f.t.Fatalf("fake gpu: %d frames of kind %d after %v, want %d", f.Count(k), k, d, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// accept serves connections until the listener closes.
func (f *FakeGPU) accept(ln net.Listener) {
	defer f.wg.Done()
	for {
		nc, err := ln.Accept()
		if err != nil {
			return
		}
		f.mu.Lock()
		if f.stopping {
			f.mu.Unlock()
			_ = nc.Close()
			return
		}
		f.conns[nc] = true
		f.wg.Add(1)
		f.mu.Unlock()
		go f.serve(nc)
	}
}

// fakeConn is one server connection; replies may come from several
// goroutines (blocked searches), so writes take wmu.
type fakeConn struct {
	nc   net.Conn
	done chan struct{} // closed when the connection stops reading
	wmu  sync.Mutex
}

// reply writes one frame, ignoring errors (the peer may be gone).
func (c *fakeConn) reply(kind gpuproto.Kind, reqID uint64, msg interface{ AppendTo([]byte) []byte }) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, _ = c.nc.Write(gpuproto.AppendFrame(nil, kind, reqID, msg))
}

// serve runs one connection: the handshake, then frames in arrival order.
func (f *FakeGPU) serve(nc net.Conn) {
	var blocked sync.WaitGroup
	c := &fakeConn{nc: nc, done: make(chan struct{})}
	defer func() {
		_ = nc.Close()
		close(c.done)
		blocked.Wait()
		f.mu.Lock()
		delete(f.conns, nc)
		f.mu.Unlock()
		f.wg.Done()
	}()
	r := bufio.NewReader(nc)
	kind, reqID, body, err := gpuproto.ReadFrame(r, nil)
	if err != nil {
		return
	}
	f.count(kind)
	var hello gpuproto.Hello
	if kind != gpuproto.KindHello || hello.Decode(body) != nil || hello.Proto != gpuproto.ProtoVersion {
		c.reply(gpuproto.KindError, reqID, &gpuproto.Error{Code: gpuproto.ErrInternal, Text: "protocol"})
		return
	}
	f.mu.Lock()
	f.runIDs = append(f.runIDs, hello.RunID)
	clear(f.mirrors)
	ack := f.ack
	f.mu.Unlock()
	c.reply(gpuproto.KindHelloAck, reqID, &ack)
	for {
		f.mu.Lock()
		gate := f.gate
		f.mu.Unlock()
		if gate != nil {
			<-gate
		}
		kind, reqID, body, err := gpuproto.ReadFrame(r, nil)
		if err != nil {
			return
		}
		f.count(kind)
		msg, err := gpuproto.NewMessage(kind)
		if err == nil {
			err = msg.Decode(body)
		}
		if err != nil {
			c.reply(gpuproto.KindError, reqID, &gpuproto.Error{Code: gpuproto.ErrInternal, Text: "protocol"})
			return
		}
		if !f.handle(c, &blocked, reqID, msg) {
			return
		}
	}
}

// count records one received frame.
func (f *FakeGPU) count(k gpuproto.Kind) {
	f.mu.Lock()
	f.counts[k]++
	f.mu.Unlock()
}

// handle applies one frame after the handshake. It reports false when the
// connection must close.
func (f *FakeGPU) handle(c *fakeConn, blocked *sync.WaitGroup, reqID uint64, msg gpuproto.Message) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch m := msg.(type) {
	case *gpuproto.Hello:
		clear(f.mirrors)
		f.runIDs = append(f.runIDs, m.RunID)
		ack := f.ack
		c.reply(gpuproto.KindHelloAck, reqID, &ack)
	case *gpuproto.Stats:
		c.reply(gpuproto.KindStatsReply, reqID, &gpuproto.StatsReply{Mirrors: uint32(len(f.mirrors)), MemUsed: f.ack.MemUsed})
	case *gpuproto.MirrorCreate:
		ack := &gpuproto.MirrorAck{Mirror: m.Mirror, OK: f.refuse == ""}
		if !ack.OK {
			ack.Reason = f.refuse
		} else if m.Dim == 0 {
			ack.OK, ack.Reason = false, "bad dimension"
		} else {
			fm := &fakeMirror{quant: m.Quant, dim: int(m.Dim)}
			fm.grow(int(m.Capacity))
			f.mirrors[m.Mirror] = fm
		}
		c.reply(gpuproto.KindMirrorAck, reqID, ack)
	case *gpuproto.MirrorPut:
		if fm := f.mirrors[m.Mirror]; fm != nil && !fm.put(m) {
			delete(f.mirrors, m.Mirror)
		}
	case *gpuproto.MirrorFree:
		if fm := f.mirrors[m.Mirror]; fm != nil {
			for _, s := range m.Slots {
				fm.growTo(s)
				fm.live[s] = false
			}
		}
	case *gpuproto.MirrorDrop:
		delete(f.mirrors, m.Mirror)
	case *gpuproto.Search:
		return f.search(c, blocked, reqID, m)
	default:
		c.reply(gpuproto.KindError, reqID, &gpuproto.Error{Code: gpuproto.ErrInternal, Text: "protocol"})
		return false
	}
	return true
}

// search answers one Search according to the current action. f.mu is held.
func (f *FakeGPU) search(c *fakeConn, blocked *sync.WaitGroup, reqID uint64, s *gpuproto.Search) bool {
	switch f.action {
	case FakeSearchNoReply:
		return true
	case FakeSearchClose:
		return false
	case FakeSearchError:
		c.reply(gpuproto.KindError, reqID, &gpuproto.Error{Code: f.errCode, Text: f.errText})
		return true
	}
	kind, msg := gpuproto.KindResults, gpuproto.Message(nil)
	fm := f.mirrors[s.Mirror]
	switch {
	case fm == nil:
		kind, msg = gpuproto.KindError, &gpuproto.Error{Code: gpuproto.ErrNoMirror, Text: "no mirror"}
	case len(s.Query) != fakeVecBytes(fm.quant, fm.dim):
		kind, msg = gpuproto.KindError, &gpuproto.Error{Code: gpuproto.ErrInternal, Text: "query length"}
	default:
		slots, dists := fm.bruteForce(s.Query, s.QRange, int(s.K))
		msg = &gpuproto.Results{Slots: slots, Dists: dists}
	}
	if f.action != FakeSearchBlock {
		c.reply(kind, reqID, msg)
		return true
	}
	rel := f.release
	blocked.Add(1)
	go func() {
		defer blocked.Done()
		select {
		case <-rel:
			c.reply(kind, reqID, msg)
		case <-c.done:
		}
	}()
	return true
}

// fakeVecBytes is the size of one stored vector.
func fakeVecBytes(q gpuproto.Quant, dim int) int {
	if q == gpuproto.QuantQ8 {
		return dim
	}
	return 4 * dim
}

// grow makes room for capacity slots.
func (m *fakeMirror) grow(capacity int) {
	if capacity <= len(m.live) {
		return
	}
	vb := fakeVecBytes(m.quant, m.dim)
	m.live = append(m.live, make([]bool, capacity-len(m.live))...)
	m.vecs = append(m.vecs, make([]byte, capacity*vb-len(m.vecs))...)
	if m.quant == gpuproto.QuantQ8 {
		m.ranges = append(m.ranges, make([]float32, capacity-len(m.ranges))...)
	}
}

// growTo doubles the capacity until slot fits, as the helper does.
func (m *fakeMirror) growTo(slot uint32) {
	c := len(m.live)
	for uint64(slot) >= uint64(c) {
		c = max(1, 2*c)
	}
	m.grow(c)
}

// put applies a MirrorPut; it reports false when the put does not fit the
// mirror's shape, which drops the mirror as the helper does.
func (m *fakeMirror) put(p *gpuproto.MirrorPut) bool {
	vb := fakeVecBytes(m.quant, m.dim)
	n := len(p.Slots)
	wantRanges := 0
	if m.quant == gpuproto.QuantQ8 {
		wantRanges = n
	}
	if len(p.Live) != n || len(p.Vecs) != n*vb || len(p.Ranges) != wantRanges {
		return false
	}
	for i, s := range p.Slots {
		m.growTo(s)
		m.live[s] = p.Live[i]
		copy(m.vecs[int(s)*vb:], p.Vecs[i*vb:(i+1)*vb])
		if m.quant == gpuproto.QuantQ8 {
			m.ranges[s] = p.Ranges[i]
		}
	}
	return true
}

// bruteForce returns the k nearest live slots to the query, nearest first,
// ties by slot ascending.
func (m *fakeMirror) bruteForce(query []byte, qrange float32, k int) ([]uint32, []float32) {
	type hit struct {
		slot uint32
		dist float32
	}
	vb := fakeVecBytes(m.quant, m.dim)
	var hits []hit
	if m.quant == gpuproto.QuantQ8 {
		q := fakeInt8s(query)
		for s, live := range m.live {
			if live {
				d := gpuproto.DistQ8(fakeInt8s(m.vecs[s*vb:(s+1)*vb]), q, m.ranges[s], qrange)
				hits = append(hits, hit{uint32(s), d})
			}
		}
	} else {
		q := fakeFloat32s(query)
		for s, live := range m.live {
			if live {
				hits = append(hits, hit{uint32(s), gpuproto.DistF32(fakeFloat32s(m.vecs[s*vb:(s+1)*vb]), q)})
			}
		}
	}
	slices.SortFunc(hits, func(a, b hit) int {
		switch {
		case a.dist < b.dist:
			return -1
		case a.dist > b.dist:
			return 1
		case a.slot < b.slot:
			return -1
		case a.slot > b.slot:
			return 1
		}
		return 0
	})
	hits = hits[:min(len(hits), max(k, 0))]
	slots, dists := make([]uint32, len(hits)), make([]float32, len(hits))
	for i, h := range hits {
		slots[i], dists[i] = h.slot, h.dist
	}
	return slots, dists
}

// fakeInt8s reinterprets bytes as int8 components.
func fakeInt8s(b []byte) []int8 {
	out := make([]int8, len(b))
	for i, x := range b {
		out[i] = int8(x)
	}
	return out
}

// fakeFloat32s decodes little-endian float32 components.
func fakeFloat32s(b []byte) []float32 {
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return out
}

// GPUStats is the helper client's statistics, exported for tests.
type GPUStats = gpuStats

// GPUHandle exposes the server's helper client to the server_test package.
type GPUHandle struct{ g *gpuClient }

// GPU returns the server's helper client.
func (s *Server) GPU() GPUHandle { return GPUHandle{s.gpu} }

// Connected reports whether a helper is connected.
func (h GPUHandle) Connected() bool { return h.g.connected() }

// Search runs one search on the helper.
func (h GPUHandle) Search(ctx context.Context, mirror uint64, k int, q []byte, qr float32) ([]uint32, []float32, error) {
	return h.g.search(ctx, mirror, k, q, qr)
}

// Send sends a frame that has no reply.
func (h GPUHandle) Send(kind gpuproto.Kind, msg interface{ AppendTo([]byte) []byte }) error {
	return h.g.send(kind, msg)
}

// Call sends a frame and waits for its reply.
func (h GPUHandle) Call(ctx context.Context, kind gpuproto.Kind, msg interface{ AppendTo([]byte) []byte }) (gpuproto.Message, error) {
	return h.g.call(ctx, kind, msg)
}

// Pending returns how many requests on the current connection await a reply.
func (h GPUHandle) Pending() int { return h.g.pendingCount() }

// Stats returns the client's statistics.
func (h GPUHandle) Stats() GPUStats { return h.g.stats() }

// SetGPUOnDisconnect sets the hook run when the helper connection ends.
func (s *Server) SetGPUOnDisconnect(fn func()) { s.gpu.setOnDisconnect(fn) }

// SetGPURunnable makes the busy sampler (gpu_busy.go) read n goroutines
// waiting for a CPU instead of the runtime metric.
func (s *Server) SetGPURunnable(n int64) {
	fn := func() int64 { return n }
	s.gpuRunnableFn.Store(&fn)
}

// GPURunnable returns the busy signal the sampler keeps.
func (s *Server) GPURunnable() int64 { return s.gpuRunnable.Load() }

// GPUErrCode returns the helper's error code when err is an Error frame from
// the helper.
func GPUErrCode(err error) (uint16, bool) {
	var e *gpuRemoteError
	if errors.As(err, &e) {
		return e.Code, true
	}
	return 0, false
}

// GPUFrameLen is gpuFrameLen, for checking it against the encoder.
func GPUFrameLen(msg interface{ AppendTo([]byte) []byte }) int { return gpuFrameLen(msg) }

// SetGPUMirrorMaxPending sets the change-log bound of mirrors created from
// now on and returns a function restoring the previous one.
func SetGPUMirrorMaxPending(n int) (restore func()) {
	old := gpuMirrorMaxPending.Swap(int64(n))
	return func() { gpuMirrorMaxPending.Store(old) }
}

// gpuTestSet calls fn with the vector set at (db, key) under its shard read
// lock, or with nil when the key holds none.
func (s *Server) gpuTestSet(db int, key string, fn func(set *vectorset.Set)) {
	ks := s.keyspace
	i := ks.ShardOf(key)
	ks.LockShard(i, false)
	defer ks.UnlockShard(i, false)
	d := storage.DB{KS: ks, Idx: db, Now: s.Now().UnixMilli()}
	var set *vectorset.Set
	if e := d.Peek(key); e != nil && !d.IsExpired(e) {
		set, _ = e.Value.(*vectorset.Set)
	}
	fn(set)
}

// GPUMirror returns the id of the mirror of the vector set at (db, key) and
// whether it is current, as gpuMirrorFor would, without starting one.
func (s *Server) GPUMirror(db int, key string) (id uint64, current, ok bool) {
	s.gpuTestSet(db, key, func(set *vectorset.Set) {
		if set == nil {
			return
		}
		if v, found := s.gpuMirrors.Load(weak.Make(set)); found {
			m := v.(*gpuMirror)
			id, current, ok = m.id, m.db == db && m.key == key && m.current(set), true
		}
	})
	return id, current, ok
}

// GPUMirrorWant returns what a mirror of the vector set at (db, key) must
// hold, from CopySlots of every slot, in the shape of FakeGPU.Mirror.
func (s *Server) GPUMirrorWant(db int, key string) (FakeMirror, bool) {
	var out FakeMirror
	var ok bool
	s.gpuTestSet(db, key, func(set *vectorset.Set) {
		if set == nil {
			return
		}
		q, qok := set.GPUQuant()
		if !qok {
			return
		}
		var p gpuproto.MirrorPut
		n := set.CopySlots(0, set.Slots(), &p)
		vb := fakeVecBytes(q, set.Dim())
		out = FakeMirror{Quant: q, Dim: set.Dim(), Capacity: n, Live: p.Live,
			Vecs: make([][]byte, n), Ranges: make([]float32, n)}
		for i := range n {
			out.Vecs[i] = p.Vecs[i*vb : (i+1)*vb]
			if q == gpuproto.QuantQ8 {
				out.Ranges[i] = p.Ranges[i]
			}
		}
		ok = true
	})
	return out, ok
}

// GPUMirrorCount returns how many mirrors the server tracks.
func (s *Server) GPUMirrorCount() int {
	n := 0
	s.gpuMirrors.Range(func(_, _ any) bool { n++; return true })
	return n
}

// GPUMirrorReuploads returns how many uploads started again after a change
// log overflowed.
func (s *Server) GPUMirrorReuploads() uint64 { return s.gpuMirrorRT.reuploads.Load() }

// SetGPUMirrorUploadSteps makes uploads copy chunk slots per step and pause
// for pause after each step, and returns a function restoring the defaults.
func SetGPUMirrorUploadSteps(chunk int, pause time.Duration) (restore func()) {
	oldChunk := gpuMirrorTestChunk.Swap(int64(chunk))
	oldPause := gpuMirrorTestStepPause.Swap(int64(pause))
	return func() {
		gpuMirrorTestChunk.Store(oldChunk)
		gpuMirrorTestStepPause.Store(oldPause)
	}
}

// GPUMirrorState returns the state of the mirror of the vector set at (db,
// key): "uploading", "current" or "stale", or "" without one.
func (s *Server) GPUMirrorState(db int, key string) string {
	state := ""
	s.gpuTestSet(db, key, func(set *vectorset.Set) {
		if set == nil {
			return
		}
		if v, ok := s.gpuMirrors.Load(weak.Make(set)); ok {
			state = [...]string{"uploading", "current", "stale"}[v.(*gpuMirror).state.Load()]
		}
	})
	return state
}

// GPUMirrorUploads returns how many uploads have started, first ones and
// re-uploads.
func (s *Server) GPUMirrorUploads() uint64 { return s.gpuMirrorRT.uploads.Load() }
