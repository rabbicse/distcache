package ds

import (
	"math"
	"math/rand/v2"
	"strconv"
	"testing"
)

// filledSet returns a set of the members "0" to "n-1".
func filledSet(n int) *Set {
	s := NewSet()
	for i := range n {
		s.Add(strconv.Itoa(i))
	}
	return s
}

// checkUniform fails t unless the counts look like draws that are equally
// likely to be any of the members. The bound on the chi-square statistic is
// six standard deviations above its mean, so a fair picker practically never
// fails it.
func checkUniform(t *testing.T, counts map[string]int, members []string) {
	t.Helper()
	total := 0
	for _, n := range counts {
		total += n
	}
	expected := float64(total) / float64(len(members))
	chi := 0.0
	for _, m := range members {
		d := float64(counts[m]) - expected
		chi += d * d / expected
	}
	df := float64(len(members) - 1)
	if limit := df + 6*math.Sqrt(2*df); chi > limit {
		t.Errorf("chi-square %.0f over %d members, want at most %.0f", chi, len(members), limit)
	}
}

func TestSet_PopDrainsEveryMemberOnce(t *testing.T) {
	for _, n := range []int{1, 2, setScanMax, setScanMax + 1, 33, 1000, 5000} {
		s := filledSet(n)
		seen := map[string]bool{}
		for range n {
			m, ok := s.Pop()
			if !ok || seen[m] || s.Has(m) {
				t.Fatalf("n=%d: Pop got %q,%v (seen %v, still there %v)", n, m, ok, seen[m], s.Has(m))
			}
			seen[m] = true
			if s.Len() != n-len(seen) {
				t.Fatalf("n=%d: Len got %d, want %d", n, s.Len(), n-len(seen))
			}
		}
		if m, ok := s.Pop(); ok {
			t.Errorf("n=%d: Pop of an empty set got %q", n, m)
		}
		if s.Bytes() != 0 {
			t.Errorf("n=%d: Bytes of the drained set got %d, want 0", n, s.Bytes())
		}
	}
}

// checkPool fails t unless the set's pool, if it has one, holds exactly its
// members, each where the map says.
func checkPool(t *testing.T, s *Set) {
	t.Helper()
	if s.pool == nil {
		return
	}
	if len(s.pool.members) != len(s.m) {
		t.Fatalf("pool of %d for a set of %d", len(s.pool.members), len(s.m))
	}
	for i, m := range s.pool.members {
		if at, ok := s.m[m]; !ok || at != i {
			t.Fatalf("pool position %d holds %q, which the map has at %d (member: %v)", i, m, at, ok)
		}
	}
}

// TestSet_PopMatchesModel mixes pops with the other writes, which must keep
// whatever Pop remembers about the set in step with its members.
func TestSet_PopMatchesModel(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for round := range 200 {
		s := NewSet()
		model := map[string]bool{}
		// A small range of names, so removed members come back often.
		names := 1 + rng.IntN(300)
		// Each round leans its own way, so some sets grow and some drain.
		addPct := rng.IntN(70)
		for op := range 2000 {
			m := strconv.Itoa(rng.IntN(names))
			switch x := rng.IntN(100); {
			case x < addPct:
				if got := s.Add(m); got == model[m] {
					t.Fatalf("round %d op %d: Add(%s) got %v", round, op, m, got)
				}
				model[m] = true
			case x < addPct+(100-addPct)/2:
				if got := s.Rem(m); got != model[m] {
					t.Fatalf("round %d op %d: Rem(%s) got %v", round, op, m, got)
				}
				delete(model, m)
			default:
				p, ok := s.Pop()
				if ok != (len(model) > 0) || ok && !model[p] {
					t.Fatalf("round %d op %d: Pop got %q,%v with %d members", round, op, p, ok, len(model))
				}
				delete(model, p)
			}
			if s.Len() != len(model) {
				t.Fatalf("round %d op %d: Len got %d, want %d", round, op, s.Len(), len(model))
			}
			if op%97 == 0 {
				checkPool(t, s)
			}
		}
		checkPool(t, s)
		var bytes int64
		for m := range model {
			bytes += int64(len(m)) + SetMemberOverhead
		}
		if got := s.Bytes() - s.pool.bytes(); got != bytes {
			t.Fatalf("round %d: Bytes without the pool got %d, want %d", round, got, bytes)
		}
		for len(model) > 0 {
			p, ok := s.Pop()
			if !ok || !model[p] {
				t.Fatalf("round %d: draining, Pop got %q,%v", round, p, ok)
			}
			delete(model, p)
		}
		if s.Len() != 0 {
			t.Fatalf("round %d: %d members left", round, s.Len())
		}
	}
}

func TestSet_PopIsUniform(t *testing.T) {
	// Sizes on both sides of the one where Pop changes method.
	for _, n := range []int{2, setScanMax, setScanMax + 1, 33, 100, 1000} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			s := filledSet(n)
			members := s.Members()
			counts := map[string]int{}
			for range 200 * n {
				m, ok := s.Pop()
				if !ok {
					t.Fatal("Pop of a non-empty set failed")
				}
				counts[m]++
				s.Add(m)
			}
			checkUniform(t, counts, members)
		})
	}
}

// TestSet_PopIsUniformAfterRemovals checks the first pop of a set most of
// whose members were removed, some of them added back, after it had been
// popped from: neither a member removed and added again nor one next to a
// run of removed ones may be favoured.
func TestSet_PopIsUniformAfterRemovals(t *testing.T) {
	counts := map[string]int{}
	const n, trials = 200, 20000
	var members []string
	for range trials {
		s := filledSet(n)
		m, _ := s.Pop()
		s.Add(m)
		for i := 0; i < n; i += 2 {
			s.Rem(strconv.Itoa(i))
		}
		// 0, 4, 8, ... come back, a few of them twice.
		for i := 0; i < n; i += 4 {
			s.Add(strconv.Itoa(i))
		}
		for i := 0; i < n; i += 20 {
			s.Rem(strconv.Itoa(i))
			s.Add(strconv.Itoa(i))
		}
		members = s.Members()
		m, _ = s.Pop()
		counts[m]++
	}
	checkUniform(t, counts, members)
}

// TestSet_PopAfterClone checks that a copy and its original pop
// independently, as BGSAVE's copy-on-write needs.
func TestSet_PopAfterClone(t *testing.T) {
	s := filledSet(100)
	s.Pop()
	c := s.Clone()
	for range 99 {
		s.Pop()
	}
	if s.Len() != 0 || c.Len() != 99 {
		t.Fatalf("Len got %d and %d, want 0 and 99", s.Len(), c.Len())
	}
	for range 99 {
		if m, ok := c.Pop(); !ok {
			t.Fatalf("Pop of the copy got %q,%v", m, ok)
		}
	}
}

// BenchmarkSetPopSparse pops and puts back one of the few members of a set
// that once had a million, whose map is therefore almost all empty slots.
func BenchmarkSetPopSparse(b *testing.B) {
	for _, left := range []int{1, 8, 9, 32} {
		b.Run(strconv.Itoa(left), func(b *testing.B) {
			s := filledSet(1_000_000)
			for i := left; i < 1_000_000; i++ {
				s.Rem(strconv.Itoa(i))
			}
			for b.Loop() {
				m, _ := s.Pop()
				s.Add(m)
			}
		})
	}
}

// BenchmarkSetPopDrain pops a set of n until it is empty.
func BenchmarkSetPopDrain(b *testing.B) {
	for _, n := range []int{100, 10_000, 1_000_000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			var s *Set
			b.ReportAllocs()
			for b.Loop() {
				if s == nil || s.Len() == 0 {
					b.StopTimer()
					s = filledSet(n)
					b.StartTimer()
				}
				s.Pop()
			}
		})
	}
}
