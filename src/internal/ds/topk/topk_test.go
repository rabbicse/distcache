// Unit tests of Top-K: goldens from RedisBloom's test suite, determinism,
// memory accounting and the encoding.

package topk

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
	"strings"
	"testing"
	"testing/iotest"

	"github.com/rabbicse/distcache/src/internal/storage/moduletest"
)

// mustNew returns a sketch with the given parameters.
func mustNew(t testing.TB, k, width, depth uint32, decay float64) *TopK {
	t.Helper()
	s, err := New(k, width, depth, decay)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// add adds each space-separated item once and returns what was expelled,
// "-" for nothing.
func add(s *TopK, items string) string {
	var out []string
	for _, it := range strings.Fields(items) {
		out = append(out, incr(s, it, 1))
	}
	return strings.Join(out, " ")
}

// incr increments item and returns what was expelled, "-" for nothing.
func incr(s *TopK, item string, by uint32) string {
	if x, ok := s.Add([]byte(item), by); ok {
		return x
	}
	return "-"
}

// list renders List as "item=count ...".
func list(s *TopK) string {
	var out []string
	for _, e := range s.List() {
		out = append(out, e.Item+"="+strconv.Itoa(int(e.Count)))
	}
	return strings.Join(out, " ")
}

// counts renders the counts of the space-separated items.
func counts(s *TopK, items string) []uint32 {
	var out []uint32
	for _, it := range strings.Fields(items) {
		out = append(out, s.Count([]byte(it)))
	}
	return out
}

// TestIncrByGolden is RedisBloom's test_incrby. Its decay of 1 makes every
// collision decrement, so the result depends only on the hashes and the heap.
func TestIncrByGolden(t *testing.T) {
	s := mustNew(t, 3, 10, 3, 1)
	got := []string{incr(s, "bar", 3), incr(s, "baz", 6), incr(s, "42", 2), incr(s, "42", 8), incr(s, "xyzzy", 4)}
	if want := []string{"-", "-", "-", "-", "bar"}; !slices.Equal(got, want) {
		t.Fatalf("expelled %v, want %v", got, want)
	}
	if got, want := counts(s, "bar baz 42 xyzzy 4"), []uint32{3, 6, 10, 4, 0}; !slices.Equal(got, want) {
		t.Fatalf("counts %v, want %v", got, want)
	}
}

// TestListGoldens are RedisBloom's test_list_info, test_list_with_count and
// test_no_init_params.
func TestListGoldens(t *testing.T) {
	s := mustNew(t, 2, 50, 5, 0.9)
	add(s, "foo bar baz 42 foo bar baz")
	add(s, "foo baz 42 foo baz")
	add(s, "foo bar baz foo baz")
	names := func() []string {
		var n []string
		for _, e := range s.List() {
			n = append(n, e.Item)
		}
		return n
	}
	if got := names(); !slices.Equal(got, []string{"foo", "baz"}) {
		t.Fatalf("list %v", got)
	}
	if got := add(s, "bar bar bar bar bar"); got != "- - foo - -" {
		t.Fatalf("expelled %q", got)
	}
	if got := names(); !slices.Equal(got, []string{"bar", "baz"}) {
		t.Fatalf("list %v", got)
	}

	s = mustNew(t, 3, DefaultWidth, DefaultDepth, DefaultDecay)
	add(s, "foo bar baz 42 foo bar baz")
	add(s, "foo baz 42 foo")
	add(s, "foo bar baz foo")
	if got := list(s); got != "foo=6 baz=4 bar=3" {
		t.Fatalf("list %q", got)
	}
}

// TestEmptyItem is RedisBloom's test_empty_string: the empty string is an
// item like any other and differs from an empty heap slot.
func TestEmptyItem(t *testing.T) {
	s := mustNew(t, 3, DefaultWidth, DefaultDepth, DefaultDecay)
	add2 := func(items ...string) {
		for _, it := range items {
			s.Add([]byte(it), 1)
		}
	}
	add2("")
	if list(s) != "=1" || !s.Query(nil) || s.Count(nil) != 1 {
		t.Fatal(list(s))
	}
	incr(s, "", 100)
	if got := list(s); got != "=101" {
		t.Fatal(got)
	}
	add2("foo", "bar", "baz")
	add2("foo", "bar", "baz", "")
	add2("foo", "bar", "")
	add2("foo", "")
	if got := list(s); got != "=104 foo=4 bar=3" {
		t.Fatal(got)
	}
	incr(s, "foo", 500)
	incr(s, "bar", 500)
	incr(s, "baz", 500)
	if got := list(s); got != "foo=504 bar=503 baz=502" {
		t.Fatal(got)
	}
}

// TestZeroIncrement checks an increment of 0 takes a free slot with count 0,
// which List then leaves out.
func TestZeroIncrement(t *testing.T) {
	s := mustNew(t, 2, 8, 2, 0.9)
	if got := incr(s, "z", 0); got != "-" {
		t.Fatal(got)
	}
	if !s.Query([]byte("z")) || len(s.List()) != 0 {
		t.Fatal("z should be in the heap but not listed")
	}
}

// TestHeavyHittersSurvive checks decay lets frequent items stay, as
// RedisBloom's test_time does.
func TestHeavyHittersSurvive(t *testing.T) {
	s := mustNew(t, 100, 1000, 5, 0.9)
	one := func(i int) { s.Add([]byte(strconv.Itoa(i)), 1) }
	for range 10 {
		for i := range 50 {
			one(i * 100)
		}
	}
	for range 5 {
		for i := range 5000 {
			one(i)
		}
	}
	for range 5 {
		for i := range 100 {
			one(i * 50)
		}
	}
	l := s.List()
	n := 0
	for _, e := range l {
		if v, _ := strconv.Atoi(e.Item); v%100 == 0 {
			n++
		}
	}
	if len(l) != 100 || n <= 45 {
		t.Fatalf("%d listed, %d multiples of 100", len(l), n)
	}
}

// workload applies n random increments to s, enough collisions to exercise
// decay.
func workload(s *TopK, n int, seed uint64) {
	r := rand.New(rand.NewPCG(seed, 9))
	for range n {
		s.Add([]byte("item"+strconv.Itoa(r.IntN(60))), uint32(r.IntN(8)))
	}
}

// encoded returns s's encoding.
func encoded(t testing.TB, s *TopK) []byte {
	t.Helper()
	var w bytes.Buffer
	if err := s.WriteEncoded(&w); err != nil {
		t.Fatal(err)
	}
	return w.Bytes()
}

// TestDeterministic checks equal histories give equal sketches, decay
// included, also when one is saved and loaded half way. A replica and an AOF
// replay rely on it.
func TestDeterministic(t *testing.T) {
	a, b := mustNew(t, 5, 8, 3, 0.9), mustNew(t, 5, 8, 3, 0.9)
	workload(a, 500, 1)
	workload(b, 500, 1)
	p := encoded(t, b)
	b, err := DecodeFrom(bytes.NewReader(p), int64(len(p)))
	if err != nil {
		t.Fatal(err)
	}
	workload(a, 500, 2)
	workload(b, 500, 2)
	if !bytes.Equal(encoded(t, a), encoded(t, b)) {
		t.Fatal("the same history gave different sketches")
	}
}

// slowSize recomputes, from the heap, the number of items and their total
// length.
func slowSize(s *TopK) (items, itemBytes int) {
	for _, h := range s.heap {
		if h.ref != 0 {
			items++
			itemBytes += len(s.names[h.ref-1])
		}
	}
	return items, itemBytes
}

// TestCountersMatchHeap checks the running totals behind the O(1) MemUsage
// and EncodedSize after many insertions and expulsions.
func TestCountersMatchHeap(t *testing.T) {
	s := mustNew(t, 7, 16, 3, 0.9)
	r := rand.New(rand.NewPCG(3, 4))
	for i := range 3000 {
		item := strings.Repeat("x", r.IntN(40)) + strconv.Itoa(r.IntN(50))
		s.Add([]byte(item), uint32(r.IntN(20)))
		if i%100 == 0 {
			n, b := slowSize(s)
			if n != len(s.names) || b != s.itemBytes {
				t.Fatalf("step %d: counters %d/%d, heap %d/%d", i, len(s.names), s.itemBytes, n, b)
			}
			if int64(len(encoded(t, s))) != s.EncodedSize() {
				t.Fatalf("step %d: EncodedSize wrong", i)
			}
		}
	}
}

// TestNewBounds checks sketches over the memory cap are refused.
func TestNewBounds(t *testing.T) {
	for _, v := range [][3]uint32{
		{3, 2000000000, 200000000}, {math.MaxUint32, 1, 1}, {1, math.MaxUint32, math.MaxUint32},
		{0, 1, 1}, {1, 0, 1}, {1, 1, 0},
	} {
		if _, err := New(v[0], v[1], v[2], 0.9); !errors.Is(err, ErrNoMemory) {
			t.Errorf("New(%v): %v", v, err)
		}
	}
}

// TestEncodingIsCanonical runs the shared encoding checks on sketches of
// several shapes.
func TestEncodingIsCanonical(t *testing.T) {
	moduletest.CheckEncoding(t, mustNew(t, 1, 1, 1, 1))
	small := mustNew(t, 20, 8, 7, 0.9)
	add(small, "a b c a b a")
	small.Add(nil, 4)
	moduletest.CheckEncoding(t, small)
	large := mustNew(t, 500, 20000, 3, 0.5)
	workload(large, 3000, 1)
	large.Add(bytes.Repeat([]byte{0, 1}, 100000), 1000)
	moduletest.CheckEncoding(t, large)
}

// header returns a version 1 header.
func header(k, width, depth uint32, decay float64, rng uint64) []byte {
	le := binary.LittleEndian
	p := le.AppendUint32([]byte{1}, k)
	p = le.AppendUint32(p, width)
	p = le.AppendUint32(p, depth)
	p = le.AppendUint64(p, math.Float64bits(decay))
	return le.AppendUint64(p, rng)
}

// TestFormatVersion1 builds the version 1 form by hand: the header, the
// buckets as fingerprint and count, then the k heap slots, each a 0 byte or
// a 1 byte, count, length and item.
func TestFormatVersion1(t *testing.T) {
	le := binary.LittleEndian
	p := header(2, 2, 1, 0.5, 42)
	for _, v := range []uint32{11, 3, 0, 0} {
		p = le.AppendUint32(p, v)
	}
	p = append(p, 0, 1)
	p = le.AppendUint32(p, 3)
	p = le.AppendUint32(p, 2)
	p = append(p, "hi"...)
	s, err := DecodeFrom(iotest.OneByteReader(bytes.NewReader(p)), int64(len(p)))
	if err != nil {
		t.Fatal(err)
	}
	if s.K() != 2 || s.Width() != 2 || s.Depth() != 1 || s.Decay() != 0.5 || !s.Query([]byte("hi")) || list(s) != "hi=3" {
		t.Fatalf("%+v", s)
	}
	if !bytes.Equal(encoded(t, s), p) || s.EncodedSize() != int64(len(p)) {
		t.Fatal("round trip differs")
	}
}

// TestDecodeRejectsCorrupt checks truncated, padded and lying input.
func TestDecodeRejectsCorrupt(t *testing.T) {
	s := mustNew(t, 3, 4, 2, 0.9)
	add(s, "a bb ccc")
	good := encoded(t, s)
	bad := [][]byte{
		nil, {1}, good[:len(good)-1], append(slices.Clone(good), 0),
		append([]byte{2}, good[1:]...),
		header(0, 1, 1, 0.9, 0), header(1, 0, 1, 0.9, 0), header(1, 1, 0, 0.9, 0),
		append(header(1, 1, 1, 0, 0), make([]byte, 9)...),
		append(header(1, 1, 1, 1.5, 0), make([]byte, 9)...),
		append(header(1, 1, 1, math.NaN(), 0), make([]byte, 9)...),
		header(math.MaxUint32, math.MaxUint32, math.MaxUint32, 0.9, 0),
		append(header(1, 1, 1, 0.9, 0), 0, 0, 0, 0, 0, 0, 0, 0, 7),                                 // bad slot marker
		append(header(1, 1, 1, 0.9, 0), 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 0, 0, 0, 255, 255, 255, 255), // item longer than the payload
	}
	for i, p := range bad {
		if _, err := DecodeFrom(bytes.NewReader(p), int64(len(p))); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
	for n := range len(good) {
		if _, err := DecodeFrom(bytes.NewReader(good[:n]), int64(n)); err == nil {
			t.Errorf("prefix of %d bytes accepted", n)
		}
	}
}

// allocated returns the bytes allocated so far by the process.
func allocated() uint64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.TotalAlloc
}

// TestDecodeForgedLength checks streams that declare huge arrays or items
// but hold almost nothing allocate little.
func TestDecodeForgedLength(t *testing.T) {
	item := append(header(1, 1, 1, 0.9, 0), 0, 0, 0, 0, 0, 0, 0, 0, 1)
	item = binary.LittleEndian.AppendUint32(item, 1)
	item = binary.LittleEndian.AppendUint32(item, 1<<30)
	for name, v := range map[string]struct {
		p []byte
		n int64
	}{
		"buckets": {header(1, 1<<25, 1, 0.9, 0), 29 + 8<<25 + 1},
		"slots":   {append(header(1<<26, 1, 1, 0.9, 0), make([]byte, 8)...), 29 + 8 + 1<<26},
		"item":    {item, int64(len(item)) + 1<<30},
	} {
		before := allocated()
		r := io.MultiReader(bytes.NewReader(v.p), bytes.NewReader(make([]byte, 100)))
		if _, err := DecodeFrom(r, v.n); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if got := allocated() - before; got > 16<<20 {
			t.Errorf("%s: allocated %d bytes for a short stream", name, got)
		}
	}
}

// TestCapAppliesToDecode lowers the cap and checks the same bound holds for
// New and DecodeFrom.
func TestCapAppliesToDecode(t *testing.T) {
	old := MaxBytes
	t.Cleanup(func() { MaxBytes = old })
	big := encoded(t, mustNew(t, 4, 100, 2, 0.9))
	at := mustNew(t, 4, 100, 1, 0.9)
	MaxBytes = 100*bucketBytes + 4*slotBytes
	mustNew(t, 4, 100, 1, 0.9)
	if _, err := New(5, 100, 1, 0.9); err == nil {
		t.Fatal("New passed the cap")
	}
	add(at, "a b c d e")
	p := encoded(t, at)
	if _, err := DecodeFrom(bytes.NewReader(p), int64(len(p))); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeFrom(bytes.NewReader(big), int64(len(big))); err == nil {
		t.Fatal("a sketch over the cap decoded")
	}
}

// TestCloneSharesNothing checks a clone is independent.
func TestCloneSharesNothing(t *testing.T) {
	s := mustNew(t, 5, 8, 3, 0.9)
	workload(s, 200, 1)
	c := s.CloneModule().(*TopK)
	want := encoded(t, c)
	workload(s, 500, 2)
	if !bytes.Equal(encoded(t, c), want) {
		t.Fatal("clone changed")
	}
}

// FuzzDecode checks the decoder never panics and that what it accepts is
// usable and re-encodes to the input.
func FuzzDecode(f *testing.F) {
	s := mustNew(f, 3, 4, 2, 0.9)
	add(s, "a bb ccc")
	f.Add(encoded(f, s))
	f.Add(header(1<<30, 1<<30, 1<<30, 0.9, 0))
	f.Fuzz(func(t *testing.T, p []byte) {
		s, err := DecodeFrom(bytes.NewReader(p), int64(len(p)))
		if err != nil {
			return
		}
		if !bytes.Equal(encoded(t, s), p) {
			t.Fatal("re-encoding differs")
		}
		if int(s.Depth()) < 1000 {
			s.Add([]byte("a"), 3)
			s.Count([]byte("a"))
			s.List()
		}
	})
}

// BenchmarkCloneModule measures the copy a snapshot makes of a large sketch:
// 64 MiB of buckets and 10000 listed items.
func BenchmarkCloneModule(b *testing.B) {
	s := mustNew(b, 10000, 1<<20, 8, 0.9)
	for i := range 10000 {
		s.Add([]byte("item"+strconv.Itoa(i)), 5)
	}
	b.SetBytes(s.MemUsage())
	for b.Loop() {
		s.CloneModule()
	}
}
