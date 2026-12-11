// Package cms is the Count-min sketch behind the CMS.* commands, with the
// hashing, saturation and merge rules of RedisBloom 8.4 (src/cms.c): a
// sketch of depth rows of width 32-bit counters, row i indexed by
// MurmurHash2 of the item with seed i.
package cms

import (
	"errors"
	"math"
	"math/bits"
	"slices"

	"github.com/rabbicse/distcache/src/internal/ds/murmur2"
)

// MaxBytes bounds the counter memory of one sketch. RedisBloom fails when the
// allocator does; Go cannot report a failed allocation, so DistCache refuses
// larger sketches up front, both when a command creates one and when one is
// decoded. It is a variable so tests can lower it.
var MaxBytes uint64 = 1 << 32

// cellBytes is the size of one counter.
const cellBytes = 4

// Errors of the sketch operations.
var (
	// ErrNoMemory: the dimensions are zero or need more than MaxBytes.
	ErrNoMemory = errors.New("cms: sketch too large")
	// ErrOverflow: a merge would leave a counter or the total count out of
	// range.
	ErrOverflow = errors.New("cms: merge overflow")
	// ErrBadData: an encoded sketch is corrupt.
	ErrBadData = errors.New("cms: bad data")
)

// Sketch is one Count-min sketch.
type Sketch struct {
	width, depth uint64
	// count is the sum of every increment (CMS.INFO's count).
	count uint64
	// cells holds the rows one after another: row i starts at i*width.
	cells []uint32
}

// fits reports whether a sketch of these dimensions is allowed.
func fits(width, depth uint64) bool {
	if width == 0 || depth == 0 {
		return false
	}
	hi, n := bits.Mul64(width, depth)
	return hi == 0 && n <= MaxBytes/cellBytes
}

// SizeFor returns the bytes the counters of a sketch with these dimensions
// take, or false when New would refuse them.
func SizeFor(width, depth uint64) (uint64, bool) {
	if !fits(width, depth) {
		return 0, false
	}
	return cellBytes * width * depth, true
}

// New returns an empty sketch of depth rows of width counters, or ErrNoMemory.
func New(width, depth uint64) (*Sketch, error) {
	if !fits(width, depth) {
		return nil, ErrNoMemory
	}
	return &Sketch{width: width, depth: depth, cells: make([]uint32, width*depth)}, nil
}

// DimFromProb is CMS_DimFromProb: the dimensions for an overestimation of at
// most errorRate with probability prob of exceeding it, both in (0, 1).
// RedisBloom computes the depth in single precision. A dimension that comes
// out below 1 or beyond an int64 is returned as 0.
func DimFromProb(errorRate, prob float64) (width, depth int64) {
	toDim := func(f float64) int64 {
		if !(f >= 1 && f < math.MaxInt64) {
			return 0
		}
		return int64(f)
	}
	log10f := func(f float32) float32 { return float32(math.Log10(float64(f))) }
	d := log10f(float32(prob)) / log10f(0.5)
	return toDim(math.Ceil(2 / errorRate)), toDim(math.Ceil(float64(d)))
}

// Width returns the number of counters in a row.
func (s *Sketch) Width() uint64 { return s.width }

// Depth returns the number of rows.
func (s *Sketch) Depth() uint64 { return s.depth }

// Count returns the sum of every increment.
func (s *Sketch) Count() uint64 { return s.count }

// IncrBy adds by to item's counter in every row, each saturating at
// math.MaxUint32, and returns the smallest of them: the new estimate, where
// math.MaxUint32 means it overflowed.
func (s *Sketch) IncrBy(item []byte, by uint64) uint32 {
	est := uint32(math.MaxUint32)
	for i, row := uint64(0), uint64(0); i < s.depth; i, row = i+1, row+s.width {
		c := &s.cells[row+uint64(murmur2.Sum32(item, uint32(i)))%s.width]
		if by >= uint64(math.MaxUint32-*c) {
			*c = math.MaxUint32
		} else {
			*c += uint32(by)
		}
		est = min(est, *c)
	}
	s.count += by
	return est
}

// Query returns item's estimated count.
func (s *Sketch) Query(item []byte) uint32 {
	est := uint32(math.MaxUint32)
	for i, row := uint64(0), uint64(0); i < s.depth; i, row = i+1, row+s.width {
		est = min(est, s.cells[row+uint64(murmur2.Sum32(item, uint32(i)))%s.width])
	}
	return est
}

// mulAdd returns sum + v*weight, reporting false when the exact product or the
// sum does not fit an int64.
func mulAdd(sum int64, v uint64, weight int64) (int64, bool) {
	mag := uint64(weight)
	if weight < 0 {
		mag = -mag
	}
	hi, lo := bits.Mul64(v, mag)
	if hi != 0 || lo > 1<<63 || (weight >= 0 && lo == 1<<63) {
		return 0, false
	}
	p := int64(lo)
	if weight < 0 {
		p = -p // 1<<63 converts to MinInt64, which negates to itself
	}
	r := sum + p
	if (sum >= 0) == (p >= 0) && (r >= 0) != (sum >= 0) {
		return 0, false
	}
	return r, true
}

// Merge replaces s with the weighted sum of srcs, which must all have s's
// dimensions; s may be one of them. It returns ErrOverflow, changing nothing,
// when a counter would leave [0, math.MaxUint32] or the total count would be
// negative or beyond an int64.
func (s *Sketch) Merge(srcs []*Sketch, weights []int64) error {
	cell := func(j int) (int64, bool) {
		var sum int64
		ok := true
		for k, src := range srcs {
			if sum, ok = mulAdd(sum, uint64(src.cells[j]), weights[k]); !ok {
				break
			}
		}
		return sum, ok
	}
	for j := range s.cells {
		if v, ok := cell(j); !ok || v < 0 || v > math.MaxUint32 {
			return ErrOverflow
		}
	}
	var count int64
	for k, src := range srcs {
		var ok bool
		if count, ok = mulAdd(count, src.count, weights[k]); !ok {
			return ErrOverflow
		}
	}
	if count < 0 {
		return ErrOverflow
	}
	// Every source cell j is read before s.cells[j] is written, so s being
	// a source is fine.
	for j := range s.cells {
		v, _ := cell(j)
		s.cells[j] = uint32(v)
	}
	s.count = uint64(count)
	return nil
}

// Clone returns an independent copy.
func (s *Sketch) Clone() *Sketch {
	c := *s
	c.cells = slices.Clone(s.cells)
	return &c
}
