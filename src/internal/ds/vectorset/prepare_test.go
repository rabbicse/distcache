package vectorset

import (
	"bytes"
	"strconv"
	"sync"
	"testing"
)

// filled returns a Q8 set holding the first n vectors as e0, e1, ...
func filled(vecs [][]float32, n int) *Set {
	s := New(len(vecs[0]), QuantQ8, 16, 0)
	for i, v := range vecs[:n] {
		s.Add("e"+strconv.Itoa(i), v, DefaultBuildEF, nil)
	}
	return s
}

// checkGraph fails the test unless the set survives an encode and decode,
// which checks every link of the graph.
func checkGraph(t *testing.T, s *Set) {
	t.Helper()
	var b bytes.Buffer
	if err := s.WriteEncoded(&b); err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(bytes.NewReader(b.Bytes()), int64(b.Len())); err != nil {
		t.Fatalf("graph is broken: %v", err)
	}
}

// graphRecall is the share of the true 10 nearest that the graph search finds.
func graphRecall(s *Set, queries [][]float32) float64 {
	found, total := 0, 0
	for _, q := range queries {
		truth := map[string]bool{}
		for _, r := range s.Search(q, SearchOptions{Count: 10, Truth: true}) {
			truth[r.Name] = true
		}
		total += len(truth)
		for _, r := range s.Search(q, SearchOptions{Count: 10}) {
			if truth[r.Name] {
				found++
			}
		}
	}
	return float64(found) / float64(total)
}

func TestPrepareAdd(t *testing.T) {
	vecs := benchVectors(minPrepared+20, 32)
	next := vecs[minPrepared+1:]

	small := filled(vecs, minPrepared-1)
	if small.PrepareAdd("new", next[0], DefaultBuildEF) != nil {
		t.Error("a small set was prepared")
	}

	s := filled(vecs, minPrepared+1)
	if s.PrepareAdd("e0", next[0], DefaultBuildEF) != nil {
		t.Error("an existing element was prepared")
	}

	attr := `{"a":1}`
	p := s.PrepareAdd("plain", next[0], DefaultBuildEF)
	if p == nil || !s.g.stillThere(p) {
		t.Fatal("no usable preparation")
	}
	if !s.AddPrepared(p, "plain", next[0], DefaultBuildEF, &attr) {
		t.Fatal("AddPrepared did not add")
	}
	if got, ok := s.Attr("plain"); !ok || got != attr {
		t.Errorf("attribute = %q, %v", got, ok)
	}
	if links, _ := s.Links("plain"); len(links) == 0 || len(links[len(links)-1]) == 0 {
		t.Error("the new element has no links")
	}

	// A candidate removed in between.
	p = s.PrepareAdd("removed", next[1], DefaultBuildEF)
	s.Remove(s.g.nodes[p.found[0][0].slot].name)
	if s.g.stillThere(p) {
		t.Error("a removed candidate went unnoticed")
	}
	if !s.AddPrepared(p, "removed", next[1], DefaultBuildEF, nil) || !s.Has("removed") {
		t.Fatal("not added after a candidate was removed")
	}

	// A candidate given a new vector in between: it may reuse its slot.
	p = s.PrepareAdd("updated", next[2], DefaultBuildEF)
	s.Add(s.g.nodes[p.found[0][0].slot].name, next[3], DefaultBuildEF, nil)
	if s.g.stillThere(p) {
		t.Error("an updated candidate went unnoticed")
	}
	s.AddPrepared(p, "updated", next[2], DefaultBuildEF, nil)

	// The element added by someone else in between.
	p = s.PrepareAdd("twice", next[4], DefaultBuildEF)
	s.Add("twice", next[5], DefaultBuildEF, nil)
	n := s.Len()
	if s.AddPrepared(p, "twice", next[4], DefaultBuildEF, nil) || s.Len() != n {
		t.Error("an element was added twice")
	}

	// Prepared on another set: the key was replaced.
	p = s.PrepareAdd("moved", next[6], DefaultBuildEF)
	other := s.Clone()
	if !other.AddPrepared(p, "moved", next[6], DefaultBuildEF, nil) || !other.Has("moved") || s.Has("moved") {
		t.Error("preparation of one set applied to another")
	}

	checkGraph(t, s)
	checkGraph(t, other)
}

// Many writers preparing under a read lock while others add and remove must
// leave a sound graph that still finds its neighbours.
func TestPrepareAddConcurrent(t *testing.T) {
	const start, writers, each, removed = 1500, 8, 200, 300
	vecs := benchVectors(start+writers*each+50, 32)
	s := filled(vecs, start)
	var mu sync.RWMutex
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for i := range each {
				v := vecs[start+w*each+i]
				name := "w" + strconv.Itoa(w) + "-" + strconv.Itoa(i)
				mu.RLock()
				p := s.PrepareAdd(name, v, DefaultBuildEF)
				mu.RUnlock()
				mu.Lock()
				ok := s.AddPrepared(p, name, v, DefaultBuildEF, nil)
				mu.Unlock()
				if !ok {
					t.Errorf("%s not added", name)
				}
			}
		})
	}
	wg.Go(func() {
		for i := range removed {
			mu.Lock()
			s.Remove("e" + strconv.Itoa(i*3))
			mu.Unlock()
		}
	})
	wg.Wait()
	if want := start + writers*each - removed; s.Len() != want {
		t.Fatalf("Len = %d, want %d", s.Len(), want)
	}
	checkGraph(t, s)
	if r := graphRecall(s, vecs[len(vecs)-50:]); r < 0.9 {
		t.Errorf("recall %.3f, want at least 0.9", r)
	}
}
