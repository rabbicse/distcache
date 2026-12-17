// Tests of the distcache-gpu helper client (gpu_client.go) and the vset-gpu
// settings (gpu_config.go), against the in-process fake helper
// (gpu_fake_test.go).

package server_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/gpuproto"
	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// startGPUServer starts a server whose helper socket is path, logging into
// logs, with before run ahead of Start when non-nil.
func startGPUServer(t *testing.T, path string, logs *testutil.LogBuffer, before func(*server.Server)) (*server.Server, string) {
	t.Helper()
	return testutil.StartServerOpts(t, testutil.Options{
		Mutate: func(c *config.Config) {
			if err := c.Set("vset-gpu-socket", path, true); err != nil {
				t.Fatalf("vset-gpu-socket: %v", err)
			}
		},
		Log:         logs.Logger(),
		BeforeStart: before,
	})
}

// gpuWaitFor polls cond every 5 ms for up to d, failing with what.
func gpuWaitFor(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", d, what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// gpuLogLines returns the log lines about the helper at level ("WARN", "INFO").
func gpuLogLines(logs *testutil.LogBuffer, level string) []string {
	var out []string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, "distcache-gpu") && strings.Contains(l, "level="+level) {
			out = append(out, l)
		}
	}
	return out
}

// TestGPUClientConnectsAndReconnects checks the client connects at start,
// notices the helper going away, and reconnects within 6 s of it coming back
// with the same run ID, logging one failure line for the outage.
func TestGPUClientConnectsAndReconnects(t *testing.T) {
	f := server.StartFakeGPU(t)
	var logs testutil.LogBuffer
	var lost atomic.Int32
	s, _ := startGPUServer(t, f.Path, &logs, func(s *server.Server) {
		s.SetGPUOnDisconnect(func() { lost.Add(1) })
	})
	g := s.GPU()
	gpuWaitFor(t, "connect", 3*time.Second, g.Connected)
	st := g.Stats()
	if !st.Connected || st.Device != "fake" || st.CC != 75 || st.MemTotal != 8<<30 {
		t.Fatalf("stats after connect: %+v", st)
	}
	for _, r := range []string{"stale", "version", "timeout", "error", "nomirror"} {
		if v, ok := st.Fallback[r]; !ok || v != 0 {
			t.Fatalf("fallback %q = %d, %v", r, v, ok)
		}
	}

	f.Stop()
	gpuWaitFor(t, "disconnect", 2*time.Second, func() bool { return !g.Connected() })
	gpuWaitFor(t, "onDisconnect", 2*time.Second, func() bool { return lost.Load() == 1 })
	// Let at least one silent retry fail.
	time.Sleep(5500 * time.Millisecond)
	f.Restart()
	start := time.Now()
	gpuWaitFor(t, "reconnect", 6*time.Second, g.Connected)
	t.Logf("reconnected after %v", time.Since(start))

	ids := f.RunIDs()
	if len(ids) != 2 || ids[0] != ids[1] || ids[0] == ([16]byte{}) {
		t.Fatalf("run IDs %x, want two equal non-zero", ids)
	}
	if w := gpuLogLines(&logs, "WARN"); len(w) != 1 {
		t.Fatalf("want one failure line, got %d:\n%s", len(w), strings.Join(w, "\n"))
	}
	if n := strings.Count(logs.String(), "distcache-gpu helper connected"); n != 2 {
		t.Fatalf("want two connect lines, got %d:\n%s", n, logs.String())
	}
}

// TestGPUClientNoSocketNoCost checks a server with no helper runs normally,
// reports not connected, and says so in at most one line.
func TestGPUClientNoSocketNoCost(t *testing.T) {
	dir, err := os.MkdirTemp("", "dcgpu")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	var logs testutil.LogBuffer
	s, addr := startGPUServer(t, filepath.Join(dir, "none.sock"), &logs, nil)
	c := testutil.MustDial(t, addr)
	defer func() { _ = c.Close() }()
	if got := c.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING: %s", got)
	}
	time.Sleep(200 * time.Millisecond)
	if s.GPU().Connected() {
		t.Fatal("connected without a helper")
	}
	if _, _, err := s.GPU().Search(context.Background(), 1, 1, []byte{1}, 1); err == nil {
		t.Fatal("search without a helper succeeded")
	}
	if n := strings.Count(logs.String(), "distcache-gpu"); n > 1 {
		t.Fatalf("want at most one helper line, got %d:\n%s", n, logs.String())
	}
}

// TestGPUClientWrongProto checks a helper answering another protocol version
// is not used, and the mismatch is logged once across retries.
func TestGPUClientWrongProto(t *testing.T) {
	f := server.StartFakeGPU(t)
	f.SetHelloAck(gpuproto.HelloAck{Proto: gpuproto.ProtoVersion + 1, Device: "fake"})
	var logs testutil.LogBuffer
	s, _ := startGPUServer(t, f.Path, &logs, nil)
	f.WaitCount(gpuproto.KindHello, 2, 7*time.Second)
	time.Sleep(100 * time.Millisecond)
	if s.GPU().Connected() {
		t.Fatal("connected to a helper of another protocol version")
	}
	w := gpuLogLines(&logs, "WARN")
	if len(w) != 1 || !strings.Contains(w[0], "protocol") {
		t.Fatalf("want one protocol line, got %d:\n%s", len(w), strings.Join(w, "\n"))
	}
}

// TestGPUConfigLive checks the six vset-gpu parameters, their defaults and
// bounds, and that vset-gpu and vset-gpu-socket act at once.
func TestGPUConfigLive(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	defer func() { _ = c.Close() }()
	want := `*["vset-gpu"=>"auto", "vset-gpu-busy"=>"0", "vset-gpu-max-count"=>"1000", ` +
		`"vset-gpu-min-size"=>"100000", "vset-gpu-socket"=>"", "vset-gpu-timeout-ms"=>"1000"]`
	v, err := c.Do("CONFIG", "GET", "vset-gpu*")
	if err != nil {
		t.Fatal(err)
	}
	pairs := make([]string, 0, len(v.Elems)/2)
	for i := 0; i+1 < len(v.Elems); i += 2 {
		pairs = append(pairs, `"`+string(v.Elems[i].Str)+`"=>"`+string(v.Elems[i+1].Str)+`"`)
	}
	slices.Sort(pairs)
	if got := "*[" + strings.Join(pairs, ", ") + "]"; got != want {
		t.Fatalf("CONFIG GET vset-gpu*:\n got %s\nwant %s", got, want)
	}
	for _, bad := range [][2]string{
		{"vset-gpu", "maybe"}, {"vset-gpu-timeout-ms", "0"}, {"vset-gpu-timeout-ms", "10001"},
		{"vset-gpu-min-size", "0"}, {"vset-gpu-max-count", "0"}, {"vset-gpu-busy", "-1"},
	} {
		if got := c.DoS("CONFIG", "SET", bad[0], bad[1]); !strings.HasPrefix(got, "-ERR") {
			t.Fatalf("CONFIG SET %s %s: %s", bad[0], bad[1], got)
		}
	}
	for _, ok := range [][2]string{
		{"vset-gpu", "TRUTH-ONLY"}, {"vset-gpu-timeout-ms", "10000"}, {"vset-gpu-busy", "8"},
		{"vset-gpu-min-size", "1"}, {"vset-gpu-max-count", "5000"},
	} {
		if got := c.DoS("CONFIG", "SET", ok[0], ok[1]); got != "+OK" {
			t.Fatalf("CONFIG SET %s %s: %s", ok[0], ok[1], got)
		}
	}
	if got := c.DoS("CONFIG", "GET", "vset-gpu"); got != `*["vset-gpu", "truth-only"]` {
		t.Fatalf("CONFIG GET vset-gpu: %s", got)
	}

	f1, f2 := server.StartFakeGPU(t), server.StartFakeGPU(t)
	var logs testutil.LogBuffer
	s, addr2 := startGPUServer(t, f1.Path, &logs, nil)
	g := s.GPU()
	gpuWaitFor(t, "connect", 3*time.Second, g.Connected)
	c2 := testutil.MustDial(t, addr2)
	defer func() { _ = c2.Close() }()
	if got := c2.DoS("CONFIG", "SET", "vset-gpu", "off"); got != "+OK" {
		t.Fatalf("CONFIG SET vset-gpu off: %s", got)
	}
	gpuWaitFor(t, "disconnect on off", 2*time.Second, func() bool { return !g.Connected() })
	hellos := f1.Count(gpuproto.KindHello)
	time.Sleep(5500 * time.Millisecond)
	if g.Connected() || f1.Count(gpuproto.KindHello) != hellos {
		t.Fatal("dialled while vset-gpu is off")
	}
	if got := c2.DoS("CONFIG", "SET", "vset-gpu", "auto"); got != "+OK" {
		t.Fatalf("CONFIG SET vset-gpu auto: %s", got)
	}
	gpuWaitFor(t, "reconnect on auto", 2*time.Second, g.Connected)
	if got := c2.DoS("CONFIG", "SET", "vset-gpu-socket", f2.Path); got != "+OK" {
		t.Fatalf("CONFIG SET vset-gpu-socket: %s", got)
	}
	f2.WaitCount(gpuproto.KindHello, 1, 2*time.Second)
	gpuWaitFor(t, "connect to the new socket", 2*time.Second, g.Connected)
	if w := gpuLogLines(&logs, "WARN"); len(w) != 0 {
		t.Fatalf("deliberate disconnects logged failures:\n%s", strings.Join(w, "\n"))
	}
}

// q8Vec returns v as the raw bytes of a Q8 vector.
func q8Vec(v ...int8) []byte {
	b := make([]byte, len(v))
	for i, x := range v {
		b[i] = byte(x)
	}
	return b
}

// f32Vec returns v as the raw bytes of a float32 vector.
func f32Vec(v ...float32) []byte {
	b := make([]byte, 0, 4*len(v))
	for _, x := range v {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(x))
	}
	return b
}

// gpuMust fails the test on err.
func gpuMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// gpuCreate creates a mirror through g, failing the test unless it is acked.
func gpuCreate(t *testing.T, g server.GPUHandle, m *gpuproto.MirrorCreate) {
	t.Helper()
	msg, err := g.Call(context.Background(), gpuproto.KindMirrorCreate, m)
	if ack, ok := msg.(*gpuproto.MirrorAck); err != nil || !ok || !ack.OK {
		t.Fatalf("create mirror %d: %#v %v", m.Mirror, msg, err)
	}
}

// connectedGPU starts a fake and a server connected to it.
func connectedGPU(t *testing.T, before func(*server.Server)) (*server.FakeGPU, server.GPUHandle, *testutil.LogBuffer) {
	t.Helper()
	f := server.StartFakeGPU(t)
	logs := new(testutil.LogBuffer)
	s, _ := startGPUServer(t, f.Path, logs, before)
	g := s.GPU()
	gpuWaitFor(t, "connect", 3*time.Second, g.Connected)
	return f, g, logs
}

// TestGPUClientSearch creates, fills, searches and drops mirrors through the
// client, and checks the fake's brute-force answers and slot contents.
func TestGPUClientSearch(t *testing.T) {
	f, g, _ := connectedGPU(t, nil)
	ctx := context.Background()

	msg, err := g.Call(ctx, gpuproto.KindMirrorCreate, &gpuproto.MirrorCreate{Mirror: 7, Quant: gpuproto.QuantQ8, Dim: 2, Capacity: 2})
	if ack, ok := msg.(*gpuproto.MirrorAck); err != nil || !ok || !ack.OK || ack.Mirror != 7 {
		t.Fatalf("create: %#v %v", msg, err)
	}
	// Slot 4 is past capacity 2: the mirror grows to 8.
	put := &gpuproto.MirrorPut{Mirror: 7, Slots: []uint32{0, 1, 4}, Live: []bool{true, true, true},
		Vecs: q8Vec(127, 0, 0, 127, -127, 0), Ranges: []float32{1, 1, 1}}
	if err := g.Send(gpuproto.KindMirrorPut, put); err != nil {
		t.Fatal(err)
	}
	q := q8Vec(127, 0)
	slots, dists, err := g.Search(ctx, 7, 2, q, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(slots, []uint32{0, 1}) || len(dists) != 2 || dists[0] > dists[1] {
		t.Fatalf("search: slots %v dists %v", slots, dists)
	}
	if want := gpuproto.DistQ8([]int8{127, 0}, []int8{127, 0}, 1, 1); dists[0] != want {
		t.Fatalf("distance %v, want %v", dists[0], want)
	}
	m, ok := f.Mirror(7)
	if !ok || m.Capacity != 8 || !m.Live[4] || m.Live[2] || !slices.Equal(m.Vecs[4], q8Vec(-127, 0)) || m.Ranges[4] != 1 {
		t.Fatalf("mirror: %+v %v", m, ok)
	}
	if err := g.Send(gpuproto.KindMirrorFree, &gpuproto.MirrorFree{Mirror: 7, Slots: []uint32{0, 9}}); err != nil {
		t.Fatal(err)
	}
	slots, _, err = g.Search(ctx, 7, 5, q, 1)
	if err != nil || !slices.Equal(slots, []uint32{1, 4}) {
		t.Fatalf("after free: %v %v", slots, err)
	}
	if m, _ := f.Mirror(7); m.Capacity != 16 {
		t.Fatalf("free past capacity: capacity %d, want 16", m.Capacity)
	}

	// Float32, equal distances ordered by slot.
	if msg, err := g.Call(ctx, gpuproto.KindMirrorCreate, &gpuproto.MirrorCreate{Mirror: 8, Quant: gpuproto.QuantF32, Dim: 2, Capacity: 4}); err != nil || !msg.(*gpuproto.MirrorAck).OK {
		t.Fatalf("create f32: %#v %v", msg, err)
	}
	gpuMust(t, g.Send(gpuproto.KindMirrorPut, &gpuproto.MirrorPut{Mirror: 8, Slots: []uint32{3, 1, 2}, Live: []bool{true, true, true},
		Vecs: f32Vec(0, 1, 0, 1, 1, 0)}))
	slots, dists, err = g.Search(ctx, 8, 3, f32Vec(1, 0), 0)
	if err != nil || !slices.Equal(slots, []uint32{2, 1, 3}) || dists[1] != dists[2] {
		t.Fatalf("f32 search: %v %v %v", slots, dists, err)
	}

	gpuMust(t, g.Send(gpuproto.KindMirrorDrop, &gpuproto.MirrorDrop{Mirror: 8}))
	if _, _, err := g.Search(ctx, 8, 1, f32Vec(1, 0), 0); err == nil {
		t.Fatal("search of a dropped mirror succeeded")
	} else if code, ok := server.GPUErrCode(err); !ok || code != gpuproto.ErrNoMirror {
		t.Fatalf("dropped mirror: %v", err)
	}

	f.RefuseCreate("no room")
	msg, err = g.Call(ctx, gpuproto.KindMirrorCreate, &gpuproto.MirrorCreate{Mirror: 9, Quant: gpuproto.QuantQ8, Dim: 2, Capacity: 2})
	if ack, ok := msg.(*gpuproto.MirrorAck); err != nil || !ok || ack.OK || ack.Reason != "no room" {
		t.Fatalf("refused create: %#v %v", msg, err)
	}

	f.SetSearchError(gpuproto.ErrBusy, "busy")
	if _, _, err := g.Search(ctx, 7, 1, q, 1); err == nil {
		t.Fatal("error reply became a result")
	} else if code, ok := server.GPUErrCode(err); !ok || code != gpuproto.ErrBusy {
		t.Fatalf("error reply: %v", err)
	}
	if f.Count(gpuproto.KindSearch) != 5 || f.Count(gpuproto.KindMirrorPut) != 2 {
		t.Fatalf("counts: search %d put %d", f.Count(gpuproto.KindSearch), f.Count(gpuproto.KindMirrorPut))
	}
	if n := g.Pending(); n != 0 {
		t.Fatalf("%d requests left pending", n)
	}
}

// TestGPUClientSearchTimeout checks a search returns when its context ends,
// and the late reply is discarded without harming the connection.
func TestGPUClientSearchTimeout(t *testing.T) {
	f, g, _ := connectedGPU(t, nil)
	ctx := context.Background()
	gpuCreate(t, g, &gpuproto.MirrorCreate{Mirror: 1, Quant: gpuproto.QuantQ8, Dim: 1, Capacity: 1})
	gpuMust(t, g.Send(gpuproto.KindMirrorPut, &gpuproto.MirrorPut{Mirror: 1, Slots: []uint32{0}, Live: []bool{true}, Vecs: q8Vec(5), Ranges: []float32{1}}))

	for _, action := range []server.FakeSearchAction{server.FakeSearchBlock, server.FakeSearchNoReply} {
		f.SetSearchAction(action)
		tctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		start := time.Now()
		_, _, err := g.Search(tctx, 1, 1, q8Vec(5), 1)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("action %d: err %v, want deadline", action, err)
		}
		if d := time.Since(start); d > time.Second {
			t.Fatalf("action %d: search took %v", action, d)
		}
		if n := g.Pending(); n != 0 {
			t.Fatalf("action %d: %d requests left pending", action, n)
		}
	}
	f.Release() // the blocked search's reply arrives late and is dropped
	f.SetSearchAction(server.FakeSearchAnswer)
	slots, _, err := g.Search(ctx, 1, 1, q8Vec(5), 1)
	if err != nil || !slices.Equal(slots, []uint32{0}) || !g.Connected() {
		t.Fatalf("after a late reply: %v %v connected=%v", slots, err, g.Connected())
	}

	cctx, cancel := context.WithCancel(ctx)
	f.SetSearchAction(server.FakeSearchNoReply)
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	if _, _, err := g.Search(cctx, 1, 1, q8Vec(5), 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}

// TestGPUClientDisconnectFailsInFlight checks searches waiting on a helper
// that goes away fail at once, and the disconnect hook runs once per
// connection.
func TestGPUClientDisconnectFailsInFlight(t *testing.T) {
	var lost atomic.Int32
	f, g, logs := connectedGPU(t, func(s *server.Server) { s.SetGPUOnDisconnect(func() { lost.Add(1) }) })
	ctx := context.Background()
	gpuCreate(t, g, &gpuproto.MirrorCreate{Mirror: 1, Quant: gpuproto.QuantQ8, Dim: 1, Capacity: 1})

	f.SetSearchAction(server.FakeSearchBlock)
	errc := make(chan error, 3)
	for range 3 {
		go func() {
			_, _, err := g.Search(ctx, 1, 1, q8Vec(1), 1)
			errc <- err
		}()
	}
	f.WaitCount(gpuproto.KindSearch, 3, 2*time.Second)
	f.CloseConns()
	for range 3 {
		select {
		case err := <-errc:
			if err == nil {
				t.Fatal("in-flight search succeeded after a disconnect")
			}
		case <-time.After(time.Second):
			t.Fatal("in-flight search did not fail on disconnect")
		}
	}
	gpuWaitFor(t, "onDisconnect", time.Second, func() bool { return lost.Load() == 1 })
	if g.Connected() {
		t.Fatal("still connected")
	}
	if _, _, err := g.Search(ctx, 1, 1, q8Vec(1), 1); err == nil {
		t.Fatal("search while disconnected succeeded")
	}

	// The fake still listens: the next retry reconnects. A search the helper
	// answers by closing the connection fails too.
	gpuWaitFor(t, "reconnect", 6*time.Second, g.Connected)
	f.SetSearchAction(server.FakeSearchClose)
	if _, _, err := g.Search(ctx, 1, 1, q8Vec(1), 1); err == nil {
		t.Fatal("search answered by a close succeeded")
	}
	gpuWaitFor(t, "second onDisconnect", time.Second, func() bool { return lost.Load() == 2 })
	if w := gpuLogLines(logs, "WARN"); len(w) != 2 {
		t.Fatalf("want one failure line per outage, got %d:\n%s", len(w), strings.Join(w, "\n"))
	}
}

// bigPut returns a Q8 put of n one-KiB vectors into mirror 1.
func bigPut(n int) *gpuproto.MirrorPut {
	p := &gpuproto.MirrorPut{Mirror: 1, Slots: make([]uint32, n), Live: make([]bool, n),
		Vecs: make([]byte, n*1024), Ranges: make([]float32, n)}
	for i := range p.Slots {
		p.Slots[i], p.Live[i], p.Ranges[i] = uint32(i), true, 1
	}
	return p
}

// TestGPUClientSearchNotBehindWrites checks a search returns on time while
// the helper has stopped reading and a large upload fills the socket, that a
// write making no progress closes the connection, and that queueing past the
// limit closes it at once.
func TestGPUClientSearchNotBehindWrites(t *testing.T) {
	f, g, _ := connectedGPU(t, nil)
	pause := func() {
		t.Helper()
		f.PauseReading()
		// The fake checks the pause before each read; one small frame gets
		// it past the read it may be blocked in.
		drops := f.Count(gpuproto.KindMirrorDrop)
		gpuMust(t, g.Send(gpuproto.KindMirrorDrop, &gpuproto.MirrorDrop{Mirror: 999}))
		f.WaitCount(gpuproto.KindMirrorDrop, drops+1, 2*time.Second)
	}
	pause()
	// 16 MiB: far more than the socket buffers hold.
	put := bigPut(16 << 10)
	start := time.Now()
	gpuMust(t, g.Send(gpuproto.KindMirrorPut, put))
	// Send encodes and copies 16 MiB, which is slow under -race on a loaded
	// host; 1 s still tells it apart from waiting out the 2 s write stall.
	if d := time.Since(start); d > time.Second {
		t.Fatalf("send waited %v on the socket", d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	start = time.Now()
	_, _, err := g.Search(ctx, 1, 1, make([]byte, 1024), 1)
	cancel()
	if d := time.Since(start); d > 250*time.Millisecond {
		t.Fatalf("search took %v behind a stalled upload", d)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("search behind a stalled upload: %v", err)
	}
	// The writer makes no progress for gpuWriteStall (2 s; up to twice that
	// when the first write still moved some bytes) and gives up.
	gpuWaitFor(t, "stalled writer closes the connection", 8*time.Second, func() bool { return !g.Connected() })

	f.ResumeReading()
	gpuWaitFor(t, "reconnect", 6*time.Second, g.Connected)
	pause()
	// One 33 MiB put is queued; the same put again would pass 64 MiB and is
	// refused before it is encoded.
	big := bigPut(33 << 10)
	gpuMust(t, g.Send(gpuproto.KindMirrorPut, big))
	start = time.Now()
	if err := g.Send(gpuproto.KindMirrorPut, big); err == nil {
		t.Fatal("queueing past 64 MiB succeeded")
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("a full queue took %v to refuse", d)
	}
	gpuWaitFor(t, "full queue closes the connection", time.Second, func() bool { return !g.Connected() })
}

// TestGPUClientFrameLen checks the pre-encoding size of the large frames against
// the encoder.
func TestGPUClientFrameLen(t *testing.T) {
	for _, m := range []interface{ AppendTo([]byte) []byte }{
		&gpuproto.MirrorPut{Mirror: 1, Slots: []uint32{1, 2}, Live: []bool{true, false}, Vecs: make([]byte, 6), Ranges: []float32{1, 2}},
		&gpuproto.MirrorPut{Mirror: 1, Slots: []uint32{1}, Live: []bool{true}, Vecs: make([]byte, 8)},
		&gpuproto.MirrorPut{},
		&gpuproto.MirrorFree{Mirror: 2, Slots: []uint32{4, 5, 6}},
		&gpuproto.MirrorFree{},
		&gpuproto.Search{Mirror: 3, K: 10, Query: make([]byte, 17), QRange: 1},
	} {
		if got, want := server.GPUFrameLen(m), len(gpuproto.AppendFrame(nil, gpuproto.KindMirrorPut, 1, m)); got != want {
			t.Fatalf("%T: frame length %d, want %d", m, got, want)
		}
	}
}

// oneHot returns a Q8 vector of dim with 127 at i.
func oneHot(dim, i int) []byte {
	v := make([]byte, dim)
	v[i] = 127
	return v
}

// TestGPUClientConcurrentFrames sends bursts of puts and searches from many
// goroutines, with idle gaps so the writer goes idle between bursts, and
// checks every frame arrives intact and every search gets its own reply.
// It guards against the writer's buffers sharing an array.
func TestGPUClientConcurrentFrames(t *testing.T) {
	f, g, _ := connectedGPU(t, nil)
	const dim, workers, rounds, burst = 8, 16, 20, 5
	gpuCreate(t, g, &gpuproto.MirrorCreate{Mirror: 1, Quant: gpuproto.QuantQ8, Dim: dim, Capacity: dim})
	seed := &gpuproto.MirrorPut{Mirror: 1, Ranges: make([]float32, dim)}
	for i := range dim {
		seed.Slots = append(seed.Slots, uint32(i))
		seed.Live = append(seed.Live, true)
		seed.Vecs = append(seed.Vecs, oneHot(dim, i)...)
		seed.Ranges[i] = 1
	}
	gpuMust(t, g.Send(gpuproto.KindMirrorPut, seed))
	gpuCreate(t, g, &gpuproto.MirrorCreate{Mirror: 2, Quant: gpuproto.QuantQ8, Dim: dim, Capacity: workers})

	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range rounds {
				for b := range burst {
					v := bytes.Repeat([]byte{byte(w*rounds*burst + r*burst + b)}, dim)
					put := &gpuproto.MirrorPut{Mirror: 2, Slots: []uint32{uint32(w)}, Live: []bool{true},
						Vecs: v, Ranges: []float32{float32(w + 1)}}
					if err := g.Send(gpuproto.KindMirrorPut, put); err != nil {
						t.Errorf("worker %d: put: %v", w, err)
						return
					}
					want := (w + r + b) % dim
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					slots, dists, err := g.Search(ctx, 1, 1, oneHot(dim, want), 1)
					cancel()
					if err != nil || len(slots) != 1 || slots[0] != uint32(want) || dists[0] > 0.5 {
						t.Errorf("worker %d: search for slot %d: %v %v %v", w, want, slots, dists, err)
						return
					}
				}
				time.Sleep(time.Duration(1+w%3) * time.Millisecond) // let the writer go idle
			}
		}()
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	if !g.Connected() {
		t.Fatal("the helper dropped the connection: a frame arrived corrupted")
	}
	if got, want := f.Count(gpuproto.KindSearch), workers*rounds*burst; got != want {
		t.Fatalf("fake got %d searches, want %d", got, want)
	}
	if got, want := f.Count(gpuproto.KindMirrorPut), 1+workers*rounds*burst; got != want {
		t.Fatalf("fake got %d puts, want %d", got, want)
	}
	m, ok := f.Mirror(2)
	if !ok {
		t.Fatal("mirror 2 is gone: a put arrived corrupted")
	}
	for w := range workers {
		last := byte(w*rounds*burst + (rounds-1)*burst + burst - 1)
		if !m.Live[w] || !bytes.Equal(m.Vecs[w], bytes.Repeat([]byte{last}, dim)) || m.Ranges[w] != float32(w+1) {
			t.Fatalf("slot %d: live %v vec %v range %v, want last put %d", w, m.Live[w], m.Vecs[w], m.Ranges[w], last)
		}
	}
}
