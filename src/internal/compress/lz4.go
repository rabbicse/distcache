// A self-contained LZ4 block compressor and decompressor.
//
// The output is the LZ4 block format (no frame): a run of sequences, each
//
//	token        u8: high nibble literal length, low nibble match length - 4
//	[litlen+]    255-continued extension when the literal nibble is 15
//	literals     the literal bytes
//	offset       u16 little endian, 1..65535 bytes back
//	[matchlen+]  255-continued extension when the match nibble is 15
//
// and a last sequence of literals only. As the format requires, the last five
// bytes are always literals and no match starts in the last twelve, so any
// LZ4 block decoder reads the output. The encoder is the greedy single-probe
// hash search of LZ4's fast mode, with its skip acceleration over
// incompressible runs.
//
// The decoder is written for hostile input: every length and offset is
// checked against both buffers before use, and the output must come out at
// exactly the expected size.

package compress

import (
	"encoding/binary"
	"math/bits"
	"sync"
)

const (
	lz4MinMatch     = 4
	lz4LastLiterals = 5  // the block ends with at least this many literals
	lz4MatchLimit   = 12 // no match starts within this many bytes of the end
	lz4MaxOffset    = 65535
	lz4MaxTableBits = 14
	lz4MinTableBits = 8
)

// lz4TablePool holds hash tables of the largest size; smaller inputs use a
// prefix. Entries are position+1, so the zero value means empty.
var lz4TablePool = sync.Pool{New: func() any { return new([1 << lz4MaxTableBits]int32) }}

// newBytesPool returns a pool of byte slices, initially empty.
func newBytesPool() *sync.Pool {
	return &sync.Pool{New: func() any { b := []byte(nil); return &b }}
}

// lz4Compress compresses src, failing when the output would exceed limit.
func lz4Compress(src []byte, limit int) ([]byte, bool) {
	var dst []byte
	pooled := limit <= scratchMax
	var bp *[]byte
	if pooled {
		bp = scratchPool.Get().(*[]byte)
		if cap(*bp) < limit {
			*bp = make([]byte, limit)
		}
		dst = (*bp)[:limit]
	} else {
		dst = make([]byte, limit)
	}
	table := lz4TablePool.Get().(*[1 << lz4MaxTableBits]int32)
	n := lz4Encode(dst, src, table[:1<<lz4TableBits(len(src))])
	lz4TablePool.Put(table)
	var out []byte
	if n > 0 {
		out = make([]byte, n)
		copy(out, dst[:n])
	}
	if pooled {
		scratchPool.Put(bp)
	}
	return out, n > 0
}

// lz4TableBits sizes the hash table to the input: about one slot per four
// bytes, so clearing it never costs more than the compression itself.
func lz4TableBits(n int) int {
	b := bits.Len(uint(n)) - 2
	return max(lz4MinTableBits, min(lz4MaxTableBits, b))
}

// lz4Hash maps four input bytes to a table slot.
func lz4Hash(v uint32, shift uint) uint32 { return (v * 2654435761) >> shift }

// lz4Encode writes the LZ4 block of src to dst and returns its length, or 0
// when it does not fit in dst. table must be a power-of-two length.
func lz4Encode(dst, src []byte, table []int32) int {
	clear(table)
	n := len(src)
	shift := uint(32 - bits.Len(uint(len(table))-1))
	d, anchor := 0, 0
	if n > lz4MatchLimit {
		limit := n - lz4MatchLimit // matches start before this
		i := 0
		for i < limit {
			seq := binary.LittleEndian.Uint32(src[i:])
			h := lz4Hash(seq, shift)
			ref := int(table[h]) - 1
			table[h] = int32(i + 1)
			if ref < 0 || i-ref > lz4MaxOffset || binary.LittleEndian.Uint32(src[ref:]) != seq {
				// Step further the longer nothing has matched, as LZ4 does:
				// incompressible input is skipped through quickly.
				i += 1 + (i-anchor)>>6
				continue
			}
			// Extend backwards over equal bytes not yet emitted.
			for i > anchor && ref > 0 && src[i-1] == src[ref-1] {
				i--
				ref--
			}
			// Extend forwards, keeping the last literals free.
			end := i + lz4MinMatch
			for r := ref + lz4MinMatch; end < n-lz4LastLiterals && src[end] == src[r]; r++ {
				end++
			}
			d = lz4Sequence(dst, d, src[anchor:i], i-ref, end-i-lz4MinMatch)
			if d < 0 {
				return 0
			}
			i, anchor = end, end
			if i-2 < limit {
				// Remember a position inside the match too, which helps
				// the next search on repetitive data.
				table[lz4Hash(binary.LittleEndian.Uint32(src[i-2:]), shift)] = int32(i - 2 + 1)
			}
		}
	}
	// The last literals.
	lits := n - anchor
	need := 1 + lits + lits/255 + 1
	if d+need > len(dst) {
		return 0
	}
	d = lz4Token(dst, d, lits, 0)
	d += copy(dst[d:], src[anchor:])
	return d
}

// lz4Token writes the token for lits literals and a match-length nibble
// matchNibble, plus the literal length extension, and returns the new
// position. The caller has checked the space.
func lz4Token(dst []byte, d, lits, matchNibble int) int {
	tok := byte(matchNibble)
	if lits >= 15 {
		tok |= 15 << 4
	} else {
		tok |= byte(lits) << 4
	}
	dst[d] = tok
	d++
	if lits >= 15 {
		d = lz4Length(dst, d, lits-15)
	}
	return d
}

// lz4Length writes a 255-continued length extension.
func lz4Length(dst []byte, d, n int) int {
	for n >= 255 {
		dst[d] = 255
		d++
		n -= 255
	}
	dst[d] = byte(n)
	return d + 1
}

// lz4Sequence writes one sequence (literals, then a match of matchLen+4
// bytes offset bytes back) at d and returns the new position, or -1 when it
// does not fit.
func lz4Sequence(dst []byte, d int, lits []byte, offset, matchLen int) int {
	need := 1 + len(lits) + len(lits)/255 + 1 + 2 + matchLen/255 + 1
	if d+need > len(dst) {
		return -1
	}
	d = lz4Token(dst, d, len(lits), min(matchLen, 15))
	d += copy(dst[d:], lits)
	dst[d] = byte(offset)
	dst[d+1] = byte(offset >> 8)
	d += 2
	if matchLen >= 15 {
		d = lz4Length(dst, d, matchLen-15)
	}
	return d
}

// lz4Decode decodes the LZ4 block src into dst, which must come out exactly
// full.
func lz4Decode(dst, src []byte) error {
	s, d := 0, 0
	for {
		if s >= len(src) {
			return ErrCorrupt
		}
		tok := src[s]
		s++
		lits := int(tok >> 4)
		if lits == 15 {
			var ok bool
			if lits, s, ok = lz4ReadLength(src, s, lits, len(dst)); !ok {
				return ErrCorrupt
			}
		}
		if lits > len(src)-s || lits > len(dst)-d {
			return ErrCorrupt
		}
		d += copy(dst[d:], src[s:s+lits])
		s += lits
		if s == len(src) {
			// A block ends after the literals of its last sequence.
			if d != len(dst) {
				return ErrCorrupt
			}
			return nil
		}
		if len(src)-s < 2 {
			return ErrCorrupt
		}
		offset := int(src[s]) | int(src[s+1])<<8
		s += 2
		if offset == 0 || offset > d {
			return ErrCorrupt
		}
		match := int(tok & 15)
		if match == 15 {
			var ok bool
			if match, s, ok = lz4ReadLength(src, s, match, len(dst)); !ok {
				return ErrCorrupt
			}
		}
		match += lz4MinMatch
		if match > len(dst)-d {
			return ErrCorrupt
		}
		// Copy from the output itself. When the match overlaps what it
		// writes (offset < match) the source repeats with period offset;
		// each pass copies everything written so far from start, which
		// is a whole number of periods, so the copies double in size.
		start, end := d-offset, d+match
		for d < end {
			d += copy(dst[d:end], dst[start:d])
		}
	}
}

// lz4ReadLength reads a 255-continued length extension at s, adding it to n.
// It fails when the input ends first or n passes limit, which also keeps n
// from overflowing on a forged run of 255 bytes.
func lz4ReadLength(src []byte, s, n, limit int) (int, int, bool) {
	for {
		if s >= len(src) {
			return 0, 0, false
		}
		b := src[s]
		s++
		n += int(b)
		if n > limit {
			return 0, 0, false
		}
		if b != 255 {
			return n, s, true
		}
	}
}
