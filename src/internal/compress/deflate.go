// DEFLATE (RFC 1951, raw, no zlib or gzip header) through compress/flate at
// BestSpeed. A flate writer carries several hundred kilobytes of state and a
// reader tens of kilobytes, so both are pooled: without that every compressed
// write would allocate and the garbage collector would pay for it.

package compress

import (
	"bytes"
	"compress/flate"
	"errors"
	"io"
	"sync"
)

// errTooBig stops a DEFLATE write once the output passes the size worth
// keeping, so incompressible input is abandoned early.
var errTooBig = errors.New("compress: output over limit")

// boundedBuffer is an io.Writer into a byte slice that refuses to grow past
// limit.
type boundedBuffer struct {
	b     []byte
	limit int
}

func (w *boundedBuffer) Write(p []byte) (int, error) {
	if len(w.b)+len(p) > w.limit {
		return 0, errTooBig
	}
	w.b = append(w.b, p...)
	return len(p), nil
}

// deflater is a pooled flate writer with its output buffer.
type deflater struct {
	w   *flate.Writer
	out boundedBuffer
}

var deflaterPool = sync.Pool{New: func() any {
	d := &deflater{}
	// BestSpeed is a valid level, so NewWriter cannot fail.
	d.w, _ = flate.NewWriter(&d.out, flate.BestSpeed)
	return d
}}

// inflater is a pooled flate reader with the bytes.Reader it reads from.
type inflater struct {
	r   io.ReadCloser
	src bytes.Reader
	one [1]byte // the probe for the end of the stream, kept off the heap
}

var inflaterPool = sync.Pool{New: func() any {
	f := &inflater{}
	f.r = flate.NewReader(&f.src)
	return f
}}

// deflateCompress compresses src, failing when the output would exceed
// limit.
func deflateCompress(src []byte, limit int) ([]byte, bool) {
	d := deflaterPool.Get().(*deflater)
	d.out.b = d.out.b[:0]
	d.out.limit = limit
	d.w.Reset(&d.out)
	_, err := d.w.Write(src)
	if err == nil {
		err = d.w.Close()
	}
	var out []byte
	if err == nil {
		out = bytes.Clone(d.out.b)
	}
	if cap(d.out.b) > scratchMax {
		d.out.b = nil // do not pin a huge buffer in the pool
	}
	deflaterPool.Put(d)
	return out, err == nil
}

// deflateDecode inflates src into dst, which must come out exactly full with
// src fully consumed.
func deflateDecode(dst, src []byte) error {
	f := inflaterPool.Get().(*inflater)
	defer inflaterPool.Put(f)
	f.src.Reset(src)
	if err := f.r.(flate.Resetter).Reset(&f.src, nil); err != nil {
		return ErrCorrupt
	}
	if _, err := io.ReadFull(f.r, dst); err != nil {
		return ErrCorrupt
	}
	// The stream must end here: one more byte would mean the declared
	// length is wrong.
	if n, err := f.r.Read(f.one[:]); n != 0 || err != io.EOF {
		return ErrCorrupt
	}
	if f.src.Len() != 0 {
		return ErrCorrupt
	}
	return nil
}
