// The Count-min sketch as a module data type: registration, memory
// accounting and the serialized form.

package cms

import (
	"encoding/binary"
	"io"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// Type is the Count-min sketch's module data type: TYPE reports "CMSk-TYPE",
// the name RedisBloom registers.
var Type = &storage.ModuleType{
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
// as a DUMP payload in memory does, the array is allocated once. Otherwise
// the length is only the stream's claim, so memory is allocated a chunk at a
// time as the data arrives and joined at the end.
func readCells(r io.Reader, n int) ([]uint32, error) {
	step := growCells
	if l, ok := r.(interface{ Len() int }); ok && l.Len()/cellBytes >= n {
		step = n
	}
	buf := make([]byte, cellBytes*min(n, ioCells))
	var chunks [][]uint32
	for got := 0; got < n; {
		chunk := make([]uint32, min(n-got, step))
		for i := 0; i < len(chunk); {
			k := min(len(chunk)-i, ioCells)
			if _, err := io.ReadFull(r, buf[:cellBytes*k]); err != nil {
				return nil, err
			}
			for j := range k {
				chunk[i+j] = binary.LittleEndian.Uint32(buf[cellBytes*j:])
			}
			i += k
		}
		got += len(chunk)
		chunks = append(chunks, chunk)
	}
	if len(chunks) == 1 {
		return chunks[0], nil
	}
	all := make([]uint32, 0, n)
	for i, c := range chunks {
		all = append(all, c...)
		chunks[i] = nil
	}
	return all, nil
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
