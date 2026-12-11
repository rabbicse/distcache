// Requests: encoding them for clients, and turning a stream of them back into
// RESP for the server.

// Package pbwire is the protobuf wire format of the protobuf port, described
// by proto/distcache.proto. Each message is preceded by its length as a
// varint. It is encoded by hand: the server has no protobuf library.
//
// The server does not run a second command path. It translates at the edge of
// the connection: RequestReader turns requests into the RESP a Redis client
// would have sent, and ReplyWriter turns the RESP replies into protobuf.
package pbwire

import (
	"encoding/binary"
	"io"
	"math/bits"
	"slices"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// argTag is the tag byte of Request.args: field 1, length-delimited. It is
// the only field a request may contain.
const argTag = 1<<3 | 2

const (
	// minBuffer is the first size of a RequestReader's input buffer.
	minBuffer = 16 * 1024
	// keepBuffer is the largest buffer kept once it has been emptied.
	keepBuffer = 1 << 20
)

// The limits on a client that has not authenticated, the same as the RESP
// reader's, and the longest message that can respect them.
const (
	unauthMaxArgs  = 10
	unauthMaxArg   = 16 * 1024
	unauthMaxFrame = unauthMaxArgs * (unauthMaxArg + 4)
)

// Limits bound the next request a RequestReader accepts.
type Limits struct {
	MaxFrame int64 // bytes of one request message (client-query-buffer-limit)
	MaxArg   int64 // bytes of one argument (proto-max-bulk-len)
	MaxArgs  int64 // arguments of one request
	// Unauthenticated lowers the limits as for RESP, and makes each Read
	// carry at most one command: the next one may be allowed more.
	Unauthenticated bool
}

// AppendRequest appends args to dst as one framed Request message.
func AppendRequest(dst []byte, args ...[]byte) []byte {
	size := 0
	for _, a := range args {
		size += 1 + uvarintLen(uint64(len(a))) + len(a)
	}
	dst = appendUvarint(dst, uint64(size))
	for _, a := range args {
		dst = append(dst, argTag)
		dst = appendUvarint(dst, uint64(len(a)))
		dst = append(dst, a...)
	}
	return dst
}

// AppendRequestStrings is AppendRequest for string arguments.
func AppendRequestStrings(dst []byte, args ...string) []byte {
	b := make([][]byte, len(args))
	for i, a := range args {
		b[i] = []byte(a)
	}
	return AppendRequest(dst, b...)
}

// appendUvarint appends v as a protobuf varint.
func appendUvarint(dst []byte, v uint64) []byte { return binary.AppendUvarint(dst, v) }

// uvarintLen is the number of bytes appendUvarint writes for v.
func uvarintLen(v uint64) int { return (bits.Len64(v|1) + 6) / 7 }

// RequestReader reads framed Request messages from a connection and serves
// them as RESP multi-bulk requests. Malformed or oversized input gives a
// *resp.ProtocolError. Any other error of the source is passed on and what
// had arrived is kept, so reading can go on after a deadline.
//
// It is not safe for concurrent use.
type RequestReader struct {
	src    io.Reader
	limits func() Limits

	in         []byte // input buffer; in[start:end] is not yet decoded
	start, end int
	need       int // length of the incomplete frame at in[start:], or 0

	out  []byte // translated RESP; out[off:] is not yet returned
	off  int
	args [][]byte // scratch for one request's arguments
	err  error    // protocol error, returned for ever after
}

// NewRequestReader returns a reader of the requests in src. limits is asked
// before each request.
func NewRequestReader(src io.Reader, limits func() Limits) *RequestReader {
	return &RequestReader{src: src, limits: limits}
}

// Read fills p with RESP. It translates every complete request already
// received that fits, and reads the source only when there is none, so a
// pipeline reaches the caller as a pipeline.
func (r *RequestReader) Read(p []byte) (int, error) {
	for {
		if r.off < len(r.out) {
			n := copy(p, r.out[r.off:])
			r.off += n
			return n, nil
		}
		if r.err != nil {
			return 0, r.err
		}
		r.out, r.off = r.out[:0], 0
		if cap(r.out) > keepBuffer {
			r.out = nil
		}
		for len(r.out) < len(p) {
			l := r.limits()
			ok, err := r.next(l)
			if err != nil {
				r.err = err
				break
			}
			if !ok || l.Unauthenticated {
				break
			}
		}
		if len(r.out) > 0 || r.err != nil {
			continue
		}
		if len(p) == 0 {
			return 0, nil
		}
		if err := r.fill(); err != nil {
			return 0, err
		}
	}
}

// next translates the request at the front of the input onto out. It returns
// false when that request has not wholly arrived.
func (r *RequestReader) next(l Limits) (bool, error) {
	if l.Unauthenticated {
		l.MaxFrame = min(l.MaxFrame, unauthMaxFrame)
		l.MaxArg = min(l.MaxArg, unauthMaxArg)
		l.MaxArgs = min(l.MaxArgs, unauthMaxArgs)
	}
	buf := r.in[r.start:r.end]
	size, n := binary.Uvarint(buf)
	if n == 0 {
		r.need = 0
		return false, nil
	}
	if n < 0 {
		return false, &resp.ProtocolError{Msg: "invalid protobuf message length"}
	}
	// Checked before the message is read, so a refused length costs nothing.
	if l.MaxFrame < 0 || size > uint64(l.MaxFrame) {
		if l.Unauthenticated {
			return false, &resp.ProtocolError{Msg: "unauthenticated protobuf message length"}
		}
		return false, &resp.ProtocolError{Msg: "too big protobuf request"}
	}
	if size > uint64(len(buf)-n) {
		r.need = n + int(size)
		return false, nil
	}
	body := buf[n : n+int(size)]
	args := r.args[:0]
	for len(body) > 0 {
		// Unknown fields are refused rather than skipped: skipping would let
		// bytes of another protocol, such as an HTTP request a browser was
		// made to send, pass for a request.
		if body[0] != argTag {
			return false, &resp.ProtocolError{Msg: "invalid protobuf request"}
		}
		length, m := binary.Uvarint(body[1:])
		if m <= 0 || length > uint64(len(body)-1-m) {
			return false, &resp.ProtocolError{Msg: "invalid protobuf request"}
		}
		if length > uint64(max(l.MaxArg, 0)) {
			if l.Unauthenticated {
				return false, &resp.ProtocolError{Msg: "unauthenticated bulk length"}
			}
			return false, &resp.ProtocolError{Msg: "invalid bulk length"}
		}
		if int64(len(args)) >= l.MaxArgs {
			if l.Unauthenticated {
				return false, &resp.ProtocolError{Msg: "unauthenticated multibulk length"}
			}
			return false, &resp.ProtocolError{Msg: "invalid multibulk length"}
		}
		body = body[1+m:]
		args = append(args, body[:length])
		body = body[length:]
	}
	// One allocation for a large request instead of several doublings.
	r.out = slices.Grow(r.out, int(size)+16+8*len(args))
	r.out = resp.AppendCommand(r.out, args...)
	r.start += n + int(size)
	r.need = 0
	clear(args)
	if cap(args) <= 1024 {
		r.args = args[:0]
	} else {
		r.args = nil
	}
	return true, nil
}

// fill reads more input. The buffer grows only when it is full of data that
// has arrived, never to a length a peer merely declared.
func (r *RequestReader) fill() error {
	if r.start == r.end {
		r.start, r.end = 0, 0
		if cap(r.in) > keepBuffer {
			r.in = nil
		}
	}
	if r.end == len(r.in) {
		if r.start > 0 {
			r.end = copy(r.in, r.in[r.start:r.end])
			r.start = 0
		} else {
			size := max(2*len(r.in), minBuffer)
			if r.need > 0 {
				size = min(size, max(r.need, minBuffer))
			}
			grown := make([]byte, size)
			copy(grown, r.in[:r.end])
			r.in = grown
		}
	}
	n, err := r.src.Read(r.in[r.end:])
	r.end += n
	if n > 0 {
		return nil
	}
	return err
}
