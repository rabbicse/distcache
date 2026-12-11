// Tests for the hash's two layouts: scanned field hashes while small, an
// index map once large.
package ds

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
)

// checkHash verifies h against model: same fields and values, a consistent
// layout for its size, and the byte count the fields add up to.
func checkHash(t *testing.T, h *Hash, model map[string]string) {
	t.Helper()
	if h.RawLen() != len(model) || len(h.values) != len(h.fields) {
		t.Fatalf("hash holds %d fields and %d values, model %d", len(h.fields), len(h.values), len(model))
	}
	var bytes int64
	for i, f := range h.fields {
		want, ok := model[f]
		if !ok || string(h.values[i]) != want {
			t.Fatalf("field %q holds %q, model %q (%v)", f, h.values[i], want, ok)
		}
		if got, ok := h.Get(f, 0); !ok || string(got) != want {
			t.Fatalf("Get(%q) = %q,%v", f, got, ok)
		}
		bytes += int64(len(f) + len(want))
	}
	if bytes != h.bytes {
		t.Fatalf("bytes %d, fields add up to %d", h.bytes, bytes)
	}
	if h.index == nil {
		if len(h.hashes) != len(h.fields) {
			t.Fatalf("small hash has %d hashes for %d fields", len(h.hashes), len(h.fields))
		}
		for i, f := range h.fields {
			if h.hashes[i] != memberHash(f) {
				t.Fatalf("hash of %q out of date", f)
			}
		}
		return
	}
	if len(h.index) != len(h.fields) {
		t.Fatalf("index has %d entries for %d fields", len(h.index), len(h.fields))
	}
	for f, i := range h.index {
		if h.fields[i] != f {
			t.Fatalf("index sends %q to slot %d holding %q", f, i, h.fields[i])
		}
	}
}

// TestHash_MatchesModel grows a hash past the small limit and shrinks it
// again with random sets, replaces and deletes.
func TestHash_MatchesModel(t *testing.T) {
	rnd := rand.New(rand.NewPCG(3, 4))
	h := NewHash()
	model := map[string]string{}
	for _, addFrac := range []int{9, 5, 1} {
		for i := range 3000 {
			f := fmt.Sprint("f", rnd.IntN(200))
			v := fmt.Sprint("v", rnd.IntN(1000))
			switch op := rnd.IntN(10); {
			case op < addFrac:
				_, had := model[f]
				if h.Set(f, []byte(v), 0) == had {
					t.Fatalf("Set(%q) new=%v with had=%v", f, !had, had)
				}
				model[f] = v
			case op == addFrac:
				_, had := model[f]
				found, fresh := h.Replace(f, []byte(v), 0)
				if found != had || fresh {
					t.Fatalf("Replace(%q) = %v,%v with had=%v", f, found, fresh, had)
				}
				if had {
					model[f] = v
				}
			default:
				_, had := model[f]
				if h.Del(f, 0) != had {
					t.Fatalf("Del(%q) disagrees with the model", f)
				}
				delete(model, f)
			}
			if i%100 == 0 {
				checkHash(t, h, model)
			}
		}
		checkHash(t, h, model)
	}
	c := h.Clone()
	h.Set("after clone", []byte("x"), 0)
	checkHash(t, c, model)
}

// TestHash_SmallKeepsInsertionOrder checks that a small hash lists its
// fields in insertion order, deletions included, as a Redis listpack does.
func TestHash_SmallKeepsInsertionOrder(t *testing.T) {
	h := NewHash()
	for _, f := range []string{"c", "a", "d", "b"} {
		h.Set(f, []byte(f), 0)
	}
	h.Del("a", 0)
	h.Set("c", []byte("again"), 0)
	var got []string
	h.ForEach(0, func(f string, _ []byte) bool { got = append(got, f); return true })
	if want := []string{"c", "d", "b"}; !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}

// TestHash_LargeWithTTLs crosses into the indexed layout with field TTLs
// set, purges, and checks the survivors.
func TestHash_LargeWithTTLs(t *testing.T) {
	h := NewHash()
	model := map[string]string{}
	for i := range hashSmallMax * 3 {
		f := fmt.Sprint("f", i)
		h.Set(f, []byte(f), 0)
		model[f] = f
		if i%3 == 0 {
			h.SetTTL(f, 100)
		}
	}
	if h.index == nil {
		t.Fatal("hash past the small limit has no index")
	}
	if n := h.Purge(200); n != hashSmallMax {
		t.Fatalf("Purge removed %d, want %d", n, hashSmallMax)
	}
	maps.DeleteFunc(model, func(f, _ string) bool {
		var i int
		_, _ = fmt.Sscanf(f, "f%d", &i)
		return i%3 == 0
	})
	checkHash(t, h, model)
	if h.HasTTLs() {
		t.Fatal("purged hash still has TTLs")
	}
}

// oneFieldSink keeps the hashes of TestHash_OneFieldSharesOneBlock on the
// heap.
var oneFieldSink *Hash

// TestHash_OneFieldSharesOneBlock checks that a one-field hash, the common
// smallest one, takes two allocations: the Hash and one block for its three
// slices. Growing and emptying it must then behave as any hash.
func TestHash_OneFieldSharesOneBlock(t *testing.T) {
	v := []byte("v")
	allocs := testing.AllocsPerRun(100, func() {
		h := NewHash()
		h.Set("field", v, 0)
		oneFieldSink = h
	})
	if allocs != 2 {
		t.Errorf("creating a one-field hash allocates %v times, want 2", allocs)
	}

	h := NewHash()
	h.Set("a", []byte("1"), 0)
	checkHash(t, h, map[string]string{"a": "1"})
	h.Set("b", []byte("2"), 0)
	checkHash(t, h, map[string]string{"a": "1", "b": "2"})
	h.Del("a", 0)
	h.Del("b", 0)
	checkHash(t, h, map[string]string{})
	h.Set("c", []byte("3"), 0)
	checkHash(t, h, map[string]string{"c": "3"})
	h.Del("c", 0)
	h.Set("d", []byte("4"), 0)
	h.Set("e", []byte("5"), 0)
	checkHash(t, h, map[string]string{"d": "4", "e": "5"})
}

// TestHash_ReplaceDoesNotAllocate guards the allocation-free update HSET
// relies on for fields a hash already has.
func TestHash_ReplaceDoesNotAllocate(t *testing.T) {
	for _, n := range []int{1, hashSmallMax * 2} {
		h := NewHash()
		for i := range n {
			h.Set(fmt.Sprint("field:", i), []byte("v"), 0)
		}
		b, v := []byte("field:0"), []byte("w")
		allocs := testing.AllocsPerRun(100, func() {
			if found, _ := h.Replace(string(b), v, 0); !found {
				t.Fatal("field not found")
			}
		})
		if allocs != 0 {
			t.Errorf("%d fields: Replace allocates %v times", n, allocs)
		}
	}
}
