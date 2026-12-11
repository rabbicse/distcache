// RESP2 encoding and decoding for the gateway's upstream connections: the
// command writer and a bounded reply parser.

package upstream

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// Kind is the type of a RESP reply.
type Kind byte

// The RESP2 reply kinds.
const (
	KindStatus Kind = '+'
	KindError  Kind = '-'
	KindInt    Kind = ':'
	KindBulk   Kind = '$'
	KindArray  Kind = '*'
)

// Value is one RESP2 reply.
type Value struct {
	Kind  Kind
	Str   []byte  // status text, error text or bulk payload
	Int   int64   // integer reply
	Array []Value // array elements
	Null  bool    // null bulk string or null array
}

// Err returns the reply as an Error when it is an error reply, else nil.
func (v Value) Err() error {
	if v.Kind == KindError {
		return Error(v.Str)
	}
	return nil
}

// Error is an error reply from the server, such as "WRONGTYPE ...".
type Error string

// Error returns the reply text.
func (e Error) Error() string { return string(e) }

// Prefix returns the error's first word, for example "MOVED" or "ERR".
func (e Error) Prefix() string {
	for i := 0; i < len(e); i++ {
		if e[i] == ' ' {
			return string(e[:i])
		}
	}
	return string(e)
}

// Limits on what the parser accepts, so a misbehaving upstream cannot make
// the gateway allocate without bound.
const (
	maxBulkLen  = 64 << 20
	maxArrayLen = 1 << 20
	maxDepth    = 8
	maxLineLen  = 64 << 10
)

// errProtocol reports a malformed reply.
var errProtocol = errors.New("upstream: protocol error")

// appendCommand appends args as a RESP array of bulk strings.
func appendCommand(buf []byte, args [][]byte) []byte {
	buf = append(buf, '*')
	buf = strconv.AppendInt(buf, int64(len(args)), 10)
	buf = append(buf, '\r', '\n')
	for _, a := range args {
		buf = append(buf, '$')
		buf = strconv.AppendInt(buf, int64(len(a)), 10)
		buf = append(buf, '\r', '\n')
		buf = append(buf, a...)
		buf = append(buf, '\r', '\n')
	}
	return buf
}

// readLine reads one CRLF-terminated line without the terminator.
func readLine(r *bufio.Reader) ([]byte, error) {
	line, err := r.ReadSlice('\n')
	if err == bufio.ErrBufferFull {
		return nil, fmt.Errorf("%w: line too long", errProtocol)
	}
	if err != nil {
		return nil, err
	}
	if len(line) < 2 || line[len(line)-2] != '\r' {
		return nil, fmt.Errorf("%w: line without CRLF", errProtocol)
	}
	if len(line) > maxLineLen {
		return nil, fmt.Errorf("%w: line too long", errProtocol)
	}
	return line[:len(line)-2], nil
}

// readValue parses one reply from r.
func readValue(r *bufio.Reader) (Value, error) {
	return readValueDepth(r, 0)
}

func readValueDepth(r *bufio.Reader, depth int) (Value, error) {
	if depth > maxDepth {
		return Value{}, fmt.Errorf("%w: nesting too deep", errProtocol)
	}
	line, err := readLine(r)
	if err != nil {
		return Value{}, err
	}
	if len(line) == 0 {
		return Value{}, fmt.Errorf("%w: empty line", errProtocol)
	}
	kind, rest := Kind(line[0]), line[1:]
	switch kind {
	case KindStatus, KindError:
		return Value{Kind: kind, Str: append([]byte(nil), rest...)}, nil
	case KindInt:
		n, err := strconv.ParseInt(string(rest), 10, 64)
		if err != nil {
			return Value{}, fmt.Errorf("%w: bad integer", errProtocol)
		}
		return Value{Kind: KindInt, Int: n}, nil
	case KindBulk:
		n, err := strconv.Atoi(string(rest))
		if err != nil || n < -1 || n > maxBulkLen {
			return Value{}, fmt.Errorf("%w: bad bulk length", errProtocol)
		}
		if n == -1 {
			return Value{Kind: KindBulk, Null: true}, nil
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return Value{}, err
		}
		if buf[n] != '\r' || buf[n+1] != '\n' {
			return Value{}, fmt.Errorf("%w: bulk without CRLF", errProtocol)
		}
		return Value{Kind: KindBulk, Str: buf[:n]}, nil
	case KindArray:
		n, err := strconv.Atoi(string(rest))
		if err != nil || n < -1 || n > maxArrayLen {
			return Value{}, fmt.Errorf("%w: bad array length", errProtocol)
		}
		if n == -1 {
			return Value{Kind: KindArray, Null: true}, nil
		}
		arr := make([]Value, n)
		for i := range arr {
			if arr[i], err = readValueDepth(r, depth+1); err != nil {
				return Value{}, err
			}
		}
		return Value{Kind: KindArray, Array: arr}, nil
	default:
		return Value{}, fmt.Errorf("%w: unexpected type byte %q", errProtocol, line[0])
	}
}
