// The t-digest as a module data type: registration and the serialized form.
//
// Version 1, all integers little-endian:
//
//	version:u8=1 compression:u64 min:f64 max:f64 compressions:u64
//	mergedWeight:u64 unmergedWeight:u64 merged:u32 unmerged:u32
//	mean:f64 * (merged+unmerged)
//	weight:u64 * (merged+unmerged)
//
// A digest is compressed before it is written, as RedisBloom's RDB save does.
// Compressing is all a query can change, so concurrent queries cannot alter
// the bytes or their number once encoding has started. The only buffered node
// left after compressing is that of a digest with a single observation.

package tdigest

import (
	"encoding/binary"
	"errors"
	"io"
	"math"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// Type is the t-digest's module data type: TYPE reports "TDIS-TYPE", the name
// RedisBloom registers.
var Type = &storage.ModuleType{
	NoCopy:      true,
	Tag:         storage.TagTDigest,
	Name:        "TDIS-TYPE",
	Display:     "t-digest",
	InfoCommand: "TDIGEST.INFO",
	Decode:      decode,
}

func init() { storage.RegisterModuleType(Type) }

// ModuleType implements storage.ModuleValue.
func (d *Digest) ModuleType() *storage.ModuleType { return Type }

// CloneModule implements storage.ModuleValue.
func (d *Digest) CloneModule() storage.ModuleValue { return d.Clone() }

const (
	encodingVersion = 1
	headerSize      = 1 + 6*8 + 2*4
	// chunkNodes is how many 8-byte items are written or read at a time.
	chunkNodes = 8192
)

// errCorrupt is returned for input that is not a valid digest.
var errCorrupt = errors.New("tdigest: invalid encoding")

// EncodedSize implements storage.SizedModuleValue.
func (d *Digest) EncodedSize() int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.compress()
	return headerSize + nodeBytes*int64(len(d.means))
}

// WriteEncoded implements storage.ModuleValue.
func (d *Digest) WriteEncoded(w io.Writer) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.compress()
	n := len(d.means)
	le := binary.LittleEndian
	buf := make([]byte, 0, max(headerSize, 8*min(n, chunkNodes)))
	buf = append(buf, encodingVersion)
	for _, v := range []uint64{
		uint64(d.compression), math.Float64bits(d.min), math.Float64bits(d.max),
		uint64(d.compressions), uint64(d.mergedWeight), uint64(d.unmergedWeight),
	} {
		buf = le.AppendUint64(buf, v)
	}
	buf = le.AppendUint32(buf, uint32(d.merged))
	buf = le.AppendUint32(buf, uint32(n-d.merged))
	if _, err := w.Write(buf); err != nil {
		return err
	}
	// put writes the n items item returns, a chunk at a time.
	put := func(item func(int) uint64) error {
		for start := 0; start < n; start += chunkNodes {
			buf = buf[:0]
			for i := start; i < min(start+chunkNodes, n); i++ {
				buf = le.AppendUint64(buf, item(i))
			}
			if _, err := w.Write(buf); err != nil {
				return err
			}
		}
		return nil
	}
	if err := put(func(i int) uint64 { return math.Float64bits(d.means[i]) }); err != nil {
		return err
	}
	return put(func(i int) uint64 { return uint64(d.weights[i]) })
}

// decode reads a digest of n encoded bytes. The input is untrusted: the node
// count is checked against the capacity and n, and the arrays grow only as
// data arrives.
func decode(r io.Reader, n int64) (storage.ModuleValue, error) {
	var h [headerSize]byte
	if n < headerSize {
		return nil, errCorrupt
	}
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	if h[0] != encodingVersion {
		return nil, errCorrupt
	}
	le := binary.LittleEndian
	u64 := func(i int) uint64 { return le.Uint64(h[1+8*i:]) }
	compression := u64(0)
	if compression > uint64(MaxCompression()) {
		return nil, errCorrupt
	}
	d, err := New(int64(compression))
	if err != nil {
		return nil, errCorrupt
	}
	d.min, d.max = math.Float64frombits(u64(1)), math.Float64frombits(u64(2))
	compressions, mergedW, unmergedW := u64(3), u64(4), u64(5)
	merged, unmerged := uint64(le.Uint32(h[49:])), uint64(le.Uint32(h[53:]))
	count := merged + unmerged
	if compressions > math.MaxInt64 || mergedW > math.MaxInt64 || unmergedW > math.MaxInt64-mergedW ||
		(merged == 0) != (mergedW == 0) || (unmerged == 0) != (unmergedW == 0) ||
		count > uint64(d.capacity) || n != headerSize+nodeBytes*int64(count) {
		return nil, errCorrupt
	}
	d.compressions, d.mergedWeight, d.unmergedWeight = int64(compressions), int64(mergedW), int64(unmergedW)
	d.merged = int(merged)

	buf := make([]byte, 8*min(count, chunkNodes))
	// get reads count items and passes each to item.
	get := func(item func(uint64) bool) error {
		for left := int(count); left > 0; {
			k := min(left, chunkNodes)
			if _, err := io.ReadFull(r, buf[:8*k]); err != nil {
				return err
			}
			for i := range k {
				if !item(le.Uint64(buf[8*i:])) {
					return errCorrupt
				}
			}
			left -= k
		}
		return nil
	}
	if err := get(func(v uint64) bool {
		d.means = append(d.means, math.Float64frombits(v))
		return true
	}); err != nil {
		return nil, err
	}
	// The means have arrived, so the weights can be sized exactly.
	d.weights = make([]int64, 0, count)
	if err := get(func(v uint64) bool {
		d.weights = append(d.weights, int64(v))
		return int64(v) > 0
	}); err != nil {
		return nil, err
	}
	return d, nil
}
