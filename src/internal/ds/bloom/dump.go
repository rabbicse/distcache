package bloom

import (
	"encoding/binary"
	"errors"
	"math"
)

// SCANDUMP layout. The header is RedisBloom's packed dumpedChainHeader
// followed by one packed dumpedChainLink per link, little-endian:
//
//	header := size:u64 nfilters:u32 options:u32 growth:u32 link*
//	link   := bytes:u64 bits:u64 size:u64 error:f64 bpe:f64 hashes:u32 entries:u64 n2:u8
//
// The bit arrays follow as chunks addressed by an iterator: 1 + the byte
// offset into the concatenation of every link's bit array.
const (
	headerSize = 20
	linkSize   = 53
	// MaxChunk is the largest chunk BF.SCANDUMP returns (MAX_SCANDUMP_SIZE).
	MaxChunk = 16 << 20
)

// AppendHeader appends the SCANDUMP header (iterator 1 of BF.SCANDUMP).
func (f *Filter) AppendHeader(dst []byte) []byte {
	le := binary.LittleEndian
	dst = le.AppendUint64(dst, f.size)
	dst = le.AppendUint32(dst, uint32(len(f.links)))
	dst = le.AppendUint32(dst, f.options)
	dst = le.AppendUint32(dst, f.growth)
	for i := range f.links {
		l := &f.links[i]
		dst = le.AppendUint64(dst, l.bytes)
		dst = le.AppendUint64(dst, l.bits)
		dst = le.AppendUint64(dst, l.size)
		dst = le.AppendUint64(dst, math.Float64bits(l.errRate))
		dst = le.AppendUint64(dst, math.Float64bits(l.bpe))
		dst = le.AppendUint32(dst, l.hashes)
		dst = le.AppendUint64(dst, l.entries)
		dst = append(dst, l.n2)
	}
	return dst
}

// linkAt is getLinkPos: the link holding chunk iterator iter (iterators start
// at 1) and the byte offset into it, or nil past the last link.
func (f *Filter) linkAt(iter int64) (*link, uint64) {
	if iter < 1 {
		return nil, 0
	}
	pos := uint64(iter - 1)
	var seek uint64
	for i := range f.links {
		l := &f.links[i]
		if seek+l.bytes > pos {
			return l, pos - seek
		}
		seek += l.bytes
	}
	return nil, 0
}

// Chunk is SBChain_GetEncodedChunk: the bit array bytes at iterator iter, at
// most maxLen of them, and the iterator of the next chunk. It returns
// (0, nil) once iter is past the end. The slice aliases the filter.
func (f *Filter) Chunk(iter int64, maxLen int) (int64, []byte) {
	l, off := f.linkAt(iter)
	if l == nil {
		return 0, nil
	}
	n := min(uint64(maxLen), l.bytes-off)
	return iter + int64(n), l.bf[off : off+n]
}

// FromHeader is SB_NewChainFromHeader: an empty filter shaped by a SCANDUMP
// header, whose bit arrays BF.LOADCHUNK then fills. It returns ErrBadData
// for a header RedisBloom would refuse, and for one whose bit arrays would
// exceed MaxBytes.
func FromHeader(p []byte) (*Filter, error) {
	if len(p) < headerSize {
		return nil, ErrBadData
	}
	le := binary.LittleEndian
	n := le.Uint32(p[8:])
	if n == 0 || uint64(len(p)) != headerSize+linkSize*uint64(n) {
		return nil, ErrBadData
	}
	f := &Filter{size: le.Uint64(p), options: le.Uint32(p[12:]), growth: le.Uint32(p[16:])}
	f.links = make([]link, n)
	var total, items uint64
	for i := range f.links {
		q := p[headerSize+linkSize*i:]
		l := &f.links[i]
		l.bytes = le.Uint64(q)
		l.bits = le.Uint64(q[8:])
		l.size = le.Uint64(q[16:])
		l.errRate = math.Float64frombits(le.Uint64(q[24:]))
		l.bpe = math.Float64frombits(le.Uint64(q[32:]))
		l.hashes = le.Uint32(q[40:])
		l.entries = le.Uint64(q[44:])
		l.n2 = q[52]
		l.force64 = f.options&OptForce64 != 0
		if !l.valid() || l.bytes > MaxBytes-total {
			return nil, ErrBadData
		}
		total += l.bytes
		if l.size > math.MaxUint64-items {
			return nil, ErrBadData
		}
		items += l.size
	}
	if f.options&^optAll != 0 || items != f.size {
		return nil, ErrBadData
	}
	for i := range f.links {
		f.links[i].bf = make([]byte, f.links[i].bytes)
	}
	return f, nil
}

// valid is bloom_validate_integrity, plus the checks C leaves to undefined
// behaviour (n2 below 64) and a resource bound RedisBloom lacks: the
// bits-per-entry must be positive and at most bpeLimit, the most any error
// rate produces, so a crafted header cannot make each lookup probe millions
// of bits while the shard lock is held. Positive bits-per-entry also means
// at least one hash.
func (l *link) valid() bool {
	if !(l.errRate > 0 && l.errRate < 1) || l.n2 >= 64 || (l.n2 != 0 && l.bits < 1<<l.n2) ||
		l.bits == 0 || l.bits != l.bytes*8 {
		return false
	}
	if !(l.bpe > 0 && l.bpe <= bpeLimit) { // also rejects NaN
		return false
	}
	return l.hashes == uint32(math.Ceil(ln2*l.bpe))
}

// Errors of LoadChunk besides ErrBadData.
var (
	// ErrNoLink reports a chunk iterator past the filter's bit arrays.
	ErrNoLink = errors.New("bloom: invalid offset - no link found")
	// ErrTooBig reports a chunk that runs past the end of its link.
	ErrTooBig = errors.New("bloom: invalid chunk - too big for current filter")
)

// LoadChunk is SBChain_LoadEncodedChunk: it copies a chunk that BF.SCANDUMP
// returned with iterator iter back into the bit arrays.
func (f *Filter) LoadChunk(iter int64, data []byte) error {
	if iter <= 0 || uint64(iter) < uint64(len(data)) {
		return ErrBadData
	}
	l, off := f.linkAt(iter - int64(len(data)))
	if l == nil {
		return ErrNoLink
	}
	if uint64(len(data)) > l.bytes-off {
		return ErrTooBig
	}
	copy(l.bf[off:], data)
	return nil
}

// encodingVersion is the first byte of AppendEncoded's output.
const encodingVersion = 1

// AppendEncoded appends the snapshot form of f: a version byte, the
// SCANDUMP header, then every link's bit array in order.
func (f *Filter) AppendEncoded(dst []byte) []byte {
	dst = append(dst, encodingVersion)
	dst = f.AppendHeader(dst)
	for i := range f.links {
		dst = append(dst, f.links[i].bf...)
	}
	return dst
}

// Decode parses the output of AppendEncoded, validating it like a SCANDUMP
// header and requiring exactly the bit array bytes the header declares.
func Decode(p []byte) (*Filter, error) {
	if len(p) < 1+headerSize || p[0] != encodingVersion {
		return nil, ErrBadData
	}
	p = p[1:]
	n := uint64(binary.LittleEndian.Uint32(p[8:]))
	hdr := headerSize + linkSize*n
	if n == 0 || uint64(len(p)) < hdr {
		return nil, ErrBadData
	}
	// Check the declared bit array total against the payload before
	// FromHeader allocates it.
	var total uint64
	for i := uint64(0); i < n; i++ {
		b := binary.LittleEndian.Uint64(p[headerSize+linkSize*i:])
		total += b
		if b > uint64(len(p)) || total > uint64(len(p)) {
			return nil, ErrBadData
		}
	}
	if total != uint64(len(p))-hdr {
		return nil, ErrBadData
	}
	f, err := FromHeader(p[:hdr])
	if err != nil {
		return nil, err
	}
	data := p[hdr:]
	for i := range f.links {
		k := copy(f.links[i].bf, data)
		data = data[k:]
	}
	return f, nil
}
