// Package datasets reads and writes the vector files the lab benchmarks with
// (the fvecs/ivecs format of the ANN benchmark sets), knows which datasets
// exist, generates the synthetic set, and computes the exact cosine ground
// truth that recall is measured against.
package datasets

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

// maxDims bounds the dimension read from a record header, so a corrupt file
// fails with an error instead of a huge allocation.
const maxDims = 1 << 16

// ReadFvecs reads up to limit float32 vectors from r (limit <= 0 reads them
// all). Each record is a little-endian int32 dimension followed by that many
// little-endian float32 values; every record must have the same dimension.
func ReadFvecs(r io.Reader, limit int) ([][]float32, error) {
	var out [][]float32
	err := readRecords(r, limit, func(dim int, raw []byte) {
		v := make([]float32, dim)
		for j := range v {
			v[j] = math.Float32frombits(binary.LittleEndian.Uint32(raw[4*j:]))
		}
		out = append(out, v)
	})
	return out, err
}

// ReadIvecs reads up to limit int32 vectors from r (limit <= 0 reads them
// all), in the same record layout as ReadFvecs.
func ReadIvecs(r io.Reader, limit int) ([][]int32, error) {
	var out [][]int32
	err := readRecords(r, limit, func(dim int, raw []byte) {
		v := make([]int32, dim)
		for j := range v {
			v[j] = int32(binary.LittleEndian.Uint32(raw[4*j:]))
		}
		out = append(out, v)
	})
	return out, err
}

// readRecords reads up to limit records from r and passes each record's
// dimension and raw value bytes to add. The bytes are reused between calls.
func readRecords(r io.Reader, limit int, add func(dim int, raw []byte)) error {
	br, ok := r.(*bufio.Reader)
	if !ok {
		br = bufio.NewReaderSize(r, 1<<20)
	}
	var head [4]byte
	var raw []byte
	want := -1
	for i := 0; limit <= 0 || i < limit; i++ {
		if _, err := io.ReadFull(br, head[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("record %d: reading dimension: %w", i, err)
		}
		dim := int(int32(binary.LittleEndian.Uint32(head[:])))
		if dim <= 0 || dim > maxDims {
			return fmt.Errorf("record %d: invalid dimension %d", i, dim)
		}
		if want < 0 {
			want = dim
		} else if dim != want {
			return fmt.Errorf("record %d: dimension %d, want %d", i, dim, want)
		}
		if cap(raw) < 4*dim {
			raw = make([]byte, 4*dim)
		}
		raw = raw[:4*dim]
		if _, err := io.ReadFull(br, raw); err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return fmt.Errorf("record %d: reading values: %w", i, err)
		}
		add(dim, raw)
	}
	return nil
}

// WriteFvecs writes v to w as fvecs records. Every vector must have the same,
// non-zero length.
func WriteFvecs(w io.Writer, v [][]float32) error {
	return writeRecords(w, len(v), func(i int) int { return len(v[i]) }, func(i int, raw []byte) {
		for j, x := range v[i] {
			binary.LittleEndian.PutUint32(raw[4*j:], math.Float32bits(x))
		}
	})
}

// WriteIvecs writes v to w as ivecs records. Every vector must have the same,
// non-zero length.
func WriteIvecs(w io.Writer, v [][]int32) error {
	return writeRecords(w, len(v), func(i int) int { return len(v[i]) }, func(i int, raw []byte) {
		for j, x := range v[i] {
			binary.LittleEndian.PutUint32(raw[4*j:], uint32(x))
		}
	})
}

// writeRecords writes n records to w; dim gives record i's length and fill
// encodes its values into raw.
func writeRecords(w io.Writer, n int, dim func(i int) int, fill func(i int, raw []byte)) error {
	bw := bufio.NewWriterSize(w, 1<<20)
	raw := make([]byte, 0, 4)
	want := -1
	for i := range n {
		d := dim(i)
		if d <= 0 || d > maxDims {
			return fmt.Errorf("record %d: invalid dimension %d", i, d)
		}
		if want < 0 {
			want = d
		} else if d != want {
			return fmt.Errorf("record %d: dimension %d, want %d", i, d, want)
		}
		if cap(raw) < 4+4*d {
			raw = make([]byte, 4+4*d)
		}
		raw = raw[:4+4*d]
		binary.LittleEndian.PutUint32(raw, uint32(d))
		fill(i, raw[4:])
		if _, err := bw.Write(raw); err != nil {
			return err
		}
	}
	return bw.Flush()
}
