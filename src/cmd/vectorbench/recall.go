// This file computes exact cosine nearest neighbours by brute force, splits
// the ids over tenants, and scores VSIM replies as recall@k.

package main

import (
	"math"
	"runtime"
	"strconv"
	"sync"
)

// dot returns the dot product of a and b, which have the same length.
func dot(a, b []float32) float32 {
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+4 <= len(a); i += 4 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	for ; i < len(a); i++ {
		s0 += a[i] * b[i]
	}
	return s0 + s1 + s2 + s3
}

// invNorms returns 1/|v| for each of the flattened vectors, or 0 for a zero
// vector, so cosine similarity is a dot product times two of these.
func invNorms(flat []float32, dim int) []float32 {
	out := make([]float32, len(flat)/dim)
	for i := range out {
		v := flat[i*dim : (i+1)*dim]
		if n := math.Sqrt(float64(dot(v, v))); n > 0 {
			out[i] = float32(1 / n)
		}
	}
	return out
}

// topK returns the ids among cands whose vectors in base (flattened, dim
// dimensions, with inverse norms inv) are most cosine-similar to q, most
// similar first. Equal scores keep the lower id first.
func topK(q, base, inv []float32, dim int, cands []int, k int) []int {
	type hit struct {
		id    int
		score float32
	}
	best := make([]hit, 0, k+1)
	for _, id := range cands {
		s := dot(q, base[id*dim:(id+1)*dim]) * inv[id]
		if len(best) == k && s <= best[k-1].score {
			continue
		}
		pos := len(best)
		for pos > 0 && best[pos-1].score < s {
			pos--
		}
		best = append(best, hit{})
		copy(best[pos+1:], best[pos:])
		best[pos] = hit{id, s}
		if len(best) > k {
			best = best[:k]
		}
	}
	out := make([]int, len(best))
	for i, h := range best {
		out[i] = h.id
	}
	return out
}

// exactNeighbours computes the exact top k for every query on all CPUs.
// candsFor returns the ids query i may match (its tenant, after the filter).
func exactNeighbours(d *dataset, k int, candsFor func(q int) []int) [][]int {
	inv := invNorms(d.base[:d.n*d.dim], d.dim)
	out := make([][]int, d.numQueries())
	next := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for q := range next {
				// The query's own norm does not change the order.
				out[q] = topK(d.query(q), d.base, inv, d.dim, candsFor(q), k)
			}
		})
	}
	for q := range out {
		next <- q
	}
	close(next)
	wg.Wait()
	return out
}

// tenantOf returns the tenant (vector-set key) that id i belongs to: ids
// are dealt round-robin, so tenant t holds t, t+keys, t+2*keys, ...
func tenantOf(i, keys int) int { return i % keys }

// tenantMembers returns the ids below n in tenant t of keys that keep
// accepts (keep nil accepts all).
func tenantMembers(n, keys, t int, keep func(int) bool) []int {
	var out []int
	for i := t; i < n; i += keys {
		if keep == nil || keep(i) {
			out = append(out, i)
		}
	}
	return out
}

// recallAt returns how many of the first k exact ids appear among the
// element names VSIM returned (decimal ids), and how many were wanted: k,
// or fewer when fewer than k elements qualify.
func recallAt(got []string, exact []int, k int) (hits, want int) {
	if len(exact) > k {
		exact = exact[:k]
	}
	seen := make(map[int]bool, len(got))
	for _, g := range got {
		if id, err := strconv.Atoi(g); err == nil {
			seen[id] = true
		}
	}
	for _, id := range exact {
		if seen[id] {
			hits++
		}
	}
	return hits, len(exact)
}

// recallTally accumulates recall over many queries.
type recallTally struct {
	sum     float64 // sum of per-query recall
	queries int     // queries that had at least one exact neighbour
}

// add scores one query; a query with no qualifying element is not counted.
func (t *recallTally) add(got []string, exact []int, k int) {
	hits, want := recallAt(got, exact, k)
	if want == 0 {
		return
	}
	t.sum += float64(hits) / float64(want)
	t.queries++
}

// mean returns the mean per-query recall, or NaN when no query counted.
func (t recallTally) mean() float64 {
	if t.queries == 0 {
		return math.NaN()
	}
	return t.sum / float64(t.queries)
}

// gtToInts converts -gt rows to ids.
func gtToInts(rows [][]int32) [][]int {
	out := make([][]int, len(rows))
	for i, r := range rows {
		out[i] = make([]int, len(r))
		for j, v := range r {
			out[i][j] = int(v)
		}
	}
	return out
}
