// Priority queues and visit marks for the HNSW searches.

package vectorset

import (
	"cmp"
	"slices"
	"sync"
)

// maxCandidates caps the queue of nodes still to expand during a layer
// search, as HNSW_MAX_CANDIDATES does: the farthest candidate is dropped
// when a nearer one arrives at a full queue.
const maxCandidates = 256

// cand is a node and its distance from the query.
type cand struct {
	slot uint32
	dist float32
}

// candQueue keeps up to cap candidates sorted by decreasing distance, so the
// nearest is popped from the end in O(1), like Redis's pqueue.
type candQueue struct {
	items []cand
	cap   int
}

func (q *candQueue) reset(capacity int) {
	q.items, q.cap = q.items[:0], capacity
}

// push adds a candidate, dropping the farthest when the queue is full; a
// candidate no nearer than the farthest of a full queue is ignored.
func (q *candQueue) push(slot uint32, d float32) {
	n := len(q.items)
	if n < q.cap {
		q.items = append(q.items, cand{})
		i := n
		for i > 0 && q.items[i-1].dist < d {
			q.items[i] = q.items[i-1]
			i--
		}
		q.items[i] = cand{slot, d}
		return
	}
	if n == 0 || !(d < q.items[0].dist) {
		return
	}
	i := 0
	for i < n-1 && q.items[i+1].dist > d {
		q.items[i] = q.items[i+1]
		i++
	}
	q.items[i] = cand{slot, d}
}

// pop removes and returns the nearest candidate.
func (q *candQueue) pop() cand {
	c := q.items[len(q.items)-1]
	q.items = q.items[:len(q.items)-1]
	return c
}

// resultHeap keeps the cap nearest results in a max-heap by distance: the
// farthest is at the root, where a nearer arrival replaces it in O(log cap).
// seq orders equal distances, earlier pushes first.
type resultHeap struct {
	items []resItem
	cap   int
	seq   uint32
}

// resItem is a heap entry.
type resItem struct {
	cand
	seq uint32
}

// farther reports whether a sorts after b in the result order.
func (a resItem) farther(b resItem) bool {
	if a.dist != b.dist {
		return a.dist > b.dist
	}
	return a.seq > b.seq
}

func (h *resultHeap) reset(capacity int) {
	h.items, h.cap, h.seq = h.items[:0], capacity, 0
}

func (h *resultHeap) len() int { return len(h.items) }

// max returns the distance of the farthest result, +Inf when empty.
func (h *resultHeap) max() float32 {
	if len(h.items) == 0 {
		return inf32
	}
	return h.items[0].dist
}

// push adds a result, evicting the farthest from a full heap; a result no
// nearer than the farthest of a full heap is ignored.
func (h *resultHeap) push(slot uint32, d float32) {
	h.seq++
	it := resItem{cand{slot, d}, h.seq}
	if len(h.items) < h.cap {
		h.items = append(h.items, it)
		h.up(len(h.items) - 1)
		return
	}
	if len(h.items) == 0 || !(d < h.items[0].dist) {
		return
	}
	h.items[0] = it
	h.down(0)
}

func (h *resultHeap) up(i int) {
	for i > 0 {
		p := (i - 1) / 2
		if !h.items[i].farther(h.items[p]) {
			return
		}
		h.items[i], h.items[p] = h.items[p], h.items[i]
		i = p
	}
}

func (h *resultHeap) down(i int) {
	n := len(h.items)
	for {
		l := 2*i + 1
		if l >= n {
			return
		}
		m := l
		if r := l + 1; r < n && h.items[r].farther(h.items[l]) {
			m = r
		}
		if !h.items[m].farther(h.items[i]) {
			return
		}
		h.items[i], h.items[m] = h.items[m], h.items[i]
		i = m
	}
}

// sorted returns the results nearest first in a new slice.
func (h *resultHeap) sorted() []cand {
	items := slices.Clone(h.items)
	slices.SortFunc(items, func(a, b resItem) int {
		if a.farther(b) {
			return 1
		}
		if b.farther(a) {
			return -1
		}
		return cmp.Compare(a.slot, b.slot)
	})
	out := make([]cand, len(items))
	for i, it := range items {
		out[i] = it.cand
	}
	return out
}

// searchState is the scratch memory of one search: visit marks for every
// slot, and the two queues. Searches running concurrently on one set (VSIM
// under a shared shard lock) each take their own from a pool, so reading a
// set never writes to it.
type searchState struct {
	marks []uint32
	gen   uint32
	cands candQueue
	res   resultHeap
}

var searchPool = sync.Pool{New: func() any { return new(searchState) }}

// getSearch returns a search state with marks for n slots.
func getSearch(n int) *searchState {
	s := searchPool.Get().(*searchState)
	if len(s.marks) < n {
		s.marks = make([]uint32, n+n/4)
		s.gen = 0
	}
	return s
}

// putSearch returns s to the pool unless its marks are very large.
func putSearch(s *searchState) {
	if len(s.marks) <= 1<<24 {
		searchPool.Put(s)
	}
}

// begin starts a new visit generation.
func (s *searchState) begin() {
	s.gen++
	if s.gen == 0 {
		clear(s.marks)
		s.gen = 1
	}
}

// visit marks slot and reports whether it was already visited in this
// generation.
func (s *searchState) visit(slot uint32) bool {
	if s.marks[slot] == s.gen {
		return true
	}
	s.marks[slot] = s.gen
	return false
}
