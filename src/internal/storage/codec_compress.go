// Compressed DCSNAP snapshots (version 2): the record stream cut into blocks,
// each compressed with DEFLATE at its fastest level.

package storage

import (
	"bufio"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"hash/crc64"
	"io"
)

const (
	// snapVersionCompressed is the version byte of a compressed snapshot.
	// Servers that predate it refuse such a file with "unsupported version".
	snapVersionCompressed = 2

	// compressBlockSize is the most record-stream bytes one block holds. It
	// is part of the format: a reader refuses a block that claims more, which
	// bounds what it allocates whatever the input says. It is large compared
	// with DEFLATE's 32 KiB window, so cutting the stream into blocks costs
	// almost nothing in ratio.
	compressBlockSize = 256 << 10
)

// NewCompressedEncoder is NewEncoder for a compressed snapshot. Any server
// that knows the format loads it, whatever its own settings.
func NewCompressedEncoder(w io.Writer) *Encoder {
	e := &Encoder{crc: crc64.New(crcTable), db: -1, blocks: &blockWriter{w: w}, keepCompressed: true}
	hdr := append([]byte(snapMagic), snapVersionCompressed)
	// The header goes out uncompressed, and is checksummed like version 1's.
	_, e.err = w.Write(hdr)
	e.crc.Write(hdr)
	e.n = int64(len(hdr))
	// A buffer of one block: each flush of it becomes one full block.
	e.w = bufio.NewWriterSize(e.blocks, compressBlockSize)
	return e
}

// blockWriter writes what it is given to w as compressed blocks.
type blockWriter struct {
	w   io.Writer
	fw  *flate.Writer
	out bytes.Buffer // the compressed form of the current block
}

// Write emits p as one block, or several when p is longer than a block.
func (z *blockWriter) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		k := min(len(p), compressBlockSize)
		if err := z.block(p[:k]); err != nil {
			return n, err
		}
		n, p = n+k, p[k:]
	}
	return n, nil
}

// block writes one block holding raw, which is 1 to compressBlockSize bytes.
// Data that does not shrink is stored as it is, marked by equal lengths.
func (z *blockWriter) block(raw []byte) error {
	z.out.Reset()
	if z.fw == nil {
		fw, err := flate.NewWriter(&z.out, flate.BestSpeed)
		if err != nil {
			return err
		}
		z.fw = fw
	} else {
		z.fw.Reset(&z.out)
	}
	if _, err := z.fw.Write(raw); err != nil {
		return err
	}
	if err := z.fw.Close(); err != nil {
		return err
	}
	data := z.out.Bytes()
	if len(data) >= len(raw) {
		data = raw
	}
	var hdr [2 * binary.MaxVarintLen64]byte
	n := binary.PutUvarint(hdr[:], uint64(len(raw)))
	n += binary.PutUvarint(hdr[n:], uint64(len(data)))
	if _, err := z.w.Write(hdr[:n]); err != nil {
		return err
	}
	_, err := z.w.Write(data)
	return err
}

// finish writes the end-of-blocks marker followed by trailer.
func (z *blockWriter) finish(trailer []byte) error {
	_, err := z.w.Write(append([]byte{0}, trailer...))
	return err
}

// blockReader reads the record stream back from the blocks in src. It returns
// io.EOF after the end-of-blocks marker and never reads past it. Both its
// buffers are at most compressBlockSize, whatever the input claims.
type blockReader struct {
	src    *bufio.Reader
	raw    []byte // the unread part of the current block
	buf    []byte // holds the current block, decompressed
	stored []byte // holds the current block as read from src
	in     bytes.Reader
	fr     io.ReadCloser
	err    error // sticky: io.EOF after the marker, or the first failure
}

// Read implements io.Reader over the decompressed blocks.
func (z *blockReader) Read(p []byte) (int, error) {
	if len(z.raw) == 0 {
		if z.err == nil {
			z.err = z.next()
		}
		if z.err != nil {
			return 0, z.err
		}
	}
	n := copy(p, z.raw)
	z.raw = z.raw[n:]
	return n, nil
}

// next reads and decompresses the next block into z.raw. It returns io.EOF at
// the marker; input that ends before it is io.ErrUnexpectedEOF.
func (z *blockReader) next() error {
	rawLen, err := binary.ReadUvarint(z.src)
	if err != nil {
		return badBlock(err)
	}
	if rawLen == 0 {
		return io.EOF
	}
	storedLen, err := binary.ReadUvarint(z.src)
	if err != nil {
		return badBlock(err)
	}
	if rawLen > compressBlockSize || storedLen == 0 || storedLen > rawLen {
		return fmt.Errorf("%w: block of %d bytes stored in %d", ErrBadSnapshot, rawLen, storedLen)
	}
	z.buf = resize(z.buf, int(rawLen))
	if storedLen == rawLen {
		if _, err := io.ReadFull(z.src, z.buf); err != nil {
			return badBlock(err)
		}
		z.raw = z.buf
		return nil
	}
	z.stored = resize(z.stored, int(storedLen))
	if _, err := io.ReadFull(z.src, z.stored); err != nil {
		return badBlock(err)
	}
	z.in.Reset(z.stored)
	if z.fr == nil {
		z.fr = flate.NewReader(&z.in)
	} else if err := z.fr.(flate.Resetter).Reset(&z.in, nil); err != nil {
		return badBlock(err)
	}
	if _, err := io.ReadFull(z.fr, z.buf); err != nil {
		return badBlock(err)
	}
	// The DEFLATE stream must end exactly here, using every stored byte.
	var extra [1]byte
	if n, err := io.ReadFull(z.fr, extra[:]); n != 0 || err != io.EOF || z.in.Len() != 0 {
		return fmt.Errorf("%w: block does not match its length", ErrBadSnapshot)
	}
	z.raw = z.buf
	return nil
}

// badBlock wraps a failure to read a block as ErrBadSnapshot. A plain io.EOF
// becomes io.ErrUnexpectedEOF, since only the marker ends the blocks.
func badBlock(err error) error {
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return fmt.Errorf("%w: compressed block: %w", ErrBadSnapshot, err)
}

// resize returns b with length n, reallocating only when it is too small.
func resize(b []byte, n int) []byte {
	if cap(b) < n {
		return make([]byte, n)
	}
	return b[:n]
}

// endOfBlocks checks that the record stream r ends here: nothing follows the
// EOF record in its block, and the end-of-blocks marker comes next. It
// consumes the marker.
func endOfBlocks(r *bufio.Reader) error {
	switch _, err := r.ReadByte(); err {
	case io.EOF:
		return nil
	case nil:
		return fmt.Errorf("%w: data after the end record", ErrBadSnapshot)
	default:
		return err
	}
}
