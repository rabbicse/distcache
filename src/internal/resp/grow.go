// Read buffers that start small and grow once the input needs more.

package resp

import (
	"bufio"
	"io"
)

// NewGrowingReader is NewReader with a buffer of initial bytes that
// ReadCommand replaces with one of size bytes once a read from r fills it, so
// that a connection sending little at a time costs little memory and one that
// pipelines or sends large requests reads as much per call as with a large
// buffer from the start. The buffer grows once and does not shrink.
//
// Only ReadCommand grows the buffer; a caller that keeps the result of
// Underlying must fetch it again after calling ReadCommand.
func NewGrowingReader(r io.Reader, initial, size int) *Reader {
	if initial >= size {
		return NewReader(r, size)
	}
	src := &growSource{r: r, size: size}
	rd := NewReader(src, initial)
	rd.growing = src
	rd.size.Store(int32(rd.br.Size()))
	return rd
}

// BufferSize returns the size of the read buffer. Unlike the Reader's other
// methods it is safe to call from any goroutine.
func (r *Reader) BufferSize() int { return int(r.size.Load()) }

// growSource is the source of a growing Reader's buffer. It notes when a read
// filled all the room it was given, which means more input was waiting.
type growSource struct {
	r    io.Reader
	size int  // the buffer size to grow to
	full bool // a read has filled the small buffer
	// carry is the input left in the small buffer when it was replaced; Read
	// hands it to the new one before reading from r again.
	carry []byte
}

// Read implements io.Reader.
func (g *growSource) Read(p []byte) (int, error) {
	if len(g.carry) > 0 {
		n := copy(p, g.carry)
		if g.carry = g.carry[n:]; len(g.carry) == 0 {
			g.carry = nil // let the old buffer be collected
		}
		return n, nil
	}
	n, err := g.r.Read(p)
	if n == len(p) && n > 0 && err == nil {
		g.full = true
	}
	return n, err
}

// grow replaces the small read buffer with the large one, keeping whatever
// input is still buffered.
func (r *Reader) grow() {
	g := r.growing
	r.growing = nil // it grows only once
	rest, _ := r.br.Peek(r.br.Buffered())
	g.carry = rest
	br := bufio.NewReaderSize(g, g.size)
	if len(rest) > 0 {
		// Cannot fail: carry holds this many bytes and they fit.
		_, _ = br.Peek(len(rest))
	}
	r.br = br
	r.size.Store(int32(br.Size()))
}
