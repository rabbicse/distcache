// Package topk is the Top-K structure behind the TOPK.* commands, following
// RedisBloom 8.4 (src/topk.c): a HeavyKeeper sketch of depth rows of width
// buckets, each holding an item fingerprint and a counter that colliding
// items wear down with probability decay^counter, plus a min-heap of the k
// items with the highest estimates.
//
// One difference: the random numbers of the decay come from a generator
// whose state is part of the value, not from the process, so replaying the
// same commands (on a replica, or from the AOF) gives the same sketch.
package topk

import (
	"cmp"
	"errors"
	"math"
	"math/bits"
	"slices"
	"strings"

	"github.com/rabbicse/distcache/src/internal/ds/murmur2"
)

// The parameters TOPK.RESERVE uses when only k is given.
const (
	DefaultWidth = 8
	DefaultDepth = 7
	DefaultDecay = 0.9
)

// MaxBytes bounds the memory of one sketch's buckets and heap slots (the
// listed items' text comes on top). RedisBloom fails when the allocator does;
// Go cannot report a failed allocation, so DistCache refuses larger sketches
// up front, both when a command creates one and when one is decoded. It is a
// variable so tests can lower it.
var MaxBytes uint64 = 1 << 32

const (
	// bucketBytes is the size of a bucket.
	bucketBytes = 8
	// heapEntryBytes is the size of a heap slot, and nameBytes that of the
	// string header a filled slot adds. slotBytes is what a slot costs once
	// filled, which is what MaxBytes and SizeFor count.
	heapEntryBytes = 12
	nameBytes      = 16
	slotBytes      = heapEntryBytes + nameBytes
	// fingerprintSeed seeds the hash that identifies an item (GA).
	fingerprintSeed = 1919
	// decayTableSize is the number of precomputed powers of decay.
	decayTableSize = 256
)

// Errors of the sketch operations.
var (
	// ErrNoMemory: a parameter is zero or the sketch needs more than MaxBytes.
	ErrNoMemory = errors.New("topk: sketch too large")
	// ErrBadData: an encoded sketch is corrupt.
	ErrBadData = errors.New("topk: bad data")
)

// bucket is one counter of the HeavyKeeper sketch.
type bucket struct{ fp, count uint32 }

// slot is one position of the heap. It holds no pointer, so the garbage
// collector does not scan the heap however large k is. A free slot is all
// zero.
type slot struct {
	fp, count uint32
	// ref is 1 plus the index of the slot's item in TopK.names, or 0 for a
	// free slot.
	ref uint32
}

// TopK tracks the k most frequent items of a stream.
type TopK struct {
	k, width, depth uint32
	decay           float64
	// rng is the state of the decay's random number generator.
	rng     uint64
	buckets []bucket
	// heap is a min-heap by count of k slots.
	heap []slot
	// names holds the items of the filled slots, in the order the slots were
	// first filled. A slot keeps its entry when its item is replaced.
	names []string
	// itemBytes is the total length of names, so that memory use and encoded
	// size need no walk.
	itemBytes int
	// powers[i] is decay^i.
	powers [decayTableSize]float64
}

// Entry is one listed item with its estimated count.
type Entry struct {
	Item  string
	Count uint32
}

// fits reports whether a sketch with these parameters is allowed.
func fits(k, width, depth uint32) bool {
	if k == 0 || width == 0 || depth == 0 {
		return false
	}
	hi, n := bits.Mul64(uint64(width)*uint64(depth), bucketBytes)
	heap := uint64(k) * slotBytes
	return hi == 0 && n <= MaxBytes && heap <= MaxBytes-n
}

// newEmpty returns a sketch with its parameters set and no arrays.
func newEmpty(k, width, depth uint32, decay float64) *TopK {
	s := &TopK{k: k, width: width, depth: depth, decay: decay}
	for i := range s.powers {
		s.powers[i] = math.Pow(decay, float64(i))
	}
	return s
}

// SizeFor returns the bytes a sketch with these parameters takes once its
// list is full, not counting the items' text, or false when New would refuse
// them.
func SizeFor(k, width, depth uint32) (uint64, bool) {
	if !fits(k, width, depth) {
		return 0, false
	}
	return bucketBytes*uint64(width)*uint64(depth) + slotBytes*uint64(k), true
}

// New returns an empty sketch listing k items, or ErrNoMemory. decay is in
// (0, 1].
func New(k, width, depth uint32, decay float64) (*TopK, error) {
	if !fits(k, width, depth) {
		return nil, ErrNoMemory
	}
	s := newEmpty(k, width, depth, decay)
	s.buckets = make([]bucket, uint64(width)*uint64(depth))
	s.heap = make([]slot, k)
	return s, nil
}

// K returns the number of items the sketch lists.
func (s *TopK) K() uint32 { return s.k }

// Width returns the number of buckets in a row.
func (s *TopK) Width() uint32 { return s.width }

// Depth returns the number of rows.
func (s *TopK) Depth() uint32 { return s.depth }

// Decay returns the decay base.
func (s *TopK) Decay() float64 { return s.decay }

// random returns the next number in [0, 1) (SplitMix64).
func (s *TopK) random() float64 {
	s.rng += 0x9e3779b97f4a7c15
	z := s.rng
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	z ^= z >> 31
	return float64(z>>11) / (1 << 53)
}

// decayChance is the probability that a colliding item wears down a bucket
// holding count: decay^count, assembled from the table for large counts.
func (s *TopK) decayChance(count uint32) float64 {
	if count < decayTableSize {
		return s.powers[count]
	}
	const last = decayTableSize - 1
	return math.Pow(s.powers[last], float64(count/last)) * s.powers[count%last]
}

// fingerprint returns the hash that identifies item.
func fingerprint[T string | []byte](item T) uint32 {
	return murmur2.Sum32([]byte(item), fingerprintSeed)
}

// bucketOf returns item's bucket in row.
func (s *TopK) bucketOf(item []byte, row uint32) *bucket {
	return &s.buckets[uint64(row)*uint64(s.width)+uint64(murmur2.Sum32(item, row)%s.width)]
}

// find returns the heap position of item, or -1. It scans the whole heap,
// from the leaves, where the large counts are.
func (s *TopK) find(item []byte, fp uint32) int {
	for i := len(s.heap) - 1; i >= 0; i-- {
		if h := &s.heap[i]; h.fp == fp && h.ref != 0 && s.names[h.ref-1] == string(item) {
			return i
		}
	}
	return -1
}

// Add counts item incr times. When item newly enters the list in place of
// another, it returns that expelled item and true.
func (s *TopK) Add(item []byte, incr uint32) (expelled string, ok bool) {
	fp := fingerprint(item)
	heapMin := s.heap[0].count
	var best uint32
	for row := range s.depth {
		b := s.bucketOf(item, row)
		switch {
		case b.count == 0:
			b.fp, b.count = fp, incr
			best = max(best, b.count)
		case b.fp == fp:
			b.count += incr
			best = max(best, b.count)
		default:
			chance := s.decayChance(b.count)
			// A chance of 0 can never change the bucket again.
			for left := incr; left > 0 && chance > 0; left-- {
				if s.random() >= chance {
					continue
				}
				if b.count--; b.count == 0 {
					b.fp, b.count = fp, left
					best = max(best, left)
					break
				}
				chance = s.decayChance(b.count)
			}
		}
	}
	if best < heapMin {
		return "", false
	}
	if i := s.find(item, fp); i >= 0 {
		// Not the larger of the two: the count may have decayed.
		s.heap[i].count = best
		s.siftDown(i)
		return "", false
	}
	// The new item takes the root's slot, and its place in names.
	ref := s.heap[0].ref
	name := strings.Clone(string(item))
	if ref == 0 {
		s.names = append(s.names, name)
		ref = uint32(len(s.names))
	} else {
		expelled, ok = s.names[ref-1], true
		s.names[ref-1] = name
	}
	s.itemBytes += len(name) - len(expelled)
	s.heap[0] = slot{fp: fp, count: best, ref: ref}
	s.siftDown(0)
	return expelled, ok
}

// siftDown restores the heap below position i, moving a slot whose count grew
// towards the leaves. Its tie breaking is RedisBloom's (heapifyDown), which
// decides which of two equal items is expelled first.
func (s *TopK) siftDown(i int) {
	h := s.heap
	n := len(h)
	// smaller returns the child of p with the lower count; ok is false for a
	// leaf.
	smaller := func(p int) (c int, ok bool) {
		if n < 2 || p > (n-2)/2 {
			return 0, false
		}
		c = 2*p + 1
		if c+1 < n && h[c].count > h[c+1].count {
			c++
		}
		return c, true
	}
	c, ok := smaller(i)
	if !ok || h[c].count > h[i].count {
		return
	}
	moving := h[i]
	for {
		h[i] = h[c]
		i = c
		if c, ok = smaller(i); !ok || h[c].count >= moving.count {
			break
		}
	}
	h[i] = moving
}

// Query reports whether item is one of the top k.
func (s *TopK) Query(item []byte) bool {
	return s.find(item, fingerprint(item)) >= 0
}

// Count returns item's estimated count from the sketch; for a listed item
// only buckets at least as high as the smallest listed count are believed.
func (s *TopK) Count(item []byte) uint32 {
	fp := fingerprint(item)
	heapMin := s.heap[0].count
	listed := s.find(item, fp) >= 0
	var res uint32
	for row := range s.depth {
		if b := s.bucketOf(item, row); b.fp == fp && (!listed || b.count >= heapMin) {
			res = max(res, b.count)
		}
	}
	return res
}

// List returns the top items with a non-zero count, highest first.
func (s *TopK) List() []Entry {
	l := make([]Entry, 0, len(s.names))
	for _, h := range s.heap {
		if h.count != 0 && h.ref != 0 {
			l = append(l, Entry{s.names[h.ref-1], h.count})
		}
	}
	slices.SortStableFunc(l, func(a, b Entry) int { return cmp.Compare(b.Count, a.Count) })
	return l
}

// Clone returns an independent copy. The item strings are immutable and
// shared.
func (s *TopK) Clone() *TopK {
	c := *s
	c.buckets = slices.Clone(s.buckets)
	c.heap = slices.Clone(s.heap)
	c.names = slices.Clone(s.names)
	return &c
}
