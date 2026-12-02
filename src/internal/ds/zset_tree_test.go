// Structural tests for the sorted set's B+tree: every operation is checked
// against a plain model and the tree's invariants after splits and merges.
package ds

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
)

// checkTree verifies the invariants of z: entries in order, counts and
// bounds of inner nodes, node occupancy, the leaf chain, the dict or the
// small set's hashes, and the cached length and byte count.
func checkTree(t *testing.T, z *ZSet) {
	t.Helper()
	var leaves []*znode
	var walk func(n *znode, depth int, root bool) (size, leafDepth int)
	walk = func(n *znode, depth int, root bool) (int, int) {
		if n.isLeaf() {
			if !root && (n.width() < zLeafMin || n.width() > zLeafMax) {
				t.Fatalf("leaf width %d outside [%d,%d]", n.width(), zLeafMin, zLeafMax)
			}
			if len(n.members) != len(n.scores) {
				t.Fatalf("leaf has %d members and %d scores", len(n.members), len(n.scores))
			}
			leaves = append(leaves, n)
			return n.width(), depth
		}
		if len(n.kids) != len(n.scores) || len(n.kids) != len(n.counts) || len(n.kids) != len(n.members) {
			t.Fatalf("inner node arrays differ in length")
		}
		if root && len(n.kids) < 2 {
			t.Fatalf("inner root has %d children", len(n.kids))
		}
		if !root && (len(n.kids) < zInnerMin || len(n.kids) > zInnerMax) {
			t.Fatalf("inner width %d outside [%d,%d]", len(n.kids), zInnerMin, zInnerMax)
		}
		total, ld := 0, -1
		for i, k := range n.kids {
			sz, d := walk(k, depth+1, false)
			if sz != n.counts[i] {
				t.Fatalf("count %d for a child of %d members", n.counts[i], sz)
			}
			if ld >= 0 && d != ld {
				t.Fatalf("leaves at depths %d and %d", ld, d)
			}
			ld = d
			total += sz
			if i > 0 {
				lo, _ := subtreeRange(k)
				_, hi := subtreeRange(n.kids[i-1])
				if zless(lo.s, lo.m, n.scores[i], n.members[i]) {
					t.Fatalf("child %d holds %v below its bound %v/%q", i, lo, n.scores[i], n.members[i])
				}
				if !zless(hi.s, hi.m, n.scores[i], n.members[i]) {
					t.Fatalf("child %d holds %v at or above the next bound", i-1, hi)
				}
			}
		}
		return total, ld
	}
	size, _ := walk(z.root, 0, true)
	if size != z.n {
		t.Fatalf("tree holds %d members, Len says %d", size, z.n)
	}
	var all []zpair
	for i, l := range leaves {
		if i > 0 && (l.prev != leaves[i-1] || leaves[i-1].next != l) {
			t.Fatalf("leaf chain broken at leaf %d", i)
		}
		for j, m := range l.members {
			all = append(all, zpair{m, l.scores[j]})
		}
	}
	if leaves[0].prev != nil || leaves[len(leaves)-1].next != nil {
		t.Fatal("leaf chain does not end at both sides")
	}
	var bytes int64
	for i, p := range all {
		if i > 0 && !zless(all[i-1].s, all[i-1].m, p.s, p.m) {
			t.Fatalf("entries out of order at %d: %v then %v", i, all[i-1], p)
		}
		bytes += int64(len(p.m)) + 8
	}
	if bytes != z.bytes {
		t.Fatalf("bytes %d, entries add up to %d", z.bytes, bytes)
	}
	if z.dict == nil {
		if !z.root.isLeaf() || len(z.root.hashes) != z.n {
			t.Fatal("small set is not one leaf with a hash per member")
		}
		for i, m := range z.root.members {
			if z.root.hashes[i] != memberHash(m) {
				t.Fatalf("hash of %q out of date", m)
			}
		}
		return
	}
	if len(z.dict) != z.n {
		t.Fatalf("dict holds %d members, Len says %d", len(z.dict), z.n)
	}
	for _, p := range all {
		if s, ok := z.dict[p.m]; !ok || s != p.s {
			t.Fatalf("dict has %v,%v for %v", s, ok, p)
		}
	}
}

// subtreeRange returns the lowest and highest entry under n.
func subtreeRange(n *znode) (lo, hi struct {
	s float64
	m string
}) {
	l := n
	for !l.isLeaf() {
		l = l.kids[0]
	}
	h := n
	for !h.isLeaf() {
		h = h.kids[len(h.kids)-1]
	}
	lo.s, lo.m = l.scores[0], l.members[0]
	hi.s, hi.m = h.scores[h.width()-1], h.members[h.width()-1]
	return lo, hi
}

// modelPairs returns the model's members in sorted-set order.
func modelPairs(model map[string]float64) []zpair {
	ps := make([]zpair, 0, len(model))
	for m, s := range model {
		ps = append(ps, zpair{m, s})
	}
	return sortedPairs(ps)
}

// TestZSet_TreeMatchesModel grows a set well past several levels, re-scores
// and removes members at random until it is empty again, and compares every
// query with a sorted model along the way.
func TestZSet_TreeMatchesModel(t *testing.T) {
	rnd := rand.New(rand.NewPCG(7, 9))
	z := NewZSet()
	model := map[string]float64{}
	const space = 20_000
	phases := []struct {
		ops     int
		addFrac int // out of 10
	}{{60_000, 9}, {40_000, 5}, {80_000, 1}}
	for _, ph := range phases {
		for i := range ph.ops {
			m := fmt.Sprintf("m%05d", rnd.IntN(space))
			if rnd.IntN(10) < ph.addFrac {
				s := float64(rnd.IntN(500)) // ties are common
				_, had := model[m]
				added, changed := z.Add(m, s)
				if added != !had || (had && changed != (model[m] != s)) {
					t.Fatalf("Add(%s,%v) got %v,%v with had=%v", m, s, added, changed, had)
				}
				model[m] = s
			} else {
				_, had := model[m]
				if z.Rem(m) != had {
					t.Fatalf("Rem(%s) disagrees with the model", m)
				}
				delete(model, m)
			}
			if i%5000 == 0 {
				checkTree(t, z)
			}
		}
		checkTree(t, z)
		want := modelPairs(model)
		for i, p := range want {
			if i%37 != 0 {
				continue
			}
			if r, ok := z.Rank(p.m, false); !ok || r != i {
				t.Fatalf("Rank(%s) got %d,%v, want %d", p.m, r, ok, i)
			}
			if n := z.ByRank(i); n == nil || n.Member != p.m || n.Score != p.s {
				t.Fatalf("ByRank(%d) got %+v, want %v", i, n, p)
			}
		}
		var got []zpair
		z.ForEach(func(m string, s float64) bool { got = append(got, zpair{m, s}); return true })
		if !slices.Equal(got, want) {
			t.Fatalf("ForEach order differs from the model (%d vs %d members)", len(got), len(want))
		}
		var back []zpair
		for n := z.Last(); n != nil; n = n.Prev() {
			back = append(back, zpair{n.Member, n.Score})
		}
		slices.Reverse(back)
		if !slices.Equal(back, want) {
			t.Fatal("walking backwards differs from the model")
		}
		for range 200 {
			a, b := float64(rnd.IntN(520)-10), float64(rnd.IntN(520)-10)
			r := &ScoreRange{Min: min(a, b), Max: max(a, b), MinEx: rnd.IntN(2) == 0, MaxEx: rnd.IntN(2) == 0}
			var in []zpair
			for _, p := range want {
				if r.Contains(p.s) {
					in = append(in, p)
				}
			}
			if got := z.CountInScore(r); got != len(in) {
				t.Fatalf("CountInScore(%+v) got %d, want %d", *r, got, len(in))
			}
			f, l := z.FirstInScore(r), z.LastInScore(r)
			if len(in) == 0 {
				if f != nil || l != nil {
					t.Fatalf("range %+v is empty but has ends", *r)
				}
				continue
			}
			if f == nil || l == nil || f.Member != in[0].m || l.Member != in[len(in)-1].m {
				t.Fatalf("range %+v ends wrong", *r)
			}
		}
	}
	for m := range model {
		z.Rem(m)
	}
	checkTree(t, z)
	if z.Len() != 0 || z.Bytes() != 0 || z.First() != nil || z.Last() != nil {
		t.Fatal("emptied set is not empty")
	}
}

// TestZSet_LexOnLargeSet checks lex ranges on a set with one score that spans
// many leaves.
func TestZSet_LexOnLargeSet(t *testing.T) {
	z := NewZSet()
	var all []string
	for i := range 5000 {
		m := fmt.Sprintf("k%05d", i*3)
		all = append(all, m)
		z.Add(m, 0)
	}
	checkTree(t, z)
	r := &LexRange{Min: LexBound{Val: "k00100", Ex: true}, Max: LexBound{Val: "k09000"}}
	var want []string
	for _, m := range all {
		if r.Contains(m) {
			want = append(want, m)
		}
	}
	if got := z.CountInLex(r); got != len(want) {
		t.Fatalf("CountInLex got %d, want %d", got, len(want))
	}
	var got []string
	for n := z.FirstInLex(r); n != nil && r.Contains(n.Member); n = n.Next() {
		got = append(got, n.Member)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("FirstInLex walk got %d members, want %d", len(got), len(want))
	}
	if l := z.LastInLex(r); l == nil || l.Member != want[len(want)-1] {
		t.Fatalf("LastInLex got %+v, want %s", l, want[len(want)-1])
	}
}

// TestZSet_SmallToLarge crosses the size where a set builds its dict, both
// by inserts and by re-scoring, and clones on both sides of it.
func TestZSet_SmallToLarge(t *testing.T) {
	z := NewZSet()
	for i := range zSmallMax {
		z.Add(fmt.Sprint("m", i), float64(i%7))
	}
	if z.dict != nil {
		t.Fatal("set at the small limit already has a dict")
	}
	checkTree(t, z)
	small := z.Clone()
	if !z.Rescore("m3", 100) || z.Rescore("m3", 100) || z.Rescore("missing", 1) {
		t.Fatal("Rescore on a small set reported the wrong change")
	}
	z.Add("one more", -1)
	if z.dict == nil {
		t.Fatal("set past the small limit has no dict")
	}
	checkTree(t, z)
	checkTree(t, small)
	if s, _ := small.Score("m3"); s != 3 {
		t.Fatalf("clone saw a later change: score %v", s)
	}
	big := z.Clone()
	z.Rem("one more")
	if !z.Rescore("m4", 200) {
		t.Fatal("Rescore on a large set reported no change")
	}
	checkTree(t, z)
	checkTree(t, big)
	if r, _ := big.Rank("one more", false); r != 0 {
		t.Fatalf("clone rank got %d, want 0", r)
	}
	if s, _ := z.Score("m4"); s != 200 {
		t.Fatalf("Score after Rescore got %v", s)
	}
}

// TestZSet_ScoreDoesNotAllocate guards the allocation-free lookup that ZADD
// relies on for members a set already has.
func TestZSet_ScoreDoesNotAllocate(t *testing.T) {
	for _, n := range []int{10, 1000} {
		z := NewZSet()
		for i := range n {
			z.Add(fmt.Sprint("member:", i), float64(i))
		}
		b := []byte("member:7")
		allocs := testing.AllocsPerRun(100, func() {
			if _, ok := z.Score(string(b)); !ok {
				t.Fatal("member not found")
			}
			z.Rescore(string(b), float64(len(b)))
		})
		if allocs != 0 {
			t.Errorf("%d members: Score and Rescore allocate %v times", n, allocs)
		}
	}
}
