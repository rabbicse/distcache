// Tests of the mirrors of large vector sets kept in the distcache-gpu helper
// (gpu_mirror.go), against the in-process fake helper (gpu_fake_test.go): the
// upload, following writes, freeing when the key stops holding the set, the
// re-upload after the change log overflows, refusals, and the sets that are
// never mirrored.

package server_test

import (
	"fmt"
	"math/rand"
	"strconv"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/gpuproto"
	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// mirrorDim is the dimension of the test vectors: small, so the sets build
// fast under -race.
const mirrorDim = 8

// startMirrorServer starts a fake helper and a server using it with
// vset-gpu-min-size 1000 and vset-gpu auto, so any search starts a mirror
// (the default truth-only starts one only for TRUTH), and waits until the
// server is connected.
func startMirrorServer(t *testing.T) (*server.FakeGPU, *server.Server, *testutil.Client) {
	t.Helper()
	f := server.StartFakeGPU(t)
	s, addr := testutil.StartServerOpts(t, testutil.Options{
		Mutate: func(c *config.Config) {
			if err := c.Set("vset-gpu-socket", f.Path, true); err != nil {
				t.Fatalf("vset-gpu-socket: %v", err)
			}
			if err := c.Set("vset-gpu", "auto", true); err != nil {
				t.Fatalf("vset-gpu: %v", err)
			}
			if err := c.Set("vset-gpu-min-size", "1000", true); err != nil {
				t.Fatalf("vset-gpu-min-size: %v", err)
			}
		},
	})
	gpuWaitFor(t, "connect", 3*time.Second, s.GPU().Connected)
	c := testutil.MustDial(t, addr)
	return f, s, c
}

// mirrorVec returns a random vector of mirrorDim components as VALUES
// arguments.
func mirrorVec(rng *rand.Rand) []string {
	out := []string{"VALUES", strconv.Itoa(mirrorDim)}
	for range mirrorDim {
		out = append(out, strconv.FormatFloat(rng.Float64()*2-1, 'f', 6, 64))
	}
	return out
}

// mirrorVAdd returns VADD key VALUES ... name, with quant (Q8, NOQUANT or
// BIN) when not empty.
func mirrorVAdd(rng *rand.Rand, key, name, quant string) []string {
	cmd := append([]string{"VADD", key}, mirrorVec(rng)...)
	cmd = append(cmd, name)
	if quant != "" {
		cmd = append(cmd, quant)
	}
	return cmd
}

// mirrorPipeline sends every command, then reads every reply, failing on an
// error reply.
func mirrorPipeline(t *testing.T, c *testutil.Client, cmds [][]string) {
	t.Helper()
	for _, cmd := range cmds {
		if err := c.Send(cmd...); err != nil {
			t.Fatalf("send %v: %v", cmd[:2], err)
		}
	}
	for i := range cmds {
		v, err := c.Read()
		if err != nil {
			t.Fatalf("reply %d: %v", i, err)
		}
		if v.Type == '-' {
			t.Fatalf("reply %d to %v: %s", i, cmds[i][:2], v.Str)
		}
	}
}

// mirrorFill adds n elements named e0..e(n-1) to key.
func mirrorFill(t *testing.T, c *testutil.Client, rng *rand.Rand, key string, n int, quant string) {
	t.Helper()
	cmds := make([][]string, 0, n)
	for i := range n {
		cmds = append(cmds, mirrorVAdd(rng, key, "e"+strconv.Itoa(i), quant))
	}
	mirrorPipeline(t, c, cmds)
}

// mirrorVSim runs one VSIM on key, which makes an eligible set mirrored.
func mirrorVSim(t *testing.T, c *testutil.Client, rng *rand.Rand, key string) {
	t.Helper()
	cmd := append([]string{"VSIM", key}, mirrorVec(rng)...)
	cmd = append(cmd, "COUNT", "3")
	if v, err := c.Do(cmd...); err != nil || v.Type == '-' {
		t.Fatalf("VSIM %s: %v %s", key, err, v.Str)
	}
}

// mirrorCompare returns nil when the fake's copy got holds what want, the
// server's own copy of the set, holds: the same live flags, and for live
// slots the same vectors and Q8 ranges. Slots past want must not be live.
func mirrorCompare(got, want server.FakeMirror) error {
	if got.Quant != want.Quant || got.Dim != want.Dim {
		return fmt.Errorf("shape quant %d dim %d, want %d %d", got.Quant, got.Dim, want.Quant, want.Dim)
	}
	if got.Capacity < want.Capacity {
		return fmt.Errorf("capacity %d < %d slots", got.Capacity, want.Capacity)
	}
	for s := range got.Capacity {
		if s >= want.Capacity {
			if got.Live[s] {
				return fmt.Errorf("slot %d live past the set's %d slots", s, want.Capacity)
			}
			continue
		}
		if got.Live[s] != want.Live[s] {
			return fmt.Errorf("slot %d live %v, want %v", s, got.Live[s], want.Live[s])
		}
		if !want.Live[s] {
			continue
		}
		if string(got.Vecs[s]) != string(want.Vecs[s]) {
			return fmt.Errorf("slot %d vector differs", s)
		}
		if got.Ranges[s] != want.Ranges[s] {
			return fmt.Errorf("slot %d range %v, want %v", s, got.Ranges[s], want.Ranges[s])
		}
	}
	return nil
}

// mirrorWaitEqual waits up to d for the mirror of key in db 0 to be current
// and the fake's copy to equal the set, and returns the mirror id.
func mirrorWaitEqual(t *testing.T, f *server.FakeGPU, s *server.Server, key string, d time.Duration) uint64 {
	t.Helper()
	deadline := time.Now().Add(d)
	var last error
	for {
		id, current, ok := s.GPUMirror(0, key)
		switch {
		case !ok:
			last = fmt.Errorf("no mirror")
		case !current:
			last = fmt.Errorf("mirror %d not current", id)
		default:
			want, wok := s.GPUMirrorWant(0, key)
			got, gok := f.Mirror(id)
			switch {
			case !wok:
				last = fmt.Errorf("no set at %s", key)
			case !gok:
				last = fmt.Errorf("fake has no mirror %d", id)
			default:
				if last = mirrorCompare(got, want); last == nil {
					return id
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("mirror of %s after %v: %v", key, d, last)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestMirrorUploadMatchesSet checks the first eligible VSIM of a 5,000
// element Q8 set uploads it, and the helper's slots then equal the set's.
func TestMirrorUploadMatchesSet(t *testing.T) {
	f, s, c := startMirrorServer(t)
	rng := rand.New(rand.NewSource(1))
	mirrorFill(t, c, rng, "vs", 5000, "Q8")
	if n := f.Count(gpuproto.KindMirrorCreate); n != 0 {
		t.Fatalf("%d MirrorCreate before any VSIM", n)
	}
	mirrorVSim(t, c, rng, "vs")
	f.WaitCount(gpuproto.KindMirrorCreate, 1, 3*time.Second)
	id := mirrorWaitEqual(t, f, s, "vs", 5*time.Second)
	m, _ := f.Mirror(id)
	if m.Quant != gpuproto.QuantQ8 || m.Dim != mirrorDim {
		t.Fatalf("mirror quant %d dim %d", m.Quant, m.Dim)
	}
	mirrorVSim(t, c, rng, "vs")
	time.Sleep(100 * time.Millisecond)
	if n := f.Count(gpuproto.KindMirrorCreate); n != 1 {
		t.Fatalf("%d MirrorCreate after a second VSIM, want 1", n)
	}
}

// TestMirrorFollowsWrites checks 2,000 VADD and VREM, half during the upload
// and half after it, all reach the mirror, which ends current.
func TestMirrorFollowsWrites(t *testing.T) {
	f, s, c := startMirrorServer(t)
	rng := rand.New(rand.NewSource(2))
	// NOQUANT, so the F32 path is covered too.
	mirrorFill(t, c, rng, "vs", 2000, "NOQUANT")
	names := make([]string, 0, 4000)
	for i := range 2000 {
		names = append(names, "e"+strconv.Itoa(i))
	}
	next := 2000
	writes := func(n int) [][]string {
		cmds := make([][]string, 0, n)
		for range n {
			switch op := rng.Intn(3); {
			case op == 0 || len(names) < 1500:
				name := "e" + strconv.Itoa(next)
				next++
				names = append(names, name)
				cmds = append(cmds, mirrorVAdd(rng, "vs", name, "NOQUANT"))
			case op == 1:
				cmds = append(cmds, mirrorVAdd(rng, "vs", names[rng.Intn(len(names))], "NOQUANT"))
			default:
				i := rng.Intn(len(names))
				cmds = append(cmds, []string{"VREM", "vs", names[i]})
				names[i] = names[len(names)-1]
				names = names[:len(names)-1]
			}
		}
		return cmds
	}
	mirrorVSim(t, c, rng, "vs")
	mirrorPipeline(t, c, writes(1000))
	mirrorWaitEqual(t, f, s, "vs", 5*time.Second)
	mirrorPipeline(t, c, writes(1000))
	mirrorWaitEqual(t, f, s, "vs", 5*time.Second)
	if n := f.Count(gpuproto.KindMirrorCreate); n != 1 {
		t.Fatalf("%d MirrorCreate, want 1", n)
	}
}

// TestMirrorFreedOnDelete checks the mirror is dropped within 5 s of the key
// no longer holding the set: DEL, UNLINK, RENAME away, FLUSHALL, SET over the
// key and expiry.
func TestMirrorFreedOnDelete(t *testing.T) {
	f, s, c := startMirrorServer(t)
	rng := rand.New(rand.NewSource(3))
	cases := []struct {
		name string
		cmd  []string
	}{
		{"DEL", []string{"DEL", "vs"}},
		{"UNLINK", []string{"UNLINK", "vs"}},
		{"RENAME", []string{"RENAME", "vs", "elsewhere"}},
		{"FLUSHALL", []string{"FLUSHALL"}},
		{"SET", []string{"SET", "vs", "plain"}},
		{"PEXPIRE", []string{"PEXPIRE", "vs", "50"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if v := c.DoS("FLUSHALL"); v != "+OK" {
				t.Fatalf("FLUSHALL: %s", v)
			}
			mirrorFill(t, c, rng, "vs", 1200, "")
			mirrorVSim(t, c, rng, "vs")
			id := mirrorWaitEqual(t, f, s, "vs", 5*time.Second)
			drops := f.Count(gpuproto.KindMirrorDrop)
			if v, err := c.Do(tc.cmd...); err != nil || v.Type == '-' {
				t.Fatalf("%v: %v %s", tc.cmd, err, v.Str)
			}
			gpuWaitFor(t, "mirror dropped", 5*time.Second, func() bool {
				_, held := f.Mirror(id)
				return !held && s.GPUMirrorCount() == 0
			})
			if n := f.Count(gpuproto.KindMirrorDrop); n != drops+1 {
				t.Fatalf("%d MirrorDrop, want %d", n, drops+1)
			}
		})
	}
}

// TestMirrorOverflowReuploads checks a write burst larger than the change
// log marks the mirror stale, re-uploads it and leaves it current and equal.
func TestMirrorOverflowReuploads(t *testing.T) {
	restore := server.SetGPUMirrorMaxPending(4)
	defer restore()
	f, s, c := startMirrorServer(t)
	rng := rand.New(rand.NewSource(4))
	mirrorFill(t, c, rng, "vs", 1200, "")
	mirrorVSim(t, c, rng, "vs")
	mirrorWaitEqual(t, f, s, "vs", 5*time.Second)
	before := s.GPUMirrorReuploads()
	// One transaction holds the lock for every write, so the sender cannot
	// drain in between and the log overflows.
	cmds := [][]string{{"MULTI"}}
	for i := range 50 {
		cmds = append(cmds, mirrorVAdd(rng, "vs", "e"+strconv.Itoa(i*7), ""))
	}
	cmds = append(cmds, []string{"EXEC"})
	mirrorPipeline(t, c, cmds)
	gpuWaitFor(t, "re-upload", 5*time.Second, func() bool { return s.GPUMirrorReuploads() > before })
	mirrorWaitEqual(t, f, s, "vs", 5*time.Second)
	if n := f.Count(gpuproto.KindMirrorCreate); n != 1 {
		t.Fatalf("%d MirrorCreate, want 1 (a re-upload reuses the mirror)", n)
	}
}

// TestMirrorRefusedNoRetrySpam checks a refused set is offered at most once
// until it doubles in size, and once more after that.
func TestMirrorRefusedNoRetrySpam(t *testing.T) {
	f, s, c := startMirrorServer(t)
	f.RefuseCreate("out of memory")
	rng := rand.New(rand.NewSource(5))
	mirrorFill(t, c, rng, "vs", 1200, "")
	mirrorVSim(t, c, rng, "vs")
	f.WaitCount(gpuproto.KindMirrorCreate, 1, 3*time.Second)
	for range 20 {
		mirrorVSim(t, c, rng, "vs")
		time.Sleep(10 * time.Millisecond)
	}
	// Still short of double.
	cmds := make([][]string, 0, 1000)
	for i := range 1000 {
		cmds = append(cmds, mirrorVAdd(rng, "vs", "x"+strconv.Itoa(i), ""))
	}
	mirrorPipeline(t, c, cmds)
	for range 20 {
		mirrorVSim(t, c, rng, "vs")
		time.Sleep(10 * time.Millisecond)
	}
	if n := f.Count(gpuproto.KindMirrorCreate); n != 1 {
		t.Fatalf("%d MirrorCreate before the set doubled, want 1", n)
	}
	if _, _, ok := s.GPUMirror(0, "vs"); ok {
		t.Fatal("a refused set has a mirror")
	}
	f.RefuseCreate("")
	cmds = cmds[:0]
	for i := range 200 { // 2,400 elements: double the refused 1,200
		cmds = append(cmds, mirrorVAdd(rng, "vs", "y"+strconv.Itoa(i), ""))
	}
	mirrorPipeline(t, c, cmds)
	mirrorVSim(t, c, rng, "vs")
	f.WaitCount(gpuproto.KindMirrorCreate, 2, 3*time.Second)
	mirrorWaitEqual(t, f, s, "vs", 5*time.Second)
}

// TestMirrorSmallSetNever checks a set under vset-gpu-min-size is never
// offered to the helper.
func TestMirrorSmallSetNever(t *testing.T) {
	f, s, c := startMirrorServer(t)
	rng := rand.New(rand.NewSource(6))
	mirrorFill(t, c, rng, "vs", 999, "")
	for range 10 {
		mirrorVSim(t, c, rng, "vs")
	}
	time.Sleep(300 * time.Millisecond)
	if n := f.Count(gpuproto.KindMirrorCreate); n != 0 {
		t.Fatalf("%d MirrorCreate for a small set", n)
	}
	if n := s.GPUMirrorCount(); n != 0 {
		t.Fatalf("%d mirrors for a small set", n)
	}
}

// TestMirrorBinNever checks a BIN set, which the helper does not support, is
// never offered to it.
func TestMirrorBinNever(t *testing.T) {
	f, s, c := startMirrorServer(t)
	rng := rand.New(rand.NewSource(7))
	mirrorFill(t, c, rng, "vs", 1200, "BIN")
	for range 10 {
		mirrorVSim(t, c, rng, "vs")
	}
	time.Sleep(300 * time.Millisecond)
	if n := f.Count(gpuproto.KindMirrorCreate); n != 0 {
		t.Fatalf("%d MirrorCreate for a BIN set", n)
	}
	if n := s.GPUMirrorCount(); n != 0 {
		t.Fatalf("%d mirrors for a BIN set", n)
	}
}

// mirrorWaitUploading waits until the mirror of key is uploading and the fake
// has received at least puts MirrorPut frames, so some chunks are sent and
// most are not.
func mirrorWaitUploading(t *testing.T, f *server.FakeGPU, s *server.Server, key string, puts int) {
	t.Helper()
	gpuWaitFor(t, "upload under way", 5*time.Second, func() bool {
		return s.GPUMirrorState(0, key) == "uploading" && f.Count(gpuproto.KindMirrorPut) >= puts
	})
}

// TestMirrorWritesBetweenChunks checks writes that land between the steps of
// a many-chunk upload reach the mirror through the change log: frees of
// slots already sent, puts of slots not sent yet, and new slots past the
// capacity announced in MirrorCreate. No re-upload may be needed.
func TestMirrorWritesBetweenChunks(t *testing.T) {
	t.Cleanup(server.SetGPUMirrorUploadSteps(64, 20*time.Millisecond))
	f, s, c := startMirrorServer(t)
	rng := rand.New(rand.NewSource(8))
	mirrorFill(t, c, rng, "vs", 3000, "")
	mirrorVSim(t, c, rng, "vs")
	// e<i> is in slot i: the first 5 chunks hold e0..e319.
	mirrorWaitUploading(t, f, s, "vs", 5)
	during, next := 0, 3000
	for round := range 10 {
		var cmds [][]string
		for i := range 5 {
			low := round*5 + i         // sent already
			high := 2900 - round*5 - i // not sent yet
			// New elements first, so the first ones take slots past
			// the capacity sent in MirrorCreate.
			cmds = append(cmds,
				mirrorVAdd(rng, "vs", "n"+strconv.Itoa(next), ""),
				mirrorVAdd(rng, "vs", "n"+strconv.Itoa(next+1), ""),
				[]string{"VREM", "vs", "e" + strconv.Itoa(low)},
				mirrorVAdd(rng, "vs", "e"+strconv.Itoa(100+low), ""),
				mirrorVAdd(rng, "vs", "e"+strconv.Itoa(high), ""),
				[]string{"VREM", "vs", "e" + strconv.Itoa(high-1000)})
			next += 2
		}
		mirrorPipeline(t, c, cmds)
		if s.GPUMirrorState(0, "vs") == "uploading" {
			during++
		}
		time.Sleep(20 * time.Millisecond)
	}
	if during < 3 {
		t.Fatalf("only %d write rounds landed during the upload; the test did not interleave", during)
	}
	mirrorWaitEqual(t, f, s, "vs", 10*time.Second)
	if n := s.GPUMirrorReuploads(); n != 0 {
		t.Fatalf("%d re-uploads, want 0: the log should have carried every write", n)
	}
	if n := f.Count(gpuproto.KindMirrorCreate); n != 1 {
		t.Fatalf("%d MirrorCreate, want 1", n)
	}
}

// TestMirrorOverflowMidUpload checks a change-log overflow in the middle of
// a many-chunk upload restarts that upload from slot 0 on the same mirror,
// which then ends current and equal to the set.
func TestMirrorOverflowMidUpload(t *testing.T) {
	t.Cleanup(server.SetGPUMirrorMaxPending(4))
	t.Cleanup(server.SetGPUMirrorUploadSteps(64, 20*time.Millisecond))
	f, s, c := startMirrorServer(t)
	rng := rand.New(rand.NewSource(9))
	mirrorFill(t, c, rng, "vs", 3000, "")
	mirrorVSim(t, c, rng, "vs")
	mirrorWaitUploading(t, f, s, "vs", 5)
	// One transaction: the sender cannot drain between these writes.
	cmds := [][]string{{"MULTI"}}
	for i := range 25 {
		cmds = append(cmds, mirrorVAdd(rng, "vs", "e"+strconv.Itoa(i*3), ""),
			mirrorVAdd(rng, "vs", "e"+strconv.Itoa(2999-i*3), ""))
	}
	cmds = append(cmds, []string{"EXEC"})
	mirrorPipeline(t, c, cmds)
	gpuWaitFor(t, "re-upload", 5*time.Second, func() bool { return s.GPUMirrorReuploads() > 0 })
	mirrorWaitEqual(t, f, s, "vs", 10*time.Second)
	if n := s.GPUMirrorUploads(); n != 1 {
		t.Fatalf("%d uploads started, want 1: the overflow should restart the first upload, not follow it", n)
	}
	if n := f.Count(gpuproto.KindMirrorCreate); n != 1 {
		t.Fatalf("%d MirrorCreate, want 1", n)
	}
}
