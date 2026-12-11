// RESP2/RESP3 reply encoder with buffered, mutex-guarded flushing.

package resp

import (
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

var (
	posInf = math.Inf(1)
	negInf = math.Inf(-1)
)

// Writer encodes replies into an internal buffer. When Out is set the buffer
// is flushed to it once it grows beyond flushThreshold or on Flush. With a nil
// Out the writer acts as an in-memory capture (used by EXEC, Lua, MONITOR).
//
// Proto selects the protocol version (2 or 3). RESP3-only types are mapped to
// their RESP2 equivalents exactly as Redis does.
type Writer struct {
	Out   io.Writer
	Proto int

	// Mu, when non-nil, is the mutex that serialises every write to Out
	// (the owning client's write mutex). Flush holds it around the Out.Write
	// call so out-of-band writers that lock the same mutex cannot interleave
	// bytes with a reply. It guards only the write to Out, not buf.
	Mu *sync.Mutex

	// AckGate, when non-nil, decides when buffered replies may go to Out.
	// Flush calls it with wait=true before writing, and it may block until
	// sending is safe (the server uses it to hand the AOF bytes of the
	// replied writes to the kernel first). The auto-flush, which can run
	// inside a command handler, calls it with wait=false and keeps the bytes
	// buffered when it returns false. FlushLocked does not consult it.
	AckGate func(wait bool) bool

	// buf, err and the Truncate/Len/append paths belong to the single
	// goroutine that owns the Writer; they are not safe for concurrent use.
	buf []byte
	err error
	// size is the capacity buf starts with, and returns to after a reply
	// that grew it past maxKeptBuffer.
	size int

	// locked is set (owner goroutine only) while the caller holds Mu around a
	// multi-step write; auto-flushing is suppressed so it cannot re-lock Mu.
	locked bool

	// mid is set by an auto-flush, which may split a reply, and cleared by
	// Flush, which runs at a reply boundary. It is written and read under
	// Mu; see MidReply.
	mid bool

	// OnBoundary, when non-nil, is called holding Mu when a Flush ends a
	// stretch that began with an auto-flush (MidReply turns false), so an
	// out-of-band writer waiting for a reply boundary can go on. It must
	// not block. Set it before the writer is used.
	OnBoundary func()

	// nflush counts writes to Out. It is atomic because Flush may run while
	// another goroutine holds Mu and reads Flushes.
	nflush atomic.Uint64

	// Meter, when non-nil, bounds and accounts the output waiting to be
	// written to Out. Set it before the writer is used.
	Meter OutputMeter
}

// OutputMeter bounds a Writer's unwritten output and accounts for it. The
// Writer calls it from its owning goroutine only.
type OutputMeter interface {
	// Over reports whether pending bytes waiting to be written exceed the
	// owner's output limit. The Writer asks before each write to Out and
	// before appending a large bulk string, never on every small append.
	Over(pending int) bool
	// Writing is called with n before n buffered bytes are written to Out
	// and with -n once the write returns, so the owner can count them. It
	// is called only for writes of MeteredWrite bytes or more: smaller ones
	// finish at once in the socket buffer, and skipping them keeps the
	// flush of a pipeline of small replies free of calls and atomics.
	Writing(n int)
}

// MeteredWrite is the smallest write to Out that the Writer reports to its
// Meter's Writing. It equals the auto-flush size, so a writer that
// accumulates many small replies reports the flush they add up to.
const MeteredWrite = flushThreshold

// ErrOutputLimit is the Writer's error once its Meter reported the output
// over the limit. The buffered output is discarded and nothing more is
// written to Out.
var ErrOutputLimit = errors.New("resp: client output buffer limit reached")

// largeAppend is the bulk string size from which the Writer asks its Meter
// before copying the string into its buffer.
const largeAppend = flushThreshold

const flushThreshold = 64 * 1024

// maxKeptBuffer is the largest buffer a Writer keeps after flushing it.
const maxKeptBuffer = 1 << 20

// NewWriter creates a writer targeting out.
func NewWriter(out io.Writer, proto int) *Writer {
	return NewWriterSize(out, proto, 4096)
}

// NewWriterSize is NewWriter with a buffer that starts at size bytes. It grows
// as replies need and keeps that capacity (up to 1 MiB).
func NewWriterSize(out io.Writer, proto, size int) *Writer {
	return &Writer{Out: out, Proto: proto, buf: make([]byte, 0, size), size: size}
}

// Bytes returns the buffered (unflushed) data.
func (w *Writer) Bytes() []byte { return w.buf }

// Reset discards buffered data.
func (w *Writer) Reset() { w.buf = w.buf[:0] }

// Len returns the number of buffered bytes.
func (w *Writer) Len() int { return len(w.buf) }

// Truncate shrinks the buffered data to its first n bytes, discarding a
// partially written reply. It is a no-op when n is negative or not smaller
// than Len; bytes already flushed to Out cannot be taken back.
func (w *Writer) Truncate(n int) {
	if n >= 0 && n < len(w.buf) {
		w.buf = w.buf[:n]
	}
}

// Flushes returns how many times buffered data was actually written to Out.
// Callers compare it before and after an operation to learn whether bytes of
// a partial reply have already left the buffer (and so cannot be Truncated).
func (w *Writer) Flushes() uint64 { return w.nflush.Load() }

// Err returns the first write error, or ErrOutputLimit.
func (w *Writer) Err() error { return w.err }

// overLimit asks Meter whether pending bytes are over the limit; when they
// are it fails the writer with ErrOutputLimit and drops the buffer. Owner
// goroutine only.
func (w *Writer) overLimit(pending int) bool {
	if w.err != nil {
		return true
	}
	if w.Meter == nil || !w.Meter.Over(pending) {
		return false
	}
	w.err = ErrOutputLimit
	w.buf = w.buf[:0]
	return true
}

// appendLarge appends a bulk string's body, skipping the copy when the
// writer already failed or the body alone would put it over its limit.
func (w *Writer) appendLarge(n int) bool {
	return n < largeAppend || !w.overLimit(len(w.buf)+n)
}

// Flush writes buffered bytes to Out, holding Mu (if set) for the write only;
// buffer handling stays on the owning goroutine. The caller must not already
// hold Mu, and nothing in this package takes Mu anywhere else.
func (w *Writer) Flush() error {
	if w.AckGate != nil && w.Out != nil && len(w.buf) > 0 {
		w.AckGate(true)
	}
	return w.flushOpen(false)
}

// flushOpen is Flush once the gate has let the bytes through. mid records
// whether the write may end inside a reply (an auto-flush) or not (Flush).
func (w *Writer) flushOpen(mid bool) error {
	if w.Mu != nil {
		w.Mu.Lock()
		defer w.Mu.Unlock()
	}
	was := w.mid
	w.mid = mid
	err := w.FlushLocked()
	if was && !mid && w.OnBoundary != nil {
		w.OnBoundary()
	}
	return err
}

// MidReply reports whether the last write to Out was an auto-flush that
// may have ended inside a reply, with no Flush since. An out-of-band writer
// that shares Mu must not write then, or its frame could land inside the
// reply. The caller holds Mu or is the goroutine that owns the Writer
// (the only one that flushes).
func (w *Writer) MidReply() bool { return w.mid }

// SetLockedSection marks that the owning goroutine holds Mu. While set,
// writes never auto-flush (the buffer just grows), because the flush would
// re-lock Mu and deadlock; end the section with FlushLocked. Owner only.
func (w *Writer) SetLockedSection(on bool) { w.locked = on }

// FlushLocked writes buffered bytes to Out without taking Mu. The caller must
// hold Mu (or have no Mu). Owner goroutine only.
func (w *Writer) FlushLocked() error {
	if w.Out == nil || len(w.buf) == 0 {
		return w.err
	}
	if !w.overLimit(len(w.buf)) {
		w.nflush.Add(1)
		metered := w.Meter != nil && len(w.buf) >= MeteredWrite
		if metered {
			w.Meter.Writing(len(w.buf))
		}
		_, w.err = w.Out.Write(w.buf)
		if metered {
			w.Meter.Writing(-len(w.buf))
		}
	}
	if cap(w.buf) > maxKeptBuffer {
		w.buf = make([]byte, 0, w.size)
	} else {
		w.buf = w.buf[:0]
	}
	return w.err
}

func (w *Writer) maybeFlush() {
	if w.Out != nil && !w.locked && len(w.buf) >= flushThreshold &&
		(w.AckGate == nil || w.AckGate(false)) {
		_ = w.flushOpen(true)
	}
}

func (w *Writer) header(t byte, n int64) {
	w.buf = append(w.buf, t)
	w.buf = strconv.AppendInt(w.buf, n, 10)
	w.buf = append(w.buf, '\r', '\n')
}

// WriteRaw appends pre-encoded RESP.
func (w *Writer) WriteRaw(b []byte) {
	if !w.appendLarge(len(b)) {
		return
	}
	w.buf = append(w.buf, b...)
	w.maybeFlush()
}

// WriteSimple writes a +status reply.
func (w *Writer) WriteSimple(s string) {
	w.buf = append(w.buf, '+')
	w.buf = append(w.buf, s...)
	w.buf = append(w.buf, '\r', '\n')
}

// WriteOK writes +OK.
func (w *Writer) WriteOK() { w.buf = append(w.buf, "+OK\r\n"...) }

// WriteError writes an error reply. msg must contain the error code prefix
// (e.g. "ERR ..." or "WRONGTYPE ..."); newlines are replaced by spaces.
func (w *Writer) WriteError(msg string) {
	if strings.ContainsAny(msg, "\r\n") {
		msg = strings.NewReplacer("\r", " ", "\n", " ").Replace(msg)
	}
	w.buf = append(w.buf, '-')
	w.buf = append(w.buf, msg...)
	w.buf = append(w.buf, '\r', '\n')
}

// WriteInt writes an integer reply.
func (w *Writer) WriteInt(n int64) { w.header(':', n) }

// WriteBulk writes a bulk string.
func (w *Writer) WriteBulk(b []byte) {
	w.header('$', int64(len(b)))
	if !w.appendLarge(len(b)) {
		return
	}
	w.buf = append(w.buf, b...)
	w.buf = append(w.buf, '\r', '\n')
	w.maybeFlush()
}

// WriteBulkString writes a bulk string from a Go string.
func (w *Writer) WriteBulkString(s string) {
	w.header('$', int64(len(s)))
	if !w.appendLarge(len(s)) {
		return
	}
	w.buf = append(w.buf, s...)
	w.buf = append(w.buf, '\r', '\n')
	w.maybeFlush()
}

// WriteBulkInt writes an integer as a bulk string.
func (w *Writer) WriteBulkInt(n int64) {
	var tmp [24]byte
	w.WriteBulk(strconv.AppendInt(tmp[:0], n, 10))
}

// WriteNull writes a null bulk ($-1 / _).
func (w *Writer) WriteNull() {
	if w.Proto >= 3 {
		w.buf = append(w.buf, "_\r\n"...)
	} else {
		w.buf = append(w.buf, "$-1\r\n"...)
	}
}

// WriteNullArray writes a null array (*-1 / _).
func (w *Writer) WriteNullArray() {
	if w.Proto >= 3 {
		w.buf = append(w.buf, "_\r\n"...)
	} else {
		w.buf = append(w.buf, "*-1\r\n"...)
	}
}

// WriteArrayLen writes an array header.
func (w *Writer) WriteArrayLen(n int) { w.header('*', int64(n)) }

// WriteMapLen writes a map header (RESP2: flat array of 2n).
func (w *Writer) WriteMapLen(n int) {
	if w.Proto >= 3 {
		w.header('%', int64(n))
	} else {
		w.header('*', int64(2*n))
	}
}

// WriteSetLen writes a set header (RESP2: array).
func (w *Writer) WriteSetLen(n int) {
	if w.Proto >= 3 {
		w.header('~', int64(n))
	} else {
		w.header('*', int64(n))
	}
}

// WritePushLen writes a push header (RESP2: array).
func (w *Writer) WritePushLen(n int) {
	if w.Proto >= 3 {
		w.header('>', int64(n))
	} else {
		w.header('*', int64(n))
	}
}

// WriteDouble writes a double (RESP2: bulk string).
func (w *Writer) WriteDouble(f float64) {
	s := FormatDouble(f)
	if w.Proto >= 3 {
		w.buf = append(w.buf, ',')
		w.buf = append(w.buf, s...)
		w.buf = append(w.buf, '\r', '\n')
		return
	}
	w.WriteBulkString(s)
}

// WriteBool writes a boolean (RESP2: integer 1/0).
func (w *Writer) WriteBool(b bool) {
	if w.Proto >= 3 {
		if b {
			w.buf = append(w.buf, "#t\r\n"...)
		} else {
			w.buf = append(w.buf, "#f\r\n"...)
		}
		return
	}
	if b {
		w.WriteInt(1)
	} else {
		w.WriteInt(0)
	}
}

// WriteVerbatim writes a verbatim string (RESP2: bulk string).
func (w *Writer) WriteVerbatim(s, format string) {
	if w.Proto >= 3 {
		w.header('=', int64(len(s)+4))
		w.buf = append(w.buf, format...)
		w.buf = append(w.buf, ':')
		w.buf = append(w.buf, s...)
		w.buf = append(w.buf, '\r', '\n')
		return
	}
	w.WriteBulkString(s)
}

// WriteBulks writes an array of bulk strings.
func (w *Writer) WriteBulks(items [][]byte) {
	w.WriteArrayLen(len(items))
	for _, it := range items {
		w.WriteBulk(it)
	}
}

// WriteStrings writes an array of bulk strings.
func (w *Writer) WriteStrings(items []string) {
	w.WriteArrayLen(len(items))
	for _, it := range items {
		w.WriteBulkString(it)
	}
}

// FormatDouble formats a float the way Redis 7.2+ does: the shortest
// representation that round-trips, using exponent notation like printf %.17g.
func FormatDouble(f float64) string {
	if math.IsInf(f, 1) {
		return "inf"
	}
	if math.IsInf(f, -1) {
		return "-inf"
	}
	if math.IsNaN(f) {
		return "nan"
	}
	if f == math.Trunc(f) && math.Abs(f) < 1e17 {
		if f == 0 && math.Signbit(f) {
			return "-0"
		}
		return strconv.FormatInt(int64(f), 10)
	}
	e := strconv.FormatFloat(f, 'e', -1, 64) // d.ddddde±XX
	mant, expS, _ := strings.Cut(e, "e")
	exp, _ := strconv.Atoi(expS)
	if exp < -4 || exp >= 17 {
		// printf style exponent: at least two digits.
		sign := "+"
		if exp < 0 {
			sign = "-"
			exp = -exp
		}
		es := strconv.Itoa(exp)
		if len(es) < 2 {
			es = "0" + es
		}
		return mant + "e" + sign + es
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// AppendCommand encodes args as a RESP multi-bulk request.
func AppendCommand(dst []byte, args ...[]byte) []byte {
	dst = append(dst, '*')
	dst = strconv.AppendInt(dst, int64(len(args)), 10)
	dst = append(dst, '\r', '\n')
	for _, a := range args {
		dst = append(dst, '$')
		dst = strconv.AppendInt(dst, int64(len(a)), 10)
		dst = append(dst, '\r', '\n')
		dst = append(dst, a...)
		dst = append(dst, '\r', '\n')
	}
	return dst
}

// AppendCommandStrings encodes string args as a RESP request.
func AppendCommandStrings(dst []byte, args ...string) []byte {
	b := make([][]byte, len(args))
	for i, a := range args {
		b[i] = []byte(a)
	}
	return AppendCommand(dst, b...)
}
