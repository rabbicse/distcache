// Unit tests of the cuckoo filter. The expected figures are the ones
// RedisBloom 8.4's own tests assert (tests/unit/test-cuckoo.c and
// tests/flow/test_cuckoo.py): they depend on the hash function, the bucket
// indexes and the eviction order, so they only pass when all three match.

package cuckoo

import (
	"encoding/binary"
	"strconv"
	"testing"
)

// mustNew returns a new filter, failing the test when the parameters are
// refused.
func mustNew(t testing.TB, capacity uint64, bucketSize, maxIterations, expansion uint16) *Filter {
	t.Helper()
	f, err := New(capacity, bucketSize, maxIterations, expansion)
	if err != nil {
		t.Fatalf("New(%d, %d, %d, %d): %v", capacity, bucketSize, maxIterations, expansion, err)
	}
	return f
}

// word is item i of the C unit tests: the bytes of a size_t.
func word(i int) []byte { return binary.LittleEndian.AppendUint64(nil, uint64(i)) }

// num is item i of the flow tests: its decimal form.
func num(i int) []byte { return []byte(strconv.Itoa(i)) }

// bulk is NUM_BULK of the C unit tests.
const bulk = 10000

// fill inserts the first bulk words.
func fill(f *Filter) {
	for i := range bulk {
		f.Insert(word(i))
	}
}

// checkBytes compares the byte counter MemUsage reads with a recomputation.
func checkBytes(t *testing.T, f *Filter) {
	t.Helper()
	var n uint64
	for i, s := range f.subs {
		nb, _ := f.subBuckets(i)
		if want := nb * uint64(f.bucketSize); uint64(len(s)) != want {
			t.Errorf("sub-filter %d has %d bytes, want %d", i, len(s), want)
		}
		n += uint64(len(s))
	}
	if n != f.bytes {
		t.Errorf("byte counter %d, sub-filters hold %d", f.bytes, n)
	}
}

func TestBasicOps(t *testing.T) {
	f := mustNew(t, 50, 2, 500, 1)
	foo, bar, baz := []byte("foo"), []byte("bar"), []byte("baz")
	if f.Insert(foo) != Inserted || f.Insert(bar) != Inserted {
		t.Fatal("insert failed")
	}
	if !f.Exists(foo) || !f.Exists(bar) || f.Exists(baz) || f.NumItems() != 2 {
		t.Fatalf("after two inserts: %d items", f.NumItems())
	}
	if r := f.InsertUnique(baz); r != Inserted || f.NumItems() != 3 {
		t.Fatalf("InsertUnique(baz) = %v", r)
	}
	if r := f.InsertUnique(foo); r != Exists {
		t.Fatalf("InsertUnique(foo) = %v", r)
	}
	if !f.Delete(foo) || f.NumItems() != 2 || f.Exists(foo) {
		t.Fatal("delete failed")
	}
	if f.Delete(foo) || f.NumItems() != 2 || f.NumDeletes() != 1 {
		t.Fatal("second delete of foo changed the filter")
	}
	// Capacity below the bucket size: one bucket.
	if n := mustNew(t, 64, 32, 500, 1).NumBuckets(); n != 2 {
		t.Fatalf("buckets = %d, want 2", n)
	}
}

func TestCount(t *testing.T) {
	f := mustNew(t, 10, 2, 500, 1)
	foo := []byte("foo")
	for i := range 10 {
		if got := f.Count(foo); got != uint64(i) {
			t.Fatalf("count = %d, want %d", got, i)
		}
		if f.Insert(foo) != Inserted {
			t.Fatalf("insert %d failed", i)
		}
	}
	if f.NumItems() != 10 {
		t.Fatalf("items = %d", f.NumItems())
	}
}

func TestRelocations(t *testing.T) {
	f := mustNew(t, bulk/2, 4, 5, 1)
	for i := range bulk {
		if f.Insert(word(i)) != Inserted {
			t.Fatalf("insert %d failed", i)
		}
		if i%500 == 0 {
			for j := range i {
				if !f.Exists(word(j)) {
					t.Fatalf("item %d lost after inserting %d", j, i)
				}
			}
		}
	}
	for i := range bulk {
		if f.InsertUnique(word(i)) != Exists || f.Insert(word(i)) != Inserted {
			t.Fatalf("item %d", i)
		}
	}
}

func TestFalsePositiveCollisions(t *testing.T) {
	if f := mustNew(t, bulk, 2, 500, 1); f.NumBuckets()*uint64(f.BucketSize()) != 16384 {
		t.Fatalf("slots = %d", f.NumBuckets()*uint64(f.BucketSize()))
	}
	for _, c := range []struct {
		capacity uint64
		limit    float64
	}{{bulk, 0.015}, {bulk / 2, 0.03}, {bulk / 4, 0.06}, {bulk / 8, 0.08}} {
		f := mustNew(t, c.capacity, 2, 500, 1)
		fill(f)
		if f.NumItems() != bulk {
			t.Fatalf("capacity %d: %d items", c.capacity, f.NumItems())
		}
		colls := 0
		for i := range bulk {
			switch n := f.Count(word(i)); {
			case n == 0:
				t.Fatalf("capacity %d: item %d missing", c.capacity, i)
			case n > 1:
				colls++
			}
		}
		if float64(colls) > bulk*c.limit {
			t.Errorf("capacity %d: %d collisions", c.capacity, colls)
		}
	}
}

func TestBulkDelete(t *testing.T) {
	for _, expansion := range []uint16{1, 2} {
		f := mustNew(t, bulk/8, 2, 500, expansion)
		fill(f)
		for i := range bulk {
			if !f.Delete(word(i)) {
				t.Fatalf("expansion %d: item %d not deleted", expansion, i)
			}
		}
		if f.NumItems() != 0 {
			t.Fatalf("expansion %d: %d items left", expansion, f.NumItems())
		}
		checkBytes(t, f)
	}
}

func TestBucketSizeGoldens(t *testing.T) {
	for bucketSize, filters := range map[uint16]int{1: 12, 2: 11, 4: 10} {
		f := mustNew(t, bulk/10, bucketSize, 50, 1)
		fill(f)
		if f.NumFilters() != filters {
			t.Errorf("bucket size %d: %d filters, want %d", bucketSize, f.NumFilters(), filters)
		}
	}
}

func TestFlowDebugGoldens(t *testing.T) {
	for _, c := range []struct {
		capacity           uint64
		bucketSize, mi, ex uint16
		want               string
	}{
		// test_bucket_size
		{64, 1, 20, 1, "bktsize:1 buckets:64 items:1000 deletes:0 filters:18 max_iterations:20 expansion:1"},
		{64, 2, 20, 1, "bktsize:2 buckets:32 items:1000 deletes:0 filters:17 max_iterations:20 expansion:1"},
		{256, 4, 500, 1, "bktsize:4 buckets:64 items:1000 deletes:0 filters:4 max_iterations:500 expansion:1"},
		// test_expansion
		{64, 2, 20, 2, "bktsize:2 buckets:32 items:1000 deletes:0 filters:5 max_iterations:20 expansion:2"},
		{64, 2, 500, 4, "bktsize:2 buckets:32 items:1000 deletes:0 filters:3 max_iterations:500 expansion:4"},
	} {
		f := mustNew(t, c.capacity, c.bucketSize, c.mi, c.ex)
		for i := range 1000 {
			f.Insert(num(i))
		}
		if got := f.Debug(); got != c.want {
			t.Errorf("got  %s\nwant %s", got, c.want)
		}
		for i := range 1000 {
			if !f.Exists(num(i)) {
				t.Fatalf("%s: item %d missing", c.want, i)
			}
		}
		checkBytes(t, f)
	}
}

func TestSizeAndRounding(t *testing.T) {
	// test_info: CF.RESERVE a 1000 is 1080 bytes in 512 buckets.
	f := mustNew(t, 1000, 2, 20, 1)
	if f.MemUsage() != 1080 || f.NumBuckets() != 512 {
		t.Fatalf("size %d, buckets %d", f.MemUsage(), f.NumBuckets())
	}
	// Expansion is rounded up to a power of two; 0 stays 0.
	for in, want := range map[uint16]uint16{0: 0, 1: 1, 2: 2, 3: 4, 1337: 2048, 32768: 32768} {
		if got := mustNew(t, 100, 2, 20, in).Expansion(); got != want {
			t.Errorf("expansion %d rounds to %d, want %d", in, got, want)
		}
	}
}

func TestNonScalingFull(t *testing.T) {
	// test_expansion_0.
	f := mustNew(t, 4, 2, 20, 0)
	for i := 1; i <= 4; i++ {
		if f.Insert(num(i)) != Inserted {
			t.Fatalf("insert %d", i)
		}
	}
	before := string(f.AppendEncoded(nil))
	for _, i := range []int{5, 6} {
		if r := f.Insert(num(i)); r != Full {
			t.Fatalf("insert %d = %v, want Full", i, r)
		}
	}
	// A refused insert rolls its evictions back.
	if string(f.AppendEncoded(nil)) != before {
		t.Fatal("a refused insert changed the filter")
	}
}

func TestNewRefuses(t *testing.T) {
	for _, c := range []struct {
		capacity           uint64
		bucketSize, mi, ex uint16
	}{{3, 2, 20, 1}, {100, 0, 20, 1}, {100, 256, 20, 1}, {100, 2, 0, 1}, {100, 2, 20, 32769}} {
		if _, err := New(c.capacity, c.bucketSize, c.mi, c.ex); err != ErrInvalid {
			t.Errorf("%+v: %v, want ErrInvalid", c, err)
		}
	}
	for _, capacity := range []uint64{1 << 50, 1<<63 + 1, ^uint64(0)} {
		if _, err := New(capacity, 1, 20, 1); err != ErrNoMemory {
			t.Errorf("capacity %d: %v, want ErrNoMemory", capacity, err)
		}
	}
}

func TestCompactFreesFilters(t *testing.T) {
	f := mustNew(t, 8, 2, 50, 1)
	for i := range 100 {
		f.Insert(num(i))
	}
	grown := f.NumFilters()
	for i := range 90 {
		f.Delete(num(i))
	}
	f.Compact()
	if f.NumFilters() >= grown || f.NumDeletes() != 0 {
		t.Fatalf("filters %d -> %d, deletes %d", grown, f.NumFilters(), f.NumDeletes())
	}
	for i := 90; i < 100; i++ {
		if !f.Exists(num(i)) {
			t.Fatalf("item %d lost by Compact", i)
		}
	}
	checkBytes(t, f)
}
