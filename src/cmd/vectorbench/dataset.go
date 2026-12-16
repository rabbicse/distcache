// This file reads the fvecs/ivecs files that ann-benchmarks and the
// TEXMEX corpus (SIFT, GloVe exports) use, and generates the synthetic data
// vectorbench uses when no file is given.

package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
)

// maxDim bounds the dimension read from a file header, so a corrupt or
// foreign file fails with a clear error instead of a huge allocation.
const maxDim = 1 << 16

// readVecs reads vectors in the fvecs/ivecs layout: per vector a
// little-endian int32 dimension, then that many 4-byte little-endian words,
// which decode converts. It reads at most limit vectors (all when limit <= 0)
// and returns them flattened, with their dimension.
func readVecs[T any](r io.Reader, limit int, decode func(uint32) T) ([]T, int, error) {
	var (
		out  []T
		dim  int
		hdr  [4]byte
		body []byte
	)
	for i := 0; limit <= 0 || i < limit; i++ {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, 0, fmt.Errorf("vector %d: truncated dimension header", i)
		}
		d := int(int32(binary.LittleEndian.Uint32(hdr[:])))
		if d <= 0 || d > maxDim {
			return nil, 0, fmt.Errorf("vector %d: invalid dimension %d (corrupt file, or not fvecs/ivecs)", i, d)
		}
		if dim == 0 {
			dim = d
			body = make([]byte, 4*dim)
		} else if d != dim {
			return nil, 0, fmt.Errorf("vector %d: dimension %d differs from the first vector's %d", i, d, dim)
		}
		if n, err := io.ReadFull(r, body); err != nil {
			return nil, 0, fmt.Errorf("vector %d: truncated: got %d of %d bytes", i, n, len(body))
		}
		for j := range dim {
			out = append(out, decode(binary.LittleEndian.Uint32(body[4*j:])))
		}
	}
	if dim == 0 {
		return nil, 0, errors.New("no vectors")
	}
	return out, dim, nil
}

// vecFile is the content read from one fvecs or ivecs file.
type vecFile[T any] struct {
	data  []T // the vectors read, flattened
	dim   int // dimension of every vector
	total int // vectors in the whole file, read or not
}

// readVecFile reads up to limit vectors (all when limit <= 0) from path and
// checks that the file size is a whole number of vectors.
func readVecFile[T any](path string, limit int, decode func(uint32) T) (vecFile[T], error) {
	f, err := os.Open(path)
	if err != nil {
		return vecFile[T]{}, err
	}
	defer func() { _ = f.Close() }() // best-effort: the file was only read
	st, err := f.Stat()
	if err != nil {
		return vecFile[T]{}, err
	}
	data, dim, err := readVecs(bufio.NewReaderSize(f, 1<<20), limit, decode)
	if err != nil {
		return vecFile[T]{}, fmt.Errorf("%s: %w", path, err)
	}
	per := int64(4 + 4*dim)
	if st.Size()%per != 0 {
		return vecFile[T]{}, fmt.Errorf("%s: size %d is not a multiple of %d bytes per %d-dimension vector: truncated or corrupt",
			path, st.Size(), per, dim)
	}
	return vecFile[T]{data: data, dim: dim, total: int(st.Size() / per)}, nil
}

// readFvecs reads float32 vectors from an .fvecs file.
func readFvecs(path string, limit int) (vecFile[float32], error) {
	return readVecFile(path, limit, math.Float32frombits)
}

// readIvecs reads int32 vectors (ground-truth neighbour ids) from an .ivecs
// file.
func readIvecs(path string, limit int) (vecFile[int32], error) {
	return readVecFile(path, limit, func(u uint32) int32 { return int32(u) })
}

// dataset is the data one benchmark run uses.
type dataset struct {
	name    string      // shown in the output and the CSV
	dim     int         // dimensions per vector
	n       int         // vectors loaded into the server, ids 0..n-1
	total   int         // train vectors in the source (n for random data)
	base    []float32   // stored train vectors, flattened; at least n
	queries []float32   // query vectors, flattened
	gt      [][]int32   // neighbour ids per query from -gt, or nil
	centres [][]float64 // cluster centres of random data, nil for files
}

// vec returns stored train vector i.
func (d *dataset) vec(i int) []float32 { return d.base[i*d.dim : (i+1)*d.dim] }

// stored is the number of train vectors held in memory.
func (d *dataset) stored() int { return len(d.base) / d.dim }

// query returns query vector i.
func (d *dataset) query(i int) []float32 { return d.queries[i*d.dim : (i+1)*d.dim] }

// numQueries is the number of query vectors.
func (d *dataset) numQueries() int { return len(d.queries) / d.dim }

// extraVector fills dst with the vector for id i >= n, written during the
// mixed phase: the next unloaded train vector while the file has one, else
// a new vector from the random clusters, else a jittered copy of a stored
// train vector so the data keeps the file's distribution.
func (d *dataset) extraVector(i int, r *rand.Rand, dst []float32) {
	switch {
	case i < d.stored():
		copy(dst, d.vec(i))
	case d.centres != nil:
		randomVector(r, d.centres, dst)
	default:
		src := d.vec(i % d.n)
		for j, x := range src {
			dst[j] = x * float32(1+0.05*r.NormFloat64())
		}
	}
}

// newCentres returns count random cluster centres of dim dimensions.
func newCentres(r *rand.Rand, count, dim int) [][]float64 {
	centres := make([][]float64, count)
	for i := range centres {
		centres[i] = make([]float64, dim)
		for j := range centres[i] {
			centres[i][j] = r.NormFloat64()
		}
	}
	return centres
}

// randomVector fills dst with a random centre plus noise, the shape real
// embeddings have.
func randomVector(r *rand.Rand, centres [][]float64, dst []float32) {
	c := centres[r.IntN(len(centres))]
	for j, x := range c {
		dst[j] = float32(x + 0.6*r.NormFloat64())
	}
}

// randomVectors returns n flattened random vectors.
func randomVectors(r *rand.Rand, centres [][]float64, n int) []float32 {
	dim := len(centres[0])
	out := make([]float32, n*dim)
	for i := range n {
		randomVector(r, centres, out[i*dim:(i+1)*dim])
	}
	return out
}

// appendFP32 appends v to dst as the little-endian FP32 blob VADD and VSIM
// take.
func appendFP32(dst []byte, v []float32) []byte {
	for _, x := range v {
		dst = binary.LittleEndian.AppendUint32(dst, math.Float32bits(x))
	}
	return dst
}
