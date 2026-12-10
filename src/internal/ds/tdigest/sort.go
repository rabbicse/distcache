// Sorting of the node arrays. Nodes with equal means may carry different
// weights, and the order they end up in decides how they merge, so the order
// has to be the one t-digest-c's quicksort produces. That quicksort is
// quadratic on runs of equal values; past a work budget the remaining nodes
// are sorted by a stable O(n log n) sort instead.

package tdigest

import (
	"cmp"
	"math/bits"
	"slices"
)

// sortBudget is the number of partition steps allowed for any input, enough
// for the quadratic worst case of a digest with compression 200.
const sortBudget = 1 << 20

// nodes is the pair of parallel arrays being sorted.
type nodes struct {
	means   []float64
	weights []int64
	// budget is the number of partition steps left.
	budget int
}

// swap exchanges nodes i and j.
func (s *nodes) swap(i, j int) {
	s.means[i], s.means[j] = s.means[j], s.means[i]
	s.weights[i], s.weights[j] = s.weights[j], s.weights[i]
}

// sortNodes sorts both arrays by mean.
func sortNodes(means []float64, weights []int64) {
	n := len(means)
	s := nodes{means: means, weights: weights, budget: max(sortBudget, 8*n*bits.Len(uint(n)))}
	if !s.quicksort(0, n-1) {
		s.stableSort()
	}
}

// quicksort is td_qsort on the inclusive range [start, end]: Lomuto partition
// around the middle element. It reports false when the budget ran out. It
// recurses into the smaller side only; the two sides are independent, so the
// result does not depend on their order.
func (s *nodes) quicksort(start, end int) bool {
	for start < end {
		if end-start == 1 {
			if s.means[start] > s.means[end] {
				s.swap(start, end)
			}
			return true
		}
		if s.budget -= end - start; s.budget < 0 {
			return false
		}
		p := s.partition(start, end, (start+end)/2)
		if p-start < end-p {
			if !s.quicksort(start, p-1) {
				return false
			}
			start = p + 1
		} else {
			if !s.quicksort(p+1, end) {
				return false
			}
			end = p - 1
		}
	}
	return true
}

// partition moves the nodes with a mean below the pivot's before it and
// returns the pivot's new index.
func (s *nodes) partition(start, end, pivot int) int {
	v := s.means[pivot]
	s.swap(pivot, end)
	i := start - 1
	for j := start; j < end; j++ {
		if s.means[j] < v {
			i++
			s.swap(i, j)
		}
	}
	s.swap(i+1, end)
	return i + 1
}

// stableSort sorts all nodes by mean, keeping the order of equal ones.
func (s *nodes) stableSort() {
	type node struct {
		mean   float64
		weight int64
	}
	all := make([]node, len(s.means))
	for i := range all {
		all[i] = node{s.means[i], s.weights[i]}
	}
	slices.SortStableFunc(all, func(a, b node) int { return cmp.Compare(a.mean, b.mean) })
	for i, n := range all {
		s.means[i], s.weights[i] = n.mean, n.weight
	}
}
