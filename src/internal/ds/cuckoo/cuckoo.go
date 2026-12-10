// Package cuckoo implements RedisBloom's scalable cuckoo filter (cuckoo.c),
// bit for bit: the same MurmurHash64A hash, one-byte fingerprints, bucket
// indexes, eviction order, growth and compaction. A filter built here answers
// CF.EXISTS and CF.COUNT with the same false positives as Redis and reports
// the same CF.INFO and CF.DEBUG figures.
package cuckoo

import (
	"errors"
	"fmt"
	"math/bits"
	"slices"

	"github.com/rabbicse/distcache/src/internal/ds/bloom"
)

// Limits of a filter's parameters: the widest ranges RedisBloom's
// configuration allows.
const (
	// MaxBucketSize is the most slots a bucket may have.
	MaxBucketSize = 255
	// MaxExpansion is the largest growth factor of a new sub-filter.
	MaxExpansion = 32768
	// MaxFilters is the most sub-filters a filter holds (a uint16 in C).
	MaxFilters = 65535
	// maxBuckets bounds a sub-filter's bucket count (CF_MAX_NUM_BUCKETS, 56
	// bits).
	maxBuckets = 1<<56 - 1
)

// MaxBytes bounds the fingerprint memory of one filter, the sum over its
// sub-filters, everywhere a filter is built: New, an insert that adds a
// sub-filter, FromHeader and DecodeFrom. The same total is checked on every
// side, so any filter that inserts can grow loads again. RedisBloom has no
// such bound; its allocation fails instead, with the same error replies this
// one produces. A Go program that cannot allocate dies, hence the bound.
// Tests lower it to exercise the limit.
var MaxBytes uint64 = 1 << 34

// Errors returned by New, FromHeader, LoadChunk and DecodeFrom.
var (
	// ErrInvalid reports parameters no filter can be created with.
	ErrInvalid = errors.New("cuckoo: invalid parameters")
	// ErrNoMemory reports a filter larger than MaxBytes.
	ErrNoMemory = errors.New("cuckoo: insufficient memory")
	// ErrBadData reports a header, chunk or encoding that does not decode.
	ErrBadData = errors.New("cuckoo: received bad data")
)

// Guard is asked before an allocation of that many bytes and refuses it by
// returning false. The caller's resource limits go here; they come on top of
// MaxBytes.
type Guard = func(bytes uint64) bool

// allowed reports whether every guard accepts an allocation of n bytes.
func allowed(guards []Guard, n uint64) bool {
	for _, g := range guards {
		if !g(n) {
			return false
		}
	}
	return true
}

// Result is the outcome of an insert, with the values of RedisBloom's
// CuckooInsertStatus, which are also what CF.INSERTNX replies.
type Result int8

const (
	// Inserted means the fingerprint was stored.
	Inserted Result = 1
	// Exists means InsertUnique found the fingerprint already there.
	Exists Result = 0
	// Full means a non-scaling filter had no room.
	Full Result = -1
	// NoMemory means a new sub-filter was needed and could not be created.
	NoMemory Result = -2
)

// Filter is a scalable cuckoo filter: a list of sub-filters, each an array
// of buckets of bucketSize one-byte fingerprints (0 is an empty slot).
// Sub-filter i has numBuckets * expansion^i buckets, always a power of two.
// It is not safe for concurrent use; the keyspace's shard lock guards it.
type Filter struct {
	subs          [][]byte
	bytes         uint64 // total length of subs
	numBuckets    uint64 // buckets of the first sub-filter
	numItems      uint64
	numDeletes    uint64 // deletes since the last compaction
	bucketSize    uint16
	maxIterations uint16
	expansion     uint16 // 0 or a power of two; 0 never adds a sub-filter
}

// New creates a filter for capacity items, as CuckooFilter_Init does: the
// bucket count is capacity/bucketSize and the expansion factor is rounded up
// to a power of two. It returns ErrInvalid for a capacity below two buckets
// or a parameter out of range, and ErrNoMemory past MaxBytes or when a guard
// refuses the allocation.
func New(capacity uint64, bucketSize, maxIterations, expansion uint16, guards ...Guard) (*Filter, error) {
	if bucketSize == 0 || bucketSize > MaxBucketSize || maxIterations == 0 ||
		expansion > MaxExpansion || capacity < 2*uint64(bucketSize) {
		return nil, ErrInvalid
	}
	n := capacity / uint64(bucketSize)
	if n > 1<<55 {
		return nil, ErrNoMemory
	}
	f := &Filter{
		numBuckets: nextPow2(n), bucketSize: bucketSize,
		maxIterations: maxIterations, expansion: uint16(nextPow2(uint64(expansion))),
	}
	if !f.grow(guards...) {
		return nil, ErrNoMemory
	}
	return f, nil
}

// nextPow2 returns the smallest power of two not below n, and 0 for 0.
func nextPow2(n uint64) uint64 {
	if n < 2 {
		return n
	}
	return 1 << bits.Len64(n-1)
}

// subBuckets returns the bucket count of sub-filter i and whether a
// sub-filter of that index can exist.
func (f *Filter) subBuckets(i int) (uint64, bool) {
	if i == 0 {
		return f.numBuckets, f.numBuckets <= maxBuckets
	}
	if f.expansion == 0 {
		return 0, false
	}
	shift := i * bits.TrailingZeros16(f.expansion)
	if shift >= 56 || f.numBuckets > maxBuckets>>shift {
		return 0, false
	}
	return f.numBuckets << shift, true
}

// subBytes returns the size of sub-filter i of a filter that already holds
// used bytes, and whether it stays within MaxBytes.
func (f *Filter) subBytes(i int, used uint64) (uint64, bool) {
	n, ok := f.subBuckets(i)
	if !ok || used > MaxBytes || n > (MaxBytes-used)/uint64(f.bucketSize) {
		return 0, false
	}
	return n * uint64(f.bucketSize), true
}

// grow appends an empty sub-filter and reports whether it could.
func (f *Filter) grow(guards ...Guard) bool {
	if len(f.subs) >= MaxFilters {
		return false
	}
	n, ok := f.subBytes(len(f.subs), f.bytes)
	if !ok || !allowed(guards, n) {
		return false
	}
	f.subs = append(f.subs, make([]byte, n))
	f.bytes += n
	return true
}

// probe is the fingerprint of an item and the two hashes that select its
// candidate buckets.
type probe struct {
	h1, h2 uint64
	fp     byte
}

// altHash maps a bucket hash of fingerprint fp to its other one, and back.
func altHash(fp byte, h uint64) uint64 { return h ^ uint64(fp)*0x5bd1e995 }

// probeFor is getLookupParams for item.
func probeFor(item []byte) probe {
	h := bloom.CuckooHash(item)
	fp := byte(h%255 + 1)
	return probe{h1: h, h2: altHash(fp, h), fp: fp}
}

// buckets returns the two candidate buckets of p in sub-filter sub.
func (f *Filter) buckets(sub []byte, p probe) (b1, b2 []byte) {
	size := uint64(f.bucketSize)
	n := uint64(len(sub)) / size
	i, j := p.h1%n*size, p.h2%n*size
	return sub[i : i+size], sub[j : j+size]
}

// index returns the first slot of b holding v, or -1.
func index(b []byte, v byte) int {
	for i, c := range b {
		if c == v {
			return i
		}
	}
	return -1
}

// store puts p's fingerprint in a free slot of sub and reports whether there
// was one.
func (f *Filter) store(sub []byte, p probe) bool {
	b1, b2 := f.buckets(sub, p)
	if i := index(b1, 0); i >= 0 {
		b1[i] = p.fp
		return true
	}
	if i := index(b2, 0); i >= 0 {
		b2[i] = p.fp
		return true
	}
	return false
}

// has reports whether any sub-filter holds p's fingerprint.
func (f *Filter) has(p probe) bool {
	for _, sub := range f.subs {
		b1, b2 := f.buckets(sub, p)
		if index(b1, p.fp) >= 0 || index(b2, p.fp) >= 0 {
			return true
		}
	}
	return false
}

// Exists reports whether item may have been inserted.
func (f *Filter) Exists(item []byte) bool { return f.has(probeFor(item)) }

// Count returns the number of slots that may hold item (CF.COUNT). As in
// RedisBloom, an item whose two buckets are the same one counts twice.
func (f *Filter) Count(item []byte) uint64 {
	p := probeFor(item)
	var n uint64
	for _, sub := range f.subs {
		b1, b2 := f.buckets(sub, p)
		for i := range b1 {
			if b1[i] == p.fp {
				n++
			}
			if b2[i] == p.fp {
				n++
			}
		}
	}
	return n
}

// Insert adds item, whether or not it is already there. The guards are asked
// before a sub-filter is added; a refusal gives NoMemory and leaves the
// filter unchanged.
func (f *Filter) Insert(item []byte, guards ...Guard) Result {
	return f.insert(probeFor(item), guards)
}

// InsertUnique adds item unless the filter may already hold it. The guards
// are as for Insert.
func (f *Filter) InsertUnique(item []byte, guards ...Guard) Result {
	p := probeFor(item)
	if f.has(p) {
		return Exists
	}
	return f.insert(p, guards)
}

// insert stores p in the newest sub-filter with a free slot, else makes room
// in the newest one by moving fingerprints around, else adds a sub-filter.
func (f *Filter) insert(p probe, guards []Guard) Result {
	for {
		for i := len(f.subs) - 1; i >= 0; i-- {
			if f.store(f.subs[i], p) {
				f.numItems++
				return Inserted
			}
		}
		if f.evictInsert(f.subs[len(f.subs)-1], p) {
			f.numItems++
			return Inserted
		}
		if f.expansion == 0 {
			return Full
		}
		if !f.grow(guards...) {
			return NoMemory
		}
	}
}

// evictInsert is Filter_KOInsert: it swaps p's fingerprint into its bucket
// and relocates the one it displaced, up to maxIterations times. When no
// free slot turns up it undoes every swap and reports false.
func (f *Filter) evictInsert(sub []byte, p probe) bool {
	size := uint64(f.bucketSize)
	n := uint64(len(sub)) / size
	fp, i, victim := p.fp, p.h1%n, uint64(0)
	for range f.maxIterations {
		slot := i*size + victim
		fp, sub[slot] = sub[slot], fp
		i = altHash(fp, i) % n
		b := sub[i*size : (i+1)*size]
		if free := index(b, 0); free >= 0 {
			b[free] = fp
			return true
		}
		victim = (victim + 1) % size
	}
	for range f.maxIterations {
		victim = (victim + size - 1) % size
		i = altHash(fp, i) % n
		slot := i*size + victim
		fp, sub[slot] = sub[slot], fp
	}
	return false
}

// Delete removes one occurrence of item, newest sub-filter first, and
// reports whether it found one. Once deletes exceed a tenth of the items, a
// filter with several sub-filters is compacted.
func (f *Filter) Delete(item []byte) bool {
	p := probeFor(item)
	for i := len(f.subs) - 1; i >= 0; i-- {
		b1, b2 := f.buckets(f.subs[i], p)
		b, slot := b1, index(b1, p.fp)
		if slot < 0 {
			b, slot = b2, index(b2, p.fp)
		}
		if slot < 0 {
			continue
		}
		b[slot] = 0
		f.numItems--
		f.numDeletes++
		if len(f.subs) > 1 && float64(f.numDeletes) > float64(f.numItems)*0.10 {
			f.compact(false)
		}
		return true
	}
	return false
}

// Compact moves fingerprints into older sub-filters and frees the newest
// ones that end up empty (CF.COMPACT).
func (f *Filter) Compact() { f.compact(true) }

// compact is CuckooFilter_Compact. When all is false it stops at the first
// sub-filter that cannot be emptied, since none before it can be freed.
func (f *Filter) compact(all bool) {
	for i := len(f.subs) - 1; i > 0; i-- {
		if !f.compactSub(i) && !all {
			break
		}
	}
	f.numDeletes = 0
}

// compactSub moves every fingerprint of sub-filter i that fits into an older
// one. If all of them fit and i is the newest, it frees the sub-filter. It
// reports whether all of them fit.
func (f *Filter) compactSub(i int) bool {
	sub := f.subs[i]
	size := int(f.bucketSize)
	emptied := true
	for slot, fp := range sub {
		if fp == 0 {
			continue
		}
		// Older sub-filters have no more buckets than this one, so this
		// bucket's index stands in for the item's hash.
		bucket := uint64(slot / size)
		p := probe{h1: bucket, h2: altHash(fp, bucket), fp: fp}
		if slices.ContainsFunc(f.subs[:i], func(older []byte) bool { return f.store(older, p) }) {
			sub[slot] = 0
		} else {
			emptied = false
		}
	}
	if emptied && i == len(f.subs)-1 {
		f.bytes -= uint64(len(sub))
		f.subs[i] = nil
		f.subs = f.subs[:i]
	}
	return emptied
}

// NumItems is the number of items stored.
func (f *Filter) NumItems() uint64 { return f.numItems }

// NumDeletes is the number of deletes since the last compaction.
func (f *Filter) NumDeletes() uint64 { return f.numDeletes }

// NumBuckets is the bucket count of the first sub-filter.
func (f *Filter) NumBuckets() uint64 { return f.numBuckets }

// NumFilters is the number of sub-filters.
func (f *Filter) NumFilters() int { return len(f.subs) }

// BucketSize is the number of slots per bucket.
func (f *Filter) BucketSize() uint16 { return f.bucketSize }

// MaxIterations is the number of relocations an insert tries.
func (f *Filter) MaxIterations() uint16 { return f.maxIterations }

// Expansion is the growth factor of new sub-filters; 0 means non-scaling.
func (f *Filter) Expansion() uint16 { return f.expansion }

// Sizes of the C structures RedisBloom's CFMemUsage counts on 64-bit
// platforms: CuckooFilter and SubCF.
const (
	filterStructSize = 40
	subStructSize    = 16
)

// MemUsage is RedisBloom's CFMemUsage (CF.INFO Size): the filter header, one
// header per sub-filter and the fingerprint arrays. It is O(1).
func (f *Filter) MemUsage() int64 {
	return filterStructSize + subStructSize*int64(len(f.subs)) + int64(f.bytes)
}

// Debug returns the CF.DEBUG line.
func (f *Filter) Debug() string {
	return fmt.Sprintf("bktsize:%d buckets:%d items:%d deletes:%d filters:%d max_iterations:%d expansion:%d",
		f.bucketSize, f.numBuckets, f.numItems, f.numDeletes, len(f.subs), f.maxIterations, f.expansion)
}

// Clone returns a deep copy: one bulk copy per sub-filter.
func (f *Filter) Clone() *Filter {
	c := *f
	c.subs = make([][]byte, len(f.subs))
	for i, sub := range f.subs {
		c.subs[i] = slices.Clone(sub)
	}
	return &c
}
