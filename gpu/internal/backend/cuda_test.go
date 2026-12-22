//go:build cuda

// This file tests the CUDA backend against the CPU backend, which is the
// reference: for the same stored vectors and queries both must return the
// same slots in the same order with bit-identical distances, ties included.
// The tests need a CUDA device and run only in a build with the cuda tag.

package backend

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/rabbicse/distcache/src/gpuproto"
)

// matchN is the number of vectors in the TestCUDAMatchesCPU sets.
const matchN = 200000

// putChunk is how many slots one test Put carries, like the server's frames.
const putChunk = 4096

// newTestCUDA returns the CUDA backend on device 0 or fails the test.
func newTestCUDA(tb testing.TB) Backend {
	tb.Helper()
	b, err := NewCUDA(0)
	if err != nil {
		tb.Fatalf("NewCUDA(0): %v", err)
	}
	return b
}

// quantName names a quantization in subtest names.
func quantName(q gpuproto.Quant) string {
	if q == gpuproto.QuantQ8 {
		return "q8"
	}
	return "f32"
}

// randomPut builds n random unit vectors of dimension dim in slots 0..n-1,
// all live. About one Q8 vector in a thousand gets range 0, which puts it at
// distance 1 from everything.
func randomPut(rng *rand.Rand, q gpuproto.Quant, dim, n int) *gpuproto.MirrorPut {
	p := &gpuproto.MirrorPut{
		Slots: make([]uint32, n),
		Live:  make([]bool, n),
		Vecs:  make([]byte, 0, n*VecBytes(q, dim)),
	}
	for i := 0; i < n; i++ {
		p.Slots[i] = uint32(i)
		p.Live[i] = true
		v, r := randomVector(rng, q, dim)
		p.Vecs = append(p.Vecs, v...)
		if q == gpuproto.QuantQ8 {
			if rng.Intn(1000) == 0 {
				r = 0
			}
			p.Ranges = append(p.Ranges, r)
		}
	}
	return p
}

// randomVector returns one random unit vector in stored form and, for Q8,
// its range, quantized as the server quantizes.
func randomVector(rng *rand.Rand, q gpuproto.Quant, dim int) ([]byte, float32) {
	f := make([]float32, dim)
	for j := range f {
		f[j] = rng.Float32()*2 - 1
	}
	if q == gpuproto.QuantQ8 {
		return quantizeLikeServer(f)
	}
	var sum float32
	for _, x := range f {
		sum += x * x
	}
	norm := float32(math.Sqrt(float64(sum)))
	b := make([]byte, 0, 4*dim)
	for _, x := range f {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(x/norm))
	}
	return b, 0
}

// randomQueries returns nq queries: every fourth one a copy of a stored
// vector (so distances near 0, and for Q8 clamped ties at 0), the rest
// random.
func randomQueries(rng *rand.Rand, q gpuproto.Quant, dim, nq int, p *gpuproto.MirrorPut) ([][]byte, []float32) {
	vb := VecBytes(q, dim)
	n := len(p.Slots)
	queries := make([][]byte, nq)
	var qr []float32
	for i := range queries {
		if i%4 == 0 {
			j := rng.Intn(n)
			queries[i] = p.Vecs[j*vb : (j+1)*vb]
			if q == gpuproto.QuantQ8 {
				qr = append(qr, p.Ranges[j])
			}
			continue
		}
		v, r := randomVector(rng, q, dim)
		queries[i] = v
		if q == gpuproto.QuantQ8 {
			qr = append(qr, r)
		}
	}
	return queries, qr
}

// putChunks writes p into m in frames of putChunk slots.
func putChunks(tb testing.TB, m Mirror, p *gpuproto.MirrorPut, vb int) {
	tb.Helper()
	for lo := 0; lo < len(p.Slots); lo += putChunk {
		hi := min(lo+putChunk, len(p.Slots))
		c := &gpuproto.MirrorPut{
			Mirror: p.Mirror,
			Slots:  p.Slots[lo:hi],
			Live:   p.Live[lo:hi],
			Vecs:   p.Vecs[lo*vb : hi*vb],
		}
		if p.Ranges != nil {
			c.Ranges = p.Ranges[lo:hi]
		}
		if err := m.Put(c); err != nil {
			tb.Fatalf("put slots %d..%d: %v", lo, hi, err)
		}
	}
}

// mirrors builds the same set on the CPU backend and on b, applying p and
// then freeing the slots in free.
func mirrors(t *testing.T, b Backend, q gpuproto.Quant, dim int, p *gpuproto.MirrorPut, free []uint32) (cpu, gpu Mirror) {
	t.Helper()
	var err error
	if cpu, err = NewCPU(runtime.GOMAXPROCS(0)).Alloc(q, dim, len(p.Slots)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cpu.Release)
	if gpu, err = b.Alloc(q, dim, len(p.Slots)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gpu.Release)
	if err := cpu.Put(p); err != nil {
		t.Fatal(err)
	}
	putChunks(t, gpu, p, VecBytes(q, dim))
	if len(free) > 0 {
		if err := cpu.Free(free); err != nil {
			t.Fatal(err)
		}
		if err := gpu.Free(free); err != nil {
			t.Fatal(err)
		}
	}
	return cpu, gpu
}

// sameAs checks that query i of a GPU answer equals the first k results of
// the CPU reference answer: same slots in the same order, bit-identical
// distances. The reference was searched with a k at least as large, which
// gives the same prefix because the order is total (distance, then slot).
func sameAs(t *testing.T, label string, k int, refSlots []uint32, refDists []float32, slots []uint32, dists []float32) {
	t.Helper()
	want := min(k, len(refSlots))
	if len(slots) != want || len(dists) != want {
		t.Fatalf("%s: got %d slots and %d distances, want %d", label, len(slots), len(dists), want)
	}
	for r := 0; r < want; r++ {
		if slots[r] != refSlots[r] || math.Float32bits(dists[r]) != math.Float32bits(refDists[r]) {
			t.Fatalf("%s rank %d: got slot %d dist %v (%#08x), want slot %d dist %v (%#08x)",
				label, r, slots[r], dists[r], math.Float32bits(dists[r]),
				refSlots[r], refDists[r], math.Float32bits(refDists[r]))
		}
	}
}

// compare searches gpu with every batch size and k and checks each answer
// against one CPU search of all the queries with the largest k.
func compare(t *testing.T, cpu, gpu Mirror, queries [][]byte, qr []float32, batches, ks []int) {
	t.Helper()
	kmax := 0
	for _, k := range ks {
		kmax = max(kmax, k)
	}
	refSlots, refDists, err := cpu.Search(queries, qr, kmax)
	if err != nil {
		t.Fatal(err)
	}
	for _, batch := range batches {
		for _, k := range ks {
			for lo := 0; lo < len(queries); lo += batch {
				hi := min(lo+batch, len(queries))
				var bqr []float32
				if qr != nil {
					bqr = qr[lo:hi]
				}
				slots, dists, err := gpu.Search(queries[lo:hi], bqr, k)
				if err != nil {
					t.Fatalf("batch %d k %d: %v", batch, k, err)
				}
				if len(slots) != hi-lo || len(dists) != hi-lo {
					t.Fatalf("batch %d k %d: %d answers for %d queries", batch, k, len(slots), hi-lo)
				}
				for i := range slots {
					sameAs(t, fmt.Sprintf("batch %d k %d query %d", batch, k, lo+i), k,
						refSlots[lo+i], refDists[lo+i], slots[i], dists[i])
				}
				if batch == 1 && lo >= 8 {
					break // single queries: the first few are enough
				}
			}
		}
	}
}

// TestCUDAMatchesCPU checks random sets of every dimension and quantization
// against the CPU backend, then sets of duplicate vectors whose ties cross
// the k-th result, where the lowest slots must win.
func TestCUDAMatchesCPU(t *testing.T) {
	b := newTestCUDA(t)
	for _, q := range []gpuproto.Quant{gpuproto.QuantQ8, gpuproto.QuantF32} {
		for _, dim := range []int{3, 100, 768, 1536} {
			t.Run(fmt.Sprintf("%s/dim%d", quantName(q), dim), func(t *testing.T) {
				rng := rand.New(rand.NewSource(int64(dim)*10 + int64(q)))
				p := randomPut(rng, q, dim, matchN)
				queries, qr := randomQueries(rng, q, dim, 256, p)
				cpu, gpu := mirrors(t, b, q, dim, p, nil)
				compare(t, cpu, gpu, queries, qr, []int{1, 64, 256}, []int{1, 10, 1000})
			})
		}
		t.Run(quantName(q)+"/ties", func(t *testing.T) { tiesAcrossK(t, b, q) })
	}
}

// tiesAcrossK stores only 40 distinct vectors over matchN slots, so each
// distance is shared by thousands of slots, frees every seventh slot and
// writes some not live, then checks that the cut at k keeps the lowest slots.
func tiesAcrossK(t *testing.T, b Backend, q gpuproto.Quant) {
	const dim, distinct = 100, 40
	rng := rand.New(rand.NewSource(99))
	base := randomPut(rng, q, dim, distinct)
	vb := VecBytes(q, dim)
	p := &gpuproto.MirrorPut{}
	for i := 0; i < matchN; i++ {
		j := rng.Intn(distinct)
		p.Slots = append(p.Slots, uint32(i))
		p.Live = append(p.Live, i%11 != 3)
		p.Vecs = append(p.Vecs, base.Vecs[j*vb:(j+1)*vb]...)
		if q == gpuproto.QuantQ8 {
			p.Ranges = append(p.Ranges, base.Ranges[j])
		}
	}
	var free []uint32
	for i := 0; i < matchN; i += 7 {
		free = append(free, uint32(i))
	}
	queries, qr := randomQueries(rng, q, dim, 64, base)
	cpu, gpu := mirrors(t, b, q, dim, p, free)

	// The test is only worth something if ties really cross the cut.
	ks := []int{1, 10, 1000, 4096}
	refSlots, refDists, err := cpu.Search(queries[:1], qrPrefix(qr, 1), 4097)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range ks {
		if math.Float32bits(refDists[0][k-1]) != math.Float32bits(refDists[0][k]) {
			t.Fatalf("k %d: ranks %d and %d have different distances; the tie set-up is wrong", k, k-1, k)
		}
		if refSlots[0][k-1] > refSlots[0][k] {
			t.Fatalf("k %d: CPU reference does not order ties by slot", k)
		}
	}
	compare(t, cpu, gpu, queries, qr, []int{1, 64}, ks)
}

// qrPrefix returns the first n query ranges, or nil for F32 (no ranges).
func qrPrefix(qr []float32, n int) []float32 {
	if qr == nil {
		return nil
	}
	return qr[:n]
}

// gloveFile is a GloVe vector file name inside GLOVE_DIR; GLOVE_TRAIN and
// GLOVE_TEST override the names.
func gloveFile(t *testing.T, dir, env, def string) string {
	t.Helper()
	name := os.Getenv(env)
	if name == "" {
		name = def
	}
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err != nil {
		entries, _ := os.ReadDir(dir)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("%v (set %s; %s holds %v)", err, env, dir, names)
	}
	return path
}

// readFvecs reads up to limit vectors (all when limit is 0) from an .fvecs
// file: each vector is a little-endian int32 dimension, then that many
// float32 components.
func readFvecs(t *testing.T, path string, limit int) (vecs [][]float32, dim int) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for off := 0; off+4 <= len(data) && (limit == 0 || len(vecs) < limit); {
		d := int(binary.LittleEndian.Uint32(data[off:]))
		if d <= 0 || off+4+4*d > len(data) || (dim != 0 && d != dim) {
			t.Fatalf("%s: bad vector at byte %d (dimension %d)", path, off, d)
		}
		dim = d
		v := make([]float32, d)
		for j := range v {
			v[j] = math.Float32frombits(binary.LittleEndian.Uint32(data[off+4+4*j:]))
		}
		vecs = append(vecs, v)
		off += 4 + 4*d
	}
	return vecs, dim
}

// quantizeLikeServer normalizes x and quantizes it to Q8 the way the server's
// vector sets do (normalize, then quantizeQ8 in src/internal/ds/vectorset),
// returning the stored bytes and the range.
func quantizeLikeServer(x []float32) ([]byte, float32) {
	var l2 float32
	n := len(x)
	i := 0
	for ; i+3 < n; i += 4 {
		l2 += float32(float32(float32(x[i]*x[i])+float32(x[i+1]*x[i+1]))+float32(x[i+2]*x[i+2])) + float32(x[i+3]*x[i+3])
	}
	for ; i < n; i++ {
		l2 += float32(x[i] * x[i])
	}
	v := make([]float32, n)
	copy(v, x)
	if l2 != 0 {
		l2 = float32(math.Sqrt(float64(l2)))
		for j := range v {
			v[j] /= l2
		}
	}
	var maxAbs float32
	for _, c := range v {
		maxAbs = max(maxAbs, c, -c)
	}
	out := make([]byte, n)
	if maxAbs == 0 {
		return out, 0
	}
	scale := 127 / maxAbs
	for j, c := range v {
		out[j] = byte(int8(int32(math.Round(float64(float32(c * scale))))))
	}
	return out, maxAbs
}

// TestCUDAGlove checks 1,000 GloVe-100 test queries against the whole train
// file, quantized to Q8 as the server stores it. It needs GLOVE_DIR.
func TestCUDAGlove(t *testing.T) {
	dir := os.Getenv("GLOVE_DIR")
	if dir == "" {
		t.Skip("GLOVE_DIR is not set")
	}
	train, dim := readFvecs(t, gloveFile(t, dir, "GLOVE_TRAIN", "glove-100-train.fvecs"), 0)
	test, tdim := readFvecs(t, gloveFile(t, dir, "GLOVE_TEST", "glove-100-test.fvecs"), 1000)
	if dim != tdim || len(test) < 1000 {
		t.Fatalf("train dimension %d, test dimension %d, %d test vectors", dim, tdim, len(test))
	}
	t.Logf("GloVe: %d train vectors of dimension %d, %d queries", len(train), dim, len(test))

	p := &gpuproto.MirrorPut{Vecs: make([]byte, 0, len(train)*dim)}
	for i, x := range train {
		v, r := quantizeLikeServer(x)
		p.Slots = append(p.Slots, uint32(i))
		p.Live = append(p.Live, true)
		p.Vecs = append(p.Vecs, v...)
		p.Ranges = append(p.Ranges, r)
	}
	train = nil
	queries := make([][]byte, len(test))
	qr := make([]float32, len(test))
	for i, x := range test {
		queries[i], qr[i] = quantizeLikeServer(x)
	}
	cpu, gpu := mirrors(t, newTestCUDA(t), gpuproto.QuantQ8, dim, p, nil)
	compare(t, cpu, gpu, queries, qr, []int{256}, []int{10, 100})
}

// TestCUDAFreeAndPut follows the CPU backend through growth, overwrites,
// duplicate slots in one Put, frees (including past the capacity), not-live
// writes, k above the live count and malformed Puts.
func TestCUDAFreeAndPut(t *testing.T) {
	b := newTestCUDA(t)
	for _, q := range []gpuproto.Quant{gpuproto.QuantQ8, gpuproto.QuantF32} {
		t.Run(quantName(q), func(t *testing.T) { freeAndPut(t, b, q) })
	}
}

// freeAndPut is TestCUDAFreeAndPut for one quantization.
func freeAndPut(t *testing.T, b Backend, q gpuproto.Quant) {
	const dim = 37
	vb := VecBytes(q, dim)
	rng := rand.New(rand.NewSource(5))
	cpu, err := NewCPU(4).Alloc(q, dim, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer cpu.Release()
	gpu, err := b.Alloc(q, dim, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer gpu.Release()

	queries, qr := randomQueries(rng, q, dim, 16, randomPut(rng, q, dim, 100))
	step := func(name string, op func(m Mirror) error) {
		t.Helper()
		if err := op(cpu); err != nil {
			t.Fatalf("%s on cpu: %v", name, err)
		}
		if err := op(gpu); err != nil {
			t.Fatalf("%s on cuda: %v", name, err)
		}
		if cpu.Bytes() != gpu.Bytes() {
			t.Fatalf("%s: cuda holds %d bytes, cpu %d", name, gpu.Bytes(), cpu.Bytes())
		}
		for _, k := range []int{0, 1, 7, 100, 5000} {
			cs, cd, err := cpu.Search(queries, qr, k)
			if err != nil {
				t.Fatal(err)
			}
			gs, gd, err := gpu.Search(queries, qr, k)
			if err != nil {
				t.Fatalf("%s: search k %d: %v", name, k, err)
			}
			for i := range queries {
				sameAs(t, fmt.Sprintf("%s k %d query %d", name, k, i), k, cs[i], cd[i], gs[i], gd[i])
				if gs[i] == nil || gd[i] == nil {
					t.Fatalf("%s k %d: nil result slice", name, k)
				}
			}
		}
	}

	step("empty", func(Mirror) error { return nil })

	// Grow from 10 slots to 8192 in one Put, some slots written not live.
	p := randomPut(rng, q, dim, 3000)
	for i := range p.Slots {
		p.Slots[i] = uint32(i * 2)
		p.Live[i] = i%13 != 0
	}
	step("grow", func(m Mirror) error { return m.Put(p) })

	step("free", func(m Mirror) error { return m.Free([]uint32{0, 2, 4, 5, 999999, 1 << 31}) })

	// Overwrite some slots with new vectors, revive freed ones, and give one
	// slot twice in the same Put: the later write wins.
	o := randomPut(rng, q, dim, 50)
	for i := range o.Slots {
		o.Slots[i] = uint32(i * 3)
	}
	o.Slots[49] = o.Slots[10]
	o.Live[10] = false
	step("overwrite", func(m Mirror) error { return m.Put(o) })

	// A write far past the capacity grows the mirror again.
	far := randomPut(rng, q, dim, 2)
	far.Slots = []uint32{40000, 3}
	step("far", func(m Mirror) error { return m.Put(far) })

	// Free everything but a handful: k above the live count returns them all.
	var all []uint32
	for s := uint32(0); s < 40001; s++ {
		if s%1000 != 1 {
			all = append(all, s)
		}
	}
	step("sparse", func(m Mirror) error { return m.Free(all) })

	step("empty put", func(m Mirror) error { return m.Put(&gpuproto.MirrorPut{}) })

	bad := []*gpuproto.MirrorPut{
		{Slots: []uint32{0}, Live: []bool{true}, Vecs: make([]byte, vb-1), Ranges: []float32{1}},
		{Slots: []uint32{0}, Live: nil, Vecs: make([]byte, vb), Ranges: []float32{1}},
	}
	if q == gpuproto.QuantQ8 {
		bad = append(bad, &gpuproto.MirrorPut{Slots: []uint32{0}, Live: []bool{true}, Vecs: make([]byte, vb)})
	}
	for i, p := range bad {
		if err := gpu.Put(p); err == nil {
			t.Fatalf("bad put %d: want error", i)
		}
	}
	if _, _, err := gpu.Search([][]byte{make([]byte, vb+1)}, []float32{1}, 3); err == nil {
		t.Fatal("search with a wrong-length query: want error")
	}
	if q == gpuproto.QuantQ8 {
		if _, _, err := gpu.Search(queries, qr[:1], 3); err == nil {
			t.Fatal("search with too few query ranges: want error")
		}
	}
	step("after errors", func(Mirror) error { return nil })
}

// TestCUDAOutOfMemory checks that a mirror larger than the card, at Alloc or
// by growth, is an error and leaves the backend and the mirror usable.
func TestCUDAOutOfMemory(t *testing.T) {
	b := newTestCUDA(t)
	name, cc, total, free := b.Device()
	t.Logf("device %s, compute capability %d, %d bytes total, %d free", name, cc, total, free)
	if total == 0 {
		t.Fatal("Device reports no memory")
	}
	const dim = 1536
	per := BytesFor(gpuproto.QuantQ8, dim, 1)
	tooMany := int(2*total/per) + 1
	if m, err := b.Alloc(gpuproto.QuantQ8, dim, tooMany); err == nil {
		m.Release()
		t.Fatalf("Alloc of %d bytes on a %d-byte card: want error", per*uint64(tooMany), total)
	} else {
		t.Logf("Alloc: %v", err)
	}

	m, err := b.Alloc(gpuproto.QuantQ8, dim, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Release()
	rng := rand.New(rand.NewSource(1))
	p := randomPut(rng, gpuproto.QuantQ8, dim, 4)
	if err := m.Put(p); err != nil {
		t.Fatal(err)
	}
	before := m.Bytes()
	huge := randomPut(rng, gpuproto.QuantQ8, dim, 1)
	huge.Slots[0] = uint32(min(uint64(tooMany), math.MaxUint32))
	if err := m.Put(huge); err == nil {
		t.Fatalf("Put growing to slot %d: want error", huge.Slots[0])
	} else {
		t.Logf("Put: %v", err)
	}
	if m.Bytes() != before {
		t.Fatalf("failed growth changed Bytes from %d to %d", before, m.Bytes())
	}
	ref, _ := NewCPU(1).Alloc(gpuproto.QuantQ8, dim, 4)
	if err := ref.Put(p); err != nil {
		t.Fatal(err)
	}
	query, qr := [][]byte{p.Vecs[:dim]}, []float32{p.Ranges[0]}
	rs, rd, _ := ref.Search(query, qr, 4)
	slots, dists, err := m.Search(query, qr, 4)
	if err != nil {
		t.Fatalf("search after a failed growth: %v", err)
	}
	sameAs(t, "after a failed growth", 4, rs[0], rd[0], slots[0], dists[0])
	m2, err := b.Alloc(gpuproto.QuantF32, 8, 1000)
	if err != nil {
		t.Fatalf("Alloc after out of memory: %v", err)
	}
	m2.Release()
}

// BenchmarkCUDASearch times one batch of k=10 searches over 200,000 Q8
// vectors of dimension 100, at batch sizes 1, 64 and 256.
func BenchmarkCUDASearch(b *testing.B) {
	const dim = 100
	be := newTestCUDA(b)
	rng := rand.New(rand.NewSource(11))
	p := randomPut(rng, gpuproto.QuantQ8, dim, matchN)
	m, err := be.Alloc(gpuproto.QuantQ8, dim, matchN)
	if err != nil {
		b.Fatal(err)
	}
	defer m.Release()
	putChunks(b, m, p, dim)
	queries, qr := randomQueries(rng, gpuproto.QuantQ8, dim, 256, p)
	for _, batch := range []int{1, 64, 256} {
		b.Run(fmt.Sprint("batch", batch), func(b *testing.B) {
			for b.Loop() {
				if _, _, err := m.Search(queries[:batch], qr[:batch], 10); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(batch)*float64(b.N)/b.Elapsed().Seconds(), "queries/s")
		})
	}
}
