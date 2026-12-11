// Tests of the cuckoo filter's two serialized forms, the SCANDUMP header and
// chunks and the snapshot encoding, including hostile input for both.

package cuckoo

import (
	"bytes"
	"encoding/binary"
	"io"
	"runtime"
	"testing"

	"github.com/rabbicse/distcache/src/internal/storage"
	"github.com/rabbicse/distcache/src/internal/storage/moduletest"
)

// grown returns a filter holding the numbers below n.
func grown(t testing.TB, capacity uint64, bucketSize, expansion uint16, n int) *Filter {
	f := mustNew(t, capacity, bucketSize, 20, expansion)
	for i := range n {
		f.Insert(num(i))
	}
	return f
}

func TestEncoding(t *testing.T) {
	deleted := grown(t, 16, 2, 1, 300)
	for i := range 200 {
		deleted.Delete(num(i))
	}
	for name, f := range map[string]*Filter{
		"empty":      grown(t, 1024, 2, 1, 0),
		"small":      grown(t, 100, 2, 1, 10),
		"grown":      grown(t, 64, 2, 2, 5000),
		"bucket255":  grown(t, 1000, 255, 1, 3000),
		"nonscaling": grown(t, 100, 4, 0, 200),
		"deleted":    deleted,
		"many links": grown(t, 4, 2, 1, 2000),
		"4 MiB":      grown(t, 1<<22, 4, 1, 100),
	} {
		t.Run(name, func(t *testing.T) { moduletest.CheckEncoding(t, f) })
	}
}

// version1 builds the snapshot form by hand: a filter of 2 buckets of 2
// slots, expansion 2, with two sub-filters of 4 and 8 bytes.
func version1() []byte {
	le := binary.LittleEndian
	p := []byte{1}
	p = le.AppendUint64(p, 3)  // items
	p = le.AppendUint64(p, 2)  // buckets
	p = le.AppendUint64(p, 1)  // deletes
	p = le.AppendUint64(p, 2)  // filters
	p = le.AppendUint16(p, 2)  // bucket size
	p = le.AppendUint16(p, 20) // max iterations
	p = le.AppendUint16(p, 2)  // expansion
	p = append(p, 1, 0, 2, 0)
	return append(p, 0, 0, 0, 0, 3, 0, 0, 0)
}

// withHeader returns version1 with its header edited.
func withHeader(edit func(h []byte)) []byte {
	p := version1()
	edit(p[1:])
	return p
}

func TestDecodeVersion1(t *testing.T) {
	v, err := storage.DecodeModule(Type, version1())
	if err != nil {
		t.Fatal(err)
	}
	f := v.(*Filter)
	if got, want := f.Debug(), "bktsize:2 buckets:2 items:3 deletes:1 filters:2 max_iterations:20 expansion:2"; got != want {
		t.Fatalf("got %s", got)
	}
	if got := f.AppendEncoded(nil); !bytes.Equal(got, version1()) {
		t.Fatalf("re-encoded as %v", got)
	}
}

// onlyReader hides Len, like a snapshot or replication stream.
type onlyReader struct{ r io.Reader }

// Read implements io.Reader.
func (o onlyReader) Read(p []byte) (int, error) { return o.r.Read(p) }

func TestDecodeStream(t *testing.T) {
	f := grown(t, 1<<22, 2, 1, 1000)
	p := f.AppendEncoded(nil)
	got, err := DecodeFrom(onlyReader{bytes.NewReader(p)}, int64(len(p)))
	if err != nil || !bytes.Equal(got.AppendEncoded(nil), p) {
		t.Fatalf("stream decode: %v", err)
	}
}

func TestDecodeRejects(t *testing.T) {
	le := binary.LittleEndian
	good := version1()
	for name, p := range map[string][]byte{
		"empty":                    nil,
		"version only":             {1},
		"unknown version":          append([]byte{2}, good[1:]...),
		"truncated header":         good[:20],
		"truncated data":           good[:len(good)-1],
		"trailing byte":            append(bytes.Clone(good), 0),
		"zero buckets":             withHeader(func(h []byte) { le.PutUint64(h[8:], 0) }),
		"buckets not power of 2":   withHeader(func(h []byte) { le.PutUint64(h[8:], 3) }),
		"buckets huge":             withHeader(func(h []byte) { le.PutUint64(h[8:], 1<<55) }),
		"buckets over 56 bits":     withHeader(func(h []byte) { le.PutUint64(h[8:], 1<<63) }),
		"zero filters":             withHeader(func(h []byte) { le.PutUint64(h[24:], 0) }),
		"too many filters":         withHeader(func(h []byte) { le.PutUint64(h[24:], 1<<16) }),
		"filter count wraps":       withHeader(func(h []byte) { le.PutUint64(h[24:], 1<<16+2) }),
		"zero bucket size":         withHeader(func(h []byte) { le.PutUint16(h[32:], 0) }),
		"bucket size 256":          withHeader(func(h []byte) { le.PutUint16(h[32:], 256) }),
		"zero iterations":          withHeader(func(h []byte) { le.PutUint16(h[34:], 0) }),
		"expansion not power of 2": withHeader(func(h []byte) { le.PutUint16(h[36:], 3) }),
		"expansion too big":        withHeader(func(h []byte) { le.PutUint16(h[36:], 65535) }),
		"nonscaling with two":      withHeader(func(h []byte) { le.PutUint16(h[36:], 0) }),
		"sizes overflow": withHeader(func(h []byte) {
			le.PutUint64(h[24:], 65535)
			le.PutUint16(h[36:], 32768)
		}),
	} {
		if _, err := DecodeFrom(bytes.NewReader(p), int64(len(p))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestDecodeShortStream checks that a stream declaring a 2 GiB filter and
// ending at once costs about what it sent, not what it declared.
func TestDecodeShortStream(t *testing.T) {
	p := withHeader(func(h []byte) {
		binary.LittleEndian.PutUint64(h[8:], 1<<30)
		binary.LittleEndian.PutUint64(h[24:], 1)
	})
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := DecodeFrom(onlyReader{bytes.NewReader(p)}, 1+HeaderSize+2<<30)
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("short stream accepted")
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 16<<20 {
		t.Fatalf("allocated %d bytes", alloc)
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(version1())
	f.Add(grown(f, 8, 2, 1, 50).AppendEncoded(nil))
	f.Fuzz(func(t *testing.T, p []byte) {
		v, err := DecodeFrom(bytes.NewReader(p), int64(len(p)))
		if err != nil {
			return
		}
		// Whatever decodes must be usable.
		v.Insert([]byte("x"))
		v.Count([]byte("x"))
		v.Delete([]byte("x"))
		v.Compact()
		v.Chunk(1)
	})
}

// TestFilterAtMaxBytesReloads grows a filter until the byte cap refuses a new
// sub-filter and checks it still loads on every path.
func TestFilterAtMaxBytesReloads(t *testing.T) {
	old := MaxBytes
	MaxBytes = 1000
	t.Cleanup(func() { MaxBytes = old })
	f := mustNew(t, 128, 2, 20, 2)
	refused := false
	for i := 0; i < 5000 && !refused; i++ {
		refused = f.Insert(num(i)) == NoMemory
	}
	if !refused || f.bytes > MaxBytes {
		t.Fatalf("refused %v, %d bytes", refused, f.bytes)
	}
	moduletest.CheckEncoding(t, f)
	if _, err := FromHeader(f.AppendHeader(nil), MaxBucketSize); err != nil {
		t.Fatalf("FromHeader of a filter at the cap: %v", err)
	}
	if _, err := New(2048, 2, 20, 1); err != ErrNoMemory {
		t.Fatalf("New past the cap: %v", err)
	}
}

// dump copies f through its header and chunks of at most limit bytes.
func dump(t *testing.T, f *Filter, limit int) *Filter {
	t.Helper()
	g, err := FromHeader(f.AppendHeader(nil), MaxBucketSize)
	if err != nil {
		t.Fatal(err)
	}
	for pos := int64(1); ; {
		next, data := f.chunk(pos, limit)
		if data == nil {
			if next != 0 {
				t.Fatalf("end iterator %d", next)
			}
			return g
		}
		if err := g.LoadChunk(next, data); err != nil {
			t.Fatalf("LoadChunk(%d, %d bytes): %v", next, len(data), err)
		}
		pos = next
	}
}

func TestScanDump(t *testing.T) {
	for _, f := range []*Filter{grown(t, 62, 2, 1, 500), grown(t, 62, 2, 2, 500), grown(t, 1<<16, 4, 1, 100)} {
		for _, limit := range []int{MaxChunk, 1000, 7} {
			if g := dump(t, f, limit); !bytes.Equal(g.AppendEncoded(nil), f.AppendEncoded(nil)) {
				t.Fatalf("copy differs with chunks of %d", limit)
			}
		}
	}
	f := grown(t, 4, 2, 1, 20)
	// Iterators past the end, and ones in the middle of a sub-filter, never
	// read out of bounds.
	for pos := int64(1); pos < int64(f.bytes)+10; pos++ {
		if _, data := f.Chunk(pos); (data == nil) != (pos > int64(f.bytes)) {
			t.Fatalf("Chunk(%d) returned %d bytes", pos, len(data))
		}
	}
	for _, pos := range []int64{1<<63 - 1, 0, -5, -1 << 63} {
		if next, data := f.Chunk(pos); next != 0 || data != nil {
			t.Errorf("Chunk(%d) returned data", pos)
		}
	}
}

func TestLoadChunkRejects(t *testing.T) {
	f := mustNew(t, 4, 2, 20, 1) // 4 bytes
	for _, c := range []struct {
		pos  int64
		data string
	}{
		{-1 << 63, "1"}, {922337203685477588, "12345"}, {4, "kdoasdksaodsadsadsadsadsadadsadadsdad"},
		{4, "abcd"}, {0, "a"}, {5, ""}, {7, "ab"}, {1<<63 - 1, "abcde"},
	} {
		if err := f.LoadChunk(c.pos, []byte(c.data)); err != ErrBadData {
			t.Errorf("LoadChunk(%d, %q) = %v", c.pos, c.data, err)
		}
	}
}

func TestFromHeaderRejects(t *testing.T) {
	good := grown(t, 100, 2, 1, 50).AppendHeader(nil)
	if len(good) != HeaderSize {
		t.Fatalf("header is %d bytes", len(good))
	}
	for name, edit := range map[string]func(h []byte){
		// test_scandump_invalid_header and _alloc.
		"first 9 bytes zero": func(h []byte) { clear(h[:9]) },
		"huge allocation":    func(h []byte) { clear(h[8:13]); h[14] = 1 },
	} {
		h := bytes.Clone(good)
		edit(h)
		if _, err := FromHeader(h, MaxBucketSize); err != ErrBadData {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, h := range [][]byte{nil, good[:37], append(bytes.Clone(good), 0)} {
		if _, err := FromHeader(h, MaxBucketSize); err != ErrBadData {
			t.Errorf("%d bytes accepted", len(h))
		}
	}
	two := grown(t, 4, 2, 1, 8).AppendHeader(nil)
	if _, err := FromHeader(two, 1); err != ErrBadData {
		t.Error("bucket size above the limit accepted")
	}
	if _, err := FromHeader(two, MaxBucketSize, func(uint64) bool { return false }); err != ErrNoMemory {
		t.Error("the guard was not obeyed")
	}
}

// TestGuard checks that every allocation asks the guard for its size, and
// that a refusal changes nothing.
func TestGuard(t *testing.T) {
	var asked []uint64
	allow := true
	guard := func(n uint64) bool { asked = append(asked, n); return allow }
	f, err := New(4, 2, 20, 2, guard)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		f.Insert(num(i), guard)
	}
	if len(asked) < 3 || asked[0] != 4 || asked[1] != 8 || asked[2] != 16 {
		t.Fatalf("asked for %v", asked)
	}
	allow = false
	if _, err := New(4, 2, 20, 2, guard); err != ErrNoMemory {
		t.Fatalf("New: %v", err)
	}
	for i := 100; i < 10000; i++ {
		before := string(f.AppendEncoded(nil))
		if r := f.InsertUnique(num(i), guard); r == NoMemory {
			if string(f.AppendEncoded(nil)) != before {
				t.Fatal("a refused insert changed the filter")
			}
			return
		}
	}
	t.Fatal("no insert needed to grow")
}

func TestCloneIsDeep(t *testing.T) {
	f := grown(t, 8, 2, 1, 50)
	before := f.AppendEncoded(nil)
	c := f.CloneModule().(*Filter)
	for i := range 50 {
		c.Delete(num(i))
	}
	for i := 100; i < 200; i++ {
		c.Insert(num(i))
	}
	c.Compact()
	if !bytes.Equal(before, f.AppendEncoded(nil)) {
		t.Fatal("changing the clone changed the original")
	}
}

// BenchmarkCloneModule measures the copy a snapshot makes of a large filter:
// one sub-filter of 128 MiB, 4096 sub-filters of 32 KiB, and 1 MiB.
func BenchmarkCloneModule(b *testing.B) {
	for _, c := range []struct {
		name     string
		capacity uint64
		links    int
	}{{"128MiB-1sub", 1 << 27, 1}, {"128MiB-4096subs", 1 << 15, 4096}, {"1MiB-1sub", 1 << 20, 1}} {
		f := mustNew(b, c.capacity, 2, 20, 1)
		for len(f.subs) < c.links {
			if !f.grow() {
				b.Fatal("grow failed")
			}
		}
		b.Run(c.name, func(b *testing.B) {
			b.SetBytes(int64(f.bytes))
			b.ReportAllocs()
			for b.Loop() {
				f.CloneModule()
			}
		})
	}
}
