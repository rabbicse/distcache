// Compressed string values and the single accessor every string read goes
// through.
//
// A string value is normally a []byte in Entry.Value. With value compression
// it may instead be a *Compressed: the compressed bytes, the algorithm and
// the original length. Both are TYPE "string". Code that needs a string's
// bytes calls StringBytes, which returns a []byte value as it is (the same
// type assertion the code made before compression existed, inlined) and
// decompresses only a *Compressed, so no read path can see compressed bytes
// and an uncompressed read costs nothing extra.
//
// A *Compressed is immutable: commands that modify a string decompress it,
// change the copy and store a new value. That lets CloneValue share it, and
// keeps the compression statistics (Keyspace.CompressionStats) exact, since
// a value's sizes never change while it is stored.

package storage

import (
	"fmt"
	"sync/atomic"

	"github.com/rabbicse/distcache/src/internal/compress"
)

// Compressed is a string value stored compressed.
type Compressed struct {
	// Data is the compressed form of the value.
	Data []byte
	// Len is the length of the original value, so STRLEN needs no
	// decompression.
	Len int
	// Algo is the algorithm Data was compressed with. It is kept per value,
	// so changing value-compression-algorithm never affects stored values.
	Algo compress.Algorithm
}

// compressedOverhead is the estimated memory of the Compressed header itself
// (a slice, an int and a byte, rounded to the allocation size class).
const compressedOverhead = 48

// CompressString returns b compressed with alg, or nil when compression
// does not save at least an eighth of its size (the value is then stored as
// it is).
func CompressString(alg compress.Algorithm, b []byte) *Compressed {
	data, ok := compress.Compress(alg, b)
	if !ok {
		return nil
	}
	return &Compressed{Data: data, Len: len(b), Algo: alg}
}

// Bytes returns the original value in a new slice, which the caller may
// modify. Values are checked when created or loaded, so failing to decode
// one means memory corruption; it panics rather than return wrong data.
func (z *Compressed) Bytes() []byte {
	b, err := compress.Decompress(z.Algo, z.Data, z.Len)
	if err != nil {
		panic(fmt.Sprintf("storage: compressed value does not decode (%s, %d bytes): %v", z.Algo, z.Len, err))
	}
	return b
}

// StringBytes returns the bytes of a string value and true, or nil and false
// when v is not a string. A compressed value is decompressed into a new
// slice; an uncompressed one is returned as stored, so callers must not
// modify the result in place unless they copied it (as before compression
// existed). It is small enough to inline: the uncompressed case is a single
// type assertion.
func StringBytes(v any) (b []byte, ok bool) {
	if b, ok = v.([]byte); !ok {
		b, ok = compressedBytes(v)
	}
	return b, ok
}

// compressedBytes is the out-of-line half of StringBytes.
//
//go:noinline
func compressedBytes(v any) ([]byte, bool) {
	if z, ok := v.(*Compressed); ok {
		return z.Bytes(), true
	}
	return nil, false
}

// StringLen returns the length of a string value without decompressing it,
// and false when v is not a string.
func StringLen(v any) (int, bool) {
	switch x := v.(type) {
	case []byte:
		return len(x), true
	case *Compressed:
		return x.Len, true
	}
	return 0, false
}

// IsString reports whether v is a string value, compressed or not.
func IsString(v any) bool {
	switch v.(type) {
	case []byte, *Compressed:
		return true
	}
	return false
}

// CompressionOf returns the algorithm a value is stored with: None for any
// value that is not a compressed string.
func CompressionOf(v any) compress.Algorithm {
	if z, ok := v.(*Compressed); ok {
		return z.Algo
	}
	return compress.None
}

// CompressionStats are the totals over every compressed value in the
// keyspace.
type CompressionStats struct {
	Values   int64 // compressed values stored
	Original int64 // their total length before compression
	Stored   int64 // their total compressed length
}

// compressionCounters keep CompressionStats exact: they change exactly when
// a compressed value enters or leaves the keyspace.
type compressionCounters struct {
	values, original, stored atomic.Int64
}

// count adds (sign 1) or removes (sign -1) v from the counters when it is a
// compressed value. For any other value it is one failed type assertion.
func (c *compressionCounters) count(v any, sign int64) {
	if z, ok := v.(*Compressed); ok {
		c.values.Add(sign)
		c.original.Add(sign * int64(z.Len))
		c.stored.Add(sign * int64(len(z.Data)))
	}
}

// CompressionStats returns the compression totals of the keyspace.
func (ks *Keyspace) CompressionStats() CompressionStats {
	return CompressionStats{
		Values:   ks.compression.values.Load(),
		Original: ks.compression.original.Load(),
		Stored:   ks.compression.stored.Load(),
	}
}
