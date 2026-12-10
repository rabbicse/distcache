// Top-K as a module data type: registration, memory accounting and the
// serialized form.

package topk

import (
	"encoding/binary"
	"io"
	"math"
	"strings"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// Type is the Top-K module data type: TYPE reports "TopK-TYPE", the name
// RedisBloom registers.
var Type = &storage.ModuleType{
	Tag:         storage.TagTopK,
	Name:        "TopK-TYPE",
	Display:     "Top-K",
	InfoCommand: "TOPK.INFO",
	Decode:      decodeValue,
}

func init() { storage.RegisterModuleType(Type) }

// The serialized form, little-endian:
//
//	version:u8 (1) k:u32 width:u32 depth:u32 decay:f64 rng:u64
//	bucket * width*depth   bucket := fingerprint:u32 count:u32
//	slot * k               slot   := 0:u8 | 1:u8 count:u32 length:u32 item
//
// The heap slots are in heap order. An item's fingerprint is not stored: it is
// the hash of the item.
const (
	encodingVersion = 1
	headerSize      = 29
	// slotHeader is the size of a used slot without its item.
	slotHeader = 9
	// ioBytes is the size of the write and read buffers.
	ioBytes = 64 << 10
	// growBuckets and growSlots are the chunks a stream of untrusted length
	// is read in.
	growBuckets = 128 << 10
	growSlots   = 4 << 10
	// structBytes approximates the TopK struct, mostly the decay table.
	structBytes = 8*decayTableSize + 112
)

// ModuleType implements storage.ModuleValue.
func (s *TopK) ModuleType() *storage.ModuleType { return Type }

// MemUsage implements storage.ModuleValue.
func (s *TopK) MemUsage() int64 {
	return structBytes + bucketBytes*int64(len(s.buckets)) + slotBytes*int64(len(s.heap)) + int64(s.itemBytes)
}

// CloneModule implements storage.ModuleValue.
func (s *TopK) CloneModule() storage.ModuleValue { return s.Clone() }

// EncodedSize implements storage.SizedModuleValue.
func (s *TopK) EncodedSize() int64 {
	return headerSize + bucketBytes*int64(len(s.buckets)) + int64(len(s.heap)) +
		(slotHeader-1)*int64(s.items) + int64(s.itemBytes)
}

// WriteEncoded implements storage.ModuleValue.
func (s *TopK) WriteEncoded(w io.Writer) error {
	le := binary.LittleEndian
	buf := make([]byte, 0, min(s.EncodedSize(), ioBytes+slotHeader))
	buf = append(buf, encodingVersion)
	buf = le.AppendUint32(buf, s.k)
	buf = le.AppendUint32(buf, s.width)
	buf = le.AppendUint32(buf, s.depth)
	buf = le.AppendUint64(buf, math.Float64bits(s.decay))
	buf = le.AppendUint64(buf, s.rng)
	var err error
	// flush writes the buffer once it is nearly full.
	flush := func() {
		if len(buf) >= ioBytes && err == nil {
			_, err = w.Write(buf)
			buf = buf[:0]
		}
	}
	for _, b := range s.buckets {
		buf = le.AppendUint32(buf, b.fp)
		buf = le.AppendUint32(buf, b.count)
		if flush(); err != nil {
			return err
		}
	}
	for i := range s.heap {
		h := &s.heap[i]
		if !h.used {
			buf = append(buf, 0)
		} else {
			buf = append(buf, 1)
			buf = le.AppendUint32(buf, h.count)
			buf = le.AppendUint32(buf, uint32(len(h.item)))
			// A long item goes out in pieces, not through one big buffer.
			for rest := h.item; len(rest) > 0 && err == nil; {
				n := min(len(rest), ioBytes)
				buf = append(buf, rest[:n]...)
				rest = rest[n:]
				flush()
			}
		}
		if flush(); err != nil {
			return err
		}
	}
	if len(buf) > 0 {
		_, err = w.Write(buf)
	}
	return err
}

// DecodeFrom reads a sketch of exactly n encoded bytes from r. Every size is
// checked against n and MaxBytes before it is allocated.
func DecodeFrom(r io.Reader, n int64) (*TopK, error) {
	var head [headerSize]byte
	if n < headerSize {
		return nil, ErrBadData
	}
	if _, err := io.ReadFull(r, head[:]); err != nil || head[0] != encodingVersion {
		return nil, ErrBadData
	}
	le := binary.LittleEndian
	k, width, depth := le.Uint32(head[1:]), le.Uint32(head[5:]), le.Uint32(head[9:])
	decay := math.Float64frombits(le.Uint64(head[13:]))
	if !fits(k, width, depth) || !(decay > 0 && decay <= 1) {
		return nil, ErrBadData
	}
	cells := uint64(width) * uint64(depth)
	// left is what remains after the buckets and one byte per slot.
	left := n - headerSize - int64(bucketBytes*cells) - int64(k)
	if left < 0 {
		return nil, ErrBadData
	}
	s := newEmpty(k, width, depth, decay)
	s.rng = le.Uint64(head[21:])
	// A reader that reports (Len) holding the whole value, as a DUMP payload
	// does, lets the arrays be allocated once.
	whole := false
	if l, ok := r.(interface{ Len() int }); ok {
		whole = int64(l.Len()) >= n-headerSize
	}
	buf := make([]byte, ioBytes)
	var err error
	if s.buckets, err = readBuckets(r, int(cells), whole, buf); err != nil {
		return nil, ErrBadData
	}
	if err := s.readHeap(r, left, whole, buf); err != nil {
		return nil, ErrBadData
	}
	return s, nil
}

// readBuckets reads n buckets, allocating as the data arrives unless whole
// says it is all there.
func readBuckets(r io.Reader, n int, whole bool, buf []byte) ([]bucket, error) {
	step := growBuckets
	if whole {
		step = n
	}
	var chunks [][]bucket
	for got := 0; got < n; {
		chunk := make([]bucket, min(n-got, step))
		for i := 0; i < len(chunk); {
			k := min(len(chunk)-i, len(buf)/bucketBytes)
			if _, err := io.ReadFull(r, buf[:bucketBytes*k]); err != nil {
				return nil, err
			}
			for j := range k {
				p := buf[bucketBytes*j:]
				chunk[i+j] = bucket{binary.LittleEndian.Uint32(p), binary.LittleEndian.Uint32(p[4:])}
			}
			i += k
		}
		got += len(chunk)
		chunks = append(chunks, chunk)
	}
	return join(chunks, n), nil
}

// join concatenates chunks into one slice of n elements.
func join[T any](chunks [][]T, n int) []T {
	if len(chunks) == 1 {
		return chunks[0]
	}
	all := make([]T, 0, n)
	for i, c := range chunks {
		all = append(all, c...)
		chunks[i] = nil
	}
	return all
}

// readHeap reads the k heap slots. extra is the number of bytes the used
// slots may take beyond their marker byte; all of it must be consumed.
func (s *TopK) readHeap(r io.Reader, extra int64, whole bool, buf []byte) error {
	k := int(s.k)
	step := growSlots
	if whole {
		step = k
	}
	var chunks [][]slot
	for got := 0; got < k; {
		chunk := make([]slot, min(k-got, step))
		for i := range chunk {
			if _, err := io.ReadFull(r, buf[:1]); err != nil {
				return err
			}
			switch buf[0] {
			case 0:
				continue
			case 1:
			default:
				return ErrBadData
			}
			if extra < slotHeader-1 {
				return ErrBadData
			}
			if _, err := io.ReadFull(r, buf[:slotHeader-1]); err != nil {
				return err
			}
			count, length := binary.LittleEndian.Uint32(buf), binary.LittleEndian.Uint32(buf[4:])
			if extra -= slotHeader - 1; int64(length) > extra {
				return ErrBadData
			}
			extra -= int64(length)
			item, err := readItem(r, int(length), buf)
			if err != nil {
				return err
			}
			chunk[i] = slot{item: item, fp: fingerprint(item), count: count, used: true}
			s.items++
			s.itemBytes += len(item)
		}
		got += len(chunk)
		chunks = append(chunks, chunk)
	}
	if extra != 0 {
		return ErrBadData
	}
	s.heap = join(chunks, k)
	return nil
}

// readItem reads an item of n bytes. One longer than the buffer grows as it
// arrives.
func readItem(r io.Reader, n int, buf []byte) (string, error) {
	if n <= len(buf) {
		if _, err := io.ReadFull(r, buf[:n]); err != nil {
			return "", err
		}
		return string(buf[:n]), nil
	}
	var b strings.Builder
	for b.Len() < n {
		k := min(n-b.Len(), len(buf))
		if _, err := io.ReadFull(r, buf[:k]); err != nil {
			return "", err
		}
		b.Write(buf[:k])
	}
	return b.String(), nil
}

// decodeValue adapts DecodeFrom to storage.ModuleType.Decode without turning
// a nil *TopK into a non-nil interface.
func decodeValue(r io.Reader, n int64) (storage.ModuleValue, error) {
	s, err := DecodeFrom(r, n)
	if err != nil {
		return nil, err
	}
	return s, nil
}
