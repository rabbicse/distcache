package bloom

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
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
// exceed MaxBytes, and ErrNoMemory when a guard refuses the allocation.
func FromHeader(p []byte, guards ...Guard) (*Filter, error) {
	f, err := parseHeader(p)
	if err != nil {
		return nil, err
	}
	if !allowed(guards, f.bitBytes()) {
		return nil, ErrNoMemory
	}
	for i := range f.links {
		f.links[i].bf = make([]byte, f.links[i].bytes)
	}
	return f, nil
}

// parseHeader validates a SCANDUMP header and returns the filter it shapes,
// with every link's bit array still nil.
func parseHeader(p []byte) (*Filter, error) {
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

// encodingVersion is the first byte of the snapshot form. The form is
// unchanged since version 1 (streaming only changed how it is written and
// read), so snapshots, AOF preambles and DUMP payloads written earlier load.
const encodingVersion = 1

// encodedHeaderSize is the length of the snapshot form up to the bit arrays.
func (f *Filter) encodedHeaderSize() int64 {
	return 1 + headerSize + linkSize*int64(len(f.links))
}

// EncodedSize implements storage.SizedModuleValue: the length of the
// snapshot form, from the header and the link sizes alone.
func (f *Filter) EncodedSize() int64 {
	n := f.encodedHeaderSize()
	for i := range f.links {
		n += int64(len(f.links[i].bf))
	}
	return n
}

// WriteEncoded implements storage.ModuleValue: it streams the snapshot form
// of f, a version byte, the SCANDUMP header, then every link's bit array in
// order, writing each bit array straight from the filter.
func (f *Filter) WriteEncoded(w io.Writer) error {
	hdr := make([]byte, 0, f.encodedHeaderSize())
	hdr = append(hdr, encodingVersion)
	hdr = f.AppendHeader(hdr)
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	for i := range f.links {
		if _, err := w.Write(f.links[i].bf); err != nil {
			return err
		}
	}
	return nil
}

// AppendEncoded appends the snapshot form of f to dst. It is the buffered
// counterpart of WriteEncoded, for tests and small filters.
func (f *Filter) AppendEncoded(dst []byte) []byte {
	b := bytes.NewBuffer(dst)
	_ = f.WriteEncoded(b)
	return b.Bytes()
}

// Decode parses the snapshot form in p; see DecodeFrom.
func Decode(p []byte) (*Filter, error) {
	return DecodeFrom(bytes.NewReader(p), int64(len(p)))
}

// DecodeFrom reads the snapshot form, exactly n bytes, from r, validating it
// like a SCANDUMP header and requiring exactly the bit array bytes the
// header declares. Each link's bit array is filled in place, so no second
// copy of the filter exists, and a forged length costs only the data that
// really arrives (see readLink).
func DecodeFrom(r io.Reader, n int64) (*Filter, error) {
	if n < 1+headerSize {
		return nil, ErrBadData
	}
	head := make([]byte, 1+headerSize)
	if _, err := io.ReadFull(r, head); err != nil || head[0] != encodingVersion {
		return nil, ErrBadData
	}
	links := uint64(binary.LittleEndian.Uint32(head[1+8:]))
	hdr := headerSize + linkSize*links
	if links == 0 || hdr+1 > uint64(n) {
		return nil, ErrBadData
	}
	// Read the link table in bounded steps; hdr is checked against n above
	// but n of a stream is only as honest as the file.
	for uint64(len(head)-1) < hdr {
		k := min(hdr-uint64(len(head)-1), 1<<20)
		old := len(head)
		head = append(head, make([]byte, k)...)
		if _, err := io.ReadFull(r, head[old:]); err != nil {
			return nil, ErrBadData
		}
	}
	// The declared bit array total must match the field before anything is
	// allocated for it.
	var total uint64
	for i := uint64(0); i < links; i++ {
		b := binary.LittleEndian.Uint64(head[1+headerSize+linkSize*i:])
		if b > uint64(n) || total+b > uint64(n) {
			return nil, ErrBadData
		}
		total += b
	}
	if total != uint64(n)-1-hdr {
		return nil, ErrBadData
	}
	f, err := parseHeader(head[1:])
	if err != nil {
		return nil, err
	}
	for i := range f.links {
		bf, err := readLink(r, f.links[i].bytes)
		if err != nil {
			return nil, ErrBadData
		}
		f.links[i].bf = bf
	}
	return f, nil
}

// growStep is the size of the chunks a stream of untrusted length is read in.
const growStep = 1 << 20

// readLink reads one link's size bytes from r. When r reports (Len) that it
// holds at least that many, as a DUMP payload in memory does, the array is
// allocated once. Otherwise the length came from a stream, snapshot file or
// replication link, and is only a claim: the data is read into growStep
// chunks, each allocated only after the previous one filled, so a corrupt file
// or hostile master declaring gigabytes costs no more than the bytes it really
// sends. Once all size bytes have arrived they are copied once into an exact
// allocation, releasing the chunks as they go: the cost of an honest large
// link is one extra copy and a brief peak near twice the link, instead of the
// regrowth chain and capacity slack of append.
func readLink(r io.Reader, size uint64) ([]byte, error) {
	if l, ok := r.(interface{ Len() int }); ok && uint64(l.Len()) >= size {
		buf := make([]byte, size)
		_, err := io.ReadFull(r, buf)
		return buf, err
	}
	var chunks [][]byte
	for got := uint64(0); got < size; {
		c := make([]byte, min(size-got, growStep))
		if _, err := io.ReadFull(r, c); err != nil {
			return nil, err
		}
		chunks = append(chunks, c)
		got += uint64(len(c))
	}
	if len(chunks) == 1 {
		return chunks[0], nil
	}
	buf := make([]byte, 0, size)
	for i, c := range chunks {
		buf = append(buf, c...)
		chunks[i] = nil
	}
	return buf, nil
}
