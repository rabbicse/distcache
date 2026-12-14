// Package pbcodec encodes and decodes the protobuf bodies of the gateway's
// HTTP API, described by gateway/proto/gateway.proto. It is written by hand
// on encoding/binary, in the style of the server's pbwire package: the
// gateway has no protobuf dependency.
//
// Decoding never panics and trusts no length: each is checked against the
// bytes that remain before anything is sliced. Fields the schema does not
// have are skipped, so newer clients can send more; a known field with the
// wrong wire type, a truncated field, a group or a field number 0 makes the
// message malformed. Decoded bytes fields point into the input, which must
// not change while they are in use.
package pbcodec

import (
	"encoding/binary"
	"errors"
	"math/bits"
)

// The wire types the schema and the skipper know. Groups (3 and 4) are
// refused: proto3 has none.
const (
	wireVarint  = 0
	wireFixed64 = 1
	wireBytes   = 2
	wireFixed32 = 5
)

// maxFieldNum is the largest field number protobuf allows.
const maxFieldNum = 1<<29 - 1

// Decoding errors.
var (
	// ErrMalformed reports input that is not a well-formed message of the
	// schema.
	ErrMalformed = errors.New("pbcodec: malformed protobuf message")
	// ErrTooMany reports more repeated elements than the caller allows.
	ErrTooMany = errors.New("pbcodec: too many elements")
)

// Field is one field of a message.
type Field struct {
	Num  int
	Wire int
	// Varint holds the value of a varint, fixed64 or fixed32 field.
	Varint uint64
	// Bytes holds the value of a length-delimited field; it points into
	// the message.
	Bytes []byte
}

// NextField decodes the field at the front of b and returns it with the
// rest of b. b must not be empty.
func NextField(b []byte) (Field, []byte, error) {
	tag, n := binary.Uvarint(b)
	if n <= 0 || tag>>3 == 0 || tag>>3 > maxFieldNum {
		return Field{}, nil, ErrMalformed
	}
	f := Field{Num: int(tag >> 3), Wire: int(tag & 7)}
	b = b[n:]
	switch f.Wire {
	case wireVarint:
		v, n := binary.Uvarint(b)
		if n <= 0 {
			return Field{}, nil, ErrMalformed
		}
		f.Varint = v
		return f, b[n:], nil
	case wireFixed64:
		if len(b) < 8 {
			return Field{}, nil, ErrMalformed
		}
		f.Varint = binary.LittleEndian.Uint64(b)
		return f, b[8:], nil
	case wireBytes:
		length, n := binary.Uvarint(b)
		if n <= 0 || length > uint64(len(b)-n) {
			return Field{}, nil, ErrMalformed
		}
		end := n + int(length)
		f.Bytes = b[n:end:end]
		return f, b[end:], nil
	case wireFixed32:
		if len(b) < 4 {
			return Field{}, nil, ErrMalformed
		}
		f.Varint = uint64(binary.LittleEndian.Uint32(b))
		return f, b[4:], nil
	}
	return Field{}, nil, ErrMalformed
}

// sizeVarint is the number of bytes of v as a varint.
func sizeVarint(v uint64) int { return (bits.Len64(v|1) + 6) / 7 }

// sizeBytes is the size of field num holding n bytes, length-delimited.
func sizeBytes(num, n int) int { return sizeVarint(uint64(num)<<3) + sizeVarint(uint64(n)) + n }

// sizeVarintField is the size of field num holding the varint v.
func sizeVarintField(num int, v uint64) int { return sizeVarint(uint64(num)<<3) + sizeVarint(v) }

// appendTag appends the tag of field num with wire type wire.
func appendTag(dst []byte, num, wire int) []byte {
	return binary.AppendUvarint(dst, uint64(num)<<3|uint64(wire))
}

// appendBytes appends field num holding b, length-delimited: bytes, a
// string or an embedded message.
func appendBytes[T string | []byte](dst []byte, num int, b T) []byte {
	dst = appendTag(dst, num, wireBytes)
	dst = binary.AppendUvarint(dst, uint64(len(b)))
	return append(dst, b...)
}

// appendVarint appends field num holding the varint v: an integer, a bool
// or an enum. A negative int64 is its two's complement, ten bytes long.
func appendVarint(dst []byte, num int, v uint64) []byte {
	return binary.AppendUvarint(appendTag(dst, num, wireVarint), v)
}

// appendHeader appends the tag and length of field num, an embedded
// message of size bytes that the caller appends next.
func appendHeader(dst []byte, num, size int) []byte {
	return binary.AppendUvarint(appendTag(dst, num, wireBytes), uint64(size))
}
