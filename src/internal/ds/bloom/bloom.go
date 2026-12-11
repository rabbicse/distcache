// Package bloom implements RedisBloom's scalable Bloom filter (sb.c and the
// vendored bloom.c), bit for bit: the same MurmurHash64A double hashing, the
// same link sizing, the same error tightening and growth, and the same
// SCANDUMP header layout. A filter built here answers BF.EXISTS with the same
// false positives as Redis and reports the same BF.INFO and BF.DEBUG figures.
package bloom

import (
	"errors"
	"fmt"
	"math"
	"strconv"
)

// Filter options, the bit flags RedisBloom stores with every filter.
const (
	// OptNoRound sizes links to the exact bit count instead of a power of
	// two. Every filter RedisBloom creates today has it.
	OptNoRound uint32 = 1
	// OptEntsIsBits means the capacity given is a bit count (legacy).
	OptEntsIsBits uint32 = 2
	// OptForce64 selects 64-bit MurmurHash64A hashing. Every filter
	// RedisBloom creates today has it.
	OptForce64 uint32 = 4
	// OptNoScaling stops the filter from adding links: once full, adds fail.
	OptNoScaling uint32 = 8

	// optAll are the options a valid filter may carry.
	optAll = OptNoRound | OptEntsIsBits | OptForce64 | OptNoScaling
)

const (
	// ln2 is the truncated constant bloom.c multiplies by; using math.Ln2
	// would change the hash count of some error rates.
	ln2 = 0.693147180559945
	// ln2Squared is ln(2)^2 as bloom.c writes it.
	ln2Squared = 0.480453013918201
	// tightening halves the error rate of every new link.
	tightening = 0.5
)

// MaxBytes bounds the total bit array memory of one filter, the sum over all
// its links, everywhere a filter is built: New (BF.RESERVE and auto-create),
// Add when the chain grows a link, and FromHeader/Decode (BF.LOADCHUNK,
// RESTORE, snapshot and replica loading). Because the same total is checked
// on every side, any filter Add can grow loads again. RedisBloom has no such
// bound; its allocations use TryCalloc and fail with "Insufficient memory to
// create filter" (BF.RESERVE), "problem inserting into filter" (a new link)
// or "received bad data" (loading). A Go program that cannot allocate dies
// instead, so the bound turns an absurd request into those same errors.
// Tests lower it to exercise the limit.
var MaxBytes uint64 = 1 << 34

// Errors returned by New and Add.
var (
	// ErrInvalid reports parameters bloom_init refuses (zero capacity, an
	// error rate outside (0, 1), a size too large to represent).
	ErrInvalid = errors.New("bloom: invalid parameters")
	// ErrNoMemory reports a link that would take the filter's bit arrays
	// past MaxBytes.
	ErrNoMemory = errors.New("bloom: insufficient memory")
	// ErrFull reports an add to a full non-scaling filter.
	ErrFull = errors.New("bloom: non scaling filter is full")
	// ErrBadData reports a SCANDUMP header or chunk that does not decode.
	ErrBadData = errors.New("bloom: received bad data")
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

// link is one fixed-size Bloom filter in the chain (struct bloom plus the
// SBLink item count).
type link struct {
	entries uint64  // capacity: items it holds before the next link is added
	errRate float64 // target false positive rate
	bpe     float64 // bits per entry
	bits    uint64  // bit count, bytes*8
	bytes   uint64  // len(bf)
	hashes  uint32  // bit positions per item
	n2      uint8   // log2 of the bit count for power-of-two links, else 0
	force64 bool    // 64-bit index arithmetic (OptForce64)
	size    uint64  // items added to this link
	bf      []byte  // the bit array
}

// Filter is a scalable Bloom filter: a chain of links, each with twice
// (growth times) the capacity and half the error rate of the previous one.
// It is not safe for concurrent use; the keyspace's shard lock guards it.
type Filter struct {
	links   []link
	size    uint64 // items added across all links
	options uint32
	growth  uint32
}

// maxBPE is the largest bits-per-entry any link can have: the one of the
// smallest positive error rate (about 1549.45). Smaller error rates are 0,
// which bloom_init refuses.
var maxBPE = calcBPE(math.SmallestNonzeroFloat64)

// bpeLimit is the largest bits-per-entry a loaded header may declare: maxBPE
// rounded up, so a value another libm computed a few ulps higher still
// loads. It bounds a lookup to ceil(ln2*1550) = 1075 bit probes per link,
// whatever a crafted BF.LOADCHUNK or RESTORE payload says.
const bpeLimit = 1550

// calcBPE returns the bits per entry for error rate e.
func calcBPE(e float64) float64 {
	bpe := -(ln(e) / ln2Squared)
	if bpe < 0 {
		bpe = -bpe
	}
	return bpe
}

// ln is math.Log made correct for subnormal x. On amd64 math.Log is wrong
// below the smallest normal double, which would size a filter differently
// there than on arm64 or in RedisBloom; such x is scaled up first.
func ln(x float64) float64 {
	if x > 0 && x < 0x1p-1022 {
		return math.Log(x*0x1p52) - 52*math.Ln2
	}
	return math.Log(x)
}

// newLink is bloom_init: it sizes and allocates one link for entries items
// at error rate errRate, in a filter whose other links already hold used
// bytes. It returns ErrNoMemory when the filter's total would exceed
// MaxBytes or a guard refuses the allocation, where RedisBloom's TryCalloc
// would fail.
func newLink(entries uint64, errRate float64, options uint32, used uint64, guards ...Guard) (link, error) {
	l, err := sizeLink(entries, errRate, options)
	if err != nil {
		return link{}, err
	}
	if used > MaxBytes || l.bytes > MaxBytes-used || !allowed(guards, l.bytes) {
		return link{}, ErrNoMemory
	}
	l.bf = make([]byte, l.bytes)
	return l, nil
}

// sizeLink computes a link's parameters as bloom_init does, without
// allocating its bit array.
func sizeLink(entries uint64, errRate float64, options uint32) (link, error) {
	if entries < 1 || errRate <= 0 || errRate >= 1 {
		return link{}, ErrInvalid
	}
	l := link{errRate: errRate, entries: entries, bpe: calcBPE(errRate)}
	var bits uint64
	switch {
	case options&OptEntsIsBits != 0:
		if entries > 64 {
			return link{}, ErrInvalid
		}
		l.n2 = uint8(entries)
		bits = 1 << l.n2
		l.entries = uint64(float64(bits) / l.bpe)
	case options&OptNoRound != 0:
		f := float64(entries) * l.bpe
		if f >= 1<<64 {
			return link{}, ErrNoMemory
		}
		bits = uint64(f)
		if bits == 0 {
			bits = 1
		}
	default:
		bn2 := math.Logb(float64(entries) * l.bpe)
		if bn2 > 63 || math.IsInf(bn2, 1) {
			return link{}, ErrInvalid
		}
		l.n2 = uint8(bn2 + 1)
		if l.n2 >= 64 {
			return link{}, ErrNoMemory
		}
		bits = 1 << l.n2
		bitDiff := uint64(float64(bits) - float64(entries)*l.bpe)
		l.entries += uint64(float64(bitDiff) / l.bpe)
	}
	if bits%64 != 0 {
		l.bytes = (bits/64 + 1) * 8
	} else {
		l.bytes = bits / 8
	}
	l.bits = l.bytes * 8
	l.force64 = options&OptForce64 != 0
	l.hashes = uint32(math.Ceil(ln2 * l.bpe))
	return l, nil
}

// mod returns the modulus bit indexes are reduced by.
func (l *link) mod() uint64 {
	if l.n2 > 0 {
		return 1 << l.n2
	}
	return l.bits
}

// check reports whether every bit of h is set (bloom_check_h).
func (l *link) check(h hashPair) bool {
	mod := l.mod()
	for i := uint64(0); i < uint64(l.hashes); i++ {
		x := (h.a + i*h.b) % mod
		if l.bf[x>>3]&(1<<(x&7)) == 0 {
			return false
		}
	}
	return true
}

// add sets every bit of h and reports whether any was clear (the inverse of
// bloom_add_h's "already present" result).
func (l *link) add(h hashPair) bool {
	mod := l.mod()
	unset := false
	for i := uint64(0); i < uint64(l.hashes); i++ {
		x := (h.a + i*h.b) % mod
		if l.bf[x>>3]&(1<<(x&7)) == 0 {
			l.bf[x>>3] |= 1 << (x & 7)
			unset = true
		}
	}
	return unset
}

// New is SB_NewChain: a filter for capacity items at error rate errRate.
// RedisBloom's commands pass OptNoRound|OptForce64, plus OptNoScaling for a
// non-scaling filter. The first link of a scaling filter gets half the
// requested error rate, so the chain as a whole stays within it.
func New(capacity uint64, errRate float64, options, growth uint32, guards ...Guard) (*Filter, error) {
	if capacity == 0 || errRate == 0 || errRate >= 1 {
		return nil, ErrInvalid
	}
	f := &Filter{options: options, growth: growth}
	t := tightening
	if options&OptNoScaling != 0 {
		t = 1
	}
	l, err := newLink(capacity, errRate*t, options, 0, guards...)
	if err != nil {
		return nil, err
	}
	f.links = []link{l}
	return f, nil
}

// hash returns the hash pair of item under the filter's hashing option.
func (f *Filter) hash(item []byte) hashPair {
	if f.options&OptForce64 != 0 {
		return hash64(item)
	}
	return hash32(item)
}

// Add is SBChain_Add: it adds item and reports whether it was new (false
// when every link already reports it, false positives included). Adding to
// a full link appends a link with growth times the capacity and half the
// error rate; a full non-scaling filter returns ErrFull, and a link that
// cannot be created returns its creation error, leaving the filter
// unchanged. The guards are asked before a link is added.
func (f *Filter) Add(item []byte, guards ...Guard) (bool, error) {
	h := f.hash(item)
	for i := len(f.links) - 1; i >= 0; i-- {
		if f.links[i].check(h) {
			return false, nil
		}
	}
	cur := &f.links[len(f.links)-1]
	if cur.size >= cur.entries {
		if f.options&OptNoScaling != 0 {
			return false, ErrFull
		}
		l, err := newLink(cur.entries*uint64(f.growth), cur.errRate*tightening, f.options, f.bitBytes(), guards...)
		if err != nil {
			return false, err
		}
		f.links = append(f.links, l)
		cur = &f.links[len(f.links)-1]
	}
	if !cur.add(h) {
		return false, nil
	}
	cur.size++
	f.size++
	return true, nil
}

// Exists is SBChain_Check: whether item may have been added.
func (f *Filter) Exists(item []byte) bool {
	h := f.hash(item)
	for i := len(f.links) - 1; i >= 0; i-- {
		if f.links[i].check(h) {
			return true
		}
	}
	return false
}

// Capacity is the sum of the links' capacities (BF.INFO Capacity).
func (f *Filter) Capacity() uint64 {
	var c uint64
	for i := range f.links {
		c += f.links[i].entries
	}
	return c
}

// Count is the number of items added (BF.CARD, BF.INFO items).
func (f *Filter) Count() uint64 { return f.size }

// NumFilters is the number of links (BF.INFO filters).
func (f *Filter) NumFilters() int { return len(f.links) }

// Growth is the expansion factor stored with the filter.
func (f *Filter) Growth() uint32 { return f.growth }

// NonScaling reports whether the filter never adds links.
func (f *Filter) NonScaling() bool { return f.options&OptNoScaling != 0 }

// Sizes of the C structures RedisBloom's BFMemUsage counts on 64-bit
// platforms: SBChain and SBLink (struct bloom plus the item count).
const (
	chainStructSize = 32
	linkStructSize  = 64
)

// MemUsage is RedisBloom's BFMemUsage (BF.INFO Size): the chain header, one
// link header per link and the bit arrays.
func (f *Filter) MemUsage() int64 {
	n := int64(chainStructSize)
	for i := range f.links {
		n += linkStructSize + int64(f.links[i].bytes)
	}
	return n
}

// bitBytes returns the total size of the filter's bit arrays.
func (f *Filter) bitBytes() uint64 {
	var n uint64
	for i := range f.links {
		n += f.links[i].bytes
	}
	return n
}

// Clone returns a deep copy.
func (f *Filter) Clone() *Filter {
	c := *f
	c.links = make([]link, len(f.links))
	for i, l := range f.links {
		l.bf = append([]byte(nil), l.bf...)
		c.links[i] = l
	}
	return &c
}

// LinkInfo describes one link for BF.DEBUG.
type LinkInfo struct {
	Bytes, Bits, Capacity, Size uint64
	Hashes                      uint32
	HashWidth                   int
	ErrorRate                   float64
}

// Links returns a description of every link, oldest first.
func (f *Filter) Links() []LinkInfo {
	out := make([]LinkInfo, len(f.links))
	width := 32
	if f.options&OptForce64 != 0 {
		width = 64
	}
	for i := range f.links {
		l := &f.links[i]
		bits := l.bits
		if bits == 0 {
			bits = 1 << l.n2
		}
		out[i] = LinkInfo{Bytes: l.bytes, Bits: bits, Hashes: l.hashes, HashWidth: width,
			Capacity: l.entries, Size: l.size, ErrorRate: l.errRate}
	}
	return out
}

// DebugLines returns BF.DEBUG's reply lines: "size:<items>" and one line per
// link, with the ratio printed like C's %g.
func (f *Filter) DebugLines() []string {
	out := make([]string, 0, 1+len(f.links))
	out = append(out, "size:"+strconv.FormatUint(f.size, 10))
	for _, li := range f.Links() {
		out = append(out, fmt.Sprintf("bytes:%d bits:%d hashes:%d hashwidth:%d capacity:%d size:%d ratio:%s",
			li.Bytes, li.Bits, li.Hashes, li.HashWidth, li.Capacity, li.Size,
			strconv.FormatFloat(li.ErrorRate, 'g', 6, 64)))
	}
	return out
}
