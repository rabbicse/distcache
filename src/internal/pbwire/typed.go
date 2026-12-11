// Typed requests: the operations of the Request oneof (Get, Set, ...), and
// their translation into the command a RESP client would have sent.

package pbwire

import (
	"encoding/binary"
	"strconv"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// Op is the field number of an operation in the Request oneof. The numbers
// are part of the wire format and never change.
type Op int

// The operations, in the order of proto/distcache.proto.
const (
	OpGet    Op = 2  // Get{key}: GET key
	OpSet    Op = 3  // Set{...}: SET key value [PX ms] [NX|XX] [GET] [KEEPTTL] [COMPRESS|NOCOMPRESS]
	OpDel    Op = 4  // Del{keys}: DEL key...
	OpMGet   Op = 5  // MGet{keys}: MGET key...
	OpMSet   Op = 6  // MSet{pairs}: MSET key value...
	OpIncr   Op = 7  // Incr{key}: INCR key
	OpIncrBy Op = 8  // IncrBy{key, delta}: INCRBY key delta
	OpExpire Op = 9  // Expire{key, ttl_ms}: PEXPIRE key ms
	OpExists Op = 10 // Exists{keys}: EXISTS key...
	OpTTL    Op = 11 // Ttl{key}: PTTL key

	opFirst, opLast = OpGet, OpTTL
)

// The values of Set.Condition.
const (
	condAlways      = 0
	condIfNotExists = 1
	condIfExists    = 2
)

// The values of Set.Compression.
const (
	compressDefault = 0
	compressOn      = 1
	compressOff     = 2
)

// The protobuf wire types a request may use.
const (
	wireVarint = 0
	wireBytes  = 2
)

// The words of the translated commands. They are only read.
var (
	wordGet      = []byte("GET")
	wordSet      = []byte("SET")
	wordDel      = []byte("DEL")
	wordMGet     = []byte("MGET")
	wordMSet     = []byte("MSET")
	wordIncr     = []byte("INCR")
	wordIncrBy   = []byte("INCRBY")
	wordPExpire  = []byte("PEXPIRE")
	wordExists   = []byte("EXISTS")
	wordPTTL     = []byte("PTTL")
	wordPX       = []byte("PX")
	wordNX       = []byte("NX")
	wordXX       = []byte("XX")
	wordKeepTTL  = []byte("KEEPTTL")
	wordCompress = []byte("COMPRESS")
	wordNoComp   = []byte("NOCOMPRESS")
)

// errInvalid is the refusal of a request that is not well-formed protobuf or
// holds a field the schema does not have.
func errInvalid() error { return &resp.ProtocolError{Msg: "invalid protobuf request"} }

// refuse is the refusal of a well-formed request the server will not run.
func refuse(msg string) error { return &resp.ProtocolError{Msg: msg} }

// field is one field of a message.
type field struct {
	num    int
	wire   int
	varint uint64 // the value of a varint field
	bytes  []byte // the value of a length-delimited field
}

// nextField decodes the field at the front of b and returns the rest. Every
// field of the schema has a number below 16, so its tag is one byte; a tag of
// more bytes, or a wire type other than varint or length-delimited, belongs to
// no field of the schema and is refused.
func nextField(b []byte) (field, []byte, error) {
	tag := b[0]
	if tag&0x80 != 0 {
		return field{}, nil, errInvalid()
	}
	f := field{num: int(tag >> 3), wire: int(tag & 7)}
	switch f.wire {
	case wireVarint:
		v, n := binary.Uvarint(b[1:])
		if n <= 0 {
			return field{}, nil, errInvalid()
		}
		f.varint = v
		return f, b[1+n:], nil
	case wireBytes:
		length, n := binary.Uvarint(b[1:])
		if n <= 0 || length > uint64(len(b)-1-n) {
			return field{}, nil, errInvalid()
		}
		rest := b[1+n:]
		f.bytes = rest[:length]
		return f, rest[length:], nil
	}
	return field{}, nil, errInvalid()
}

// AppendOp appends to args the command that the operation op, encoded in
// body, stands for, and returns the extended slice. num is scratch for the
// one number a command may hold; the returned arguments point into body, num
// and read-only words, so they are valid while those are. Scalar fields that
// occur more than once take the last value, as protobuf parsers do.
//
// It refuses unknown fields, wrong wire types, unknown enum values and a
// missing or empty key; a refusal is a *resp.ProtocolError.
func AppendOp(args [][]byte, op Op, body []byte, num *[20]byte) ([][]byte, error) {
	switch op {
	case OpGet, OpIncr, OpTTL:
		key, err := keyOnly(op, body)
		if err != nil {
			return args, err
		}
		word := wordGet
		if op == OpIncr {
			word = wordIncr
		} else if op == OpTTL {
			word = wordPTTL
		}
		return append(args, word, key), nil
	case OpDel, OpMGet, OpExists:
		word := wordDel
		if op == OpMGet {
			word = wordMGet
		} else if op == OpExists {
			word = wordExists
		}
		return appendKeys(append(args, word), body)
	case OpSet:
		return appendSet(args, body, num)
	case OpMSet:
		return appendMSet(args, body)
	case OpIncrBy, OpExpire:
		return appendKeyNumber(args, op, body, num)
	}
	return args, errInvalid()
}

// opName is the message name of op, for refusals.
func opName(op Op) string {
	switch op {
	case OpGet:
		return "Get"
	case OpSet:
		return "Set"
	case OpDel:
		return "Del"
	case OpMGet:
		return "MGet"
	case OpMSet:
		return "MSet"
	case OpIncr:
		return "Incr"
	case OpIncrBy:
		return "IncrBy"
	case OpExpire:
		return "Expire"
	case OpExists:
		return "Exists"
	case OpTTL:
		return "Ttl"
	}
	return "operation"
}

// errNoKey refuses an operation whose key is missing or empty. proto3 does
// not send an empty bytes field, so the two cannot be told apart.
func errNoKey(op Op) error {
	return refuse(opName(op) + " without a key (the empty key is reachable through args)")
}

// keyOnly decodes a message whose only field is bytes key = 1.
func keyOnly(op Op, body []byte) ([]byte, error) {
	var key []byte
	for len(body) > 0 {
		f, rest, err := nextField(body)
		if err != nil {
			return nil, err
		}
		if f.num != 1 || f.wire != wireBytes {
			return nil, errInvalid()
		}
		key, body = f.bytes, rest
	}
	if len(key) == 0 {
		return nil, errNoKey(op)
	}
	return key, nil
}

// appendKeys appends the keys of a message whose only field is
// repeated bytes keys = 1. Here an empty key is a key: repeated fields send
// every element.
func appendKeys(args [][]byte, body []byte) ([][]byte, error) {
	for len(body) > 0 {
		f, rest, err := nextField(body)
		if err != nil {
			return args, err
		}
		if f.num != 1 || f.wire != wireBytes {
			return args, errInvalid()
		}
		args, body = append(args, f.bytes), rest
	}
	return args, nil
}

// appendSet translates Set{key = 1, value = 2, ttl_ms = 3, condition = 4,
// compression = 5, return_old = 6, keep_ttl = 7}.
func appendSet(args [][]byte, body []byte, num *[20]byte) ([][]byte, error) {
	var (
		key, value         []byte
		ttl, cond, comp    uint64
		returnOld, keepTTL bool
	)
	for len(body) > 0 {
		f, rest, err := nextField(body)
		if err != nil {
			return args, err
		}
		body = rest
		switch {
		case f.num == 1 && f.wire == wireBytes:
			key = f.bytes
		case f.num == 2 && f.wire == wireBytes:
			value = f.bytes
		case f.num == 3 && f.wire == wireVarint:
			ttl = f.varint
		case f.num == 4 && f.wire == wireVarint:
			cond = f.varint
		case f.num == 5 && f.wire == wireVarint:
			comp = f.varint
		case f.num == 6 && f.wire == wireVarint:
			returnOld = f.varint != 0
		case f.num == 7 && f.wire == wireVarint:
			keepTTL = f.varint != 0
		default:
			return args, errInvalid()
		}
	}
	if len(key) == 0 {
		return args, errNoKey(OpSet)
	}
	if cond > condIfExists {
		return args, refuse("unknown Set.condition " + strconv.FormatUint(cond, 10))
	}
	if comp > compressOff {
		return args, refuse("unknown Set.compression " + strconv.FormatUint(comp, 10))
	}
	args = append(args, wordSet, key, value)
	if ttl != 0 {
		args = append(args, wordPX, strconv.AppendUint(num[:0], ttl, 10))
	}
	switch cond {
	case condIfNotExists:
		args = append(args, wordNX)
	case condIfExists:
		args = append(args, wordXX)
	}
	if returnOld {
		args = append(args, wordGet)
	}
	if keepTTL {
		args = append(args, wordKeepTTL)
	}
	switch comp {
	case compressOn:
		args = append(args, wordCompress)
	case compressOff:
		args = append(args, wordNoComp)
	}
	return args, nil
}

// appendMSet translates MSet{repeated KeyValue pairs = 1}, where
// KeyValue{key = 1, value = 2}.
func appendMSet(args [][]byte, body []byte) ([][]byte, error) {
	args = append(args, wordMSet)
	for len(body) > 0 {
		f, rest, err := nextField(body)
		if err != nil {
			return args, err
		}
		if f.num != 1 || f.wire != wireBytes {
			return args, errInvalid()
		}
		body = rest
		var key, value []byte
		for pair := f.bytes; len(pair) > 0; {
			g, more, err := nextField(pair)
			if err != nil {
				return args, err
			}
			switch {
			case g.num == 1 && g.wire == wireBytes:
				key = g.bytes
			case g.num == 2 && g.wire == wireBytes:
				value = g.bytes
			default:
				return args, errInvalid()
			}
			pair = more
		}
		if len(key) == 0 {
			return args, errNoKey(OpMSet)
		}
		args = append(args, key, value)
	}
	return args, nil
}

// appendKeyNumber translates IncrBy{key = 1, sint64 delta = 2} and
// Expire{key = 1, uint64 ttl_ms = 2}.
func appendKeyNumber(args [][]byte, op Op, body []byte, num *[20]byte) ([][]byte, error) {
	var (
		key []byte
		n   uint64
	)
	for len(body) > 0 {
		f, rest, err := nextField(body)
		if err != nil {
			return args, err
		}
		body = rest
		switch {
		case f.num == 1 && f.wire == wireBytes:
			key = f.bytes
		case f.num == 2 && f.wire == wireVarint:
			n = f.varint
		default:
			return args, errInvalid()
		}
	}
	if len(key) == 0 {
		return args, errNoKey(op)
	}
	if op == OpIncrBy {
		delta := int64(n>>1) ^ -int64(n&1) // zigzag (sint64)
		return append(args, wordIncrBy, key, strconv.AppendInt(num[:0], delta, 10)), nil
	}
	return append(args, wordPExpire, key, strconv.AppendUint(num[:0], n, 10)), nil
}

// AppendBytesField appends field num of a message as a length-delimited
// field: bytes, a string or an embedded message. num must be below 16.
func AppendBytesField(dst []byte, num int, b []byte) []byte {
	dst = append(dst, byte(num<<3|wireBytes))
	dst = appendUvarint(dst, uint64(len(b)))
	return append(dst, b...)
}

// AppendVarintField appends field num of a message as a varint: an integer,
// an enum or a bool. A sint64 must be zigzag-encoded first. num must be below
// 16.
func AppendVarintField(dst []byte, num int, v uint64) []byte {
	return appendUvarint(append(dst, byte(num<<3|wireVarint)), v)
}

// AppendOpRequest appends a framed Request holding the operation op, whose
// message is body (built with AppendBytesField and AppendVarintField).
func AppendOpRequest(dst []byte, op Op, body []byte) []byte {
	size := 1 + uvarintLen(uint64(len(body))) + len(body)
	return AppendBytesField(appendUvarint(dst, uint64(size)), int(op), body)
}
