// The Count-min sketch as a module data type: registration, memory
// accounting and the serialized form.

package cms

import (
	"encoding/binary"
	"io"

	"github.com/rabbicse/distcache/src/internal/ds/lazyslice"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// Type is the Count-min sketch's module data type: TYPE reports "CMSk-TYPE",
// the name RedisBloom registers.
var Type = &storage.ModuleType{
	NoCopy:      true,
	Tag:         storage.TagCMS,
	Name:        "CMSk-TYPE",
	Display:     "Count-min sketch",
	InfoCommand: "CMS.INFO",
	Decode:      decodeValue,
}

func init() { storage.RegisterModuleType(Type) }

// The serialized form, little-endian:
//
//	version:u8 (1) width:u64 depth:u64 count:u64 counter:u32 * width*depth
const (
	encodingVersion = 1
	headerSize      = 25
	// ioCells is how many counters one write or read moves.
	ioCells = 16 << 10
	// growCells is the chunk a stream of untrusted length is read in.
	growCells = 256 << 10
	// structBytes approximates the Sketch struct itself.
	structBytes = 48
)

// ModuleType implements storage.ModuleValue.
func (s *Sketch) ModuleType() *storage.ModuleType { return Type }

// MemUsage implements storage.ModuleValue.
func (s *Sketch) MemUsage() int64 { return structBytes + cellBytes*int64(len(s.cells)) }

// CloneModule implements storage.ModuleValue.
func (s *Sketch) CloneModule() storage.ModuleValue { return s.Clone() }

// EncodedSize implements storage.SizedModuleValue.
func (s *Sketch) EncodedSize() int64 { return headerSize + cellBytes*int64(len(s.cells)) }

// WriteEncoded implements storage.ModuleValue.
func (s *Sketch) WriteEncoded(w io.Writer) error {
	le := binary.LittleEndian
	buf := make([]byte, 0, headerSize+cellBytes*min(len(s.cells), ioCells))
	buf = append(buf, encodingVersion)
	buf = le.AppendUint64(buf, s.width)
	buf = le.AppendUint64(buf, s.depth)
	buf = le.AppendUint64(buf, s.count)
	for rest := s.cells; ; {
		n := min(len(rest), ioCells)
		for _, c := range rest[:n] {
			buf = le.AppendUint32(buf, c)
		}
		if _, err := w.Write(buf); err != nil {
			return err
		}
		if rest = rest[n:]; len(rest) == 0 {
			return nil
		}
		buf = buf[:0]
	}
}

// DecodeFrom reads a sketch of exactly n encoded bytes from r. The
// dimensions are checked against n and MaxBytes before the counters are
// allocated.
func DecodeFrom(r io.Reader, n int64) (*Sketch, error) {
	var head [headerSize]byte
	if n < headerSize {
		return nil, ErrBadData
	}
	if _, err := io.ReadFull(r, head[:]); err != nil || head[0] != encodingVersion {
		return nil, ErrBadData
	}
	le := binary.LittleEndian
	s := &Sketch{width: le.Uint64(head[1:]), depth: le.Uint64(head[9:]), count: le.Uint64(head[17:])}
	if !fits(s.width, s.depth) || uint64(n-headerSize) != cellBytes*s.width*s.depth {
		return nil, ErrBadData
	}
	cells, err := readCells(r, int(s.width*s.depth))
	if err != nil {
		return nil, ErrBadData
	}
	s.cells = cells
	return s, nil
}

// readCells reads n counters. When r reports (Len) that it holds them all,
// as a DUMP payload in memory does, the array is allocated once; otherwise
// the length is only the stream's claim and lazyslice allocates as the data
// arrives.
func readCells(r io.Reader, n int) ([]uint32, error) {
	l, ok := r.(interface{ Len() int })
	whole := ok && l.Len()/cellBytes >= n
	buf := make([]byte, cellBytes*min(n, ioCells))
	return lazyslice.Read(n, growCells, whole, func(part []uint32) error {
		for len(part) > 0 {
			k := min(len(part), ioCells)
			if _, err := io.ReadFull(r, buf[:cellBytes*k]); err != nil {
				return err
			}
			for j := range k {
				part[j] = binary.LittleEndian.Uint32(buf[cellBytes*j:])
			}
			part = part[k:]
		}
		return nil
	})
}

// decodeValue adapts DecodeFrom to storage.ModuleType.Decode without turning
// a nil *Sketch into a non-nil interface.
func decodeValue(r io.Reader, n int64) (storage.ModuleValue, error) {
	s, err := DecodeFrom(r, n)
	if err != nil {
		return nil, err
	}
	return s, nil
}
