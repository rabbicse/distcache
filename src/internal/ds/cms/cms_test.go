// Unit tests of the Count-min sketch: goldens from RedisBloom's test suite,
// merge rules, and the encoding.

package cms

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"testing/iotest"

	"github.com/rabbicse/distcache/src/internal/storage/moduletest"
)

// mustNew returns a sketch of the given dimensions.
func mustNew(t testing.TB, width, depth uint64) *Sketch {
	t.Helper()
	s, err := New(width, depth)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// fill increments n random items of s.
func fill(s *Sketch, n int) {
	r := rand.New(rand.NewPCG(1, 2))
	for range n {
		s.IncrBy([]byte("item"+strconv.Itoa(r.IntN(1000))), uint64(r.IntN(100)))
	}
}

// TestOverflowGolden is RedisBloom's test_overflow: in a 5x2 sketch the
// estimates depend on which items collide, so it pins the hash and the row
// layout, and counters saturate at 2^32-1.
func TestOverflowGolden(t *testing.T) {
	const large = 1<<31 - 1
	s := mustNew(t, 5, 2)
	items := []string{"a", "b", "c", "d"}
	by := []uint64{large, 10, 7, 5}
	incr := func() (got []uint32) {
		for i, it := range items {
			got = append(got, s.IncrBy([]byte(it), by[i]))
		}
		return got
	}
	query := func() (got []uint32) {
		for _, it := range items {
			got = append(got, s.Query([]byte(it)))
		}
		return got
	}
	check := func(what string, got, want []uint32) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", what, got, want)
		}
	}
	check("incr 1", incr(), []uint32{large, 10, 17, 5})
	check("query 1", query(), []uint32{large, 17, 17, 5})
	check("incr 2", incr(), []uint32{2 * large, 27, 34, 10})
	check("query 2", query(), []uint32{2 * large, 34, 34, 10})
	check("incr 3", incr(), []uint32{math.MaxUint32, 44, 51, 15})
	check("query 3", query(), []uint32{math.MaxUint32, 51, 51, 15})
}

// TestIncrBySaturates covers increments larger than a counter.
func TestIncrBySaturates(t *testing.T) {
	s := mustNew(t, 10, 3)
	if got := s.IncrBy([]byte("x"), 1<<32+5); got != math.MaxUint32 {
		t.Fatalf("got %d", got)
	}
	if got := s.IncrBy([]byte("x"), 1); got != math.MaxUint32 {
		t.Fatalf("got %d", got)
	}
	if s.Count() != 1<<32+6 {
		t.Fatalf("count %d", s.Count())
	}
}

// TestDimFromProb checks CMS.INITBYPROB's dimensions, including the cases
// that come out invalid (0).
func TestDimFromProb(t *testing.T) {
	for _, v := range []struct {
		e, p         float64
		width, depth int64
	}{
		{0.001, 0.01, 2000, 7},
		{0.1, 0.1, 20, 4},
		{0.01, 0.001, 200, 10},
		{0.5, 0.5, 4, 1},
		{0.9, 0.9999999999999999, 3, 0}, // the probability rounds to 1 as a float
		{1e-19, 0.5, 0, 1},              // the width does not fit an int64
		{1e-300, 0.5, 0, 1},
		{0.5, 1e-60, 4, 0}, // the probability rounds to 0 as a float
	} {
		w, d := DimFromProb(v.e, v.p)
		if w != v.width || d != v.depth {
			t.Errorf("DimFromProb(%g, %g) = %d, %d; want %d, %d", v.e, v.p, w, d, v.width, v.depth)
		}
	}
}

// TestNewBounds checks the memory cap and the overflow of width*depth.
func TestNewBounds(t *testing.T) {
	for _, v := range [][2]uint64{{0, 1}, {1, 0}, {1e9, 1e9}, {1 << 62, 1 << 62}, {MaxBytes/4 + 1, 1}, {1, MaxBytes/4 + 1}} {
		if _, err := New(v[0], v[1]); !errors.Is(err, ErrNoMemory) {
			t.Errorf("New(%d, %d): %v", v[0], v[1], err)
		}
	}
}

// TestMerge covers weights, the destination being a source, and that an
// overflowing merge changes nothing.
func TestMerge(t *testing.T) {
	a, b, d := mustNew(t, 100, 4), mustNew(t, 100, 4), mustNew(t, 100, 4)
	a.IncrBy([]byte("x"), 21)
	b.IncrBy([]byte("x"), 21)
	b.IncrBy([]byte("y"), 3)
	d.IncrBy([]byte("stale"), 9)
	if err := d.Merge([]*Sketch{a, b}, []int64{1, 1}); err != nil {
		t.Fatal(err)
	}
	if d.Query([]byte("x")) != 42 || d.Query([]byte("y")) != 3 || d.Query([]byte("stale")) != 0 || d.Count() != 45 {
		t.Fatal(d.Query([]byte("x")), d.Query([]byte("y")), d.Count())
	}
	if err := d.Merge([]*Sketch{d, b}, []int64{1, -1}); err != nil {
		t.Fatal(err)
	}
	if d.Query([]byte("x")) != 21 || d.Count() != 21 {
		t.Fatal(d.Query([]byte("x")), d.Count())
	}
	before := d.Clone()
	for _, w := range [][]int64{{1, -2}, {-1, 0}, {math.MaxInt64, 0}, {1 << 40, 0}, {math.MinInt64, math.MinInt64}} {
		if err := d.Merge([]*Sketch{d, b}, w); !errors.Is(err, ErrOverflow) {
			t.Errorf("weights %v: %v", w, err)
		}
	}
	if !slices.Equal(d.cells, before.cells) || d.count != before.count {
		t.Fatal("a refused merge changed the sketch")
	}
}

// TestMergeLargeWeights is the success case of RedisBloom's
// test_merge_overflow_large_weight.
func TestMergeLargeWeights(t *testing.T) {
	a, b := mustNew(t, 2, 2), mustNew(t, 2, 2)
	a.IncrBy([]byte("foo"), 4)
	b.IncrBy([]byte("foo"), 4)
	if err := a.Merge([]*Sketch{a, b}, []int64{-922337203685477500, 922337203685477502}); err != nil {
		t.Fatal(err)
	}
	if a.Query([]byte("foo")) != 8 || a.Count() != 8 {
		t.Fatal(a.Query([]byte("foo")), a.Count())
	}
}

// TestMergeCountOverflow checks the total count is validated too: a negative
// or overflowing total refuses.
func TestMergeCountOverflow(t *testing.T) {
	a, d := mustNew(t, 4, 1), mustNew(t, 4, 1)
	a.count = math.MaxUint64
	if err := d.Merge([]*Sketch{a}, []int64{1}); !errors.Is(err, ErrOverflow) {
		t.Fatal(err)
	}
	a.count = math.MaxInt64
	if err := d.Merge([]*Sketch{a, a}, []int64{1, 1}); !errors.Is(err, ErrOverflow) {
		t.Fatal(err)
	}
	if err := d.Merge([]*Sketch{a, a}, []int64{1, -1}); err != nil || d.Count() != 0 {
		t.Fatal(err, d.Count())
	}
}

// TestEncodingIsCanonical runs the shared encoding checks on sketches of
// several shapes, one larger than the encoder's write buffer.
func TestEncodingIsCanonical(t *testing.T) {
	moduletest.CheckEncoding(t, mustNew(t, 1, 1))
	small := mustNew(t, 20, 5)
	fill(small, 50)
	moduletest.CheckEncoding(t, small)
	large := mustNew(t, 70000, 3)
	fill(large, 2000)
	moduletest.CheckEncoding(t, large)
}

// header returns a version 1 header declaring the given dimensions.
func header(width, depth uint64) []byte {
	le := binary.LittleEndian
	p := le.AppendUint64([]byte{1}, width)
	p = le.AppendUint64(p, depth)
	return le.AppendUint64(p, 0)
}

// encoded returns s's encoding.
func encoded(t testing.TB, s *Sketch) []byte {
	t.Helper()
	var w bytes.Buffer
	if err := s.WriteEncoded(&w); err != nil {
		t.Fatal(err)
	}
	return w.Bytes()
}

// TestFormatVersion1 builds the version 1 form by hand: version, width,
// depth, count, then the counters, little-endian.
func TestFormatVersion1(t *testing.T) {
	le := binary.LittleEndian
	p := header(3, 2)
	le.PutUint64(p[17:], 77)
	for i := range 6 {
		p = le.AppendUint32(p, uint32(i*1000))
	}
	s, err := DecodeFrom(iotest.OneByteReader(bytes.NewReader(p)), int64(len(p)))
	if err != nil {
		t.Fatal(err)
	}
	if s.Width() != 3 || s.Depth() != 2 || s.Count() != 77 || !slices.Equal(s.cells, []uint32{0, 1000, 2000, 3000, 4000, 5000}) {
		t.Fatalf("%+v", s)
	}
	if !bytes.Equal(encoded(t, s), p) || s.EncodedSize() != int64(len(p)) {
		t.Fatal("round trip differs")
	}
}

// TestDecodeRejectsCorrupt checks truncated, padded and lying input.
func TestDecodeRejectsCorrupt(t *testing.T) {
	good := encoded(t, mustNew(t, 8, 3))
	bad := [][]byte{
		nil, {1}, good[:len(good)-1], append(slices.Clone(good), 0),
		append([]byte{2}, good[1:]...),
		header(0, 1), header(1, 0), header(1<<62, 4), header(1<<30, 1<<30),
		append(header(5, 5), 0, 0, 0, 0),
	}
	for i, p := range bad {
		if _, err := DecodeFrom(bytes.NewReader(p), int64(len(p))); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}

// allocated returns the bytes allocated so far by the process.
func allocated() uint64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.TotalAlloc
}

// TestDecodeForgedLength checks a stream that declares a huge sketch but
// holds almost nothing allocates little.
func TestDecodeForgedLength(t *testing.T) {
	const cells = 1 << 28
	p := header(cells, 1)
	n := int64(len(p)) + 4*cells
	before := allocated()
	if _, err := DecodeFrom(io.MultiReader(bytes.NewReader(p), bytes.NewReader(make([]byte, 100))), n); err == nil {
		t.Fatal("accepted")
	}
	if got := allocated() - before; got > 16<<20 {
		t.Fatalf("allocated %d bytes for a short stream", got)
	}
}

// TestDecodeLargeStream decodes a sketch larger than the decoder's growth
// step from a reader that does not report its length.
func TestDecodeLargeStream(t *testing.T) {
	s := mustNew(t, 700000, 1)
	fill(s, 5000)
	p := encoded(t, s)
	g, err := DecodeFrom(iotest.HalfReader(bytes.NewReader(p)), int64(len(p)))
	if err != nil || !slices.Equal(g.cells, s.cells) || cap(g.cells) != len(g.cells) {
		t.Fatal("large stream not read back", err)
	}
}

// TestCapAppliesToDecode lowers the cap and checks the largest sketch New
// builds still decodes and a larger one does not.
func TestCapAppliesToDecode(t *testing.T) {
	old := MaxBytes
	t.Cleanup(func() { MaxBytes = old })
	big := encoded(t, mustNew(t, 101, 1))
	MaxBytes = 400
	at := encoded(t, mustNew(t, 50, 2))
	if _, err := DecodeFrom(bytes.NewReader(at), int64(len(at))); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeFrom(bytes.NewReader(big), int64(len(big))); err == nil {
		t.Fatal("a sketch over the cap decoded")
	}
}

// TestCloneSharesNothing checks a clone is independent.
func TestCloneSharesNothing(t *testing.T) {
	s := mustNew(t, 20, 5)
	fill(s, 20)
	c := s.CloneModule().(*Sketch)
	want := encoded(t, c)
	fill(s, 100)
	if !bytes.Equal(encoded(t, c), want) {
		t.Fatal("clone changed")
	}
}

// FuzzDecode checks the decoder never panics and that what it accepts
// re-encodes to the input.
func FuzzDecode(f *testing.F) {
	s := mustNew(f, 4, 2)
	fill(s, 5)
	f.Add(encoded(f, s))
	f.Add(header(1<<40, 1<<40))
	f.Fuzz(func(t *testing.T, p []byte) {
		s, err := DecodeFrom(bytes.NewReader(p), int64(len(p)))
		if err != nil {
			return
		}
		s.Query([]byte("a"))
		if !bytes.Equal(encoded(t, s), p) {
			t.Fatal("re-encoding differs")
		}
	})
}

// BenchmarkCloneModule measures the copy a snapshot makes of a 64 MiB sketch.
func BenchmarkCloneModule(b *testing.B) {
	s := mustNew(b, 1<<21, 8)
	b.SetBytes(s.MemUsage())
	for b.Loop() {
		s.CloneModule()
	}
}
