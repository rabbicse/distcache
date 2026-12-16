// Exact cosine ground truth: brute-force top-k, the agreement between two
// truths, and the truth command that writes a truth file next to a dataset.

package datasets

import (
	"container/heap"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
)

// TruthSource computes the exact cosine top-k of every query over base: row i
// holds the indexes of the k base vectors most similar to queries[i], most
// similar first, ties broken by the lower index. It is the seam where another
// implementation (a GPU one, say) can replace CPUTruth.
type TruthSource func(base, queries [][]float32, k int) ([][]int32, error)

// CPUTruth returns a TruthSource that runs Truth on workers goroutines.
func CPUTruth(workers int) TruthSource {
	return func(base, queries [][]float32, k int) ([][]int32, error) {
		return Truth(base, queries, k, workers), nil
	}
}

// Truth computes the exact cosine top-k of every query over base by brute
// force, splitting the queries across workers goroutines (workers <= 0 uses
// one per CPU). Vectors are normalised on copies; a zero vector has
// similarity 0 with everything. Rows are most similar first, ties broken by
// the lower index; k is capped at len(base).
func Truth(base, queries [][]float32, k, workers int) [][]int32 {
	k = min(k, len(base))
	out := make([][]int32, len(queries))
	if k <= 0 || len(queries) == 0 {
		for i := range out {
			out[i] = []int32{}
		}
		return out
	}
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	workers = min(workers, len(queries))
	dims := len(base[0])
	flat := normalise(base, dims)

	var next atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h := make(topK, 0, k)
			q := make([]float32, dims)
			for {
				i := int(next.Add(1) - 1)
				if i >= len(queries) {
					return
				}
				normaliseInto(q, queries[i])
				h = h[:0]
				for b := range len(base) {
					s := dot(q, flat[b*dims:(b+1)*dims])
					if len(h) < k {
						heap.Push(&h, scored{s, int32(b)})
					} else if better(scored{s, int32(b)}, h[0]) {
						h[0] = scored{s, int32(b)}
						heap.Fix(&h, 0)
					}
				}
				row := make([]int32, len(h))
				for j := len(h) - 1; j >= 0; j-- {
					row[j] = heap.Pop(&h).(scored).index
				}
				out[i] = row
			}
		}()
	}
	wg.Wait()
	return out
}

// normalise returns the vectors of v scaled to unit length, packed one after
// another into one slice of len(v)*dims values.
func normalise(v [][]float32, dims int) []float32 {
	flat := make([]float32, len(v)*dims)
	for i, x := range v {
		normaliseInto(flat[i*dims:(i+1)*dims], x)
	}
	return flat
}

// normaliseInto writes src scaled to unit length into dst; a zero vector is
// copied as zeros.
func normaliseInto(dst, src []float32) {
	var sum float64
	for _, x := range src {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		clear(dst)
		return
	}
	inv := 1 / math.Sqrt(sum)
	for j, x := range src {
		dst[j] = float32(float64(x) * inv)
	}
}

// dot returns the dot product of a and b, accumulated in float64.
func dot(a, b []float32) float64 {
	var s float64
	for j, x := range a {
		s += float64(x) * float64(b[j])
	}
	return s
}

// scored is a base vector index with its similarity to a query.
type scored struct {
	sim   float64
	index int32
}

// better reports whether a ranks before b: higher similarity, or equal
// similarity and lower index.
func better(a, b scored) bool {
	if a.sim != b.sim {
		return a.sim > b.sim
	}
	return a.index < b.index
}

// topK is a min-heap with the worst-ranked candidate at the root, so the k
// best seen so far stay in it.
type topK []scored

func (h topK) Len() int           { return len(h) }
func (h topK) Less(i, j int) bool { return better(h[j], h[i]) }
func (h topK) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *topK) Push(x any)        { *h = append(*h, x.(scored)) }
func (h *topK) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

// Agreement returns the mean share of a[i][:k] found in b[i][:k], over the
// rows both have. Rows shorter than k are compared over their own length; a
// row with no entries in a counts for nothing, in the sum and in the divisor.
func Agreement(a, b [][]int32, k int) float64 {
	rows := min(len(a), len(b))
	if rows == 0 || k <= 0 {
		return 0
	}
	var total float64
	counted := 0
	for i := range rows {
		x := a[i][:min(k, len(a[i]))]
		y := b[i][:min(k, len(b[i]))]
		if len(x) == 0 {
			continue
		}
		in := make(map[int32]struct{}, len(y))
		for _, v := range y {
			in[v] = struct{}{}
		}
		hits := 0
		for _, v := range x {
			if _, ok := in[v]; ok {
				hits++
			}
		}
		total += float64(hits) / float64(len(x))
		counted++
	}
	if counted == 0 {
		return 0
	}
	return total / float64(counted)
}

// Files inside a prepared dataset directory.
const (
	BaseFile        = "base.fvecs"
	QueryFile       = "query.fvecs"
	GroundTruthFile = "groundtruth.ivecs"
)

// AgreementK is the depth at which the lab's truth is compared with a
// dataset's shipped ground truth.
const AgreementK = 10

// TruthOptions are the inputs of the truth command.
type TruthOptions struct {
	// Dir is the dataset directory holding base.fvecs and query.fvecs.
	Dir string
	// N is how many base vectors to use, the first ones; 0 means all.
	N int
	// Queries is how many queries to use, the first ones; fewer if the file
	// has fewer.
	Queries int
	// K is the requested depth; it is capped at N, but the file name keeps it.
	K int
	// Source computes the truth; nil means CPUTruth with one worker per CPU.
	Source TruthSource
	// Metric is the distance of the dataset's shipped ground truth; the
	// agreement with it is recorded only for "angular". Empty means the
	// metric of the known dataset named in the manifest.
	Metric string
}

// RunTruth is the truth command: it computes the exact cosine truth for the
// dataset in o.Dir, writes it as TruthName(N, K), and records it in the
// directory's manifest (creating one named after the directory if there is
// none), replacing any earlier entry for the same file.
func RunTruth(o TruthOptions) (TruthFile, error) {
	if o.N < 0 || o.Queries <= 0 || o.K <= 0 {
		return TruthFile{}, fmt.Errorf("truth: need n >= 0, queries > 0 and k > 0 (got n=%d queries=%d k=%d)", o.N, o.Queries, o.K)
	}
	src := o.Source
	if src == nil {
		src = CPUTruth(0)
	}

	// Read one vector past N to learn whether N is the whole base.
	limit := 0
	if o.N > 0 {
		limit = o.N + 1
	}
	base, err := readFvecsFile(filepath.Join(o.Dir, BaseFile), limit)
	if err != nil {
		return TruthFile{}, err
	}
	n := o.N
	switch {
	case n == 0:
		n = len(base)
	case len(base) < n:
		return TruthFile{}, fmt.Errorf("truth: %s has %d vectors, fewer than n=%d", BaseFile, len(base), n)
	}
	full := len(base) == n
	base = base[:n]
	if n == 0 {
		return TruthFile{}, fmt.Errorf("truth: %s is empty", BaseFile)
	}
	queries, err := readFvecsFile(filepath.Join(o.Dir, QueryFile), o.Queries)
	if err != nil {
		return TruthFile{}, err
	}
	if len(queries) == 0 {
		return TruthFile{}, fmt.Errorf("truth: %s is empty", QueryFile)
	}
	if len(queries[0]) != len(base[0]) {
		return TruthFile{}, fmt.Errorf("truth: queries have %d dimensions, base vectors %d", len(queries[0]), len(base[0]))
	}

	k := min(o.K, n)
	rows, err := src(base, queries, k)
	if err != nil {
		return TruthFile{}, fmt.Errorf("truth: %w", err)
	}
	if len(rows) != len(queries) {
		return TruthFile{}, fmt.Errorf("truth: source returned %d rows for %d queries", len(rows), len(queries))
	}

	m, err := ReadManifest(o.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		m = Manifest{Name: filepath.Base(filepath.Clean(o.Dir)), Dims: len(base[0])}
		if full {
			m.Base = n
		}
	} else if err != nil {
		return TruthFile{}, err
	}

	tf := TruthFile{File: TruthName(n, o.K), N: n, Queries: len(queries), K: k}
	metric := o.Metric
	if metric == "" {
		if d, ok := Lookup(m.Name); ok {
			metric = d.Metric
		}
	}
	if metric == "angular" && full {
		shipped, err := readIvecsFile(filepath.Join(o.Dir, GroundTruthFile), len(queries))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return TruthFile{}, err
		}
		if err == nil {
			tf.ShippedAgreement = Agreement(rows, shipped, AgreementK)
		}
	}

	err = writeFileAtomic(filepath.Join(o.Dir, tf.File), func(f *os.File) error {
		return WriteIvecs(f, rows)
	})
	if err != nil {
		return TruthFile{}, err
	}

	kept := m.Truth[:0]
	for _, t := range m.Truth {
		if t.File != tf.File {
			kept = append(kept, t)
		}
	}
	m.Truth = append(kept, tf)
	sort.Slice(m.Truth, func(i, j int) bool { return m.Truth[i].File < m.Truth[j].File })
	if err := WriteManifest(o.Dir, m); err != nil {
		return TruthFile{}, err
	}
	return tf, nil
}

// readFvecsFile reads up to limit vectors from the fvecs file at path.
func readFvecsFile(path string, limit int) ([][]float32, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	v, err := ReadFvecs(f, limit)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return v, nil
}

// readIvecsFile reads up to limit vectors from the ivecs file at path.
func readIvecsFile(path string, limit int) ([][]int32, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	v, err := ReadIvecs(f, limit)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return v, nil
}
