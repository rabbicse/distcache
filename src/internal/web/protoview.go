// Schema-less protobuf view for the key page: it decodes the wire format
// (field numbers, wire types and values) the way protoc --decode_raw does,
// into the same tree the JSON viewer draws. Without the .proto file, field
// names are unknown and a length-delimited field is shown as text when it is
// printable UTF-8, as a nested message when its bytes parse as one, and as
// hex otherwise.

package web

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
	"unicode/utf8"
)

const (
	protoMaxDepth = 16
	protoMaxNodes = 2000
	protoMaxField = 1<<29 - 1
	protoHexBytes = 64 // longest bytes field shown in full
)

var errNotProto = errors.New("not protobuf")

// decodeProtoTree decodes b as one protobuf message. It reports false unless
// every byte belongs to a well-formed field, so arbitrary binary rarely
// passes.
func decodeProtoTree(b []byte) (jsonNode, bool) {
	if len(b) == 0 {
		return jsonNode{}, false
	}
	nodes := 0
	kids, err := decodeProto(b, 0, &nodes)
	if err != nil || len(kids) == 0 {
		return jsonNode{}, false
	}
	return jsonNode{Kind: "object", Count: len(kids), Children: kids, Open: true}, true
}

// decodeProto decodes the fields of one message.
func decodeProto(b []byte, depth int, nodes *int) ([]jsonNode, error) {
	if depth > protoMaxDepth {
		return nil, errNotProto
	}
	var out []jsonNode
	for len(b) > 0 {
		if *nodes++; *nodes > protoMaxNodes {
			return nil, errNotProto
		}
		tag, n := binary.Uvarint(b)
		if n <= 0 {
			return nil, errNotProto
		}
		b = b[n:]
		field, wt := tag>>3, tag&7
		if field == 0 || field > protoMaxField {
			return nil, errNotProto
		}
		node := jsonNode{Name: strconv.FormatUint(field, 10), HasName: true}
		switch wt {
		case 0: // varint
			v, n := binary.Uvarint(b)
			if n <= 0 {
				return nil, errNotProto
			}
			b = b[n:]
			node.Kind, node.Text = "number", varintText(v)
		case 1: // 64-bit
			if len(b) < 8 {
				return nil, errNotProto
			}
			v := binary.LittleEndian.Uint64(b)
			b = b[8:]
			node.Kind, node.Text = "number", fixedText(v, math.Float64frombits(v))
		case 5: // 32-bit
			if len(b) < 4 {
				return nil, errNotProto
			}
			v := binary.LittleEndian.Uint32(b)
			b = b[4:]
			node.Kind, node.Text = "number", fixedText(uint64(v), float64(math.Float32frombits(v)))
		case 2: // length-delimited
			l, n := binary.Uvarint(b)
			if n <= 0 || l > uint64(len(b)-n) {
				return nil, errNotProto
			}
			sub := b[n : n+int(l)]
			b = b[n+int(l):]
			switch {
			case len(sub) > 0 && utf8.Valid(sub) && isPrintable(sub, false):
				node.Kind, node.Text = "string", strconv.Quote(string(sub))
			default:
				saved := *nodes
				if kids, err := decodeProto(sub, depth+1, nodes); err == nil && len(kids) > 0 {
					node.Kind, node.Count, node.Children, node.Open = "object", len(kids), kids, depth < 2
				} else {
					*nodes = saved
					node.Kind, node.Text = "string", bytesText(sub)
				}
			}
		default: // groups (3, 4) are deprecated; 6 and 7 do not exist
			return nil, errNotProto
		}
		out = append(out, node)
	}
	return out, nil
}

// varintText shows a varint as unsigned, adding the signed reading when the
// value only makes sense as a negative int64 or a zigzag sint.
func varintText(v uint64) string {
	s := strconv.FormatUint(v, 10)
	if int64(v) < 0 {
		return s + " (int64 " + strconv.FormatInt(int64(v), 10) + ")"
	}
	return s
}

// fixedText shows a fixed-width value as an integer and, when it reads as a
// plain finite number, as a float too.
func fixedText(v uint64, f float64) string {
	s := strconv.FormatUint(v, 10)
	if !math.IsNaN(f) && !math.IsInf(f, 0) && f != 0 && math.Abs(f) > 1e-9 && math.Abs(f) < 1e15 {
		s += " (float " + strconv.FormatFloat(f, 'g', 8, 64) + ")"
	}
	return s
}

// bytesText shows a bytes field as hex, cut at protoHexBytes.
func bytesText(b []byte) string {
	if len(b) == 0 {
		return `""`
	}
	if len(b) > protoHexBytes {
		return fmt.Sprintf("bytes[%d] % x …", len(b), b[:protoHexBytes])
	}
	return fmt.Sprintf("bytes[%d] % x", len(b), b)
}
