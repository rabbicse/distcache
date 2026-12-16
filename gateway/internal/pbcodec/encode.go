// Encoding of response bodies: Value, MGetResponse, PutResponse, the three
// count responses, Error and the results of a BatchResponse. Embedded
// messages are sized first and written once, without copying.

package pbcodec

// Value is a key and its value. Found is false for a missing key of an
// mget.
type Value struct {
	Key   string
	Value []byte
	Found bool
}

// size is the size of v as a Value message.
func (v *Value) size() int {
	n := 0
	if v.Key != "" {
		n += sizeBytes(1, len(v.Key))
	}
	if len(v.Value) > 0 {
		n += sizeBytes(2, len(v.Value))
	}
	if v.Found {
		n += 2
	}
	return n
}

// AppendValue appends v as a Value message: the body of GET /v1/kv/{key}.
func AppendValue(dst []byte, v Value) []byte {
	if v.Key != "" {
		dst = appendBytes(dst, 1, v.Key)
	}
	if len(v.Value) > 0 {
		dst = appendBytes(dst, 2, v.Value)
	}
	if v.Found {
		dst = appendVarint(dst, 3, 1)
	}
	return dst
}

// Values are the values of an MGetResponse, given one at a time so the
// caller needs no slice of Value.
type Values interface {
	Len() int
	At(i int) Value
}

// mgetSize is the size of vs as an MGetResponse; nil is empty.
func mgetSize(vs Values) int {
	if vs == nil {
		return 0
	}
	n := 0
	for i := range vs.Len() {
		v := vs.At(i)
		n += sizeBytes(1, v.size())
	}
	return n
}

// AppendMGet appends vs as an MGetResponse; nil is empty.
func AppendMGet(dst []byte, vs Values) []byte {
	if vs == nil {
		return dst
	}
	for i := range vs.Len() {
		v := vs.At(i)
		dst = appendHeader(dst, 1, v.size())
		dst = AppendValue(dst, v)
	}
	return dst
}

// AppendPutResponse appends a PutResponse with stored set.
func AppendPutResponse(dst []byte) []byte { return appendVarint(dst, 1, 1) }

// AppendCount appends a DeleteResponse, IncrResponse or PublishResponse
// holding n: the three share one layout, an int64 in field 1. Zero is the
// empty message, as proto3 leaves out default values.
func AppendCount(dst []byte, n int64) []byte {
	if n == 0 {
		return dst
	}
	return appendVarint(dst, 1, uint64(n))
}

// errorSize is the size of an Error message.
func errorSize(code, msg string) int {
	n := 0
	if code != "" {
		n += sizeBytes(1, len(code))
	}
	if msg != "" {
		n += sizeBytes(2, len(msg))
	}
	return n
}

// AppendError appends an Error message: the body of every error status.
func AppendError(dst []byte, code, msg string) []byte {
	if code != "" {
		dst = appendBytes(dst, 1, code)
	}
	if msg != "" {
		dst = appendBytes(dst, 2, msg)
	}
	return dst
}

// Result is one OpResult of a BatchResponse.
type Result struct {
	// Status is the HTTP status the op's own route would have answered.
	Status uint32
	// Code and Message make the result an error when Code is not empty.
	Code, Message string
	// Op is the operation whose result this is, when it is not an error.
	Op OpKind
	// Value is the result of an OpGet.
	Value Value
	// N is the result of an OpDelete, OpIncr or OpPublish.
	N int64
	// Values is the result of an OpMGet.
	Values Values
}

// countField is the OpResult field of the count result of op.
func countField(op OpKind) int {
	switch op {
	case OpDelete:
		return 5
	case OpIncr:
		return 6
	}
	return 8 // OpPublish
}

// AppendResult appends r as one element of BatchResponse.results, so that
// a BatchResponse is the results appended one after another. The oneof
// member is written even when it holds zero (deleted: 0), since a oneof
// member that is set is always sent.
func AppendResult(dst []byte, r *Result) []byte {
	n, inner := 0, 0
	if r.Status != 0 {
		n += sizeVarintField(1, uint64(r.Status))
	}
	switch {
	case r.Code != "":
		inner = errorSize(r.Code, r.Message)
		n += sizeBytes(2, inner)
	case r.Op == OpGet:
		inner = r.Value.size()
		n += sizeBytes(3, inner)
	case r.Op == OpPut:
		n += sizeVarintField(4, 1)
	case r.Op == OpDelete, r.Op == OpIncr, r.Op == OpPublish:
		n += sizeVarintField(countField(r.Op), uint64(r.N))
	case r.Op == OpMGet:
		inner = mgetSize(r.Values)
		n += sizeBytes(7, inner)
	}
	dst = appendHeader(dst, 1, n)
	if r.Status != 0 {
		dst = appendVarint(dst, 1, uint64(r.Status))
	}
	switch {
	case r.Code != "":
		dst = appendHeader(dst, 2, inner)
		dst = AppendError(dst, r.Code, r.Message)
	case r.Op == OpGet:
		dst = appendHeader(dst, 3, inner)
		dst = AppendValue(dst, r.Value)
	case r.Op == OpPut:
		dst = appendVarint(dst, 4, 1)
	case r.Op == OpDelete, r.Op == OpIncr, r.Op == OpPublish:
		dst = appendVarint(dst, countField(r.Op), uint64(r.N))
	case r.Op == OpMGet:
		dst = appendHeader(dst, 7, inner)
		dst = AppendMGet(dst, r.Values)
	}
	return dst
}
