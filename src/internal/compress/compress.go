// Package compress holds the value compression algorithms: a built-in
// LZ4-block compressor and DEFLATE (compress/flate at its fastest level).
//
// Both compress whole values and never stream: the caller keeps the original
// length next to the compressed bytes, so decompression knows its output size
// before it starts, allocates exactly that and refuses input that would
// produce more or less. That makes the decoders safe on malicious input (a
// forged DUMP payload or snapshot): no decompression bomb can make them
// allocate more than the declared length, which the caller bounds.
package compress

import (
	"errors"
	"strings"
)

// Algorithm identifies a compression algorithm. Its numeric value is stored
// with every compressed value (and in snapshots), so the values are part of
// the persistent format and must never be renumbered.
type Algorithm uint8

// The algorithms. None marks a value that is not compressed.
const (
	None    Algorithm = 0
	LZ4     Algorithm = 1
	Deflate Algorithm = 2
)

// ErrCorrupt reports compressed data that does not decode to exactly the
// declared length.
var ErrCorrupt = errors.New("compress: corrupt data")

// ErrUnknownAlgorithm reports an algorithm id this build does not know.
var ErrUnknownAlgorithm = errors.New("compress: unknown algorithm")

// String returns the algorithm's configuration name: "lz4", "deflate" or
// "none".
func (a Algorithm) String() string {
	switch a {
	case LZ4:
		return "lz4"
	case Deflate:
		return "deflate"
	case None:
		return "none"
	}
	return "unknown"
}

// Valid reports whether a names a real compression algorithm (not None).
func (a Algorithm) Valid() bool { return a == LZ4 || a == Deflate }

// Parse returns the algorithm named s ("lz4" or "deflate", any case).
func Parse(s string) (Algorithm, bool) {
	switch strings.ToLower(s) {
	case "lz4":
		return LZ4, true
	case "deflate":
		return Deflate, true
	}
	return None, false
}

// MaxExpansion bounds how many original bytes one compressed byte can stand
// for, with some slack: an LZ4 match byte of 255 adds 255 bytes, a DEFLATE
// stream reaches about 1032:1. A declared original length above
// MaxExpansion*len(data)+64 cannot be genuine, and decoders of untrusted input
// refuse it before allocating.
const MaxExpansion = 1100

// PlausibleLen reports whether n original bytes could come from stored
// compressed bytes.
func PlausibleLen(stored, n int) bool {
	return n > 0 && uint64(n) <= uint64(stored)*MaxExpansion+64
}

// worthIt is the largest compressed size kept for an n-byte value: the
// compressed form must save at least an eighth of the original, otherwise
// the CPU spent on every read is not paid back in memory.
func worthIt(n int) int { return n - (n+7)/8 }

// Compress compresses src with alg. It returns ok=false, and no data, when
// the result would not save at least an eighth of len(src), when src is
// empty or too large to compress (over 2 GiB), or when alg is not a real
// algorithm. The returned slice is freshly allocated and exactly sized.
func Compress(alg Algorithm, src []byte) (out []byte, ok bool) {
	if len(src) == 0 || len(src) > maxInput {
		return nil, false
	}
	limit := worthIt(len(src))
	if limit <= 0 {
		return nil, false
	}
	switch alg {
	case LZ4:
		return lz4Compress(src, limit)
	case Deflate:
		return deflateCompress(src, limit)
	}
	return nil, false
}

// Decompress returns the n original bytes of src, compressed with alg. It
// fails with ErrCorrupt when src does not decode to exactly n bytes.
func Decompress(alg Algorithm, src []byte, n int) ([]byte, error) {
	if n <= 0 || n > maxInput {
		return nil, ErrCorrupt
	}
	dst := make([]byte, n)
	if err := DecompressInto(alg, dst, src); err != nil {
		return nil, err
	}
	return dst, nil
}

// DecompressInto decompresses src into dst, which must be exactly the
// original length.
func DecompressInto(alg Algorithm, dst, src []byte) error {
	switch alg {
	case LZ4:
		return lz4Decode(dst, src)
	case Deflate:
		return deflateDecode(dst, src)
	}
	return ErrUnknownAlgorithm
}

// Check reports whether src decodes to exactly n bytes with alg, without
// keeping the output. Loaders use it on untrusted input (snapshots, RESTORE
// payloads) so a corrupt value is refused at load and not when it is read.
// Callers must check PlausibleLen first: Check allocates n bytes.
func Check(alg Algorithm, src []byte, n int) error {
	if !alg.Valid() {
		return ErrUnknownAlgorithm
	}
	if n <= 0 || n > maxInput {
		return ErrCorrupt
	}
	if n <= scratchMax {
		bp := scratchPool.Get().(*[]byte)
		defer scratchPool.Put(bp)
		if cap(*bp) < n {
			*bp = make([]byte, n)
		}
		return DecompressInto(alg, (*bp)[:n], src)
	}
	return DecompressInto(alg, make([]byte, n), src)
}

// maxInput is the largest value compressed: LZ4 positions are int32 here.
const maxInput = 1<<31 - 1

// scratchMax is the largest buffer kept in scratchPool, so a rare huge value
// does not pin a huge buffer.
const scratchMax = 1 << 20

// scratchPool holds output buffers for Check and compression scratch space.
var scratchPool = newBytesPool()
