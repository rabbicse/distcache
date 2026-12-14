// Tests of the t-digest as a module data type: encoding, decoding of hostile
// input, cloning and concurrent readers.
package tdigest

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"runtime"
	"sync"
	"testing"

	"github.com/rabbicse/distcache/src/internal/storage"
	"github.com/rabbicse/distcache/src/internal/storage/moduletest"
)

// encode returns d's encoded form.
func encode(t testing.TB, d *Digest) []byte {
	t.Helper()
	p, err := storage.EncodeModule(d)
	if err != nil {
		t.Error(err)
	}
	return p
}

// roundTrip checks that d survives encoding and decoding.
func roundTrip(t testing.TB, d *Digest) *Digest {
	t.Helper()
	p := encode(t, d)
	v, err := storage.DecodeModule(Type, p)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !bytes.Equal(p, encode(t, v.(*Digest))) {
		t.Fatal("round trip changed the bytes")
	}
	return v.(*Digest)
}

// randomDigest returns a digest of n random values.
func randomDigest(t testing.TB, compression int64, n int) *Digest {
	d := build(t, compression)
	r := rand.New(rand.NewPCG(1, 2))
	for range n {
		if err := d.Add(r.NormFloat64() * 100); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestCheckEncoding(t *testing.T) {
	huge := build(t, 100, -math.MaxFloat64, math.MaxFloat64, math.MaxFloat64, -math.MaxFloat64)
	for name, d := range map[string]*Digest{
		"empty":   build(t, 100),
		"one":     build(t, 100, 3.5),
		"small":   build(t, 100, 1, 2, 3),
		"large":   randomDigest(t, 500, 20000),
		"chunked": randomDigest(t, 100000, 300000),
		"extreme": huge,
	} {
		t.Run(name, func(t *testing.T) { moduletest.CheckEncoding(t, d) })
	}
}

// TestSingleSampleSurvivesReload: the one unmerged node is stored too.
func TestSingleSampleSurvivesReload(t *testing.T) {
	d := roundTrip(t, build(t, 100, 42))
	if d.Size() != 1 || d.Min() != 42 || d.ByRanks([]int64{0}, false)[0] != 42 {
		t.Fatalf("info = %+v", d.Info())
	}
	if err := d.Add(43); err != nil {
		t.Fatal(err)
	}
	if got := d.Quantiles([]float64{0, 1}); got[0] != 42 || got[1] != 43 {
		t.Fatalf("quantiles = %v", got)
	}
}

// version1 builds a version 1 encoding by hand.
func version1(compression uint64, lo, hi float64, compressions, mergedW, unmergedW uint64, merged, unmerged uint32, means []float64, weights []uint64) []byte {
	le := binary.LittleEndian
	p := []byte{1}
	for _, v := range []uint64{compression, math.Float64bits(lo), math.Float64bits(hi), compressions, mergedW, unmergedW} {
		p = le.AppendUint64(p, v)
	}
	p = le.AppendUint32(p, merged)
	p = le.AppendUint32(p, unmerged)
	for _, m := range means {
		p = le.AppendUint64(p, math.Float64bits(m))
	}
	for _, w := range weights {
		p = le.AppendUint64(p, w)
	}
	return p
}

func TestVersion1Form(t *testing.T) {
	p := version1(100, 1, 3, 1, 3, 0, 2, 0, []float64{1, 2.5}, []uint64{1, 2})
	v, err := storage.DecodeModule(Type, p)
	if err != nil {
		t.Fatal(err)
	}
	d := v.(*Digest)
	if d.Size() != 3 || d.Min() != 1 || d.Max() != 3 {
		t.Fatalf("decoded %+v", d.Info())
	}
	if !bytes.Equal(p, encode(t, d)) {
		t.Fatal("re-encoding differs")
	}
}

// ones returns n weights of 1.
func ones(n int) []uint64 {
	w := make([]uint64, n)
	for i := range w {
		w[i] = 1
	}
	return w
}

func TestDecodeRejects(t *testing.T) {
	good := version1(100, 1, 3, 1, 3, 0, 2, 0, []float64{1, 2.5}, []uint64{1, 2})
	cases := map[string][]byte{
		"empty":               {},
		"version":             append([]byte{2}, good[1:]...),
		"short header":        good[:40],
		"truncated":           good[:len(good)-1],
		"trailing":            append(bytes.Clone(good), 0),
		"compression 0":       version1(0, 0, 0, 0, 0, 0, 0, 0, nil, nil),
		"compression huge":    version1(1<<62, 0, 0, 0, 0, 0, 0, 0, nil, nil),
		"too many nodes":      version1(1, 0, 0, 0, 17, 0, 17, 0, make([]float64, 17), ones(17)),
		"node count forged":   version1(100, 0, 0, 0, 1, 0, math.MaxUint32, 0, nil, nil),
		"node count wraps":    version1(100, 0, 0, 0, 1, 1, math.MaxUint32, 2, []float64{1}, []uint64{1}),
		"zero weight":         version1(100, 1, 1, 1, 1, 0, 1, 0, []float64{1}, []uint64{0}),
		"negative weight":     version1(100, 1, 1, 1, 1, 0, 1, 0, []float64{1}, []uint64{1 << 63}),
		"merged, no weight":   version1(100, 1, 1, 1, 0, 0, 1, 0, []float64{1}, []uint64{1}),
		"weight, no merged":   version1(100, 1, 1, 1, 5, 0, 0, 0, nil, nil),
		"unmerged, no weight": version1(100, 1, 1, 1, 0, 0, 0, 1, []float64{1}, []uint64{1}),
		"weight overflow":     version1(100, 1, 1, 1, math.MaxInt64, 1, 1, 1, []float64{1, 2}, []uint64{1, 1}),
		"negative count":      version1(100, 1, 1, 1<<63, 1, 0, 1, 0, []float64{1}, []uint64{1}),
	}
	for name, p := range cases {
		if _, err := storage.DecodeModule(Type, p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestDecodeForgedLength: a huge declared length with a short stream must not
// allocate what it declares.
func TestDecodeForgedLength(t *testing.T) {
	c := MaxCompression()
	n := uint32(6*c + 10)
	p := version1(uint64(c), 0, 1, 1, uint64(n), 0, n, 0, nil, nil)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := Type.Decode(bytes.NewReader(p), int64(len(p))+16*int64(n))
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("accepted a truncated stream")
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 4<<20 {
		t.Errorf("decoding a truncated stream allocated %d bytes", got)
	}
}

// TestDecodeMutated mutates valid encodings; whatever decodes must be usable.
func TestDecodeMutated(t *testing.T) {
	base := encode(t, randomDigest(t, 10, 500))
	r := rand.New(rand.NewPCG(3, 4))
	for range 3000 {
		p := bytes.Clone(base)
		for range 1 + r.IntN(8) {
			p[r.IntN(len(p))] ^= byte(1 + r.IntN(255))
		}
		v, err := storage.DecodeModule(Type, p)
		if err != nil {
			continue
		}
		d := v.(*Digest)
		_ = d.Add(1)
		d.Quantiles([]float64{0, 0.3, 0.9, 1})
		d.CDFs([]float64{-1e9, 0, 1e9})
		d.Ranks([]float64{0}, true)
		d.ByRanks([]int64{1, 100}, false)
		d.TrimmedMean(0.1, 0.9)
		_ = build(t, 10, 1, 2).Merge(d)
		for i := range 100 {
			_ = d.Add(float64(i))
		}
	}
}

func TestCloneShares(t *testing.T) {
	d := build(t, 100, 1, 2, 3)
	c := d.CloneModule().(*Digest)
	before := encode(t, c)
	for i := range 2000 {
		if err := d.Add(float64(i)); err != nil {
			t.Fatal(err)
		}
	}
	d.Quantiles([]float64{0.5})
	if !bytes.Equal(before, encode(t, c)) {
		t.Fatal("clone changed with the original")
	}
	// Cloning does not compress the original.
	e := build(t, 100, 1, 2, 3)
	e.CloneModule()
	if e.Info().UnmergedNodes != 3 {
		t.Errorf("info = %+v", e.Info())
	}
}

// TestConcurrentReaders: read commands share the shard read lock, yet reading
// compresses. Run with -race.
func TestConcurrentReaders(t *testing.T) {
	d := randomDigest(t, 100, 500)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch i % 4 {
			case 0:
				d.Quantiles([]float64{0.5})
				d.Info()
			case 1:
				d.Info()
				d.CDFs([]float64{0})
				d.Ranks([]float64{0}, false)
				d.ByRanks([]int64{3}, true)
			case 2:
				n := d.EncodedSize()
				if got := int64(len(encode(t, d))); got != n {
					t.Errorf("size %d, wrote %d", n, got)
				}
			default:
				d.CloneModule()
				d.Min()
				d.Max()
				d.Size()
				d.TrimmedMean(0.1, 0.9)
			}
		}()
	}
	wg.Wait()
}

func BenchmarkCloneModule(b *testing.B) {
	for _, bc := range []struct {
		name        string
		compression int64
		n           int
	}{{"compression100", 100, 600}, {"compression1000", 1000, 6000}, {"compression100000", 100000, 600000}} {
		d := randomDigest(b, bc.compression, bc.n)
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				d.CloneModule()
			}
		})
	}
}

func BenchmarkAdd(b *testing.B) {
	d := build(b, 100)
	r := rand.New(rand.NewPCG(1, 2))
	b.ReportAllocs()
	for b.Loop() {
		if err := d.Add(r.Float64()); err != nil {
			b.Fatal(err)
		}
	}
}
