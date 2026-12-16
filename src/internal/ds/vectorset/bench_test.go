// Benchmarks of the HNSW graph and the Set write path on clustered vectors.

package vectorset

import (
	"math/rand/v2"
	"strconv"
	"testing"
)

// benchVectors returns n clustered vectors like cmd/vectorbench makes.
func benchVectors(n, dim int) [][]float32 {
	r := rand.New(rand.NewPCG(1, 2))
	centres := make([][]float32, 200)
	for i := range centres {
		centres[i] = make([]float32, dim)
		for j := range centres[i] {
			centres[i][j] = float32(r.NormFloat64())
		}
	}
	out := make([][]float32, n)
	for i := range out {
		c := centres[r.IntN(len(centres))]
		v := make([]float32, dim)
		for j := range v {
			v[j] = c[j] + float32(0.6*r.NormFloat64())
		}
		out[i] = v
	}
	return out
}

// benchGraph returns a Q8 graph with M 16 holding vecs.
func benchGraph(vecs [][]float32) graph {
	g := newGraph(len(vecs[0]), QuantQ8, 16)
	for _, v := range vecs {
		g.insert(v, 200)
	}
	return g
}

// BenchmarkSearchQ8 measures a graph search with EF 100 in 20,000 vectors.
func BenchmarkSearchQ8(b *testing.B) {
	vecs := benchVectors(21000, 384)
	g := benchGraph(vecs[:20000])
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		g.search(vecs[20000+i%1000], 100, nil, 0)
	}
}

// BenchmarkInsertQ8 measures a graph insert with EF 200 into 10,000 or more
// vectors.
func BenchmarkInsertQ8(b *testing.B) {
	vecs := benchVectors(20000, 384)
	g := benchGraph(vecs[:10000])
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		g.insert(vecs[10000+i%10000], 200)
	}
}

// BenchmarkSetUpdateQ8 replaces the vectors of existing elements through
// Set.Add, the path that carries the version and change-log hooks, with no
// change log installed.
func BenchmarkSetUpdateQ8(b *testing.B) {
	vecs := benchVectors(20000, 384)
	s := New(384, QuantQ8, 16, 0)
	names := make([]string, 10000)
	for i := range names {
		names[i] = "e" + strconv.Itoa(i)
		s.Add(names[i], vecs[i], 200, nil)
	}
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		s.Add(names[i%10000], vecs[10000+i%10000], 200, nil)
	}
}
