// Tests of the vector set and its HNSW graph: invariants under churn,
// recall, quantization, projection, attributes, ranges and random members.

package vectorset

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/rabbicse/distcache/src/internal/ds"
)

// randVec returns a vector of dim components uniform in [-1, 1).
func randVec(r *rand.Rand, dim int) []float32 {
	v := make([]float32, dim)
	for i := range v {
		v[i] = float32(r.Float64()*2 - 1)
	}
	return v
}

// fill adds n random elements "e0".."e<n-1>" and returns their vectors.
func fill(s *Set, r *rand.Rand, n int) map[string][]float32 {
	vecs := make(map[string][]float32, n)
	for i := range n {
		name := fmt.Sprintf("e%d", i)
		vecs[name] = randVec(r, s.Dim())
		s.Add(name, vecs[name], DefaultBuildEF, nil)
	}
	return vecs
}

// checkInvariants verifies the graph and the counters behind MemUsage and
// EncodedSize against a recount.
func checkInvariants(t *testing.T, s *Set) {
	t.Helper()
	g := &s.g
	var live, layers, links, linkCap int64
	var nameBytes, attrBytes int64
	attrs := 0
	maxLvl := -1
	for i := range g.nodes {
		n := &g.nodes[i]
		if !n.live {
			if n.layers != nil || n.name != "" {
				t.Fatalf("free slot %d not cleared", i)
			}
			continue
		}
		live++
		if s.names[n.name] != uint32(i) {
			t.Fatalf("names map does not point at slot %d (%q)", i, n.name)
		}
		nameBytes += int64(len(n.name))
		if n.hasAttr {
			attrs++
			attrBytes += int64(len(n.attr))
		}
		maxLvl = max(maxLvl, int(n.level))
		if len(n.layers) != int(n.level)+1 {
			t.Fatalf("slot %d: %d layers at level %d", i, len(n.layers), n.level)
		}
		layers += int64(len(n.layers))
		for lc, ly := range n.layers {
			links += int64(len(ly.links))
			linkCap += int64(ly.max)
			if uint32(len(ly.links)) > ly.max {
				t.Fatalf("slot %d layer %d: %d links over max %d", i, lc, len(ly.links), ly.max)
			}
			if len(ly.links) > 0 && int(ly.worstIdx) >= len(ly.links) {
				t.Fatalf("slot %d layer %d: worst index %d of %d", i, lc, ly.worstIdx, len(ly.links))
			}
			seen := map[uint32]bool{}
			for _, t2 := range ly.links {
				if seen[t2] {
					t.Fatalf("slot %d layer %d: repeated link %d", i, lc, t2)
				}
				seen[t2] = true
				tn := &g.nodes[t2]
				if !tn.live || int(tn.level) < lc || int(t2) == i {
					t.Fatalf("slot %d layer %d: bad link to %d", i, lc, t2)
				}
				if !slices.Contains(tn.layers[lc].links, uint32(i)) {
					t.Fatalf("slot %d layer %d: link to %d not reciprocal", i, lc, t2)
				}
			}
		}
	}
	if live != int64(g.count) || live != int64(len(s.names)) || int(live) != s.lex.Len() {
		t.Fatalf("count %d, live %d, names %d, lex %d", g.count, live, len(s.names), s.lex.Len())
	}
	if layers != g.totalLayers || links != g.totalLinks || linkCap != g.linkCap {
		t.Fatalf("counters layers %d/%d links %d/%d cap %d/%d", g.totalLayers, layers, g.totalLinks, links, g.linkCap, linkCap)
	}
	if nameBytes != s.nameBytes || attrBytes != s.attrBytes || attrs != s.numAttrs {
		t.Fatalf("counters names %d/%d attrs %d/%d num %d/%d", s.nameBytes, nameBytes, s.attrBytes, attrBytes, s.numAttrs, attrs)
	}
	if live == 0 {
		if g.entry != -1 {
			t.Fatalf("empty set with entry %d", g.entry)
		}
		return
	}
	if g.entry < 0 || !g.nodes[g.entry].live || int(g.nodes[g.entry].level) != maxLvl || g.maxLevel != maxLvl {
		t.Fatalf("entry %d max level %d, nodes reach %d", g.entry, g.maxLevel, maxLvl)
	}
	if len(g.free)+int(live) != len(g.nodes) {
		t.Fatalf("free list %d + live %d != slots %d", len(g.free), live, len(g.nodes))
	}
}

func TestSetChurnKeepsInvariants(t *testing.T) {
	for _, q := range []Quant{QuantNone, QuantQ8, QuantBin} {
		t.Run(q.String(), func(t *testing.T) {
			r := rand.New(rand.NewPCG(1, uint64(q)))
			s := New(8, q, 4, 0)
			names := []string{}
			for step := range 3000 {
				switch op := r.IntN(10); {
				case op < 5 || len(names) == 0:
					name := fmt.Sprintf("n%d", r.IntN(400))
					var attr *string
					if r.IntN(3) == 0 {
						a := fmt.Sprintf(`{"x":%d}`, r.IntN(9))
						attr = &a
					}
					if s.Add(name, randVec(r, 8), 1+r.IntN(50), attr) {
						names = append(names, name)
					}
				case op < 8:
					i := r.IntN(len(names))
					if !s.Remove(names[i]) {
						t.Fatalf("remove %q failed", names[i])
					}
					names = slices.Delete(names, i, i+1)
				default:
					s.SetAttr(names[r.IntN(len(names))], []string{"", `{"a":1}`}[r.IntN(2)])
				}
				if step%97 == 0 {
					checkInvariants(t, s)
				}
			}
			checkInvariants(t, s)
			for _, n := range names {
				s.Remove(n)
			}
			checkInvariants(t, s)
			if s.Len() != 0 || s.EncodedSize() != headerSize {
				t.Fatalf("emptied set: len %d size %d", s.Len(), s.EncodedSize())
			}
		})
	}
}

// recall returns the fraction of the exact top k that the graph search finds,
// averaged over queries.
func recall(s *Set, r *rand.Rand, queries, k int) float64 {
	hit, total := 0, 0
	for range queries {
		q := randVec(r, s.Dim())
		exact := s.Search(q, SearchOptions{Count: k, Truth: true})
		got := s.Search(q, SearchOptions{Count: k})
		names := map[string]bool{}
		for _, g := range got {
			names[g.Name] = true
		}
		for _, e := range exact {
			total++
			if names[e.Name] {
				hit++
			}
		}
	}
	return float64(hit) / float64(total)
}

func TestSearchRecall(t *testing.T) {
	for _, q := range []Quant{QuantNone, QuantQ8, QuantBin} {
		t.Run(q.String(), func(t *testing.T) {
			r := rand.New(rand.NewPCG(2, uint64(q)))
			s := New(32, q, DefaultM, 0)
			fill(s, r, 1000)
			for i := range 200 {
				s.Remove(fmt.Sprintf("e%d", i*5))
			}
			checkInvariants(t, s)
			// BIN distances take few values, so ties make the exact top
			// 10 ambiguous; its bar is lower.
			want := 0.9
			if q == QuantBin {
				want = 0.7
			}
			if rc := recall(s, r, 30, 10); rc < want {
				t.Fatalf("recall %.3f", rc)
			}
		})
	}
}

func TestSearchFindsItselfAndScores(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 3))
	s := New(16, QuantNone, DefaultM, 0)
	vecs := fill(s, r, 300)
	for name, v := range vecs {
		res := s.Search(v, SearchOptions{Count: 3})
		if len(res) != 3 || res[0].Name != name || res[0].Dist > 1e-5 {
			t.Fatalf("search for %s: %+v", name, res)
		}
		if res[1].Dist < res[0].Dist || res[2].Dist < res[1].Dist {
			t.Fatalf("results not ordered: %+v", res)
		}
	}
	eps := float32(1e-6)
	if res := s.Search(vecs["e1"], SearchOptions{Count: 10, Epsilon: &eps}); len(res) != 1 {
		t.Fatalf("EPSILON 1e-6 kept %d results", len(res))
	}
}

func TestSearchFilter(t *testing.T) {
	r := rand.New(rand.NewPCG(4, 4))
	s := New(8, QuantQ8, DefaultM, 0)
	for i := range 500 {
		a := fmt.Sprintf(`{"n":%d}`, i)
		var attr *string
		if i%2 == 0 {
			attr = &a
		}
		s.Add(fmt.Sprintf("e%d", i), randVec(r, 8), DefaultBuildEF, attr)
	}
	f, err := CompileFilter(".n % 10 == 0")
	if err != nil {
		t.Fatal(err)
	}
	for _, truth := range []bool{false, true} {
		res := s.Search(randVec(r, 8), SearchOptions{Count: 100, Filter: f, Truth: truth})
		if len(res) != 50 {
			t.Fatalf("truth=%v: %d results, want all 50 matches", truth, len(res))
		}
		for _, x := range res {
			var n int
			if _, err := fmt.Sscanf(x.Attr, `{"n":%d}`, &n); err != nil || !x.HasAttr || n%10 != 0 {
				t.Fatalf("result %+v does not match", x)
			}
		}
	}
	if res := s.Search(randVec(r, 8), SearchOptions{Count: 100, Filter: f, FilterEF: 1}); len(res) > 1 {
		t.Fatalf("FILTER-EF 1 returned %d", len(res))
	}
}

func TestVectorsAndQuantization(t *testing.T) {
	in := []float32{1, -2, 3.5, 0}
	cases := []struct {
		q    Quant
		want []float32
		tol  float64
		raw  int
	}{
		{QuantNone, in, 1e-6, 16},
		{QuantQ8, in, 0.05, 4},
		{QuantBin, nil, 0, 8},
	}
	for _, c := range cases {
		s := New(4, c.q, DefaultM, 0)
		s.Add("a", in, DefaultBuildEF, nil)
		got, ok := s.Vector("a")
		if !ok {
			t.Fatal("missing")
		}
		if c.q == QuantBin {
			if !slices.Equal(got, []float32{1, -1, 1, -1}) {
				t.Fatalf("bin vector %v", got)
			}
		} else {
			for i := range got {
				if math.Abs(float64(got[i]-c.want[i])) > c.tol {
					t.Fatalf("%s vector %v want %v", c.q, got, c.want)
				}
			}
		}
		raw, _ := s.Raw("a")
		if len(raw.Data) != c.raw || raw.Quant != c.q || math.Abs(float64(raw.L2)-math.Sqrt(1+4+12.25)) > 1e-5 {
			t.Fatalf("%s raw %+v", c.q, raw)
		}
	}
	z := New(3, QuantQ8, DefaultM, 0)
	z.Add("zero", []float32{0, 0, 0}, DefaultBuildEF, nil)
	if v, _ := z.Vector("zero"); !slices.Equal(v, []float32{0, 0, 0}) {
		t.Fatalf("zero vector came back as %v", v)
	}
}

func TestProjection(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 5))
	in := randVec(r, 7)
	out := project(in, 7, 3)
	scale := float32(1 / math.Sqrt(7))
	for i := range 3 {
		var want float32
		for j := range 7 {
			w := scale
			if popcount(uint64(i&j))%2 == 1 {
				w = -scale
			}
			want += w * in[j]
		}
		if math.Abs(float64(out[i]-want)) > 1e-6 {
			t.Fatalf("row %d: %v want %v", i, out[i], want)
		}
	}
}

func TestAttributesAndUpdate(t *testing.T) {
	s := New(2, QuantNone, DefaultM, 0)
	empty, a1, a2 := "", `{"a":1}`, `{"a":2}`
	if !s.Add("x", []float32{1, 0}, 100, &empty) {
		t.Fatal("not added")
	}
	if a, ok := s.Attr("x"); !ok || a != "" || s.numAttrs != 1 {
		t.Fatalf("new element with empty SETATTR: %q %v %d", a, ok, s.numAttrs)
	}
	if s.Add("x", []float32{0, 1}, 100, &a1) {
		t.Fatal("update reported as add")
	}
	if a, _ := s.Attr("x"); a != a1 {
		t.Fatalf("attr %q", a)
	}
	s.Add("x", []float32{1, 1}, 100, nil)
	if a, _ := s.Attr("x"); a != a1 {
		t.Fatalf("update without SETATTR lost the attribute: %q", a)
	}
	if v, _ := s.Vector("x"); math.Abs(float64(v[0]-1)) > 1e-6 {
		t.Fatalf("update kept old vector %v", v)
	}
	s.SetAttr("x", a2)
	s.Add("x", []float32{1, 1}, 100, &empty)
	if _, ok := s.Attr("x"); ok || s.numAttrs != 0 {
		t.Fatal("update with empty SETATTR kept the attribute")
	}
	if s.SetAttr("nope", a1) {
		t.Fatal("SetAttr on a missing element")
	}
	checkInvariants(t, s)
	if info := s.Info(); info.MaxNodeUID != 4 || info.Size != 1 {
		t.Fatalf("info %+v", info)
	}
}

func TestRangeAndRandom(t *testing.T) {
	r := rand.New(rand.NewPCG(6, 6))
	s := New(4, QuantQ8, DefaultM, 0)
	for _, n := range []string{"b", "a", "c", "ab", "\xff", ""} {
		s.Add(n, randVec(r, 4), 100, nil)
	}
	var got []string
	s.Range(&ds.LexRange{Min: ds.LexBound{Inf: -1}, Max: ds.LexBound{Inf: 1}}, func(n string) bool {
		got = append(got, n)
		return true
	})
	if !slices.Equal(got, []string{"", "a", "ab", "b", "c", "\xff"}) {
		t.Fatalf("range %q", got)
	}
	got = got[:0]
	s.Range(&ds.LexRange{Min: ds.LexBound{Val: "a", Ex: true}, Max: ds.LexBound{Val: "c"}}, func(n string) bool {
		got = append(got, n)
		return len(got) < 2
	})
	if !slices.Equal(got, []string{"ab", "b"}) {
		t.Fatalf("range (a [c limit 2: %q", got)
	}
	for _, k := range []int{1, 6, 4} {
		m := s.RandomMembers(k)
		slices.Sort(m)
		if len(m) != k || len(slices.Compact(m)) != k {
			t.Fatalf("RandomMembers(%d) = %q", k, m)
		}
	}
	seen := map[string]bool{}
	for range 500 {
		seen[s.RandomMember()] = true
	}
	if len(seen) < 4 {
		t.Fatalf("random walk reached only %d elements", len(seen))
	}
}

func TestLinks(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 7))
	s := New(4, QuantNone, 4, 0)
	fill(s, r, 50)
	ls, ok := s.Links("e3")
	if !ok || len(ls) != int(s.g.nodes[s.names["e3"]].level)+1 {
		t.Fatalf("links %v", ls)
	}
	for _, l := range ls[len(ls)-1] {
		if l.Score < 0 || l.Score > 1 || !s.Has(l.Name) {
			t.Fatalf("link %+v", l)
		}
	}
	if _, ok := s.Links("zz"); ok {
		t.Fatal("links of a missing element")
	}
}

// TestConcurrentSearches runs searches in parallel, as VSIM does under a
// shared shard lock; run with -race.
func TestConcurrentSearches(t *testing.T) {
	r := rand.New(rand.NewPCG(8, 8))
	s := New(8, QuantQ8, DefaultM, 0)
	fill(s, r, 300)
	before, _ := s.EncodedSize(), 0
	done := make(chan struct{})
	for w := range 4 {
		go func() {
			defer func() { done <- struct{}{} }()
			rr := rand.New(rand.NewPCG(9, uint64(w)))
			for range 200 {
				s.Search(randVec(rr, 8), SearchOptions{Count: 5})
				s.RandomMember()
			}
		}()
	}
	for range 4 {
		<-done
	}
	if s.EncodedSize() != before {
		t.Fatal("searches changed the set")
	}
}
