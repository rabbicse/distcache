package backend

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"testing"

	"github.com/rabbicse/distcache/src/gpuproto"
)

// testDim is the vector dimension used by the CPU backend tests.
const testDim = 100

// testSet is a random vector set kept in both stored and decoded form.
type testSet struct {
	put    *gpuproto.MirrorPut
	q8     [][]int8
	f32    [][]float32
	ranges []float32
}

// makeSet builds n random vectors of the given quantization in slots 0..n-1.
func makeSet(rng *rand.Rand, q gpuproto.Quant, n int) *testSet {
	s := &testSet{put: &gpuproto.MirrorPut{Mirror: 1}}
	for i := 0; i < n; i++ {
		s.put.Slots = append(s.put.Slots, uint32(i))
		s.put.Live = append(s.put.Live, true)
		if q == gpuproto.QuantQ8 {
			v := make([]int8, testDim)
			for j := range v {
				v[j] = int8(rng.Intn(256) - 128)
				s.put.Vecs = append(s.put.Vecs, byte(v[j]))
			}
			s.q8 = append(s.q8, v)
			r := rng.Float32() + 0.1
			s.ranges = append(s.ranges, r)
			s.put.Ranges = append(s.put.Ranges, r)
		} else {
			v := randUnit(rng)
			s.f32 = append(s.f32, v)
			s.put.Vecs = appendF32(s.put.Vecs, v)
		}
	}
	return s
}

// randUnit returns a random unit-length float32 vector.
func randUnit(rng *rand.Rand) []float32 {
	v := make([]float32, testDim)
	var sum float64
	for i := range v {
		v[i] = float32(rng.NormFloat64())
		sum += float64(v[i]) * float64(v[i])
	}
	for i := range v {
		v[i] /= float32(math.Sqrt(sum))
	}
	return v
}

// appendF32 appends v as little-endian float32 components.
func appendF32(b []byte, v []float32) []byte {
	for _, x := range v {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(x))
	}
	return b
}

// expect is one expected result.
type expect struct {
	slot uint32
	dist float32
}

// brute returns the k nearest of the live slots by distance then slot.
func brute(n, k int, live func(int) bool, dist func(int) float32) []expect {
	var all []expect
	for i := 0; i < n; i++ {
		if live(i) {
			all = append(all, expect{uint32(i), dist(i)})
		}
	}
	sort.Slice(all, func(a, b int) bool {
		if all[a].dist != all[b].dist {
			return all[a].dist < all[b].dist
		}
		return all[a].slot < all[b].slot
	})
	if len(all) > k {
		all = all[:k]
	}
	return all
}

// check compares one query's result with the expectation, bitwise.
func check(t *testing.T, want []expect, slots []uint32, dists []float32) {
	t.Helper()
	if len(slots) != len(want) || len(dists) != len(want) {
		t.Fatalf("got %d slots %d dists, want %d", len(slots), len(dists), len(want))
	}
	for i, w := range want {
		if slots[i] != w.slot || math.Float32bits(dists[i]) != math.Float32bits(w.dist) {
			t.Fatalf("rank %d: got slot %d dist %v, want slot %d dist %v", i, slots[i], dists[i], w.slot, w.dist)
		}
	}
}

// TestCPUSearchExact checks batched top-k against a brute-force sort for Q8 and F32.
func TestCPUSearchExact(t *testing.T) {
	for _, threads := range []int{1, 4, 30000} {
		t.Run(fmt.Sprint("threads", threads), func(t *testing.T) { searchExact(t, threads) })
	}
}

// searchExact is TestCPUSearchExact for one thread count.
func searchExact(t *testing.T, threads int) {
	const n, nq, k = 20000, 64, 10
	for _, q := range []gpuproto.Quant{gpuproto.QuantQ8, gpuproto.QuantF32} {
		rng := rand.New(rand.NewSource(7))
		set := makeSet(rng, q, n)
		m, err := NewCPU(threads).Alloc(q, testDim, n)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Put(set.put); err != nil {
			t.Fatal(err)
		}
		qset := makeSet(rng, q, nq)
		var queries [][]byte
		var qr []float32
		vb := testDim
		if q == gpuproto.QuantF32 {
			vb = 4 * testDim
		}
		for i := 0; i < nq; i++ {
			queries = append(queries, qset.put.Vecs[i*vb:(i+1)*vb])
		}
		qr = qset.ranges
		slots, dists, err := m.Search(queries, qr, k)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < nq; i++ {
			var want []expect
			if q == gpuproto.QuantQ8 {
				want = brute(n, k, func(int) bool { return true }, func(j int) float32 {
					return gpuproto.DistQ8(qset.q8[i], set.q8[j], qset.ranges[i], set.ranges[j])
				})
			} else {
				want = brute(n, k, func(int) bool { return true }, func(j int) float32 {
					return gpuproto.DistF32(qset.f32[i], set.f32[j])
				})
			}
			check(t, want, slots[i], dists[i])
		}
	}
}

// TestCPUFreeExcluded checks freed and non-live slots never appear, and that
// Put and Free accept slots past the capacity and k above the live count.
func TestCPUFreeExcluded(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	set := makeSet(rng, gpuproto.QuantQ8, 50)
	m, err := NewCPU(3).Alloc(gpuproto.QuantQ8, testDim, 10)
	if err != nil {
		t.Fatal(err)
	}
	set.put.Live[5] = false
	if err := m.Put(set.put); err != nil {
		t.Fatal(err)
	}
	if err := m.Free([]uint32{0, 1, 2, 9999}); err != nil {
		t.Fatal(err)
	}
	q := set.put.Vecs[:testDim]
	slots, _, err := m.Search([][]byte{q}, []float32{set.ranges[0]}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(slots[0]) != 50-4 {
		t.Fatalf("got %d results, want %d", len(slots[0]), 46)
	}
	for _, s := range slots[0] {
		if s <= 2 || s == 5 {
			t.Fatalf("non-live slot %d in results", s)
		}
	}
}

// TestCPUPutValidation checks malformed puts are errors, not panics.
func TestCPUPutValidation(t *testing.T) {
	m, _ := NewCPU(1).Alloc(gpuproto.QuantQ8, 4, 4)
	bad := []*gpuproto.MirrorPut{
		{Slots: []uint32{0}, Live: []bool{true}, Vecs: []byte{1, 2, 3}, Ranges: []float32{1}},
		{Slots: []uint32{0}, Live: nil, Vecs: []byte{1, 2, 3, 4}, Ranges: []float32{1}},
		{Slots: []uint32{0}, Live: []bool{true}, Vecs: []byte{1, 2, 3, 4}},
	}
	for i, p := range bad {
		if err := m.Put(p); err == nil {
			t.Fatalf("case %d: want error", i)
		}
	}
}

// TestCPUTiesBySlot checks equal distances order by slot ascending.
func TestCPUTiesBySlot(t *testing.T) {
	m, _ := NewCPU(2).Alloc(gpuproto.QuantQ8, 2, 8)
	p := &gpuproto.MirrorPut{}
	for i := uint32(0); i < 8; i++ {
		p.Slots = append(p.Slots, 7-i)
		p.Live = append(p.Live, true)
		p.Vecs = append(p.Vecs, 5, 5)
		p.Ranges = append(p.Ranges, 0)
	}
	if err := m.Put(p); err != nil {
		t.Fatal(err)
	}
	slots, dists, err := m.Search([][]byte{{1, 1}}, []float32{1}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if slots[0][0] != 0 || slots[0][1] != 1 || slots[0][2] != 2 || dists[0][0] != 1 {
		t.Fatalf("got %v %v", slots[0], dists[0])
	}
}
