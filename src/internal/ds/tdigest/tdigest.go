// Package tdigest implements the merging t-digest behind the TDIGEST.*
// commands. It behaves like the t-digest-c library RedisBloom 8.4 builds on:
// the same buffer capacity, sort order, merge rule and interpolation, so that
// the same commands give the same numbers, including upstream's corner cases.
//
// New observations are buffered as unmerged nodes and merged into sorted
// centroids when the buffer fills, or when a query needs them. A query
// therefore changes the digest, while the server runs queries under a shared
// lock: every method takes the digest's mutex.
//
// Products that feed an addition are wrapped in float64() conversions, which
// forbids the compiler to fuse them into one multiply-add. Without that a
// master on arm64 and a replica on amd64 would round differently.
package tdigest

import (
	"errors"
	"math"
	"sync"
)

// MaxBytes caps the memory of one digest at capacity, in bytes. It bounds the
// compression parameter, both for new digests and for decoded ones.
const MaxBytes = 1 << 30

// nodeBytes is the memory of one node: a mean and a weight.
const nodeBytes = 16

var (
	// ErrCompression is returned for a compression that is not positive or
	// whose capacity would not fit in MaxBytes.
	ErrCompression = errors.New("tdigest: compression out of range")
	// ErrOverflow is returned when the total weight would not fit in an
	// int64.
	ErrOverflow = errors.New("tdigest: weight overflow")
)

// Digest is a t-digest. The zero value is not usable; see New.
type Digest struct {
	// compression and capacity never change after New.
	compression int64
	capacity    int

	mu sync.Mutex
	// means and weights hold the nodes: the first merged are centroids
	// sorted by mean, the rest are buffered observations. Both grow on
	// demand up to capacity.
	means   []float64
	weights []int64
	merged  int

	mergedWeight, unmergedWeight int64
	// min and max are MaxFloat64 and -MaxFloat64 while the digest is empty.
	min, max     float64
	compressions int64
}

// MaxCompression returns the largest compression New accepts.
func MaxCompression() int64 { return (MaxBytes/nodeBytes - 10) / 6 }

// New returns an empty digest. Its capacity is 6*compression+10 nodes.
func New(compression int64) (*Digest, error) {
	if compression <= 0 || compression > MaxCompression() {
		return nil, ErrCompression
	}
	d := &Digest{compression: compression, capacity: int(6*compression + 10)}
	d.reset()
	return d, nil
}

// Compression returns the compression the digest was created with.
func (d *Digest) Compression() int64 { return d.compression }

// Reset removes every observation.
func (d *Digest) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reset()
}

// reset is Reset with the mutex held. It releases the node arrays.
func (d *Digest) reset() {
	d.means, d.weights, d.merged = nil, nil, 0
	d.mergedWeight, d.unmergedWeight, d.compressions = 0, 0, 0
	d.min, d.max = math.MaxFloat64, -math.MaxFloat64
}

// Add adds one observation. v must be finite.
func (d *Digest) Add(v float64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.add(v, 1)
}

// add is td_add: it buffers a node of the given positive weight, compressing
// first when the buffer is nearly full.
func (d *Digest) add(mean float64, weight int64) error {
	if len(d.means) >= d.capacity-1 {
		d.compress()
	}
	if len(d.means) >= d.capacity || d.unmergedWeight > math.MaxInt64-weight {
		return ErrOverflow
	}
	unmerged := d.unmergedWeight + weight
	if unmerged > math.MaxInt64-d.mergedWeight {
		return ErrOverflow
	}
	if mean < d.min {
		d.min = mean
	}
	if mean > d.max {
		d.max = mean
	}
	d.push(mean, weight)
	d.unmergedWeight = unmerged
	return nil
}

// push appends a node, growing the arrays geometrically but never past
// capacity.
func (d *Digest) push(mean float64, weight int64) {
	if len(d.means) == cap(d.means) {
		n := min(max(2*cap(d.means), 16), d.capacity)
		d.means = append(make([]float64, 0, n), d.means...)
		d.weights = append(make([]int64, 0, n), d.weights...)
	}
	d.means = append(d.means, mean)
	d.weights = append(d.weights, weight)
}

// Merge adds every centroid of from to d. Like td_merge it compresses both
// digests first, so from changes too. d and from must be different values.
func (d *Digest) Merge(from *Digest) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.compress()
	from.mu.Lock()
	defer from.mu.Unlock()
	from.compress()
	for i, mean := range from.means {
		if err := d.add(mean, from.weights[i]); err != nil {
			return err
		}
	}
	return nil
}

// compress is td_compress: it sorts all nodes by mean and merges neighbours
// while the merged centroid stays within the size limit of its quantile. It
// does nothing when no node is buffered, and, like upstream, when the total
// weight is 1. The mutex must be held.
func (d *Digest) compress() {
	n := len(d.means)
	if n == d.merged {
		return
	}
	sortNodes(d.means, d.weights)
	total := float64(d.mergedWeight) + float64(d.unmergedWeight)
	if total <= 1 {
		return
	}
	normalizer := float64(d.compression) / (2 * math.Pi * total * math.Log(total))
	cur := 0
	soFar := 0.0
	for i := 1; i < n; i++ {
		proposed := float64(d.weights[cur]) + float64(d.weights[i])
		z := float64(proposed * normalizer)
		q0 := soFar / total
		q2 := (soFar + proposed) / total
		if z <= float64(q0*(1-q0)) && z <= float64(q2*(1-q2)) {
			d.weights[cur] = saturatingAdd(d.weights[cur], d.weights[i])
			delta := d.means[i] - d.means[cur]
			d.means[cur] += float64(float64(delta*float64(d.weights[i])) / float64(d.weights[cur]))
		} else {
			soFar += float64(d.weights[cur])
			cur++
			d.weights[cur] = d.weights[i]
			d.means[cur] = d.means[i]
		}
	}
	d.merged = cur + 1
	d.means, d.weights = d.means[:d.merged], d.weights[:d.merged]
	// The sum goes through a double, as upstream; near MaxInt64 it rounds up
	// to 2^63, which is clamped.
	d.mergedWeight = math.MaxInt64
	if total < math.MaxInt64 {
		d.mergedWeight = int64(total)
	}
	d.unmergedWeight = 0
	d.compressions++
}

// saturatingAdd returns a+b for non-negative a and b, or MaxInt64.
func saturatingAdd(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// Info is what TDIGEST.INFO reports.
type Info struct {
	Compression, Capacity        int64
	MergedNodes, UnmergedNodes   int64
	MergedWeight, UnmergedWeight int64
	Compressions                 int64
	MemoryUsage                  int64
}

// Info returns the digest's counters without compressing it.
func (d *Digest) Info() Info {
	d.mu.Lock()
	defer d.mu.Unlock()
	return Info{
		Compression: d.compression, Capacity: int64(d.capacity),
		MergedNodes: int64(d.merged), UnmergedNodes: int64(len(d.means) - d.merged),
		MergedWeight: d.mergedWeight, UnmergedWeight: d.unmergedWeight,
		Compressions: d.compressions, MemoryUsage: d.MemUsage(),
	}
}

// MemUsage implements storage.ModuleValue. It is RedisBloom's figure: a
// pointer plus both node arrays at capacity, whatever has been allocated.
func (d *Digest) MemUsage() int64 { return 8 + nodeBytes*int64(d.capacity) }

// Clone returns a deep copy. It does not compress.
func (d *Digest) Clone() *Digest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return &Digest{
		compression: d.compression, capacity: d.capacity,
		means: append([]float64(nil), d.means...), weights: append([]int64(nil), d.weights...),
		merged: d.merged, mergedWeight: d.mergedWeight, unmergedWeight: d.unmergedWeight,
		min: d.min, max: d.max, compressions: d.compressions,
	}
}
