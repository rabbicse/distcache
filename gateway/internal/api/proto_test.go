// Tests of protobuf bodies against the fake upstream: the key routes, mget
// and batch in protobuf both ways and mixed with JSON, error bodies,
// unknown fields, malformed bodies, and event streams staying
// text/event-stream.

package api

import (
	"bufio"
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/pbcodec"
)

// pbFields decodes a protobuf message into its fields by number.
func pbFields(t *testing.T, msg []byte) map[int][]pbcodec.Field {
	t.Helper()
	m := map[int][]pbcodec.Field{}
	for len(msg) > 0 {
		f, rest, err := pbcodec.NextField(msg)
		if err != nil {
			t.Fatalf("malformed protobuf % x: %v", msg, err)
		}
		m[f.Num] = append(m[f.Num], f)
		msg = rest
	}
	return m
}

// pbString returns the last value of bytes field num, or "".
func pbString(m map[int][]pbcodec.Field, num int) string {
	if fs := m[num]; len(fs) > 0 {
		return string(fs[len(fs)-1].Bytes)
	}
	return ""
}

// pbInt returns the last value of varint field num as an int64, and
// whether it was present.
func pbInt(m map[int][]pbcodec.Field, num int) (int64, bool) {
	if fs := m[num]; len(fs) > 0 {
		return int64(fs[len(fs)-1].Varint), true
	}
	return 0, false
}

// pbError checks that r is a protobuf Error with status and code.
func pbError(t *testing.T, r resp, status int, code string) {
	t.Helper()
	if r.status != status {
		t.Fatalf("status %d, want %d; body % x", r.status, status, r.body)
	}
	if ct := r.header.Get("Content-Type"); ct != ctypeProto {
		t.Fatalf("error Content-Type %q, want protobuf", ct)
	}
	if got := pbString(pbFields(t, r.body), 1); got != code {
		t.Fatalf("error code %q, want %q", got, code)
	}
}

// Headers of a protobuf client.
var (
	sendProto = []string{"Content-Type", ctypeProto, "Accept", ctypeProto}
	takeProto = []string{"Accept", ctypeProto}
)

func TestProtobufKV(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.MaxValue = 100 })
	r := h.do("PUT", "/v1/kv/greeting?ttl=60", aliceToken, string(pbcodec.AppendPayload(nil, []byte("hello"))), sendProto...)
	want(t, r, 200, "")
	if ct := r.header.Get("Content-Type"); ct != ctypeProto {
		t.Errorf("Content-Type %q", ct)
	}
	if !bytes.Equal(r.body, []byte{0x08, 0x01}) {
		t.Errorf("PutResponse % x", r.body)
	}
	if v, _ := h.fake.Get("app:alice:greeting"); v != "hello" {
		t.Fatalf("stored %q", v)
	}
	// Unknown fields of the Payload are skipped.
	body := append(pbcodec.AppendPayload(nil, []byte("\xff\x00")), 0x78, 0x01)
	want(t, h.do("PUT", "/v1/kv/bin", aliceToken, string(body), sendProto...), 200, "")
	if v, _ := h.fake.Get("app:alice:bin"); v != "\xff\x00" {
		t.Errorf("binary value stored as %q", v)
	}
	r = h.do("GET", "/v1/kv/greeting", aliceToken, "", takeProto...)
	want(t, r, 200, "")
	m := pbFields(t, r.body)
	if pbString(m, 1) != "greeting" || pbString(m, 2) != "hello" {
		t.Errorf("Value = %v", m)
	}
	if f, _ := pbInt(m, 3); f != 1 {
		t.Errorf("found = %d", f)
	}
	if m := pbFields(t, h.do("GET", "/v1/kv/bin", aliceToken, "", takeProto...).body); pbString(m, 2) != "\xff\x00" {
		t.Errorf("binary Value = %v", m)
	}
	if r := h.do("GET", "/v1/kv/bin", aliceToken, "", "Accept", "application/octet-stream"); string(r.body) != "\xff\x00" {
		t.Errorf("raw GET = %q", r.body)
	}
	r = h.do("POST", "/v1/kv/n/incr?by=-3", aliceToken, "", takeProto...)
	if n, _ := pbInt(pbFields(t, r.body), 1); n != -3 {
		t.Errorf("IncrResponse % x", r.body)
	}
	r = h.do("DELETE", "/v1/kv/greeting", aliceToken, "", takeProto...)
	if !bytes.Equal(r.body, []byte{0x08, 0x01}) {
		t.Errorf("DeleteResponse % x", r.body)
	}
	r = h.do("DELETE", "/v1/kv/greeting", aliceToken, "", takeProto...)
	if r.status != 200 || len(r.body) != 0 {
		t.Errorf("DeleteResponse of nothing: %d % x, want 200 and the empty message", r.status, r.body)
	}
	r = h.do("POST", "/v1/publish/room", aliceToken, string(pbcodec.AppendPayload(nil, []byte("hi"))), sendProto...)
	if r.status != 200 || r.header.Get("Content-Type") != ctypeProto {
		t.Errorf("publish: %d %v", r.status, r.header)
	}
	// A protobuf request with a JSON answer, and the reverse.
	r = h.do("PUT", "/v1/kv/mixed", aliceToken, string(pbcodec.AppendPayload(nil, []byte("m"))), "Content-Type", ctypeProto)
	if r.json(t)["stored"] != true {
		t.Errorf("JSON answer to a protobuf PUT: %s", r.body)
	}
	pbError(t, h.do("PUT", "/v1/kv/k", aliceToken, "\x0a\x05ab", sendProto...), 400, "bad_request")
	pbError(t, h.do("PUT", "/v1/kv/k", aliceToken, string(pbcodec.AppendPayload(nil, bytes.Repeat([]byte("x"), 101))), sendProto...), 413, "too_large")
	assertConfined(t, h)
}

func TestProtobufErrors(t *testing.T) {
	h := newHarness(t, nil)
	r := h.do("GET", "/v1/kv/missing", aliceToken, "", takeProto...)
	pbError(t, r, 404, "not_found")
	if msg := pbString(pbFields(t, r.body), 2); msg != "no such key" {
		t.Errorf("message %q", msg)
	}
	r = h.do("GET", "/v1/kv/k", "", "", takeProto...)
	pbError(t, r, 401, "unauthorized")
	if r.header.Get("WWW-Authenticate") == "" {
		t.Error("401 without a challenge")
	}
	pbError(t, h.do("GET", "/v2/kv/k", aliceToken, "", takeProto...), 404, "not_found")
	pbError(t, h.do("PATCH", "/v1/kv/k", aliceToken, "", takeProto...), 405, "method_not_allowed")
	pbError(t, h.do("PUT", "/v1/kv/k", readerToken, "v", takeProto...), 403, "forbidden")
	pbError(t, h.do("GET", "/v1/kv/a%00b", aliceToken, "", takeProto...), 400, "bad_request")
	for range 2 {
		h.do("GET", "/v1/kv/k", slowToken, "")
	}
	pbError(t, h.do("GET", "/v1/kv/k", slowToken, "", takeProto...), 429, "rate_limited")
	// Without Accept, errors stay JSON.
	want(t, h.do("GET", "/v1/kv/missing", aliceToken, ""), 404, "not_found")
	// /healthz and /v1/tickets answer JSON whatever Accept says.
	if r := h.do("GET", "/healthz", "", "", takeProto...); r.json(t)["status"] != "ok" {
		t.Errorf("healthz = %s", r.body)
	}
}

func TestProtobufMGet(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.MaxMGet = 3 })
	h.fake.Set("app:alice:a", "1")
	h.fake.Set("app:alice:b", "\xfe")
	r := h.do("POST", "/v1/mget", aliceToken, string(pbcodec.AppendMGetRequest(nil, []string{"a", "missing", "b"})), sendProto...)
	want(t, r, 200, "")
	vals := pbFields(t, r.body)[1]
	if len(vals) != 3 {
		t.Fatalf("%d values: % x", len(vals), r.body)
	}
	for i, w := range []struct {
		key, value string
		found      bool
	}{{"a", "1", true}, {"missing", "", false}, {"b", "\xfe", true}} {
		m := pbFields(t, vals[i].Bytes)
		f, _ := pbInt(m, 3)
		if pbString(m, 1) != w.key || pbString(m, 2) != w.value || (f == 1) != w.found {
			t.Errorf("value %d = %v, want %+v", i, m, w)
		}
	}
	// A JSON request with a protobuf answer, and the reverse.
	r = h.do("POST", "/v1/mget", aliceToken, `{"keys":["a"]}`, "Content-Type", "application/json", "Accept", ctypeProto)
	if vals := pbFields(t, r.body)[1]; len(vals) != 1 {
		t.Errorf("protobuf answer to JSON mget: % x", r.body)
	}
	r = h.do("POST", "/v1/mget", aliceToken, string(pbcodec.AppendMGetRequest(nil, []string{"a"})), "Content-Type", ctypeProto)
	if !strings.Contains(string(r.body), `"value":"1"`) {
		t.Errorf("JSON answer to protobuf mget: %s", r.body)
	}
	pbError(t, h.do("POST", "/v1/mget", aliceToken, string(pbcodec.AppendMGetRequest(nil, []string{"a", "b", "c", "d"})), sendProto...), 400, "bad_request")
	pbError(t, h.do("POST", "/v1/mget", aliceToken, "", sendProto...), 400, "bad_request")
	pbError(t, h.do("POST", "/v1/mget", aliceToken, "\x08\x01", sendProto...), 400, "bad_request")
	pbError(t, h.do("POST", "/v1/mget", aliceToken, string(pbcodec.AppendMGetRequest(nil, []string{"../b"})), sendProto...), 400, "bad_request")
	pbError(t, h.do("POST", "/v1/mget", aliceToken, "x", "Content-Type", "text/plain", "Accept", ctypeProto), 415, "unsupported_media_type")
	assertConfined(t, h)
}

// protoBatch encodes ops as a BatchRequest.
func protoBatch(ops ...pbcodec.Op) string {
	var b []byte
	for i := range ops {
		b = pbcodec.AppendOp(b, &ops[i])
	}
	return string(b)
}

func TestProtobufBatch(t *testing.T) {
	h := newHarness(t, nil)
	body := protoBatch(
		pbcodec.Op{Kind: pbcodec.OpPut, Key: "k", Value: []byte("v"), HasTTL: true, TTL: 60},
		pbcodec.Op{Kind: pbcodec.OpGet, Key: "k"},
		pbcodec.Op{Kind: pbcodec.OpGet, Key: "missing"},
		pbcodec.Op{Kind: pbcodec.OpDelete, Key: "missing"},
		pbcodec.Op{Kind: pbcodec.OpIncr, Key: "n", By: -2},
		pbcodec.Op{Kind: pbcodec.OpMGet, Keys: []string{"k", "missing"}},
		pbcodec.Op{Kind: pbcodec.OpPublish, Key: "room", Value: []byte("hi")},
		pbcodec.Op{Kind: pbcodec.OpPut, Key: "", Value: []byte("x")},
	) + "\x78\x01" // an unknown field of BatchRequest
	r := h.do("POST", "/v1/batch", aliceToken, body, sendProto...)
	want(t, r, 200, "")
	if ct := r.header.Get("Content-Type"); ct != ctypeProto {
		t.Fatalf("Content-Type %q", ct)
	}
	results := pbFields(t, r.body)[1]
	if len(results) != 8 {
		t.Fatalf("%d results", len(results))
	}
	res := make([]map[int][]pbcodec.Field, len(results))
	for i, f := range results {
		res[i] = pbFields(t, f.Bytes)
		status, _ := pbInt(res[i], 1)
		if want := []int64{200, 200, 404, 200, 200, 200, 200, 400}[i]; status != want {
			t.Errorf("result %d: status %d, want %d", i, status, want)
		}
	}
	if v, _ := pbInt(res[0], 4); v != 1 {
		t.Errorf("stored = %v", res[0])
	}
	if v := pbFields(t, res[1][3][0].Bytes); pbString(v, 1) != "k" || pbString(v, 2) != "v" {
		t.Errorf("get = %v", v)
	}
	if e := pbFields(t, res[2][2][0].Bytes); pbString(e, 1) != "not_found" {
		t.Errorf("get missing = %v", e)
	}
	if n, ok := pbInt(res[3], 5); !ok || n != 0 {
		t.Errorf("deleted = %d (present %v); a oneof member holding 0 must be sent", n, ok)
	}
	if n, _ := pbInt(res[4], 6); n != -2 {
		t.Errorf("counter = %d", n)
	}
	if vals := pbFields(t, res[5][7][0].Bytes)[1]; len(vals) != 2 {
		t.Errorf("mget = %v", res[5])
	}
	if _, ok := pbInt(res[6], 8); !ok {
		t.Errorf("receivers missing: %v", res[6])
	}
	if e := pbFields(t, res[7][2][0].Bytes); pbString(e, 1) != "bad_request" {
		t.Errorf("bad key = %v", e)
	}
	sets := setArgs(h)
	if !slices.Equal(sets[0], []string{"SET", "app:alice:k", "v", "EX", "60"}) {
		t.Errorf("SET = %v", sets[0])
	}
	// A protobuf batch with a JSON answer.
	r = h.do("POST", "/v1/batch", aliceToken, protoBatch(pbcodec.Op{Kind: pbcodec.OpGet, Key: "k"}), "Content-Type", ctypeProto)
	if !strings.Contains(string(r.body), `"results":[{"status":200,"key":"k","value":"v"`) {
		t.Errorf("JSON answer to a protobuf batch: %s", r.body)
	}
	// An op with no known member, a malformed body and an empty batch are
	// refused whole.
	pbError(t, h.do("POST", "/v1/batch", aliceToken, "\x0a\x02\x78\x01", sendProto...), 400, "bad_request")
	pbError(t, h.do("POST", "/v1/batch", aliceToken, "\x0a\x09", sendProto...), 400, "bad_request")
	pbError(t, h.do("POST", "/v1/batch", aliceToken, "", sendProto...), 400, "bad_request")
	assertConfined(t, h)
}

func TestProtobufBatchCap(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.MaxBatch = 2 })
	get := pbcodec.Op{Kind: pbcodec.OpGet, Key: "k"}
	pbError(t, h.do("POST", "/v1/batch", aliceToken, protoBatch(get, get, get), sendProto...), 400, "bad_request")
	want(t, h.do("POST", "/v1/batch", aliceToken, protoBatch(get, get), sendProto...), 200, "")
}

// An event stream stays text/event-stream when the client accepts
// protobuf.
func TestSubscribeStaysEventStream(t *testing.T) {
	h := newHarness(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, h.srv.URL+"/v1/subscribe/room", nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	req.Header.Set("Accept", ctypeProto+", text/event-stream")
	req.Header.Set("Accept-Encoding", "gzip")
	res, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" || res.Header.Get("Content-Encoding") != "" {
		t.Fatalf("subscribe: %d %v", res.StatusCode, res.Header)
	}
	s := &stream{res: res, br: bufio.NewReader(res.Body)}
	if ev := s.next(t); ev.event != "subscribed" {
		t.Errorf("first event %+v", ev)
	}
}
