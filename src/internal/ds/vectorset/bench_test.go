package vectorset

import (
	"math/rand/v2"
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

func benchGraph(vecs [][]float32) graph {
	g := newGraph(len(vecs[0]), QuantQ8, 16)
	for _, v := range vecs {
		g.insert(v, 200)
	}
	return g
}

func BenchmarkSearchQ8(b *testing.B) {
	vecs := benchVectors(21000, 384)
	g := benchGraph(vecs[:20000])
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		g.search(vecs[20000+i%1000], 100, nil, 0)
	}
}

func BenchmarkInsertQ8(b *testing.B) {
	vecs := benchVectors(20000, 384)
	g := benchGraph(vecs[:10000])
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		g.insert(vecs[10000+i%10000], 200)
	}
}
