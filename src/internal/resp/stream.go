// Streamed bulk replies, for payloads too large to build first.

package resp

import (
	"errors"
	"fmt"
	"io"
)

// errBulkLength reports a producer that did not write the length it declared.
var errBulkLength = errors.New("resp: bulk string body does not match its declared length")

// WriteBulkFrom writes a bulk string of exactly n bytes that body writes to
// the io.Writer it is given. The bytes are flushed to Out as they arrive, so
// the reply is never held whole; a writer without Out, or whose AckGate holds
// output back, buffers it as WriteBulk would. The output limit is checked
// against the whole length up front, as for WriteBulk.
//
// It returns body's error, or one for a body of the wrong length. If nothing
// had been sent yet the partial reply is discarded and the caller may reply
// with an error; otherwise the protocol stream is broken and Err reports the
// failure from then on.
func (w *Writer) WriteBulkFrom(n int64, body func(io.Writer) error) error {
	if n >= largeAppend && w.overLimit(len(w.buf)+int(n)) {
		return w.err
	}
	mark, flushes := len(w.buf), w.Flushes()
	w.header('$', n)
	sink := bulkSink{w: w, left: n}
	err := body(&sink)
	if err == nil && sink.left != 0 {
		err = fmt.Errorf("%w: %d bytes short", errBulkLength, sink.left)
	}
	if err == nil {
		w.buf = append(w.buf, '\r', '\n')
		w.maybeFlush()
		return w.err
	}
	if w.Flushes() == flushes {
		w.Truncate(mark)
		return err
	}
	if w.err == nil {
		w.err = err
	}
	w.buf = w.buf[:0]
	return err
}

// bulkSink is the io.Writer a WriteBulkFrom body writes to.
type bulkSink struct {
	w    *Writer
	left int64 // bytes still expected
}

// Write appends p to the reply, flushing as the buffer fills.
func (s *bulkSink) Write(p []byte) (int, error) {
	if int64(len(p)) > s.left {
		return 0, fmt.Errorf("%w: too long", errBulkLength)
	}
	total := len(p)
	for len(p) > 0 {
		if s.w.err != nil {
			return total - len(p), s.w.err
		}
		k := min(len(p), flushThreshold)
		s.w.buf = append(s.w.buf, p[:k]...)
		p = p[k:]
		s.left -= int64(k)
		s.w.maybeFlush()
	}
	return total, s.w.err
}
