// Tests for exact top-k, recall scoring, the tenant split and the choice
// of ground truth.

package main

import (
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"testing"
)

// naiveTopK is the reference: sort every candidate by cosine similarity in
// float64.
func naiveTopK(q, base []float32, dim int, cands []int, k int) []int {
	cos := func(id int) float64 {
		v := base[id*dim : (id+1)*dim]
		var d, nq, nv float64
		for i := range v {
			d += float64(q[i]) * float64(v[i])
			nq += float64(q[i]) * float64(q[i])
			nv += float64(v[i]) * float64(v[i])
		}
		return d / math.Sqrt(nq*nv)
	}
	ids := slices.Clone(cands)
	sort.SliceStable(ids, func(a, b int) bool { return cos(ids[a]) > cos(ids[b]) })
	return ids[:min(k, len(ids))]
}

func TestTopKMatchesNaive(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 7))
	const n, dim, k = 500, 13, 10
	centres := newCentres(r, 5, dim)
	base := randomVectors(r, centres, n)
	inv := invNorms(base, dim)
	all := tenantMembers(n, 1, 0, nil)
	for range 20 {
		q := randomVectors(r, centres, 1)
		got := topK(q, base, inv, dim, all, k)
		want := naiveTopK(q, base, dim, all, k)
		if !slices.Equal(got, want) {
			t.Fatalf("topK %v, want %v", got, want)
		}
	}
}

func TestTopKSmall(t *testing.T) {
	// Vectors along known angles from the query (1, 0); scale must not matter.
	base := []float32{
		0, 1, // 90 degrees
		10, 0, // 0 degrees, long
		1, 1, // 45 degrees
		-1, 0, // 180 degrees
		0, 0, // zero vector: similarity 0
	}
	inv := invNorms(base, 2)
	got := topK([]float32{1, 0}, base, inv, 2, []int{0, 1, 2, 3, 4}, 3)
	if !slices.Equal(got, []int{1, 2, 0}) {
		t.Fatalf("got %v", got)
	}
	if got := topK([]float32{1, 0}, base, inv, 2, []int{3, 2}, 5); !slices.Equal(got, []int{2, 3}) {
		t.Fatalf("fewer candidates than k: %v", got)
	}
	if got := topK([]float32{1, 0}, base, inv, 2, nil, 5); len(got) != 0 {
		t.Fatalf("no candidates: %v", got)
	}
}

func TestExactNeighbours(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 3))
	const n, dim, k, keys = 300, 8, 5, 3
	centres := newCentres(r, 4, dim)
	d := &dataset{dim: dim, n: n, base: randomVectors(r, centres, n+10), queries: randomVectors(r, centres, 40)}
	members := make([][]int, keys)
	for tn := range members {
		members[tn] = tenantMembers(n, keys, tn, nil)
	}
	got := exactNeighbours(d, k, func(q int) []int { return members[tenantOf(q, keys)] })
	for q := range got {
		want := naiveTopK(d.query(q), d.base, dim, members[q%keys], k)
		if !slices.Equal(got[q], want) {
			t.Fatalf("query %d: %v, want %v", q, got[q], want)
		}
		for _, id := range got[q] {
			if id%keys != q%keys || id >= n {
				t.Fatalf("query %d got id %d outside its tenant or the loaded ids", q, id)
			}
		}
	}
}

func TestTenantMembers(t *testing.T) {
	if got := tenantMembers(10, 3, 1, nil); !slices.Equal(got, []int{1, 4, 7}) {
		t.Fatalf("got %v", got)
	}
	if got := tenantMembers(10, 1, 0, nil); len(got) != 10 {
		t.Fatalf("one tenant holds all: %v", got)
	}
	even := func(i int) bool { return i%2 == 0 }
	if got := tenantMembers(12, 3, 0, even); !slices.Equal(got, []int{0, 6}) {
		t.Fatalf("filtered: %v", got)
	}
	// Every id lands in exactly one tenant.
	seen := map[int]int{}
	for tn := range 4 {
		for _, id := range tenantMembers(17, 4, tn, nil) {
			seen[id]++
			if tenantOf(id, 4) != tn {
				t.Fatalf("id %d in tenant %d, tenantOf says %d", id, tn, tenantOf(id, 4))
			}
		}
	}
	for id := range 17 {
		if seen[id] != 1 {
			t.Fatalf("id %d seen %d times", id, seen[id])
		}
	}
}

func TestRecallAt(t *testing.T) {
	cases := []struct {
		got        []string
		exact      []int
		k          int
		hits, want int
	}{
		{[]string{"1", "2", "3"}, []int{1, 2, 3}, 3, 3, 3},
		{[]string{"3", "9", "1"}, []int{1, 2, 3}, 3, 2, 3},
		{[]string{"1", "2"}, []int{1, 2, 3, 4, 5}, 2, 2, 2}, // only the first k count
		{[]string{"x", "2"}, []int{2}, 10, 1, 1},            // fewer qualify than k
		{nil, []int{1, 2}, 2, 0, 2},
		{[]string{"1"}, nil, 2, 0, 0},
	}
	for i, tc := range cases {
		h, w := recallAt(tc.got, tc.exact, tc.k)
		if h != tc.hits || w != tc.want {
			t.Errorf("case %d: %d/%d, want %d/%d", i, h, w, tc.hits, tc.want)
		}
	}
}

func TestRecallTally(t *testing.T) {
	var tally recallTally
	if !math.IsNaN(tally.mean()) {
		t.Fatal("empty tally is not NaN")
	}
	tally.add([]string{"1", "2"}, []int{1, 2}, 2) // 1.0
	tally.add([]string{"1", "5"}, []int{1, 2}, 2) // 0.5
	tally.add([]string{"1"}, nil, 2)              // not counted
	if got := tally.mean(); got != 0.75 || tally.queries != 2 {
		t.Fatalf("mean %v over %d", got, tally.queries)
	}
}

func TestGTChoice(t *testing.T) {
	base := config{gt: "glove.ivecs", gtMetric: "cosine", keys: 1}
	if ok, why := gtChoice(base, 100, 100); !ok {
		t.Fatalf("valid -gt refused: %s", why)
	}
	mods := map[string]func(*config){
		"no gt":     func(c *config) { c.gt = "" },
		"euclidean": func(c *config) { c.gtMetric = "euclidean" },
		"tenants":   func(c *config) { c.keys = 4 },
		"filter":    func(c *config) { c.filter = ".cat == 1" },
	}
	for name, mod := range mods {
		c := base
		mod(&c)
		if ok, why := gtChoice(c, 100, 100); ok || why == "" {
			t.Errorf("%s: -gt used", name)
		}
	}
	if ok, _ := gtChoice(base, 50, 100); ok {
		t.Error("-gt used with part of the file loaded")
	}
}
