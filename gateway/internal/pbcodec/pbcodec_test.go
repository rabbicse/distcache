// Tests of the protobuf codec: exact wire bytes of the response messages,
// request round trips, skipping of unknown fields, last-member-wins, and
// refusal of malformed input.

package pbcodec

import (
	"bytes"
	"errors"
	"slices"
	"testing"
)

// hexBytes is a test value as bytes.
func hexBytes(parts ...any) []byte {
	var out []byte
	for _, p := range parts {
		switch v := p.(type) {
		case int:
			out = append(out, byte(v))
		case string:
			out = append(out, v...)
		}
	}
	return out
}

func TestResponseWireBytes(t *testing.T) {
	values := valueList{{Key: "a", Value: []byte("1"), Found: true}, {Key: "b"}}
	cases := []struct {
		name string
		got  []byte
		want []byte
	}{
		{"value", AppendValue(nil, Value{Key: "k", Value: []byte("v"), Found: true}), hexBytes(0x0a, 1, "k", 0x12, 1, "v", 0x18, 1)},
		{"missing value", AppendValue(nil, Value{Key: "k"}), hexBytes(0x0a, 1, "k")},
		{"error", AppendError(nil, "not_found", "no such key"), hexBytes(0x0a, 9, "not_found", 0x12, 11, "no such key")},
		{"put", AppendPutResponse(nil), hexBytes(0x08, 1)},
		{"count", AppendCount(nil, 5), hexBytes(0x08, 5)},
		{"count zero", AppendCount(nil, 0), nil},
		{"count negative", AppendCount(nil, -1), hexBytes(0x08, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 1)},
		{"mget", AppendMGet(nil, values), hexBytes(0x0a, 8, 0x0a, 1, "a", 0x12, 1, "1", 0x18, 1, 0x0a, 3, 0x0a, 1, "b")},
		{"result deleted 0", AppendResult(nil, &Result{Status: 200, Op: OpDelete}), hexBytes(0x0a, 5, 0x08, 0xc8, 1, 0x28, 0)},
		{"result counter", AppendResult(nil, &Result{Status: 200, Op: OpIncr, N: 3}), hexBytes(0x0a, 5, 0x08, 0xc8, 1, 0x30, 3)},
		{"result receivers", AppendResult(nil, &Result{Status: 200, Op: OpPublish, N: 2}), hexBytes(0x0a, 5, 0x08, 0xc8, 1, 0x40, 2)},
		{"result stored", AppendResult(nil, &Result{Status: 200, Op: OpPut}), hexBytes(0x0a, 5, 0x08, 0xc8, 1, 0x20, 1)},
		{"result error", AppendResult(nil, &Result{Status: 404, Code: "not_found", Message: "x"}),
			hexBytes(0x0a, 0x13, 0x08, 0x94, 0x03, 0x12, 0x0e, 0x0a, 9, "not_found", 0x12, 1, "x")},
		{"result value", AppendResult(nil, &Result{Status: 200, Op: OpGet, Value: Value{Key: "k", Value: []byte("v"), Found: true}}),
			hexBytes(0x0a, 13, 0x08, 0xc8, 1, 0x1a, 8, 0x0a, 1, "k", 0x12, 1, "v", 0x18, 1)},
		{"result mget", AppendResult(nil, &Result{Status: 200, Op: OpMGet, Values: values}),
			hexBytes(0x0a, 0x14, 0x08, 0xc8, 1, 0x3a, 0x0f, 0x0a, 8, 0x0a, 1, "a", 0x12, 1, "1", 0x18, 1, 0x0a, 3, 0x0a, 1, "b")},
	}
	for _, c := range cases {
		if !bytes.Equal(c.got, c.want) {
			t.Errorf("%s: % x, want % x", c.name, c.got, c.want)
		}
	}
}

// valueList is a Values over a slice.
type valueList []Value

// Len returns the number of values.
func (l valueList) Len() int { return len(l) }

// At returns value i.
func (l valueList) At(i int) Value { return l[i] }

func TestRequestWireBytes(t *testing.T) {
	got := AppendOp(nil, &Op{Kind: OpGet, Key: "k"})
	if want := hexBytes(0x0a, 5, 0x0a, 3, 0x0a, 1, "k"); !bytes.Equal(got, want) {
		t.Errorf("get op % x, want % x", got, want)
	}
	got = AppendOp(nil, &Op{Kind: OpPut, Key: "k", Value: []byte("v"), HasTTL: true, TTL: 60, NX: true})
	if want := hexBytes(0x0a, 12, 0x12, 10, 0x0a, 1, "k", 0x12, 1, "v", 0x18, 60, 0x20, 1); !bytes.Equal(got, want) {
		t.Errorf("put op % x, want % x", got, want)
	}
	if got := AppendPayload(nil, []byte("hi")); !bytes.Equal(got, hexBytes(0x0a, 2, "hi")) {
		t.Errorf("payload % x", got)
	}
	if got := AppendMGetRequest(nil, []string{"a", ""}); !bytes.Equal(got, hexBytes(0x0a, 1, "a", 0x0a, 0)) {
		t.Errorf("mget request % x", got)
	}
}

// sampleOps holds one op of every kind, with the edge values.
func sampleOps() []Op {
	return []Op{
		{Kind: OpGet, Key: "k"},
		{Kind: OpPut, Key: "k", Value: []byte("\x00\xff"), HasTTL: true, TTL: 60, NX: true},
		{Kind: OpPut, Key: "k", HasTTL: true, TTL: 0, XX: true},
		{Kind: OpPut, Key: "k", HasTTL: true, TTL: -5},
		{Kind: OpDelete, Key: "d"},
		{Kind: OpIncr, Key: "n", By: 1},
		{Kind: OpIncr, Key: "n", By: -5},
		{Kind: OpIncr, Key: "n", By: 0},
		{Kind: OpMGet, Keys: []string{"a", "", "ünï"}},
		{Kind: OpPublish, Key: "room", Value: []byte("hi")},
		{Kind: OpGet},
		{},
	}
}

// equalOps compares ops, treating nil and empty slices as equal.
func equalOps(a, b []Op) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.Kind != y.Kind || x.Key != y.Key || !slices.Equal(x.Keys, y.Keys) || !bytes.Equal(x.Value, y.Value) ||
			x.TTL != y.TTL || x.HasTTL != y.HasTTL || x.NX != y.NX || x.XX != y.XX || x.By != y.By {
			return false
		}
	}
	return true
}

func TestBatchRoundTrip(t *testing.T) {
	ops := sampleOps()
	var msg []byte
	for i := range ops {
		msg = AppendOp(msg, &ops[i])
	}
	got, err := DecodeBatch(msg, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !equalOps(got, ops) {
		t.Errorf("round trip:\n got %+v\nwant %+v", got, ops)
	}
	if _, err := DecodeBatch(msg, len(ops)-1); !errors.Is(err, ErrTooMany) {
		t.Errorf("over the cap: %v, want ErrTooMany", err)
	}
}

func TestUnknownFieldsAreSkipped(t *testing.T) {
	unknown := hexBytes(0x38, 1, 0x4a, 0, 0x51, 1, 2, 3, 4, 5, 6, 7, 8, 0x5d, 1, 2, 3, 4)
	// GetOp{key "k", field 7, field 9, fixed64 10, fixed32 11}.
	getOp := append(hexBytes(0x0a, 1, "k"), unknown...)
	op := append(hexBytes(0x0a, len(getOp)), getOp...)
	op = append(op, unknown...) // unknown fields of Op
	msg := append(hexBytes(0x0a, len(op)), op...)
	msg = append(msg, unknown...) // unknown fields of BatchRequest
	ops, err := DecodeBatch(msg, 10)
	if err != nil || len(ops) != 1 || ops[0].Kind != OpGet || ops[0].Key != "k" {
		t.Fatalf("ops = %+v, %v", ops, err)
	}
	data, err := DecodePayload(append(hexBytes(0x0a, 2, "hi"), unknown...))
	if err != nil || string(data) != "hi" {
		t.Errorf("payload = %q, %v", data, err)
	}
	keys, err := DecodeMGet(append(unknown, hexBytes(0x0a, 1, "a")...), 10)
	if err != nil || !slices.Equal(keys, []string{"a"}) {
		t.Errorf("mget keys = %q, %v", keys, err)
	}
}

func TestLastMemberWins(t *testing.T) {
	get := hexBytes(0x0a, 3, 0x0a, 1, "a")
	del := hexBytes(0x1a, 3, 0x0a, 1, "b")
	op := append(append([]byte{}, get...), del...)
	ops, err := DecodeBatch(append(hexBytes(0x0a, len(op)), op...), 10)
	if err != nil || ops[0].Kind != OpDelete || ops[0].Key != "b" {
		t.Errorf("ops = %+v, %v", ops, err)
	}
}

func TestMalformedIsRefused(t *testing.T) {
	for name, in := range map[string][]byte{
		"truncated length":       {0x0a},
		"length past the end":    {0x0a, 5, 1},
		"truncated varint":       {0x08},
		"ops as a varint":        {0x08, 1},
		"tag overflow":           {0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01},
		"huge length":            {0x0a, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f},
		"group start":            {0x0b},
		"group end":              {0x0c},
		"wire type 6":            {0x0e},
		"wire type 7":            {0x0f},
		"field 0":                {0x00, 0x00},
		"member as a varint":     {0x0a, 2, 0x08, 1},
		"key as a varint":        {0x0a, 4, 0x0a, 2, 0x08, 1},
		"by as bytes":            {0x0a, 4, 0x22, 2, 0x12, 0},
		"ttl as bytes":           {0x0a, 4, 0x12, 2, 0x1a, 0},
		"truncated fixed64":      {0x51, 1, 2, 3},
		"truncated fixed32":      {0x5d, 1},
		"inner length past end":  {0x0a, 3, 0x0a, 5, 0x0a},
		"truncated inner varint": {0x0a, 3, 0x22, 1, 0x10},
	} {
		if _, err := DecodeBatch(in, 100); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: DecodeBatch error %v, want ErrMalformed", name, err)
		}
	}
	if _, err := DecodePayload([]byte{0x08, 1}); !errors.Is(err, ErrMalformed) {
		t.Errorf("payload data as a varint: %v", err)
	}
	if _, err := DecodeMGet([]byte{0x0d, 1, 2, 3, 4}, 10); !errors.Is(err, ErrMalformed) {
		t.Errorf("mget key as fixed32: %v", err)
	}
	if _, err := DecodeMGet(AppendMGetRequest(nil, []string{"a", "b", "c"}), 2); !errors.Is(err, ErrTooMany) {
		t.Errorf("mget over the cap: %v", err)
	}
}

func TestNextFieldDoesNotAliasPastTheField(t *testing.T) {
	msg := hexBytes(0x0a, 1, "a", 0x12, 1, "b")
	f, _, err := NextField(msg)
	if err != nil {
		t.Fatal(err)
	}
	if cap(f.Bytes) != 1 {
		t.Errorf("a field's bytes reach past it: cap %d", cap(f.Bytes))
	}
}
