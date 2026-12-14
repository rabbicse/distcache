// Decoding of request bodies: Payload, MGetRequest and BatchRequest. The
// decoders and AppendPayload, AppendMGetRequest and AppendOp, which encode
// the same messages for clients and tests, mirror each other.

package pbcodec

// OpKind is the operation of an Op, numbered as the members of the Op
// oneof.
type OpKind uint8

// The operations of a batch.
const (
	OpGet OpKind = iota + 1
	OpPut
	OpDelete
	OpIncr
	OpMGet
	OpPublish
)

// Op is one operation of a BatchRequest.
type Op struct {
	// Kind is the operation, or 0 when the Op held no known member.
	Kind OpKind
	// Key is the key; for OpPublish, the channel.
	Key string
	// Keys are the keys of an OpMGet.
	Keys []string
	// Value is the value of an OpPut or the message of an OpPublish. It
	// points into the decoded body.
	Value []byte
	// TTL is the ttl of an OpPut in seconds, when HasTTL.
	TTL    int64
	HasTTL bool
	// NX and XX are the conditions of an OpPut.
	NX, XX bool
	// By is the increment of an OpIncr: 1 unless given.
	By int64
}

// DecodePayload decodes a Payload and returns its data, which points into
// msg.
func DecodePayload(msg []byte) ([]byte, error) {
	var data []byte
	for len(msg) > 0 {
		f, rest, err := NextField(msg)
		if err != nil {
			return nil, err
		}
		msg = rest
		if f.Num != 1 {
			continue
		}
		if f.Wire != wireBytes {
			return nil, ErrMalformed
		}
		data = f.Bytes
	}
	return data, nil
}

// DecodeMGet decodes an MGetRequest and returns its keys, at most max of
// them; more is ErrTooMany.
func DecodeMGet(msg []byte, max int) ([]string, error) {
	var keys []string
	for len(msg) > 0 {
		f, rest, err := NextField(msg)
		if err != nil {
			return nil, err
		}
		msg = rest
		if f.Num != 1 {
			continue
		}
		if f.Wire != wireBytes {
			return nil, ErrMalformed
		}
		if len(keys) == max {
			return nil, ErrTooMany
		}
		keys = append(keys, string(f.Bytes))
	}
	return keys, nil
}

// DecodeBatch decodes a BatchRequest and returns its ops, at most max of
// them; more is ErrTooMany. An Op without a known member is returned with
// Kind 0 for the caller to refuse.
func DecodeBatch(msg []byte, max int) ([]Op, error) {
	var ops []Op
	for len(msg) > 0 {
		f, rest, err := NextField(msg)
		if err != nil {
			return nil, err
		}
		msg = rest
		if f.Num != 1 {
			continue
		}
		if f.Wire != wireBytes {
			return nil, ErrMalformed
		}
		if len(ops) == max {
			return nil, ErrTooMany
		}
		op, err := decodeOp(f.Bytes)
		if err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, nil
}

// decodeOp decodes an Op. When it holds several members, the last wins.
func decodeOp(msg []byte) (Op, error) {
	var op Op
	for len(msg) > 0 {
		f, rest, err := NextField(msg)
		if err != nil {
			return Op{}, err
		}
		msg = rest
		if f.Num < int(OpGet) || f.Num > int(OpPublish) {
			continue
		}
		if f.Wire != wireBytes {
			return Op{}, ErrMalformed
		}
		if op, err = decodeOpBody(OpKind(f.Num), f.Bytes); err != nil {
			return Op{}, err
		}
	}
	return op, nil
}

// opFieldWire returns the wire type of field num of the message of kind,
// or -1 when that message has no such field.
func opFieldWire(kind OpKind, num int) int {
	switch {
	case num == 1: // key, channel, or the keys of an mget
		return wireBytes
	case num == 2 && (kind == OpPut || kind == OpPublish): // value, message
		return wireBytes
	case num == 2 && kind == OpIncr: // by
		return wireVarint
	case num >= 3 && num <= 5 && kind == OpPut: // ttl, nx, xx
		return wireVarint
	}
	return -1
}

// decodeOpBody decodes the message of one Op member: GetOp, PutOp,
// DeleteOp, IncrOp, MGetOp or PublishOp.
func decodeOpBody(kind OpKind, msg []byte) (Op, error) {
	op := Op{Kind: kind}
	if kind == OpIncr {
		op.By = 1
	}
	for len(msg) > 0 {
		f, rest, err := NextField(msg)
		if err != nil {
			return Op{}, err
		}
		msg = rest
		switch want := opFieldWire(kind, f.Num); {
		case want < 0:
			continue
		case f.Wire != want:
			return Op{}, ErrMalformed
		}
		switch {
		case f.Num == 1 && kind == OpMGet:
			op.Keys = append(op.Keys, string(f.Bytes))
		case f.Num == 1:
			op.Key = string(f.Bytes)
		case f.Num == 2 && kind == OpIncr:
			op.By = int64(f.Varint)
		case f.Num == 2:
			op.Value = f.Bytes
		case f.Num == 3:
			op.TTL, op.HasTTL = int64(f.Varint), true
		case f.Num == 4:
			op.NX = f.Varint != 0
		case f.Num == 5:
			op.XX = f.Varint != 0
		}
	}
	return op, nil
}

// AppendPayload appends a Payload holding data.
func AppendPayload(dst, data []byte) []byte {
	if len(data) == 0 {
		return dst
	}
	return appendBytes(dst, 1, data)
}

// AppendMGetRequest appends an MGetRequest of keys.
func AppendMGetRequest(dst []byte, keys []string) []byte {
	for _, k := range keys {
		dst = appendBytes(dst, 1, k)
	}
	return dst
}

// AppendOp appends op as one element of BatchRequest.ops, so that a
// BatchRequest is the ops appended one after another. Fields that do not
// apply to op.Kind are left out; an op of Kind 0 is an empty Op.
func AppendOp(dst []byte, op *Op) []byte {
	body := opBodySize(op)
	if op.Kind == 0 {
		return appendHeader(dst, 1, 0)
	}
	dst = appendHeader(dst, 1, sizeBytes(int(op.Kind), body))
	dst = appendHeader(dst, int(op.Kind), body)
	if op.Kind == OpMGet {
		return AppendMGetRequest(dst, op.Keys)
	}
	if op.Key != "" {
		dst = appendBytes(dst, 1, op.Key)
	}
	switch op.Kind {
	case OpPut, OpPublish:
		if len(op.Value) > 0 {
			dst = appendBytes(dst, 2, op.Value)
		}
	case OpIncr:
		if op.By != 1 {
			dst = appendVarint(dst, 2, uint64(op.By))
		}
	}
	if op.Kind == OpPut {
		if op.HasTTL {
			dst = appendVarint(dst, 3, uint64(op.TTL))
		}
		if op.NX {
			dst = appendVarint(dst, 4, 1)
		}
		if op.XX {
			dst = appendVarint(dst, 5, 1)
		}
	}
	return dst
}

// opBodySize is the size of the member message AppendOp writes for op.
func opBodySize(op *Op) int {
	n := 0
	if op.Kind == OpMGet {
		for _, k := range op.Keys {
			n += sizeBytes(1, len(k))
		}
		return n
	}
	if op.Key != "" {
		n += sizeBytes(1, len(op.Key))
	}
	switch op.Kind {
	case OpPut, OpPublish:
		if len(op.Value) > 0 {
			n += sizeBytes(2, len(op.Value))
		}
	case OpIncr:
		if op.By != 1 {
			n += sizeVarintField(2, uint64(op.By))
		}
	}
	if op.Kind == OpPut {
		if op.HasTTL {
			n += sizeVarintField(3, uint64(op.TTL))
		}
		if op.NX {
			n += 2
		}
		if op.XX {
			n += 2
		}
	}
	return n
}
