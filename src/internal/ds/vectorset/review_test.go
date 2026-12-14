// Regression tests for the review of the vector set: the entry point after
// deletions (C1, C2), bounded VRANDMEMBER walks (I1), the projection cost
// bound (I2), lazy allocation in Decode (I3) and linear FILTER compilation
// (I4).

package vectorset

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand/v2"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// roundTrip checks s encodes, decodes and re-encodes to the same bytes.
func roundTrip(t *testing.T, s *Set) {
	t.Helper()
	p, err := storage.EncodeModule(s)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(p)) != s.EncodedSize() {
		t.Fatalf("EncodedSize %d, wrote %d", s.EncodedSize(), len(p))
	}
	d, err := Decode(bytes.NewReader(p), int64(len(p)))
	if err != nil {
		t.Fatalf("own encoding does not decode: %v", err)
	}
	q, _ := storage.EncodeModule(d)
	if !bytes.Equal(p, q) {
		t.Fatal("re-encoding differs")
	}
}

// topSlot returns the live slot of highest level, the first one found.
func topSlot(s *Set) uint32 {
	best, lvl := uint32(0), -1
	for i := range s.g.nodes {
		if n := &s.g.nodes[i]; n.live && int(n.level) > lvl {
			best, lvl = uint32(i), int(n.level)
		}
	}
	return best
}

// TestRemoveEntryPointKeepsTopLevel removes the entry point, or the node of
// highest level, over and over in sets of duplicate and low-diversity
// vectors, checking the invariants and an encoding round trip each time.
func TestRemoveEntryPointKeepsTopLevel(t *testing.T) {
	for run := range 40 {
		r := rand.New(rand.NewPCG(uint64(run), 99))
		q := []Quant{QuantBin, QuantQ8, QuantNone}[run%3]
		dim := 1 + run%4
		s := New(dim, q, []int{4, 16}[run%2], 0)
		for i := range 300 {
			v := make([]float32, dim)
			for j := range v {
				v[j] = float32(r.IntN(3) - 1)
			}
			s.Add(fmt.Sprint(i), v, DefaultBuildEF, nil)
		}
		for step := 0; s.Len() > 0 && step < 120; step++ {
			slot := uint32(s.g.entry)
			if step%2 == 1 {
				slot = topSlot(s)
			}
			if !s.Remove(s.g.nodes[slot].name) {
				t.Fatal("remove failed")
			}
			checkInvariants(t, s)
			if step%10 == 0 {
				roundTrip(t, s)
			}
		}
	}
}

// TestUnlinkPicksTopLevel builds the exact state of C1: the entry point has
// no link at its top layer while another node shares that level.
func TestUnlinkPicksTopLevel(t *testing.T) {
	s := New(2, QuantNone, 4, 0)
	for i := range 20 {
		s.Add(fmt.Sprint(i), []float32{float32(i%5) - 2, float32(i % 3)}, 50, nil)
	}
	g := &s.g
	// Raise two unlinked nodes to a new top level by hand.
	a, b := uint32(3), uint32(7)
	for _, x := range []uint32{a, b} {
		n := &g.nodes[x]
		for int(n.level) < g.maxLevel+1 {
			n.layers = append(n.layers, layer{links: make([]uint32, 0, g.m), max: uint32(g.m)})
			n.level++
			g.totalLayers++
			g.linkCap += int64(g.m)
		}
	}
	g.entry, g.maxLevel = int32(a), int(g.nodes[a].level)
	checkInvariants(t, s)
	s.Remove(g.nodes[a].name)
	checkInvariants(t, s)
	if g.entry != int32(b) {
		t.Fatalf("entry %d, want the other top node %d", g.entry, b)
	}
	// Removing a node above the max level must not panic either.
	roundTrip(t, s)
	s.Remove(g.nodes[b].name)
	checkInvariants(t, s)
}

// TestRandomMembersTerminates gives RandomMembers a graph whose walk reaches
// one node only: it must still return count distinct names.
func TestRandomMembersTerminates(t *testing.T) {
	s := New(2, QuantNone, 4, 0)
	for i := range 10 {
		s.Add(fmt.Sprint(i), []float32{float32(i), 1}, 50, nil)
	}
	for i := range s.g.nodes {
		for lc := range s.g.nodes[i].layers {
			s.g.totalLinks -= int64(len(s.g.nodes[i].layers[lc].links))
			s.g.nodes[i].layers[lc].links = s.g.nodes[i].layers[lc].links[:0]
		}
	}
	done := make(chan []string, 1)
	go func() { done <- s.RandomMembers(2) }()
	select {
	case got := <-done:
		if len(got) != 2 || got[0] == got[1] {
			t.Fatalf("RandomMembers(2) = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RandomMembers(2) did not return")
	}
}

// TestProjectionBound checks the projection size limit.
func TestProjectionBound(t *testing.T) {
	if !ProjectionAllowed(4096, 1024) || ProjectionAllowed(MaxDim, MaxDim) || ProjectionAllowed(MaxDim, 2048) {
		t.Fatal("ProjectionAllowed bounds")
	}
	le := binary.LittleEndian
	b := []byte{encVersion}
	b = le.AppendUint32(b, MaxDim-1)
	b = le.AppendUint32(b, 0)
	b = append(b, 0)
	b = le.AppendUint32(b, 16)
	b = append(b, 0)
	b = le.AppendUint32(b, noEntry)
	b = le.AppendUint32(b, MaxDim)
	b = le.AppendUint64(b, 0)
	if _, err := Decode(bytes.NewReader(b), int64(len(b))); err == nil {
		t.Fatal("oversized projection decoded")
	}
}

// endless yields zero bytes forever.
type endless struct{}

func (endless) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// TestDecodeAllocatesLazily decodes a header that declares many large nodes
// with a forged length: allocation must follow the bytes actually read.
func TestDecodeAllocatesLazily(t *testing.T) {
	le := binary.LittleEndian
	b := []byte{encVersion}
	b = le.AppendUint32(b, MaxDim)
	b = le.AppendUint32(b, 65536)
	b = append(b, 0)
	b = le.AppendUint32(b, 16)
	b = append(b, 0)
	b = le.AppendUint32(b, 0)
	b = le.AppendUint32(b, 0)
	b = le.AppendUint64(b, 0)
	// A name longer than what follows, then nothing.
	b = le.AppendUint32(b, 1<<30)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, err := Decode(io.MultiReader(bytes.NewReader(b), io.LimitReader(endless{}, 1<<20)), 1<<62)
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("decoded")
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 64<<20 {
		t.Fatalf("Decode allocated %d MB for a %d byte input", grew>>20, len(b)+1<<20)
	}
}

// TestDigestCoversNorm checks vectors that differ only in length, which
// VEMB tells apart, digest differently.
func TestDigestCoversNorm(t *testing.T) {
	a, b := New(2, QuantNone, DefaultM, 0), New(2, QuantNone, DefaultM, 0)
	a.Add("x", []float32{1, 0}, 10, nil)
	b.Add("x", []float32{2, 0}, 10, nil)
	var da, db bytes.Buffer
	if err := a.WriteDigest(&da); err != nil {
		t.Fatal(err)
	}
	if err := b.WriteDigest(&db); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(da.Bytes(), db.Bytes()) {
		t.Fatal("[1,0] and [2,0] digest alike")
	}
}

// TestFilterCompileIsLinear compiles long runs of operators.
func TestFilterCompileIsLinear(t *testing.T) {
	for _, expr := range []string{
		strings.Repeat("(", 200000) + "1" + strings.Repeat(")", 200000),
		strings.Repeat("!", 200000) + "1",
		strings.Repeat("(", 200000),
	} {
		start := time.Now()
		_, _ = CompileFilter(expr)
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("compiling %d bytes took %v", len(expr), d)
		}
	}
	if _, err := CompileFilter(".a == null"); err != nil {
		t.Fatal(err)
	}
	if _, err := CompileFilter(".a == nullx"); err == nil {
		t.Fatal("nullx accepted")
	}
	// An unknown run is still skipped whole for the error position.
	long := "1 == " + strings.Repeat("x", 100) + " 2"
	_, err := CompileFilter(long)
	if se, ok := err.(*SyntaxError); !ok || long[se.Pos:] != " 2" {
		t.Fatalf("error %#v", err)
	}
}
