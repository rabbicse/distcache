// Package resp implements the Redis Serialization Protocol (RESP2 and RESP3).
//
// The Reader parses client requests (multi-bulk and inline) and generic RESP
// values (used by replication and tests). The Writer encodes replies and
// transparently downgrades RESP3-only types when talking to a RESP2 client.
package resp

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"sync/atomic"
)

// ProtocolError is returned when the peer sends malformed data. The server
// replies with "-ERR Protocol error: <msg>" and closes the connection, exactly
// like Redis does.
type ProtocolError struct{ Msg string }

// Error returns "Protocol error: <msg>"; the server adds the "ERR " prefix when replying.
func (e *ProtocolError) Error() string { return "Protocol error: " + e.Msg }

// Limits mirror Redis defaults (proto-max-bulk-len, multibulk length).
const (
	DefaultMaxBulkLen   = 512 * 1024 * 1024
	DefaultMaxMultiBulk = 1024 * 1024
	// DefaultMaxDepth is the nesting limit ReadValue applies when
	// Reader.MaxDepth is 0. Real replies nest a handful of levels.
	DefaultMaxDepth = 1000
	maxInlineLen    = 64 * 1024
)

// Reader reads RESP requests from a connection.
type Reader struct {
	br *bufio.Reader
	// growing is the source of a buffer that is still small and may grow
	// (see NewGrowingReader); nil otherwise.
	growing *growSource
	// size is the size of br's buffer, for BufferSize.
	size atomic.Int32
	// consumed is the number of wire bytes read through the Reader's own
	// methods; see Consumed.
	consumed int64
	// MaxBulkLen caps bulk string lengths (proto-max-bulk-len).
	MaxBulkLen int64
	// MaxMultiBulk caps aggregate lengths. Internal readers of trusted data
	// (Lua reply conversion, AOF loading, in-process sessions) raise it.
	MaxMultiBulk int64
	// MaxDepth caps how deeply ReadValue lets aggregates nest, so a hostile
	// peer cannot overflow the stack. Zero means DefaultMaxDepth. Attribute
	// frames count as a level.
	MaxDepth int
	// Unauthenticated applies Redis's limits for clients that still have to
	// AUTH: at most unauthMultiBulk arguments of unauthBulkLen bytes each.
	Unauthenticated bool
	// lastData is the allocation holding every argument of the request last
	// parsed from the buffer, nil if they do not share one.
	lastData []byte
	// spareArgs and spareData are memory handed back through Recycle, for a
	// later request.
	spareArgs [][]byte
	spareData []byte
}

// Limits Redis applies before a client authenticates, so an anonymous peer
// cannot make the server buffer large requests.
const (
	unauthMultiBulk = 10
	unauthBulkLen   = 16 * 1024
)

// Unlimited is a MaxBulkLen/MaxMultiBulk value for readers of trusted,
// server-generated data.
const Unlimited = 1 << 62

// NewReader wraps r with a buffered reader of the given size.
func NewReader(r io.Reader, size int) *Reader {
	if size <= 0 {
		size = 16 * 1024
	}
	rd := &Reader{br: bufio.NewReaderSize(r, size), MaxBulkLen: DefaultMaxBulkLen, MaxMultiBulk: DefaultMaxMultiBulk}
	rd.size.Store(int32(rd.br.Size()))
	return rd
}

// Buffered returns the number of bytes that can be read without blocking.
// The server uses it to batch replies for pipelined requests.
func (r *Reader) Buffered() int { return r.br.Buffered() }

// Consumed returns the total number of wire bytes of everything the Reader has
// returned or skipped so far: type markers, lengths, payloads and CRLFs, plus
// blank lines and "*0" requests. It is monotonic and not safe for concurrent
// use. Reads made directly on Underlying are not counted.
func (r *Reader) Consumed() int64 { return r.consumed }

// readLine returns a line without the trailing CRLF. The returned slice is
// only valid until the next read.
func (r *Reader) readLine() ([]byte, error) {
	line, err := r.br.ReadSlice('\n')
	if err == bufio.ErrBufferFull {
		// Very long inline command: accumulate.
		buf := append([]byte(nil), line...)
		for err == bufio.ErrBufferFull {
			if len(buf) > maxInlineLen {
				return nil, &ProtocolError{"too big inline request"}
			}
			line, err = r.br.ReadSlice('\n')
			buf = append(buf, line...)
		}
		line = buf
	}
	if err != nil {
		return nil, err
	}
	r.consumed += int64(len(line))
	n := len(line) - 1
	if n > 0 && line[n-1] == '\r' {
		n--
	}
	return line[:n], nil
}

// ReadCommand reads one request. Empty requests (blank inline lines, "*0")
// return a nil slice and nil error and should simply be skipped.
//
// Every returned argument has len == cap and owns its bytes, so callers may
// keep or append to it, unless they give the request back with Recycle. Small
// arguments of one request share allocations of at most argChunkMax bytes (see
// readBuffered); larger ones get their own.
func (r *Reader) ReadCommand() ([][]byte, error) {
	if r.br.Buffered() == 0 {
		if r.growing != nil && r.growing.full {
			r.grow()
		}
		// Wait for input here so a request that arrives in one read takes
		// the buffered fast path.
		if _, err := r.br.Peek(1); err != nil {
			return nil, err
		}
	}
	args, ok := r.readBuffered()
	if ok {
		return args, nil
	}
	// A request cut off by the end of a small buffer lands here.
	if r.growing != nil && r.growing.full {
		r.grow()
	}
	return r.readCommand(args[:0])
}

// maxRecycledArgs is the largest argument slice Recycle keeps, so that one
// request with many arguments does not stay allocated.
const maxRecycledArgs = 16

// Recycle hands back the memory of args, a request this Reader returned, so
// that a later request can be read into it without allocating. The caller must
// hold no reference to the slice or to any argument's bytes: both will be
// overwritten. Bytes are reused only for the request read last.
func (r *Reader) Recycle(args [][]byte) {
	if len(args) == 0 || cap(args) > maxRecycledArgs {
		return
	}
	if len(args[0]) > 0 && len(r.lastData) > 0 && &args[0][0] == &r.lastData[0] {
		r.spareData, r.lastData = r.lastData, nil
	}
	clear(args) // do not keep large arguments alive
	r.spareArgs = args[:0]
}

// argChunkMax caps the bytes the arguments of one request share in a single
// allocation, and so what a retained argument can keep alive beyond its own
// bytes. Arguments larger than this are allocated alone.
const argChunkMax = 64

// readBuffered parses a multibulk request that is already complete in the
// read buffer without copying it out piece by piece: it checks the headers
// and lengths in place, then copies the payloads into allocations of at most
// argChunkMax bytes (shareArgs) and consumes the request in one step.
//
// It handles only well-formed requests within every limit. Anything else (an
// inline or empty request, a request that is not fully buffered, a bulk
// larger than maxPrealloc, any limit or syntax violation) returns ok false
// with nothing consumed, and ReadCommand parses it from the start the
// established way, which produces the errors. args is then a slice
// readCommand may reuse for the arguments (it may be nil).
func (r *Reader) readBuffered() (args [][]byte, ok bool) {
	buf, _ := r.br.Peek(r.br.Buffered())
	if len(buf) == 0 || buf[0] != '*' {
		return nil, false
	}
	n, pos, ok := lineInt(buf, 1)
	// Each argument takes at least 6 bytes ("$0\r\n\r\n"), so a count the
	// buffer cannot hold means the request is incomplete.
	if !ok || n <= 0 || n > r.MaxMultiBulk || (r.Unauthenticated && n > unauthMultiBulk) || n > int64(len(buf)-pos)/6 {
		return nil, false
	}
	if n <= int64(cap(r.spareArgs)) {
		args, r.spareArgs = r.spareArgs, nil
	} else {
		args = make([][]byte, 0, min(n, maxElemPrealloc))
	}
	return r.finishBuffered(buf, args, pos, n)
}

// finishBuffered parses the last n arguments of a request from buf, the
// buffered bytes, starting at pos, appends them to args, which holds the ones
// before, and consumes the request. On failure it consumes nothing.
func (r *Reader) finishBuffered(buf []byte, args [][]byte, pos int, n int64) ([][]byte, bool) {
	for range n {
		if pos >= len(buf) || buf[pos] != '$' {
			return args, false
		}
		l, p, ok := lineInt(buf, pos+1)
		if !ok || l < 0 || l > r.MaxBulkLen || l > maxPrealloc || (r.Unauthenticated && l > unauthBulkLen) {
			return args, false
		}
		end := p + int(l)
		if end+2 > len(buf) {
			return args, false
		}
		// The two bytes after the payload are skipped unchecked, as the
		// slow path does for bulks up to maxPrealloc.
		args = append(args, buf[p:end:end])
		pos = end + 2
	}
	r.shareArgs(args)
	_, _ = r.br.Discard(pos) // pos <= Buffered, so this cannot fail
	r.consumed += int64(pos)
	return args, true
}

// shareArgs replaces each argument, which aliases the read buffer, with a
// copy. Runs of consecutive arguments that fit in argChunkMax bytes together
// share one exactly sized allocation; each copy is capped at its length so an
// append cannot run into its neighbour. When one allocation holds them all it
// is remembered for Recycle, and a recycled one is used if it is big enough.
func (r *Reader) shareArgs(args [][]byte) {
	r.lastData = nil
	for i := 0; i < len(args); {
		if len(args[i]) > argChunkMax {
			args[i] = append(make([]byte, 0, len(args[i])), args[i]...)
			i++
			continue
		}
		j, size := i, 0
		for j < len(args) && size+len(args[j]) <= argChunkMax {
			size += len(args[j])
			j++
		}
		var chunk []byte
		if i == 0 && j == len(args) {
			if size <= cap(r.spareData) {
				chunk, r.spareData = r.spareData[:size], nil
			} else {
				chunk = make([]byte, size)
			}
			r.lastData = chunk
		} else {
			chunk = make([]byte, size)
		}
		for ; i < j; i++ {
			n := copy(chunk, args[i])
			args[i] = chunk[:n:n]
			chunk = chunk[n:]
		}
	}
}

// lineInt parses the integer on the line starting at buf[start], ended by
// "\n" with an optional "\r" before it, as readLine and parseInt do. next is
// the index just past the "\n". ok is false if the line is incomplete or not
// an integer.
func lineInt(buf []byte, start int) (n int64, next int, ok bool) {
	if start > len(buf) {
		return 0, 0, false
	}
	// Most lines of a request are a single digit.
	if start+3 <= len(buf) && buf[start+1] == '\r' && buf[start+2] == '\n' {
		if d := buf[start] - '0'; d <= 9 {
			return int64(d), start + 3, true
		}
	}
	i := bytes.IndexByte(buf[start:], '\n')
	if i < 0 {
		return 0, 0, false
	}
	line := buf[start : start+i]
	if k := len(line) - 1; k >= 0 && line[k] == '\r' {
		line = line[:k]
	}
	n, ok = parseInt(line)
	return n, start + i + 1, ok
}

// readCommand reads one request from the start, consuming as it goes; it
// handles everything readBuffered does not. args is reused for the
// arguments when it has room.
func (r *Reader) readCommand(args [][]byte) ([][]byte, error) {
	b, err := r.br.ReadByte()
	if err != nil {
		return nil, err
	}
	if b != '*' {
		if err := r.br.UnreadByte(); err != nil {
			return nil, err
		}
		line, err := r.readLine()
		if err != nil {
			return nil, err
		}
		args, ok := SplitArgs(string(line))
		if !ok {
			return nil, &ProtocolError{"unbalanced quotes in request"}
		}
		if len(args) == 0 {
			// A blank line is ignored, as Redis does.
			return nil, nil
		}
		out := make([][]byte, len(args))
		for i, a := range args {
			out[i] = []byte(a)
		}
		return out, nil
	}
	r.consumed++ // the '*' marker
	line, err := r.readLine()
	if err != nil {
		return nil, err
	}
	n, ok := parseInt(line)
	if !ok || n > r.MaxMultiBulk {
		return nil, &ProtocolError{"invalid multibulk length"}
	}
	if r.Unauthenticated && n > unauthMultiBulk {
		return nil, &ProtocolError{"unauthenticated multibulk length"}
	}
	if n <= 0 {
		return nil, nil
	}
	// Declared counts and lengths are only trusted up to maxElemPrealloc
	// and maxPrealloc, so memory tracks the bytes actually received.
	if args == nil {
		args = make([][]byte, 0, min(n, maxElemPrealloc))
	}
	for range n {
		b, err := r.br.ReadByte()
		if err != nil {
			return nil, err
		}
		if b != '$' {
			return nil, &ProtocolError{fmt.Sprintf("expected '$', got '%c'", b)}
		}
		r.consumed++
		line, err := r.readLine()
		if err != nil {
			return nil, err
		}
		l, ok := parseInt(line)
		if !ok || l < 0 || l > r.MaxBulkLen {
			return nil, &ProtocolError{"invalid bulk length"}
		}
		if r.Unauthenticated && l > unauthBulkLen {
			return nil, &ProtocolError{"unauthenticated bulk length"}
		}
		if l > maxPrealloc {
			buf, err := r.readBulk(l)
			if err != nil {
				return nil, err
			}
			args = append(args, buf)
			continue
		}
		buf := make([]byte, l+2)
		if _, err := io.ReadFull(r.br, buf); err != nil {
			return nil, err
		}
		r.consumed += l + 2
		args = append(args, buf[:l:l])
	}
	return args, nil
}

// Value is a decoded generic RESP value.
type Value struct {
	Type  byte // one of + - : $ * % ~ > , # _ = ( |
	Str   []byte
	Int   int64
	Float float64
	Null  bool
	Elems []Value // arrays, sets, pushes; maps hold k,v,k,v...
}

// ErrUnexpected is returned for unknown type markers.
var ErrUnexpected = errors.New("resp: unexpected type marker")

// ReadValue parses any RESP2/RESP3 value. Nesting deeper than MaxDepth fails
// with a ProtocolError.
func (r *Reader) ReadValue() (Value, error) { return r.readValue(0) }

// readValue parses one value found depth levels below the top-level value.
func (r *Reader) readValue(depth int) (Value, error) {
	if depth > cmp.Or(r.MaxDepth, DefaultMaxDepth) {
		return Value{}, &ProtocolError{"too many nested levels"}
	}
	t, err := r.br.ReadByte()
	if err != nil {
		return Value{}, err
	}
	r.consumed++
	line, err := r.readLine()
	if err != nil {
		return Value{}, err
	}
	v := Value{Type: t}
	switch t {
	case '+', '-', '(':
		v.Str = append([]byte(nil), line...)
	case ':':
		n, ok := parseInt(line)
		if !ok {
			return v, &ProtocolError{"bad integer"}
		}
		v.Int = n
	case ',':
		f, err := ParseFloat(string(line))
		if err != nil {
			return v, &ProtocolError{"bad double"}
		}
		v.Float = f
		v.Str = append([]byte(nil), line...)
	case '#':
		if len(line) == 1 && line[0] == 't' {
			v.Int = 1
		}
	case '_':
		v.Null = true
	case '$', '=', '!':
		n, ok := parseInt(line)
		if !ok || n > r.MaxBulkLen {
			return v, &ProtocolError{"invalid bulk length"}
		}
		if n < 0 {
			v.Null = true
			return v, nil
		}
		if v.Str, err = r.readBulk(n); err != nil {
			return v, err
		}
	case '*', '~', '>', '%', '|':
		n, ok := parseInt(line)
		if !ok || n > r.MaxMultiBulk {
			return v, &ProtocolError{"invalid multibulk length"}
		}
		if n < 0 {
			if t == '|' { // RESP3 has no null attribute
				return v, &ProtocolError{"invalid attribute length"}
			}
			v.Null = true
			return v, nil
		}
		if t == '%' || t == '|' {
			n *= 2
		}
		// Grow as elements actually arrive so a large declared length on a
		// short stream cannot force a big up-front allocation.
		v.Elems = make([]Value, 0, min(n, maxElemPrealloc))
		for range n {
			e, err := r.readValue(depth + 1)
			if err != nil {
				return v, err
			}
			v.Elems = append(v.Elems, e)
		}
		if t == '|' { // attributes precede the real value; skip them
			return r.readValue(depth + 1)
		}
	default:
		return v, ErrUnexpected
	}
	return v, nil
}

// maxPrealloc and maxElemPrealloc cap how many bytes and elements ReadValue
// allocates before the data has actually been received.
const (
	maxPrealloc     = 64 * 1024
	maxElemPrealloc = 1024
)

// readBulk reads an n-byte bulk payload followed by CRLF. A payload that is
// not terminated by CRLF is a protocol error. The buffer grows with the data
// received rather than trusting the declared length up front.
func (r *Reader) readBulk(n int64) ([]byte, error) {
	buf := make([]byte, 0, min(n, maxPrealloc)+2)
	for remaining := n + 2; remaining > 0; {
		chunk := min(remaining, maxPrealloc)
		start := len(buf)
		buf = slices.Grow(buf, int(chunk))[:start+int(chunk)]
		if _, err := io.ReadFull(r.br, buf[start:]); err != nil {
			return nil, err
		}
		remaining -= chunk
	}
	if buf[n] != '\r' || buf[n+1] != '\n' {
		return nil, &ProtocolError{"bulk string not terminated by CRLF"}
	}
	r.consumed += n + 2
	return buf[:n:n], nil
}

// ReadLine exposes line reads (used by replication handshake).
func (r *Reader) ReadLine() (string, error) {
	l, err := r.readLine()
	return string(l), err
}

// Underlying returns the buffered reader.
func (r *Reader) Underlying() *bufio.Reader { return r.br }

func parseInt(b []byte) (int64, bool) {
	if len(b) == 0 || len(b) > 20 {
		return 0, false
	}
	neg := false
	i := 0
	if b[0] == '-' {
		neg = true
		i = 1
		if len(b) == 1 {
			return 0, false
		}
	}
	var n int64
	for ; i < len(b); i++ {
		c := b[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		if n > (math.MaxInt64-int64(c-'0'))/10 {
			return 0, false // overflow
		}
		n = n*10 + int64(c-'0')
	}
	if neg {
		n = -n
	}
	return n, true
}

// ParseFloat parses doubles the way Redis does, accepting inf/-inf.
func ParseFloat(s string) (float64, error) {
	switch s {
	case "inf", "+inf", "Inf", "+Inf", "INF", "+INF":
		return posInf, nil
	case "-inf", "-Inf", "-INF":
		return negInf, nil
	}
	return strconv.ParseFloat(s, 64)
}

// SplitArgs splits an inline command line like sdssplitargs: it supports
// "double quoted" strings with escapes (\n \r \t \b \a \xHH) and 'single'
// quoted strings. ok is false on unbalanced quotes.
func SplitArgs(line string) ([]string, bool) {
	var out []string
	i := 0
	for {
		for i < len(line) && isSpace(line[i]) {
			i++
		}
		if i >= len(line) {
			return out, true
		}
		var cur []byte
		inq, insq, done := false, false, false
		for !done {
			if inq {
				if i >= len(line) {
					return nil, false
				}
				if line[i] == '\\' && i+3 < len(line) && line[i+1] == 'x' && isHex(line[i+2]) && isHex(line[i+3]) {
					cur = append(cur, hexVal(line[i+2])*16+hexVal(line[i+3]))
					i += 3
				} else if line[i] == '\\' && i+1 < len(line) {
					i++
					switch line[i] {
					case 'n':
						cur = append(cur, '\n')
					case 'r':
						cur = append(cur, '\r')
					case 't':
						cur = append(cur, '\t')
					case 'b':
						cur = append(cur, '\b')
					case 'a':
						cur = append(cur, '\a')
					default:
						cur = append(cur, line[i])
					}
				} else if line[i] == '"' {
					if i+1 < len(line) && !isSpace(line[i+1]) {
						return nil, false
					}
					done = true
				} else {
					cur = append(cur, line[i])
				}
			} else if insq {
				if i >= len(line) {
					return nil, false
				}
				if line[i] == '\\' && i+1 < len(line) && line[i+1] == '\'' {
					i++
					cur = append(cur, '\'')
				} else if line[i] == '\'' {
					if i+1 < len(line) && !isSpace(line[i+1]) {
						return nil, false
					}
					done = true
				} else {
					cur = append(cur, line[i])
				}
			} else {
				if i >= len(line) {
					done = true
					break
				}
				switch line[i] {
				case ' ', '\n', '\r', '\t', 0:
					done = true
				case '"':
					inq = true
				case '\'':
					insq = true
				default:
					cur = append(cur, line[i])
				}
			}
			if i < len(line) {
				i++
			}
		}
		out = append(out, string(cur))
	}
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\n' || c == '\r' || c == '\t' || c == '\v' || c == '\f'
}
func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}
func hexVal(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}
