// Replies: turning the server's RESP stream into Reply messages, and decoding
// them for clients.

package pbwire

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// The tag bytes of the Reply oneof: field number<<3 | wire type.
const (
	tagSimple    = 1<<3 | 2
	tagError     = 2<<3 | 2
	tagInteger   = 3 << 3 // wire type 0
	tagBulk      = 4<<3 | 2
	tagNull      = 5 << 3 // wire type 0
	tagArray     = 6<<3 | 2
	tagMap       = 7<<3 | 2
	tagSet       = 8<<3 | 2
	tagDouble    = 9<<3 | 1
	tagBoolean   = 10 << 3 // wire type 0
	tagVerbatim  = 11<<3 | 2
	tagPush      = 12<<3 | 2
	tagBigNumber = 13<<3 | 2

	tagItem           = 1<<3 | 2 // Aggregate.items
	tagVerbatimFormat = 1<<3 | 2 // Verbatim.format
	tagVerbatimData   = 2<<3 | 2 // Verbatim.data
)

// The values of the NullKind enum.
const (
	nullBulk  = 0 // RESP2 $-1
	nullArray = 1 // RESP2 *-1
	nullPlain = 2 // RESP3 _
)

// directMin is the size from which a piece of a top-level bulk string is
// written through instead of being copied into the output buffer.
const directMin = 32 * 1024

// errNotRESP reports a stream the writer cannot translate. The server writes
// only what it can, so it means a bug, and the connection is closed.
var errNotRESP = errors.New("pbwire: reply stream is not RESP")

// ReplyWriter translates a RESP2 or RESP3 reply stream into framed Reply
// messages. The stream may be cut anywhere between two calls of Write.
//
// A Reply holding an array, map, set or push starts with its length, so it is
// held until the last element has arrived; over bounds what is held. A bulk
// string that is not inside one is passed on as it arrives.
//
// It is not safe for concurrent use.
type ReplyWriter struct {
	dst  io.Writer
	over func(held int) bool

	pend []byte      // an incomplete RESP line or verbatim string
	out  []byte      // protobuf not yet written to dst
	open []aggregate // aggregates still waiting for elements, outermost first
	body int         // payload bytes of a bulk string still to come
	crlf int         // bytes of its terminator still to come
	err  error
}

// aggregate is an array, map, set or push being collected.
type aggregate struct {
	tag   byte
	left  int64 // elements still to come
	start int   // where its elements begin in out
}

// NewReplyWriter returns a writer of Reply messages to dst. over, which may
// be nil, is asked whether the bytes held for an unfinished reply are more
// than the connection's output limit allows; if so Write fails with
// resp.ErrOutputLimit.
func NewReplyWriter(dst io.Writer, over func(held int) bool) *ReplyWriter {
	return &ReplyWriter{dst: dst, over: over}
}

// Write consumes the next piece of the RESP stream and writes to dst every
// byte of protobuf it completes. It does not keep p.
func (w *ReplyWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	data := p
	if len(w.pend) > 0 {
		w.pend = append(w.pend, p...)
		data = w.pend
	}
	for len(data) > 0 && w.err == nil {
		if w.body > 0 || w.crlf > 0 {
			data = w.bulkBytes(data)
			continue
		}
		n := w.element(data)
		if n == 0 {
			break
		}
		data = data[n:]
	}
	if w.err != nil {
		return 0, w.err
	}
	if len(data) == 0 && cap(w.pend) > keepBuffer {
		w.pend = nil
	} else {
		w.pend = append(w.pend[:0], data...)
	}
	// Everything before the outermost unfinished aggregate can go.
	done := len(w.out)
	if len(w.open) > 0 {
		done = w.open[0].start
	}
	w.send(done)
	if w.err == nil && w.over != nil && (len(w.open) > 0 || len(w.pend) > 0) && w.over(len(w.out)+len(w.pend)) {
		w.err = resp.ErrOutputLimit
		w.out, w.pend, w.open = nil, nil, nil
	}
	if w.err != nil {
		return 0, w.err
	}
	return len(p), nil
}

// send writes the first n bytes of out to dst and removes them.
func (w *ReplyWriter) send(n int) {
	if n == 0 || w.err != nil {
		return
	}
	if _, err := w.dst.Write(w.out[:n]); err != nil {
		w.err = err
		return
	}
	rest := copy(w.out, w.out[n:])
	w.out = w.out[:rest]
	for i := range w.open {
		w.open[i].start -= n
	}
	if rest == 0 && cap(w.out) > keepBuffer {
		w.out = nil
	}
}

// bulkBytes consumes payload and terminator bytes of the current bulk string
// and returns what follows them.
func (w *ReplyWriter) bulkBytes(data []byte) []byte {
	if k := min(len(data), w.body); k > 0 {
		if len(w.open) == 0 && k >= directMin {
			w.send(len(w.out))
			if w.err == nil {
				_, w.err = w.dst.Write(data[:k])
			}
		} else {
			w.out = append(w.out, data[:k]...)
		}
		w.body -= k
		data = data[k:]
	}
	if w.body == 0 {
		k := min(len(data), w.crlf)
		w.crlf -= k
		data = data[k:]
		if w.crlf == 0 {
			w.completed()
		}
	}
	return data
}

// element translates the RESP element at the start of data and returns how
// many bytes it took, or 0 when more are needed or the writer failed. Of a
// bulk string it takes only the header.
func (w *ReplyWriter) element(data []byte) int {
	end := bytes.IndexByte(data, '\n')
	if end < 0 {
		return 0
	}
	if end < 2 || data[end-1] != '\r' {
		w.err = errNotRESP
		return 0
	}
	line, used := data[1:end-1], end+1
	switch t := data[0]; t {
	case '+':
		w.stringReply(tagSimple, line)
	case '-':
		w.stringReply(tagError, line)
	case '(':
		w.stringReply(tagBigNumber, line)
	case ':':
		n, err := strconv.ParseInt(string(line), 10, 64)
		if err != nil {
			w.err = errNotRESP
			return 0
		}
		zig := uint64(n<<1) ^ uint64(n>>63) // sint64
		w.prefix(1 + uvarintLen(zig))
		w.out = appendUvarint(append(w.out, tagInteger), zig)
	case ',':
		f, err := resp.ParseFloat(string(line))
		if err != nil {
			w.err = errNotRESP
			return 0
		}
		w.prefix(9)
		w.out = binary.LittleEndian.AppendUint64(append(w.out, tagDouble), math.Float64bits(f))
	case '#':
		b := byte(0)
		if len(line) == 1 && line[0] == 't' {
			b = 1
		}
		w.prefix(2)
		w.out = append(w.out, tagBoolean, b)
	case '_':
		w.null(nullPlain)
	case '$', '=', '!', '*', '~', '>', '%':
		n, err := strconv.ParseInt(string(line), 10, 64)
		if err != nil || n > math.MaxInt32 {
			w.err = errNotRESP
			return 0
		}
		switch t {
		case '$':
			if n < 0 {
				w.null(nullBulk)
				break
			}
			w.prefix(1 + uvarintLen(uint64(n)) + int(n))
			w.out = appendUvarint(append(w.out, tagBulk), uint64(n))
			w.body, w.crlf = int(n), 2
			return used // completed by bulkBytes
		case '=', '!':
			if n < 0 {
				w.err = errNotRESP
				return 0
			}
			if int64(len(data)-used) < n+2 {
				return 0
			}
			payload := data[used : used+int(n)]
			used += int(n) + 2
			if t == '!' {
				w.stringReply(tagError, payload)
				break
			}
			if len(payload) < 4 || payload[3] != ':' {
				w.err = errNotRESP
				return 0
			}
			w.verbatim(payload[:3], payload[4:])
		default:
			if n < 0 {
				w.null(nullArray)
				break
			}
			tag := byte(tagArray)
			switch t {
			case '~':
				tag = tagSet
			case '>':
				tag = tagPush
			case '%':
				tag, n = tagMap, 2*n
			}
			w.open = append(w.open, aggregate{tag: tag, left: n, start: len(w.out)})
			if n == 0 {
				w.closeAggregate()
				break
			}
			return used
		}
	default:
		w.err = errNotRESP
		return 0
	}
	w.completed()
	return used
}

// prefix writes what precedes a Reply of size bytes: its length when it is a
// message of its own, or the item tag and length inside an aggregate.
func (w *ReplyWriter) prefix(size int) {
	if len(w.open) > 0 {
		w.out = append(w.out, tagItem)
	}
	w.out = appendUvarint(w.out, uint64(size))
}

// stringReply writes a Reply whose value is the bytes s.
func (w *ReplyWriter) stringReply(tag byte, s []byte) {
	w.prefix(1 + uvarintLen(uint64(len(s))) + len(s))
	w.out = appendUvarint(append(w.out, tag), uint64(len(s)))
	w.out = append(w.out, s...)
}

// null writes a null Reply of the given kind.
func (w *ReplyWriter) null(kind byte) {
	w.prefix(2)
	w.out = append(w.out, tagNull, kind)
}

// verbatim writes a verbatim string Reply.
func (w *ReplyWriter) verbatim(format, data []byte) {
	size := 2 + len(format) + 1 + uvarintLen(uint64(len(data))) + len(data)
	w.prefix(1 + uvarintLen(uint64(size)) + size)
	w.out = appendUvarint(append(w.out, tagVerbatim), uint64(size))
	w.out = append(append(w.out, tagVerbatimFormat, byte(len(format))), format...)
	w.out = appendUvarint(append(w.out, tagVerbatimData), uint64(len(data)))
	w.out = append(w.out, data...)
}

// completed records that one element has been written whole, closing every
// aggregate it was the last element of.
func (w *ReplyWriter) completed() {
	if n := len(w.open); n > 0 {
		w.open[n-1].left--
		if w.open[n-1].left == 0 {
			w.closeAggregate()
			w.completed()
		}
	}
}

// closeAggregate puts the headers of the innermost aggregate, whose length is
// now known, in front of its elements.
func (w *ReplyWriter) closeAggregate() {
	a := w.open[len(w.open)-1]
	w.open = w.open[:len(w.open)-1]
	size := len(w.out) - a.start
	var tmp [24]byte
	hdr := tmp[:0]
	if len(w.open) > 0 {
		hdr = append(hdr, tagItem)
	}
	hdr = appendUvarint(hdr, uint64(1+uvarintLen(uint64(size))+size))
	hdr = appendUvarint(append(hdr, a.tag), uint64(size))
	w.out = slices.Insert(w.out, a.start, hdr...)
}

// maxDepth bounds how deeply ReadReply follows nested aggregates.
const maxDepth = resp.DefaultMaxDepth

// errBadReply reports bytes that are not a Reply message.
var errBadReply = errors.New("pbwire: invalid reply message")

// maxReply bounds the length of a Reply message ReadReply accepts.
const maxReply = 1 << 32

// ReadReply reads one framed Reply message and returns it as the RESP value
// it stands for. It returns io.EOF only between messages.
func ReadReply(br *bufio.Reader) (resp.Value, error) {
	size, err := binary.ReadUvarint(br)
	if err != nil {
		return resp.Value{}, err
	}
	if size > maxReply {
		return resp.Value{}, fmt.Errorf("%w: %d bytes long", errBadReply, size)
	}
	// Grown as the bytes arrive rather than allocated from the length.
	const step = 64 * 1024
	buf := make([]byte, 0, min(size, step))
	for remaining := int(size); remaining > 0; {
		k := min(remaining, step)
		buf = slices.Grow(buf, k)[:len(buf)+k]
		if _, err := io.ReadFull(br, buf[len(buf)-k:]); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return resp.Value{}, err
		}
		remaining -= k
	}
	return decodeReply(buf, 0)
}

// bytesField splits a length-delimited field body, without its tag, off b.
func bytesField(b []byte) (field, rest []byte, ok bool) {
	n, m := binary.Uvarint(b)
	if m <= 0 || n > uint64(len(b)-m) {
		return nil, nil, false
	}
	end := m + int(n)
	return b[m:end:end], b[end:], true
}

// decodeReply decodes one Reply message; its strings alias msg.
func decodeReply(msg []byte, depth int) (resp.Value, error) {
	if len(msg) < 2 || depth > maxDepth {
		return resp.Value{}, errBadReply
	}
	tag, b := msg[0], msg[1:]
	var v resp.Value
	switch tag {
	case tagSimple, tagError, tagBulk, tagBigNumber:
		s, rest, ok := bytesField(b)
		if !ok || len(rest) != 0 {
			return v, errBadReply
		}
		v.Str = s
		switch tag {
		case tagSimple:
			v.Type = '+'
		case tagError:
			v.Type = '-'
		case tagBulk:
			v.Type = '$'
		default:
			v.Type = '('
		}
	case tagInteger, tagNull, tagBoolean:
		n, m := binary.Uvarint(b)
		if m <= 0 || m != len(b) {
			return v, errBadReply
		}
		switch tag {
		case tagInteger:
			v.Type, v.Int = ':', int64(n>>1)^-int64(n&1)
		case tagBoolean:
			v.Type, v.Int = '#', int64(min(n, 1))
		default:
			v.Null = true
			switch n {
			case nullBulk:
				v.Type = '$'
			case nullArray:
				v.Type = '*'
			default:
				v.Type = '_'
			}
		}
	case tagDouble:
		if len(b) != 8 {
			return v, errBadReply
		}
		v.Type, v.Float = ',', math.Float64frombits(binary.LittleEndian.Uint64(b))
		v.Str = []byte(resp.FormatDouble(v.Float))
	case tagVerbatim:
		body, rest, ok := bytesField(b)
		if !ok || len(rest) != 0 || len(body) == 0 || body[0] != tagVerbatimFormat {
			return v, errBadReply
		}
		format, body, ok := bytesField(body[1:])
		if !ok || len(body) == 0 || body[0] != tagVerbatimData {
			return v, errBadReply
		}
		data, body, ok := bytesField(body[1:])
		if !ok || len(body) != 0 {
			return v, errBadReply
		}
		v.Type = '='
		v.Str = append(append(append([]byte(nil), format...), ':'), data...)
	case tagArray, tagMap, tagSet, tagPush:
		items, rest, ok := bytesField(b)
		if !ok || len(rest) != 0 {
			return v, errBadReply
		}
		switch tag {
		case tagArray:
			v.Type = '*'
		case tagMap:
			v.Type = '%'
		case tagSet:
			v.Type = '~'
		default:
			v.Type = '>'
		}
		v.Elems = []resp.Value{}
		for len(items) > 0 {
			if items[0] != tagItem {
				return v, errBadReply
			}
			item, rest, ok := bytesField(items[1:])
			if !ok {
				return v, errBadReply
			}
			e, err := decodeReply(item, depth+1)
			if err != nil {
				return v, err
			}
			v.Elems = append(v.Elems, e)
			items = rest
		}
	default:
		return v, errBadReply
	}
	return v, nil
}
