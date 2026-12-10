// The serialized forms of a cuckoo filter: RedisBloom's SCANDUMP header and
// chunks, and DistCache's snapshot encoding built on the same header.

package cuckoo

import (
	"bytes"
	"encoding/binary"
	"io"
	"slices"
)

// SCANDUMP layout. The header is RedisBloom's packed CFHeader, little-endian:
//
//	items:u64 buckets:u64 deletes:u64 filters:u64 bucketSize:u16 maxIterations:u16 expansion:u16
//
// The fingerprint arrays follow as chunks addressed by an iterator: 1 + the
// byte offset into the concatenation of every sub-filter.
const (
	// HeaderSize is the length of a SCANDUMP header.
	HeaderSize = 38
	// MaxChunk is the largest chunk CF.SCANDUMP returns (MAX_SCANDUMP_SIZE).
	MaxChunk = 16 << 20
)

// AppendHeader appends the SCANDUMP header (iterator 1 of CF.SCANDUMP).
func (f *Filter) AppendHeader(dst []byte) []byte {
	le := binary.LittleEndian
	dst = le.AppendUint64(dst, f.numItems)
	dst = le.AppendUint64(dst, f.numBuckets)
	dst = le.AppendUint64(dst, f.numDeletes)
	dst = le.AppendUint64(dst, uint64(len(f.subs)))
	dst = le.AppendUint16(dst, f.bucketSize)
	dst = le.AppendUint16(dst, f.maxIterations)
	return le.AppendUint16(dst, f.expansion)
}

// parseHeader validates a header and returns the filter it shapes, with the
// number and total size of its sub-filters, none of them allocated yet.
func parseHeader(p []byte) (f *Filter, filters int, total uint64, err error) {
	if len(p) != HeaderSize {
		return nil, 0, 0, ErrBadData
	}
	le := binary.LittleEndian
	f = &Filter{
		numItems: le.Uint64(p), numBuckets: le.Uint64(p[8:]), numDeletes: le.Uint64(p[16:]),
		bucketSize: le.Uint16(p[32:]), maxIterations: le.Uint16(p[34:]), expansion: le.Uint16(p[36:]),
	}
	n := le.Uint64(p[24:])
	// RedisBloom accepts an expansion that is not a power of two here,
	// though no command creates one and its own RDB loader then refuses the
	// sub-filter sizes; it is refused up front.
	if n == 0 || n > MaxFilters ||
		f.bucketSize == 0 || f.bucketSize > MaxBucketSize || f.maxIterations == 0 ||
		f.expansion > MaxExpansion || f.expansion&(f.expansion-1) != 0 || (f.expansion == 0 && n > 1) ||
		f.numBuckets == 0 || f.numBuckets > maxBuckets || f.numBuckets&(f.numBuckets-1) != 0 {
		return nil, 0, 0, ErrBadData
	}
	for i := range int(n) {
		size, ok := f.subBytes(i, total)
		if !ok {
			return nil, 0, 0, ErrBadData
		}
		total += size
	}
	return f, int(n), total, nil
}

// FromHeader returns an empty filter shaped by a SCANDUMP header, whose
// sub-filters CF.LOADCHUNK then fills. It returns ErrBadData for a header
// that is malformed, has buckets larger than maxBucketSize (the configured
// range) or describes more than MaxBytes, and ErrNoMemory when a guard
// refuses the allocation. The number of sub-filters is held to the range of
// cf-max-expansions, not to its current value, as RedisBloom's
// CuckooFilter_ValidateIntegrity does: a filter that grew past the value must
// still load.
func FromHeader(p []byte, maxBucketSize int64, guards ...Guard) (*Filter, error) {
	f, n, total, err := parseHeader(p)
	if err != nil || int64(f.bucketSize) > maxBucketSize {
		return nil, ErrBadData
	}
	if !allowed(guards, total) {
		return nil, ErrNoMemory
	}
	f.subs = make([][]byte, 0, n)
	for range n {
		if !f.grow() {
			return nil, ErrBadData
		}
	}
	return f, nil
}

// find returns the sub-filter holding byte offset off of the concatenated
// sub-filters, and the offset within it, or nil past the end.
func (f *Filter) find(off uint64) ([]byte, uint64) {
	for _, sub := range f.subs {
		if off < uint64(len(sub)) {
			return sub, off
		}
		off -= uint64(len(sub))
	}
	return nil, 0
}

// Chunk is CF_GetEncodedChunk: the bytes at iterator pos and the iterator of
// the next chunk, or (0, nil) once pos is past the end. A chunk never spans
// two sub-filters. The slice aliases the filter.
func (f *Filter) Chunk(pos int64) (int64, []byte) { return f.chunk(pos, MaxChunk) }

// chunk is Chunk with chunks of at most limit bytes.
func (f *Filter) chunk(pos int64, limit int) (int64, []byte) {
	if pos < 1 {
		return 0, nil
	}
	sub, off := f.find(uint64(pos - 1))
	if sub == nil {
		return 0, nil
	}
	// A sub-filter that fits in one chunk is returned whole, wherever in it
	// pos points, as RedisBloom does.
	data := sub
	if len(sub) > limit {
		data = sub[off:min(off+uint64(limit), uint64(len(sub)))]
	}
	return pos + int64(len(data)), data
}

// LoadChunk copies a chunk that CF.SCANDUMP returned with iterator pos back
// into the filter. It returns ErrBadData when the chunk does not lie within
// one sub-filter. (RedisBloom also accepts some chunks that start past the
// end, writing them into the last sub-filter; they are refused here.)
func (f *Filter) LoadChunk(pos int64, data []byte) error {
	if len(data) == 0 || pos <= 0 || uint64(pos-1) < uint64(len(data)) {
		return ErrBadData
	}
	sub, off := f.find(uint64(pos-1) - uint64(len(data)))
	if sub == nil || uint64(len(data)) > uint64(len(sub))-off {
		return ErrBadData
	}
	copy(sub[off:], data)
	return nil
}

// encodingVersion is the first byte of the snapshot form: the version, the
// SCANDUMP header, then every sub-filter in order.
const encodingVersion = 1

// EncodedSize implements storage.SizedModuleValue.
func (f *Filter) EncodedSize() int64 { return 1 + HeaderSize + int64(f.bytes) }

// WriteEncoded implements storage.ModuleValue: it streams the snapshot form,
// writing each sub-filter straight from the filter.
func (f *Filter) WriteEncoded(w io.Writer) error {
	hdr := f.AppendHeader([]byte{encodingVersion})
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	for _, sub := range f.subs {
		if _, err := w.Write(sub); err != nil {
			return err
		}
	}
	return nil
}

// AppendEncoded appends the snapshot form of f to dst, for tests and small
// filters.
func (f *Filter) AppendEncoded(dst []byte) []byte {
	b := bytes.NewBuffer(dst)
	_ = f.WriteEncoded(b)
	return b.Bytes()
}

// DecodeFrom reads the snapshot form, exactly n bytes, from r. The header is
// validated, and its sizes compared with n, before any sub-filter is
// allocated. The configured limits do not apply: whatever commands built
// under another configuration loads.
func DecodeFrom(r io.Reader, n int64) (*Filter, error) {
	if n < 1+HeaderSize {
		return nil, ErrBadData
	}
	var head [1 + HeaderSize]byte
	if _, err := io.ReadFull(r, head[:]); err != nil || head[0] != encodingVersion {
		return nil, ErrBadData
	}
	f, filters, total, err := parseHeader(head[1:])
	if err != nil || total != uint64(n)-uint64(len(head)) {
		return nil, ErrBadData
	}
	f.subs = make([][]byte, 0, filters)
	for i := range filters {
		size, _ := f.subBytes(i, f.bytes)
		sub, err := readSub(r, size)
		if err != nil {
			return nil, ErrBadData
		}
		f.subs = append(f.subs, sub)
		f.bytes += size
	}
	return f, nil
}

// readStep is the size of the pieces a stream of untrusted length is read in.
const readStep = 1 << 20

// readSub reads one sub-filter of size bytes. When r reports (Len) that it
// holds that much, as a DUMP payload does, the array is allocated once.
// Otherwise the size is only a claim of a snapshot file or master, so the
// data is read in pieces, each allocated after the previous one filled.
func readSub(r io.Reader, size uint64) ([]byte, error) {
	if l, ok := r.(interface{ Len() int }); size <= readStep || ok && uint64(l.Len()) >= size {
		buf := make([]byte, size)
		_, err := io.ReadFull(r, buf)
		return buf, err
	}
	var pieces [][]byte
	for got := uint64(0); got < size; {
		p := make([]byte, min(size-got, readStep))
		if _, err := io.ReadFull(r, p); err != nil {
			return nil, err
		}
		pieces = append(pieces, p)
		got += uint64(len(p))
	}
	return slices.Concat(pieces...), nil
}
