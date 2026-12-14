package bloom

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"strconv"
	"testing"
)

// cmdOpts are the options RedisBloom's commands create filters with.
const cmdOpts = OptNoRound | OptForce64

func mustNew(t *testing.T, capacity uint64, errRate float64, options, growth uint32) *Filter {
	t.Helper()
	f, err := New(capacity, errRate, options, growth)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func addN(t *testing.T, f *Filter, n int) {
	t.Helper()
	for i := range n {
		if _, err := f.Add([]byte(strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
}

// The expected BF.DEBUG lines below come from RedisBloom's own test suite
// (tests/flow/test_overall.py, v8.4.0 tag), run against Redis. Matching them
// bit for bit means the hashing, sizing and scaling are RedisBloom's.
func TestDebugMatchesRedisBloom(t *testing.T) {
	f := mustNew(t, 10, 0.01, cmdOpts, 2)
	addN(t, f, 100)
	want := []string{"size:99",
		"bytes:16 bits:128 hashes:8 hashwidth:64 capacity:10 size:10 ratio:0.005",
		"bytes:32 bits:256 hashes:9 hashwidth:64 capacity:20 size:20 ratio:0.0025",
		"bytes:72 bits:576 hashes:10 hashwidth:64 capacity:40 size:40 ratio:0.00125",
		"bytes:160 bits:1280 hashes:11 hashwidth:64 capacity:80 size:29 ratio:0.000625"}
	if got := f.DebugLines(); !slices.Equal(got, want) {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}

	f = mustNew(t, 100, 0.001, cmdOpts, 2)
	addN(t, f, 4000)
	want = []string{"size:3997",
		"bytes:200 bits:1600 hashes:11 hashwidth:64 capacity:100 size:100 ratio:0.0005",
		"bytes:432 bits:3456 hashes:12 hashwidth:64 capacity:200 size:200 ratio:0.00025",
		"bytes:936 bits:7488 hashes:13 hashwidth:64 capacity:400 size:400 ratio:0.000125",
		"bytes:2016 bits:16128 hashes:14 hashwidth:64 capacity:800 size:800 ratio:6.25e-05",
		"bytes:4320 bits:34560 hashes:15 hashwidth:64 capacity:1600 size:1600 ratio:3.125e-05",
		"bytes:9216 bits:73728 hashes:16 hashwidth:64 capacity:3200 size:897 ratio:1.5625e-05"}
	if got := f.DebugLines(); !slices.Equal(got, want) {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestExpansionMatchesRedisBloom(t *testing.T) {
	for growth, links := range map[uint32]int{1: 23, 2: 5, 4: 4} {
		f := mustNew(t, 4, 0.01, cmdOpts, growth)
		addN(t, f, 100)
		for i := range 100 {
			if !f.Exists([]byte(strconv.Itoa(i))) {
				t.Fatalf("growth %d: item %d missing", growth, i)
			}
		}
		if f.NumFilters() != links {
			t.Errorf("growth %d: %d filters, want %d", growth, f.NumFilters(), links)
		}
	}
}

func TestInsertSizingMatchesRedisBloom(t *testing.T) {
	f := mustNew(t, 50000, 0.001, cmdOpts, 2)
	if added, _ := f.Add([]byte("foo")); !added {
		t.Fatal("first add not new")
	}
	want := []string{"size:1", "bytes:98880 bits:791040 hashes:11 hashwidth:64 capacity:50000 size:1 ratio:0.0005"}
	if got := f.DebugLines(); !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	var got []bool
	for _, it := range []string{"foo", "bar", "baz"} {
		a, _ := f.Add([]byte(it))
		got = append(got, a)
	}
	if !slices.Equal(got, []bool{false, true, true}) {
		t.Fatalf("adds = %v", got)
	}
}

func TestMemUsageMatchesRedisBloom(t *testing.T) {
	cases := []struct {
		capacity uint64
		errRate  float64
		options  uint32
		want     int64
	}{
		{100, 0.01, cmdOpts, 240},              // BF.ADD defaults
		{100, 0.001, cmdOpts, 296},             // BF.RESERVE bf 0.001 100
		{3, 0.01, cmdOpts | OptNoScaling, 104}, // NONSCALING capacity 3
	}
	for _, c := range cases {
		f := mustNew(t, c.capacity, c.errRate, c.options, 2)
		if got := f.MemUsage(); got != c.want {
			t.Errorf("New(%d, %g): MemUsage = %d, want %d", c.capacity, c.errRate, got, c.want)
		}
	}
	// RedisBloom's test_issue178: 300M items at 1e-6 is 1132420232 bytes.
	l, err := sizeLink(300_000_000, 0.000001*tightening, cmdOpts)
	if err != nil || chainStructSize+linkStructSize+int64(l.bytes) != 1132420232 {
		t.Fatalf("issue178 sizing: %d bytes, err %v", l.bytes, err)
	}
}

func TestFalsePositiveRate(t *testing.T) {
	for _, rate := range []float64{0.1, 0.01, 0.001, 0.0001} {
		f := mustNew(t, 1024, rate, cmdOpts, 2)
		addN(t, f, 1024)
		fp := 0
		for i := 1024; i < 1024*11; i++ {
			if f.Exists([]byte(strconv.Itoa(i))) {
				fp++
			}
		}
		if got := float64(fp) / (1024 * 10); got > rate {
			t.Errorf("rate %g: false positive rate %g", rate, got)
		}
	}
}

func TestNonScalingFull(t *testing.T) {
	f := mustNew(t, 3, 0.01, cmdOpts|OptNoScaling, 2)
	for _, it := range []string{"a", "b", "c"} {
		if ok, err := f.Add([]byte(it)); !ok || err != nil {
			t.Fatalf("add %s: %v %v", it, ok, err)
		}
	}
	if ok, err := f.Add([]byte("a")); ok || err != nil {
		t.Fatalf("re-add a: %v %v", ok, err)
	}
	if _, err := f.Add([]byte("d")); !errors.Is(err, ErrFull) {
		t.Fatalf("add to full filter: %v", err)
	}
	if f.Count() != 3 || f.Capacity() != 3 || !f.NonScaling() {
		t.Fatalf("count %d capacity %d", f.Count(), f.Capacity())
	}
}

func TestNewRejects(t *testing.T) {
	for _, c := range []struct {
		capacity uint64
		errRate  float64
	}{{0, 0.01}, {10, 0}, {10, 1}, {10, -0.5}} {
		if _, err := New(c.capacity, c.errRate, cmdOpts, 2); !errors.Is(err, ErrInvalid) {
			t.Errorf("New(%d, %g) err = %v", c.capacity, c.errRate, err)
		}
	}
	old := MaxBytes
	MaxBytes = 1 << 10
	defer func() { MaxBytes = old }()
	if _, err := New(1<<20, 0.01, cmdOpts, 2); !errors.Is(err, ErrNoMemory) {
		t.Fatalf("oversized filter err = %v", err)
	}
	f := mustNew(t, 100, 0.01, cmdOpts, 64)
	addN(t, f, 100)
	if _, err := f.Add([]byte("overflow")); !errors.Is(err, ErrNoMemory) {
		t.Fatalf("oversized link err = %v", err)
	}
}

func TestVeryHighErrorRate(t *testing.T) {
	for _, r := range []float64{0.99, 0.95, 0.9999999999999999} {
		f := mustNew(t, 8, r, cmdOpts|OptNoScaling, 2)
		if _, err := f.Add([]byte("1")); err != nil {
			t.Fatalf("rate %g: %v", r, err)
		}
	}
}

// dumpAll returns the SCANDUMP chunks of f as BF.SCANDUMP iterates them.
func dumpAll(f *Filter, max int) (hdr []byte, chunks map[int64][]byte) {
	hdr = f.AppendHeader(nil)
	chunks = map[int64][]byte{}
	for it := int64(1); ; {
		next, data := f.Chunk(it, max)
		if next == 0 {
			return hdr, chunks
		}
		chunks[next] = slices.Clone(data)
		it = next
	}
}

func TestScanDumpRoundTrip(t *testing.T) {
	f := mustNew(t, 500/8, 0.01, cmdOpts, 2)
	addN(t, f, 500)
	hdr, chunks := dumpAll(f, 100)
	if len(hdr) != headerSize+linkSize*f.NumFilters() {
		t.Fatalf("header %d bytes", len(hdr))
	}
	g, err := FromHeader(hdr)
	if err != nil {
		t.Fatal(err)
	}
	for it, data := range chunks {
		if err := g.LoadChunk(it, data); err != nil {
			t.Fatalf("LoadChunk(%d): %v", it, err)
		}
	}
	for i := range 500 {
		if !g.Exists([]byte(strconv.Itoa(i))) {
			t.Fatalf("item %d lost", i)
		}
	}
	if !slices.Equal(f.DebugLines(), g.DebugLines()) || f.MemUsage() != g.MemUsage() {
		t.Fatal("restored filter differs")
	}
	if next, data := f.Chunk(1<<40, 10); next != 0 || data != nil {
		t.Fatal("chunk past the end")
	}
	if next, _ := f.Chunk(-5, 10); next != 0 {
		t.Fatal("negative iterator")
	}
}

func TestLoadChunkErrors(t *testing.T) {
	f := mustNew(t, 4, 0.1, cmdOpts, 2) // 3 bytes per link -> 8
	cases := []struct {
		iter int64
		data string
		want error
	}{
		{-9223372036854775808, "1", ErrBadData},
		{0, "", ErrBadData},
		{3, "abcd", ErrBadData},
		{922337203685477588, "1", ErrNoLink},
		{4, "kdoasdksaodsadsadsadsadsadadsadadsdad", ErrBadData},
		{1, "", nil}, // an empty chunk at a valid offset loads nothing
		{17, "x", ErrNoLink},
		{12, "abcd", ErrTooBig},
	}
	for _, c := range cases {
		if err := f.LoadChunk(c.iter, []byte(c.data)); !errors.Is(err, c.want) {
			t.Errorf("LoadChunk(%d, %q) = %v, want %v", c.iter, c.data, err, c.want)
		}
	}
}

func TestFromHeaderRejectsCorruption(t *testing.T) {
	f := mustNew(t, 5, 0.01, cmdOpts, 2)
	for i := range 50 {
		if _, err := f.Add([]byte("foo" + strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	hdr := f.AppendHeader(nil)
	corrupt := func(edit func(b []byte)) []byte {
		b := slices.Clone(hdr)
		edit(b)
		return b
	}
	set := func(off, n int, v byte) func([]byte) {
		return func(b []byte) {
			for i := range n {
				b[off+i] = v
			}
		}
	}
	for name, b := range map[string][]byte{
		"short":            hdr[:10],
		"zero filters":     corrupt(set(8, 4, 0)),
		"wrong length":     hdr[:len(hdr)-1],
		"link size zero":   corrupt(set(72, 8, 0)), // RedisBloom's test: bits of link 1... bad
		"options":          corrupt(set(12, 4, 255)),
		"item count":       corrupt(set(0, 4, 255)),
		"bytes and size":   corrupt(func(b []byte) { set(36, 8, 255)(b); set(0, 8, 255)(b) }),
		"huge allocation":  corrupt(func(b []byte) { b[27] = 0x03; b[35] = 0x18 }),
		"n2 out of range":  corrupt(set(72, 1, 70)),
		"hashes":           corrupt(set(60, 4, 1)),
		"error rate above": corrupt(func(b []byte) { binary.LittleEndian.PutUint64(b[44:], 0x3ff0000000000000) }),
	} {
		if _, err := FromHeader(b); !errors.Is(err, ErrBadData) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := FromHeader(hdr); err != nil {
		t.Fatalf("intact header: %v", err)
	}
}

func TestEncodeDecode(t *testing.T) {
	f := mustNew(t, 20, 0.01, cmdOpts, 3)
	addN(t, f, 200)
	p := f.AppendEncoded(nil)
	g, err := Decode(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(g.AppendEncoded(nil), p) || !slices.Equal(g.DebugLines(), f.DebugLines()) || g.Growth() != 3 {
		t.Fatal("round trip differs")
	}
	for _, bad := range [][]byte{nil, {2}, p[:len(p)-1], append(slices.Clone(p), 0), p[:30]} {
		if _, err := Decode(bad); err == nil {
			t.Errorf("Decode(%d bytes) accepted", len(bad))
		}
	}
	c := f.Clone()
	if _, err := c.Add([]byte("new item for the clone")); err != nil {
		t.Fatal(err)
	}
	if c.Count() == f.Count() || bytes.Equal(c.AppendEncoded(nil), f.AppendEncoded(nil)) {
		t.Fatal("Clone shares state")
	}
}

func TestHash32Filters(t *testing.T) {
	// Filters without OptForce64 only come from old dumps; they must still
	// answer consistently with what was added.
	f := mustNew(t, 100, 0.01, OptNoRound, 2)
	addN(t, f, 300)
	for i := range 300 {
		if !f.Exists([]byte(strconv.Itoa(i))) {
			t.Fatalf("item %d missing", i)
		}
	}
	if f.Links()[0].HashWidth != 32 {
		t.Fatal("hash width")
	}
	// Power-of-two links (no OptNoRound) as legacy filters had.
	p := mustNew(t, 1000, 0.01, OptForce64, 2)
	if l := p.links[0]; l.n2 == 0 || l.bits != 1<<l.n2 || l.entries <= 1000 {
		t.Fatalf("power-of-two link: n2=%d bits=%d entries=%d", l.n2, l.bits, l.entries)
	}
	addN(t, p, 50)
	if !p.Exists([]byte("7")) {
		t.Fatal("power-of-two link lost an item")
	}
}

// TestMurmurKnownValues checks the hash pairs against RedisBloom's own
// MurmurHash2.c (v8.4.0, deps/murmur2), compiled and run on the inputs below:
// bloom_calc_hash64 (two chained MurmurHash64A_Bloom rounds, the first with
// seed 0xc6a4a7935bd1e995) and bloom_calc_hash (two chained MurmurHash2
// rounds, the first with seed 0x9747b28c). The lengths cover the 8-byte
// block loop and the tail lengths.
func TestMurmurKnownValues(t *testing.T) {
	for _, v := range []struct {
		in       string
		a64, b64 uint64
		a32, b32 uint32
	}{
		{"a", 0x4292cee227b9150a, 0x7e9b527031f50c11, 0xa2d0b27c, 0x2e36e8b4},
		{"abcdefg", 0x9fa0b24601c1e9a9, 0x593e9b0945664832, 0xeb595499, 0x3219f5ed},
		{"abcdefgh", 0xd435df7a565a8af1, 0xbf3d673c0b1029cf, 0xc70d55dd, 0xd8fd56f3},
		{"hello world!!", 0x8ffee585a197184f, 0x69ce7340d3dd9996, 0x0b2090e6, 0xc4db5756},
		{"The quick brown fox jumps over the lazy dog", 0xc7a616a28f4a74d6, 0xfab0774384f74e2a, 0x1d84d036, 0x40703714},
	} {
		if h := hash64([]byte(v.in)); h.a != v.a64 || h.b != v.b64 {
			t.Errorf("hash64(%q) = %#x, %#x; want %#x, %#x", v.in, h.a, h.b, v.a64, v.b64)
		}
		if h := hash32([]byte(v.in)); h.a != uint64(v.a32) || h.b != uint64(v.b32) {
			t.Errorf("hash32(%q) = %#x, %#x; want %#x, %#x", v.in, h.a, h.b, v.a32, v.b32)
		}
	}
}

// TestMaxBytesIsATotalOnBothSides checks the MaxBytes bound applies to the
// total of a filter's bit arrays both when Add grows the chain and when a
// header or snapshot is loaded, so any filter Add can build loads again.
func TestMaxBytesIsATotalOnBothSides(t *testing.T) {
	old := MaxBytes
	defer func() { MaxBytes = old }()
	base := mustNew(t, 100, 0.01, cmdOpts, 2)
	addN(t, base, 400) // three links
	var sizes []uint64
	for _, l := range base.Links() {
		sizes = append(sizes, l.Bytes)
	}
	if len(sizes) != 3 {
		t.Fatalf("setup: %d links", len(sizes))
	}
	// Each link alone fits, but not a fourth on top of the three.
	MaxBytes = sizes[0] + sizes[1] + sizes[2] + sizes[2]
	f := mustNew(t, 100, 0.01, cmdOpts, 2)
	var err error
	for i := 0; err == nil && i < 100000; i++ {
		_, err = f.Add([]byte(strconv.Itoa(i)))
	}
	if !errors.Is(err, ErrNoMemory) {
		t.Fatalf("growing past MaxBytes: err = %v", err)
	}
	if f.NumFilters() != 3 {
		t.Fatalf("filters = %d, want 3", f.NumFilters())
	}
	if _, err := Decode(f.AppendEncoded(nil)); err != nil {
		t.Fatalf("a filter Add built does not decode: %v", err)
	}
	if _, err := FromHeader(f.AppendHeader(nil)); err != nil {
		t.Fatalf("its SCANDUMP header does not load: %v", err)
	}
	// A filter at exactly the cap still loads; one byte less does not.
	total := sizes[0] + sizes[1] + sizes[2]
	MaxBytes = total
	if _, err := Decode(f.AppendEncoded(nil)); err != nil {
		t.Fatalf("filter at the cap: %v", err)
	}
	MaxBytes = total - 1
	if _, err := Decode(f.AppendEncoded(nil)); !errors.Is(err, ErrBadData) {
		t.Fatalf("filter over the cap: err = %v", err)
	}
}

// TestBitsPerEntryBound checks the header validator accepts the largest
// bits-per-entry any error rate can produce (the smallest positive double)
// and rejects anything beyond it, which would make each lookup probe an
// unbounded number of bits.
func TestBitsPerEntryBound(t *testing.T) {
	f := mustNew(t, 1, math.SmallestNonzeroFloat64, cmdOpts|OptNoScaling, 2)
	if l := f.links[0]; l.bpe != maxBPE || l.bpe < 1549 || l.bpe > bpeLimit || l.hashes != 1075 {
		t.Fatalf("smallest error rate: bpe %v hashes %d (maxBPE %v)", l.bpe, l.hashes, maxBPE)
	}
	if _, err := Decode(f.AppendEncoded(nil)); err != nil {
		t.Fatalf("filter at the smallest error rate does not load: %v", err)
	}
	hdr := mustNew(t, 100, 0.01, cmdOpts, 2).AppendHeader(nil)
	limit := slices.Clone(hdr)
	binary.LittleEndian.PutUint64(limit[headerSize+32:], math.Float64bits(bpeLimit))
	binary.LittleEndian.PutUint32(limit[headerSize+40:], uint32(math.Ceil(ln2*bpeLimit)))
	if _, err := FromHeader(limit); err != nil {
		t.Fatalf("bpe at the limit rejected: %v", err)
	}
	for _, bpe := range []float64{math.Nextafter(bpeLimit, 2000), 1600, 3e8, 2e9} {
		b := slices.Clone(hdr)
		binary.LittleEndian.PutUint64(b[headerSize+32:], math.Float64bits(bpe))
		binary.LittleEndian.PutUint32(b[headerSize+40:], uint32(math.Ceil(ln2*bpe)))
		if _, err := FromHeader(b); !errors.Is(err, ErrBadData) {
			t.Errorf("bpe %v accepted: err = %v", bpe, err)
		}
	}
	for _, bpe := range []float64{0, -1} {
		b := slices.Clone(hdr)
		binary.LittleEndian.PutUint64(b[headerSize+32:], math.Float64bits(bpe))
		binary.LittleEndian.PutUint32(b[headerSize+40:], 0)
		if _, err := FromHeader(b); !errors.Is(err, ErrBadData) {
			t.Errorf("bpe %v with 0 hashes accepted: err = %v", bpe, err)
		}
	}
}

// TestEncodingIsDeterministic checks AppendEncoded returns the same bytes
// for the same value every time, and for a clone, so DEBUG DIGEST is stable.
func TestEncodingIsDeterministic(t *testing.T) {
	f := mustNew(t, 50, 0.001, cmdOpts, 4)
	addN(t, f, 500)
	a, b := f.AppendEncoded(nil), f.AppendEncoded(nil)
	if !bytes.Equal(a, b) || !bytes.Equal(a, f.Clone().AppendEncoded(nil)) {
		t.Fatal("encoding differs between calls")
	}
	g, err := Decode(a)
	if err != nil || !bytes.Equal(g.AppendEncoded(nil), a) {
		t.Fatalf("decoded value encodes differently: %v", err)
	}
}
