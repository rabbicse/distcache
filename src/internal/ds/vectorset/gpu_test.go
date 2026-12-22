// Tests of what the server needs to mirror a vector set in the GPU helper:
// the version counter, the change log replayed onto a mirror, the quantized
// query and the conversion of the helper's (slot, distance) answer.

package vectorset

import (
	"bytes"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/rabbicse/distcache/src/gpuproto"
)

// TestVersionBumps checks that every change of a stored vector raises the
// version and that attribute-only changes and misses do not.
func TestVersionBumps(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 8))
	s := New(8, QuantQ8, DefaultM, 0)
	step := func(what string, fn func(), wantBump bool) {
		t.Helper()
		before := s.Version()
		fn()
		if got := s.Version(); wantBump && got <= before {
			t.Fatalf("%s: version %d -> %d, want a bump", what, before, got)
		} else if !wantBump && got != before {
			t.Fatalf("%s: version %d -> %d, want unchanged", what, before, got)
		}
	}
	step("add new", func() { s.Add("a", randVec(r, 8), DefaultBuildEF, nil) }, true)
	step("add update", func() { s.Add("a", randVec(r, 8), DefaultBuildEF, nil) }, true)
	step("set attr", func() { s.SetAttr("a", `{"x":1}`) }, false)
	step("remove missing", func() { s.Remove("nope") }, false)
	step("remove", func() { s.Remove("a") }, true)
	fill(s, r, minPrepared)
	v := randVec(r, 8)
	p := s.PrepareAdd("prepared", v, DefaultBuildEF)
	if p == nil {
		t.Fatal("PrepareAdd returned nil")
	}
	step("add prepared", func() { s.AddPrepared(p, "prepared", v, DefaultBuildEF, nil) }, true)
	if s.UID() != s.Info().UID {
		t.Fatalf("UID %d, VINFO uid %d", s.UID(), s.Info().UID)
	}
}

// mirror is a test model of the helper's copy of a set: per slot, the live
// flag, the stored vector bytes and the Q8 range. A free slot is zeroed,
// which is what CopySlots reports for it.
type mirror struct {
	vb     int
	live   []bool
	vecs   []byte
	ranges []float32
}

// grow extends the mirror to hold slot.
func (m *mirror) grow(slot uint32) {
	for uint32(len(m.live)) <= slot {
		m.live = append(m.live, false)
		m.vecs = append(m.vecs, make([]byte, m.vb)...)
		m.ranges = append(m.ranges, 0)
	}
}

// put applies a MirrorPut.
func (m *mirror) put(t *testing.T, p *gpuproto.MirrorPut, q8 bool) {
	t.Helper()
	if len(p.Live) != len(p.Slots) || len(p.Vecs) != len(p.Slots)*m.vb {
		t.Fatalf("malformed put: %d slots, %d live, %d vector bytes", len(p.Slots), len(p.Live), len(p.Vecs))
	}
	if q8 && len(p.Ranges) != len(p.Slots) || !q8 && len(p.Ranges) != 0 {
		t.Fatalf("put has %d ranges for %d slots", len(p.Ranges), len(p.Slots))
	}
	for i, slot := range p.Slots {
		m.grow(slot)
		m.live[slot] = p.Live[i]
		copy(m.vecs[int(slot)*m.vb:], p.Vecs[i*m.vb:(i+1)*m.vb])
		if q8 {
			m.ranges[slot] = p.Ranges[i]
		}
	}
}

// free applies a MirrorFree.
func (m *mirror) free(f *gpuproto.MirrorFree) {
	for _, slot := range f.Slots {
		m.grow(slot)
		m.live[slot] = false
		clear(m.vecs[int(slot)*m.vb : int(slot+1)*m.vb])
		m.ranges[slot] = 0
	}
}

// snapshot returns a mirror holding a full CopySlots of s, copied in chunks
// of chunk slots.
func snapshot(t *testing.T, s *Set, chunk int) *mirror {
	t.Helper()
	m := &mirror{vb: s.g.vecBytes()}
	var p gpuproto.MirrorPut
	for first := 0; ; first += chunk {
		n := s.CopySlots(uint32(first), chunk, &p)
		if n == 0 {
			break
		}
		if n != len(p.Slots) || p.Slots[0] != uint32(first) {
			t.Fatalf("CopySlots(%d) = %d, put has %d slots from %v", first, n, len(p.Slots), p.Slots[:1])
		}
		m.put(t, &p, s.Quant() == QuantQ8)
	}
	if len(m.live) != s.Slots() {
		t.Fatalf("copied %d slots, set has %d", len(m.live), s.Slots())
	}
	return m
}

// equalMirrors fails the test unless a and b are the same byte for byte.
func equalMirrors(t *testing.T, got, want *mirror) {
	t.Helper()
	if !slices.Equal(got.live, want.live) {
		t.Fatalf("live flags differ (%d vs %d slots)", len(got.live), len(want.live))
	}
	if !bytes.Equal(got.vecs, want.vecs) {
		t.Fatal("vectors differ")
	}
	for i := range got.ranges {
		if math.Float32bits(got.ranges[i]) != math.Float32bits(want.ranges[i]) {
			t.Fatalf("slot %d: range %v, want %v", i, got.ranges[i], want.ranges[i])
		}
	}
}

// TestChangeLogReplays checks that an initial copy plus the drained change
// log rebuilds the set's current slots exactly, across adds, updates and
// removes, for both GPU quantizations.
func TestChangeLogReplays(t *testing.T) {
	for _, q := range []Quant{QuantQ8, QuantNone} {
		t.Run(q.String(), func(t *testing.T) {
			r := rand.New(rand.NewPCG(1, uint64(q)))
			const dim = 24
			s := New(dim, q, DefaultM, 0)
			fill(s, r, 2000)
			m := snapshot(t, s, 300)
			log := NewChangeLog(0)
			s.SetChangeLog(log)
			if s.ChangeLog() != log {
				t.Fatal("ChangeLog does not return the installed log")
			}
			next := 2000
			var put gpuproto.MirrorPut
			var free gpuproto.MirrorFree
			drain := func() {
				version, over := log.Drain(s, &put, &free)
				if over {
					t.Fatal("log overflowed")
				}
				if version != s.Version() {
					t.Fatalf("Drain version %d, set version %d", version, s.Version())
				}
				m.free(&free)
				m.put(t, &put, q == QuantQ8)
				if log.Pending() != 0 {
					t.Fatalf("%d changes pending after Drain", log.Pending())
				}
			}
			for i := range 500 {
				switch op := r.IntN(3); {
				case op == 0:
					s.Add(fmt.Sprintf("e%d", next), randVec(r, dim), DefaultBuildEF, nil)
					next++
				case op == 1:
					s.Add(fmt.Sprintf("e%d", r.IntN(next)), randVec(r, dim), DefaultBuildEF, nil)
				default:
					s.Remove(fmt.Sprintf("e%d", r.IntN(next)))
				}
				if i == 250 {
					drain()
				}
			}
			drain()
			equalMirrors(t, m, snapshot(t, s, 1<<20))
		})
	}
}

// TestChangeLogOverflow checks that a log stops recording once it holds
// maxPending slots, that Drain reports it and that the log then starts over.
func TestChangeLogOverflow(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	s := New(4, QuantQ8, MinM, 0)
	log := NewChangeLog(0)
	s.SetChangeLog(log)
	for i := range maxPending {
		s.Add(fmt.Sprintf("e%d", i), randVec(r, 4), 16, nil)
	}
	if log.Overflowed() || log.Pending() != maxPending {
		t.Fatalf("at maxPending: overflowed %v, %d pending", log.Overflowed(), log.Pending())
	}
	s.Add("one-more", randVec(r, 4), 16, nil)
	if !log.Overflowed() {
		t.Fatal("log did not overflow past maxPending")
	}
	var put gpuproto.MirrorPut
	var free gpuproto.MirrorFree
	if _, over := log.Drain(s, &put, &free); !over {
		t.Fatal("Drain did not report the overflow")
	}
	if log.Overflowed() || log.Pending() != 0 {
		t.Fatal("log not reset by Drain")
	}
	small := NewChangeLog(2)
	s.SetChangeLog(small)
	s.Remove("e1")
	s.Remove("e2")
	if small.Overflowed() {
		t.Fatal("limit 2 overflowed after 2 changes")
	}
	s.Remove("e3")
	if !small.Overflowed() {
		t.Fatal("limit 2 did not overflow after 3 changes")
	}
	s.SetChangeLog(nil)
	if s.ChangeLog() != nil {
		t.Fatal("log not removed")
	}
}

// rankSlots returns the live slots of m ordered by gpuproto.DistQ8 to the
// query, nearest first, with their distances.
func rankSlots(m *mirror, q []byte, qr float32) ([]uint32, []float32) {
	qv := int8s(q)
	var slots []uint32
	for s, live := range m.live {
		if live {
			slots = append(slots, uint32(s))
		}
	}
	dist := make(map[uint32]float32, len(slots))
	for _, s := range slots {
		dist[s] = gpuproto.DistQ8(qv, int8s(m.vecs[int(s)*m.vb:int(s+1)*m.vb]), qr, m.ranges[s])
	}
	slices.SortStableFunc(slots, func(a, b uint32) int {
		switch {
		case dist[a] < dist[b]:
			return -1
		case dist[a] > dist[b]:
			return 1
		}
		return 0
	})
	dists := make([]float32, len(slots))
	for i, s := range slots {
		dists[i] = dist[s]
	}
	return slots, dists
}

// int8s reinterprets stored Q8 bytes as int8s.
func int8s(b []byte) []int8 {
	out := make([]int8, len(b))
	for i, v := range b {
		out[i] = int8(v)
	}
	return out
}

// TestResultsFromSlotsMatchesTruth checks that ranking every live slot with
// the reference distance over QueryVector and passing the ranking through
// ResultsFromSlots gives what a linear-scan Search gives.
func TestResultsFromSlotsMatchesTruth(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	const dim = 32
	s := New(dim, QuantQ8, DefaultM, 0)
	vecs := fill(s, r, 2000)
	for i := 0; i < 2000; i += 7 {
		s.Remove(fmt.Sprintf("e%d", i))
		delete(vecs, fmt.Sprintf("e%d", i))
	}
	s.SetAttr("e1", `{"a":1}`)
	names := make([]string, 0, len(vecs))
	for n := range vecs {
		names = append(names, n)
	}
	slices.Sort(names)
	m := snapshot(t, s, 512)
	eps := float32(0.2)
	opts := []SearchOptions{{Count: 1}, {Count: 10}, {Count: 5000}, {Count: 10, Epsilon: &eps}, {Count: 5000, Epsilon: &eps}}
	for qi := range 50 {
		// Half the queries sit near an element so EPSILON keeps some.
		q := randVec(r, dim)
		if qi%2 == 0 {
			base := vecs[names[r.IntN(len(names))]]
			for i := range q {
				q[i] = base[i] + q[i]*0.1
			}
		}
		qd, qr := s.QueryVector(q)
		if len(qd) != dim {
			t.Fatalf("query is %d bytes, want %d", len(qd), dim)
		}
		slots, dists := rankSlots(m, qd, qr)
		byName := make(map[string]float32, len(slots))
		for i, sl := range slots {
			byName[s.g.nodes[sl].name] = dists[i]
		}
		for _, o := range opts {
			k := min(o.Count, len(slots))
			got, ok := s.ResultsFromSlots(slots[:k], dists[:k], o)
			if !ok {
				t.Fatal("ResultsFromSlots refused live slots")
			}
			want := s.Search(q, SearchOptions{Count: o.Count, Truth: true, Epsilon: o.Epsilon})
			if len(got) != len(want) {
				t.Fatalf("query %d count %d: %d results, want %d", qi, o.Count, len(got), len(want))
			}
			seen := make(map[string]bool, len(got))
			for i := range got {
				g, w := got[i], want[i]
				if math.Float32bits(g.Dist) != math.Float32bits(w.Dist) {
					t.Fatalf("query %d count %d result %d: dist %v, want %v", qi, o.Count, i, g.Dist, w.Dist)
				}
				if d, ok := byName[g.Name]; !ok || d != g.Dist || seen[g.Name] {
					t.Fatalf("query %d result %d: %q at %v (true %v, dup %v)", qi, i, g.Name, g.Dist, d, seen[g.Name])
				}
				seen[g.Name] = true
				if a, has := s.Attr(g.Name); g.HasAttr != has || g.Attr != a {
					t.Fatalf("result %q: attribute %q %v, want %q %v", g.Name, g.Attr, g.HasAttr, a, has)
				}
			}
		}
	}
	if _, ok := s.ResultsFromSlots([]uint32{0}, []float32{0}, SearchOptions{Count: 1}); ok {
		t.Fatal("ResultsFromSlots accepted the freed slot 0")
	}
	if _, ok := s.ResultsFromSlots([]uint32{uint32(s.Slots())}, []float32{0}, SearchOptions{Count: 1}); ok {
		t.Fatal("ResultsFromSlots accepted a slot past the end")
	}
}

// TestGPUQuantAndQuery checks the quantization mapping and that the query
// bytes are the stored form of the normalised query.
func TestGPUQuantAndQuery(t *testing.T) {
	cases := []struct {
		q    Quant
		want gpuproto.Quant
		ok   bool
	}{{QuantQ8, gpuproto.QuantQ8, true}, {QuantNone, gpuproto.QuantF32, true}, {QuantBin, 0, false}}
	for _, c := range cases {
		s := New(5, c.q, DefaultM, 0)
		if got, ok := s.GPUQuant(); got != c.want || ok != c.ok {
			t.Fatalf("%v: GPUQuant = %v %v, want %v %v", c.q, got, ok, c.want, c.ok)
		}
		if !c.ok {
			continue
		}
		vec := []float32{3, -1, 0.5, 2, -4}
		s.Add("x", vec, DefaultBuildEF, nil)
		raw, _ := s.Raw("x")
		data, qr := s.QueryVector(vec)
		if !bytes.Equal(data, raw.Data) || (c.q == QuantQ8 && qr != raw.QRange) {
			t.Fatalf("%v: query %v %v, stored %v %v", c.q, data, qr, raw.Data, raw.QRange)
		}
	}
}
