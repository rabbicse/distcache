// Tests of POST /v1/batch against the fake upstream: each op answered as
// its own route would answer it (compared request by request), the same
// token checks, prefixes, limits and rate-limit accounting, malformed
// batches, cluster routing in request order, and the JSON writer.

package api

import (
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/fakeresp"
	"github.com/rabbicse/distcache/gateway/internal/upstream"
)

// batchOf encodes ops as a JSON batch body.
func batchOf(t *testing.T, ops ...map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"ops": ops})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// postBatch sends a JSON batch and returns the response and its results.
func (h *harness) postBatch(token string, ops ...map[string]any) (resp, []map[string]any) {
	h.t.Helper()
	r := h.do("POST", "/v1/batch", token, batchOf(h.t, ops...), "Content-Type", "application/json")
	if r.status != 200 {
		return r, nil
	}
	var body struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(r.body, &body); err != nil {
		h.t.Fatalf("batch body %q: %v", r.body, err)
	}
	if len(body.Results) != len(ops) {
		h.t.Fatalf("%d results for %d ops: %s", len(body.Results), len(ops), r.body)
	}
	return r, body.Results
}

// resultCode returns error.code of a batch result, or "".
func resultCode(res map[string]any) string {
	e, _ := res["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

// wantResult checks the status and error code of one batch result.
func wantResult(t *testing.T, i int, res map[string]any, status int, code string) {
	t.Helper()
	if got := res["status"]; got != float64(status) {
		t.Errorf("result %d: status %v, want %d: %v", i, got, status, res)
	}
	if got := resultCode(res); got != code {
		t.Errorf("result %d: code %q, want %q: %v", i, got, code, res)
	}
}

// singleRequest is the request of the route that op stands for.
func singleRequest(op map[string]any) (method, path, body string, hdr []string) {
	str := func(k string) string { s, _ := op[k].(string); return s }
	q := url.Values{}
	for _, k := range []string{"ttl", "by"} {
		if v, ok := op[k]; ok {
			q.Set(k, fmt.Sprint(v))
		}
	}
	for _, k := range []string{"nx", "xx"} {
		if v, _ := op[k].(bool); v {
			q.Set(k, "")
		}
	}
	query := ""
	if len(q) > 0 {
		query = "?" + q.Encode()
	}
	jsonBody := func(field string) string {
		m := map[string]any{field: op[field]}
		if e, ok := op["encoding"]; ok {
			m["encoding"] = e
		}
		b, _ := json.Marshal(m)
		return string(b)
	}
	ct := []string{"Content-Type", "application/json"}
	switch str("op") {
	case "get":
		return "GET", "/v1/kv/" + url.PathEscape(str("key")) + query, "", nil
	case "put":
		return "PUT", "/v1/kv/" + url.PathEscape(str("key")) + query, jsonBody("value"), ct
	case "delete":
		return "DELETE", "/v1/kv/" + url.PathEscape(str("key")) + query, "", nil
	case "incr":
		return "POST", "/v1/kv/" + url.PathEscape(str("key")) + "/incr" + query, "", nil
	case "mget":
		b, _ := json.Marshal(map[string]any{"keys": op["keys"]})
		return "POST", "/v1/mget", string(b), ct
	case "publish":
		return "POST", "/v1/publish/" + url.PathEscape(str("channel")), jsonBody("message"), ct
	}
	panic("unknown op " + str("op"))
}

// seed gives a fake the same starting data in every comparison.
func seed(f *fakeresp.Server) {
	f.Set("app:alice:a", "1")
	f.Set("app:alice:text", "abc")
	f.Set("app:alice:bin", "\xff\x00")
	f.Set("app:alice:html", "<b>&</b> ")
}

// Every op of a batch gets the answer its own route gives: the same status
// and body, or the same status and error code, and the same effect.
func TestBatchMatchesSingleRoutes(t *testing.T) {
	limits := func(c *Config) { c.MaxValue = 50; c.MaxTTL = 3600; c.MaxMGet = 4 }
	ops := []map[string]any{
		{"op": "put", "key": "k", "value": "v1", "ttl": 60},
		{"op": "get", "key": "k"},
		{"op": "get", "key": "missing"},
		{"op": "get", "key": "bin"},
		{"op": "get", "key": "html"},
		{"op": "incr", "key": "n", "by": 5},
		{"op": "incr", "key": "n"},
		{"op": "incr", "key": "n", "by": -10},
		{"op": "incr", "key": "text"},
		{"op": "put", "key": "k", "value": "v2", "nx": true},
		{"op": "put", "key": "new", "value": "x", "xx": true},
		{"op": "put", "key": "b64", "value": "aGk=", "encoding": "base64"},
		{"op": "put", "key": "k", "value": "x", "ttl": 0},
		{"op": "put", "key": "k", "value": "x", "ttl": 3601},
		{"op": "put", "key": "k", "value": "x", "nx": true, "xx": true},
		{"op": "put", "key": "k", "value": "!!", "encoding": "base64"},
		{"op": "put", "key": "k", "value": "x", "encoding": "hex"},
		{"op": "put", "key": "big", "value": strings.Repeat("x", 51)},
		{"op": "put", "key": "", "value": "x"},
		{"op": "put", "key": "../x", "value": "x"},
		{"op": "get", "key": strings.Repeat("k", 513)},
		{"op": "mget", "keys": []string{"a", "k", "missing", "bin"}},
		{"op": "mget", "keys": []string{"a", "b", "c", "d", "e"}},
		{"op": "mget", "keys": []string{"a", "a\x00"}},
		{"op": "delete", "key": "k"},
		{"op": "delete", "key": "k"},
		{"op": "publish", "channel": "room", "message": "hi"},
		{"op": "publish", "channel": "room", "message": strings.Repeat("m", 51)},
		{"op": "publish", "channel": "a/..", "message": "x"},
	}
	hb := newHarness(t, limits)
	seed(hb.fake)
	r, results := hb.postBatch(aliceToken, ops...)
	want(t, r, 200, "")
	hs := newHarness(t, limits)
	seed(hs.fake)
	for i, op := range ops {
		method, path, body, hdr := singleRequest(op)
		single := hs.do(method, path, aliceToken, body, hdr...)
		res := results[i]
		if res["status"] != float64(single.status) {
			t.Errorf("op %d %v: batch status %v, route %d %s", i, op, res["status"], single.status, single.body)
			continue
		}
		if single.status != 200 {
			if got, want := resultCode(res), single.code(t); got != want {
				t.Errorf("op %d %v: batch code %q, route %q", i, op, got, want)
			}
			continue
		}
		delete(res, "status")
		if m := single.json(t); !reflect.DeepEqual(res, m) {
			t.Errorf("op %d %v: batch %v, route %v", i, op, res, m)
		}
	}
	keys := hb.fake.Keys()
	slices.Sort(keys)
	singleKeys := hs.fake.Keys()
	slices.Sort(singleKeys)
	if !slices.Equal(keys, singleKeys) {
		t.Errorf("keys after the batch %v, after single requests %v", keys, singleKeys)
	}
	for _, k := range keys {
		a, _ := hb.fake.Get(k)
		b, _ := hs.fake.Get(k)
		if a != b {
			t.Errorf("%s = %q after the batch, %q after single requests", k, a, b)
		}
	}
	sets := setArgs(hb)
	if !slices.Equal(sets[0], []string{"SET", "app:alice:k", "v1", "EX", "60"}) {
		t.Errorf("first SET = %v", sets[0])
	}
	assertConfined(t, hb)
}

// The ops run in request order on one connection (a single node), so each
// op sees the effects of the ones before it.
func TestBatchRunsInOrder(t *testing.T) {
	h := newHarness(t, nil)
	_, res := h.postBatch(aliceToken,
		map[string]any{"op": "put", "key": "k", "value": "1"},
		map[string]any{"op": "incr", "key": "k", "by": 2},
		map[string]any{"op": "get", "key": "k"},
		map[string]any{"op": "delete", "key": "k"},
		map[string]any{"op": "get", "key": "k"},
	)
	if res[1]["value"] != 3.0 || res[2]["value"] != "3" || res[3]["deleted"] != 1.0 {
		t.Errorf("results = %v", res)
	}
	wantResult(t, 4, res[4], 404, "not_found")
	var cmds []string
	for _, c := range h.fake.Log() {
		if c[0] != "CLUSTER" {
			cmds = append(cmds, c[0])
		}
	}
	if !slices.Equal(cmds, []string{"SET", "INCRBY", "GET", "DEL", "GET"}) {
		t.Errorf("upstream commands %v", cmds)
	}
}

// A token gets in a batch exactly the operations it gets one by one.
func TestBatchSameTokenChecks(t *testing.T) {
	h := newHarness(t, nil)
	h.fake.Set("app:bob:a", "bob's")
	all := []map[string]any{
		{"op": "get", "key": "a"},
		{"op": "mget", "keys": []string{"a"}},
		{"op": "put", "key": "a", "value": "x"},
		{"op": "delete", "key": "a"},
		{"op": "incr", "key": "a"},
		{"op": "publish", "channel": "room", "message": "x"},
	}
	r, res := h.postBatch(readerToken, all...)
	want(t, r, 200, "")
	wantResult(t, 0, res[0], 200, "")
	wantResult(t, 1, res[1], 200, "")
	for i := 2; i < 6; i++ {
		wantResult(t, i, res[i], 403, "forbidden")
	}
	_, res = h.postBatch(publisherToken, all...)
	for i := range 5 {
		wantResult(t, i, res[i], 403, "forbidden")
	}
	wantResult(t, 5, res[5], 200, "")
	if n := h.fake.Count("SET") + h.fake.Count("DEL") + h.fake.Count("INCRBY"); n != 0 {
		t.Errorf("%d writes reached the upstream for denied ops", n)
	}
	if v, _ := h.fake.Get("app:bob:a"); v != "bob's" {
		t.Error("bob's key changed")
	}
	want(t, h.do("POST", "/v1/batch", "", batchOf(t, all[0]), "Content-Type", "application/json"), 401, "unauthorized")
	want(t, h.do("POST", "/v1/batch", "nope", batchOf(t, all[0]), "Content-Type", "application/json"), 401, "unauthorized")
}

// Each op takes one token from the bucket, as its own request would: with a
// burst of 2, the first two ops of four run and the others are refused.
func TestBatchRateLimitPerOp(t *testing.T) {
	h := newHarness(t, nil)
	get := map[string]any{"op": "get", "key": "k"}
	r, res := h.postBatch(slowToken, get, get, get, get)
	want(t, r, 200, "")
	wantResult(t, 0, res[0], 404, "not_found")
	wantResult(t, 1, res[1], 404, "not_found")
	wantResult(t, 2, res[2], 429, "rate_limited")
	wantResult(t, 3, res[3], 429, "rate_limited")
	if ra := r.header.Get("Retry-After"); ra != "1" {
		t.Errorf("Retry-After = %q, want 1", ra)
	}
	if n := h.fake.Count("GET"); n != 2 {
		t.Errorf("%d GETs reached the upstream, want 2", n)
	}
	// The bucket is as empty as after four single requests.
	want(t, h.do("GET", "/v1/kv/k", slowToken, ""), 429, "rate_limited")
	want(t, h.do("POST", "/v1/batch", slowToken, batchOf(t, get), "Content-Type", "application/json"), 429, "rate_limited")
	h.advance(time.Second)
	_, res = h.postBatch(slowToken, get, get)
	wantResult(t, 0, res[0], 404, "not_found")
	wantResult(t, 1, res[1], 429, "rate_limited")
}

// A batch that cannot be read is refused whole, and nothing runs.
func TestBatchMalformed(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.MaxBatch = 3; c.MaxBody = 4096 })
	get := `{"op":"get","key":"a"}`
	for _, body := range []string{
		`not json`,
		`{}`,
		`{"ops":[]}`,
		`{"ops":null}`,
		`{"ops":[` + get + `,` + get + `,` + get + `,` + get + `]}`,
		`{"ops":[{"op":"flush","key":"a"}]}`,
		`{"ops":[{"key":"a"}]}`,
		`{"ops":[{"op":"GET","key":"a"}]}`,
		`{"ops":[{"op":"get","key":"a","extra":1}]}`,
		`{"ops":[` + get + `],"more":true}`,
		`{"ops":[` + get + `]} {"ops":[]}`,
		`{"ops":[{"op":"put","key":"a","value":"x","ttl":"60"}]}`,
		`{"ops":[{"op":"incr","key":"a","by":99999999999999999999}]}`,
		`{"ops":[{"op":"mget","keys":"a"}]}`,
		`{"ops":[` + get + `,{"op":"nope"}]}`,
	} {
		want(t, h.do("POST", "/v1/batch", aliceToken, body, "Content-Type", "application/json"), 400, "bad_request")
	}
	want(t, h.do("POST", "/v1/batch", aliceToken, `{"ops":[`+get+`]}`), 415, "unsupported_media_type")
	want(t, h.do("POST", "/v1/batch?x=1", aliceToken, `{"ops":[`+get+`]}`, "Content-Type", "application/json"), 400, "bad_request")
	want(t, h.do("POST", "/v1/batch", aliceToken, `{"ops":[{"op":"put","key":"a","value":"`+strings.Repeat("x", 5000)+`"}]}`, "Content-Type", "application/json"), 413, "too_large")
	r := h.do("GET", "/v1/batch", aliceToken, "")
	want(t, r, 405, "method_not_allowed")
	if r.header.Get("Allow") != "POST" {
		t.Errorf("Allow = %q", r.header.Get("Allow"))
	}
	for _, c := range h.fake.Log() {
		if c[0] != "CLUSTER" {
			t.Errorf("a refused batch reached the upstream: %v", c)
		}
	}
}

// Problems of one op refuse only that op; fields that do not apply to an op
// are refused as a route refuses an unknown query parameter.
func TestBatchPerOpErrors(t *testing.T) {
	h := newHarness(t, nil)
	h.fake.SetIntercept(func(_ *fakeresp.Conn, args []string) []byte {
		if len(args) > 1 && args[1] == "app:alice:list" {
			return fakeresp.Err("WRONGTYPE Operation against a key holding the wrong kind of value")
		}
		if len(args) > 1 && args[1] == "app:alice:denied" {
			return fakeresp.Err("NOPERM User app has no permissions")
		}
		return nil
	})
	r, res := h.postBatch(aliceToken,
		map[string]any{"op": "get", "key": "a", "ttl": 5},
		map[string]any{"op": "put", "key": "a"},
		map[string]any{"op": "mget", "keys": []string{}},
		map[string]any{"op": "get", "key": "list"},
		map[string]any{"op": "get", "key": "denied"},
		map[string]any{"op": "publish", "channel": "room", "message": "x", "key": "k"},
		map[string]any{"op": "put", "key": "ok", "value": "fine"},
	)
	want(t, r, 200, "")
	wantResult(t, 0, res[0], 400, "bad_request")
	if msg := res[0]["error"].(map[string]any)["message"]; msg != `field "ttl" does not apply to get` {
		t.Errorf("message %q", msg)
	}
	wantResult(t, 1, res[1], 400, "bad_request")
	wantResult(t, 2, res[2], 400, "bad_request")
	wantResult(t, 3, res[3], 409, "wrong_type")
	wantResult(t, 4, res[4], 403, "forbidden")
	wantResult(t, 5, res[5], 400, "bad_request")
	wantResult(t, 6, res[6], 200, "")
	if v, _ := h.fake.Get("app:alice:ok"); v != "fine" {
		t.Error("the good op of a batch with bad ones did not run")
	}
	if strings.Contains(string(r.body), "permissions") {
		t.Error("upstream error text leaked to the client")
	}
	if logs := h.logs.String(); !strings.Contains(logs, "failed_ops=2") {
		t.Errorf("one log line with the count of failed ops expected:\n%s", logs)
	}
}

// Keys and channels of a batch get the token's prefixes like those of the
// routes, and escape attempts are refused.
func TestBatchPrefixCannotBeEscaped(t *testing.T) {
	h := newHarness(t, nil)
	h.fake.Set("app:bob:secret", "bob's secret")
	var ops []map[string]any
	for _, k := range []string{"../bob:secret", "a/../../secret", "app:bob:secret", "*", "a\x00b", "a\r\nFLUSHALL", ".", ""} {
		ops = append(ops,
			map[string]any{"op": "get", "key": k},
			map[string]any{"op": "put", "key": k, "value": "overwritten"},
			map[string]any{"op": "delete", "key": k},
			map[string]any{"op": "incr", "key": k},
			map[string]any{"op": "mget", "keys": []string{k}},
			map[string]any{"op": "publish", "channel": k, "message": "x"},
		)
	}
	for len(ops) > 0 {
		n := min(len(ops), 100)
		h.postBatch(aliceToken, ops[:n]...)
		ops = ops[n:]
	}
	if v, _ := h.fake.Get("app:bob:secret"); v != "bob's secret" {
		t.Error("bob's key changed")
	}
	assertConfined(t, h)
}

// On a cluster the ops are grouped by node, an mget is split by slot, a
// MOVED is followed, and the results stay in request order.
func TestBatchCluster(t *testing.T) {
	h, a, b := newClusterHarness(t, nil)
	var low, high []string // client keys whose prefixed key is on a, on b
	for i := 0; len(low) < 3 || len(high) < 3; i++ {
		k := "k" + strconv.Itoa(i)
		if upstream.Slot([]byte("app:alice:"+k)) < 8192 {
			low = append(low, k)
		} else {
			high = append(high, k)
		}
	}
	moved := high[2]
	b.SetIntercept(func(_ *fakeresp.Conn, args []string) []byte {
		if len(args) > 1 && args[0] == "GET" && args[1] == "app:alice:"+moved {
			return fakeresp.Err("MOVED " + strconv.Itoa(upstream.Slot([]byte(args[1]))) + " " + a.Addr())
		}
		return nil
	})
	a.Set("app:alice:"+moved, "moved here")
	var ops []map[string]any
	for _, k := range []string{low[0], high[0], low[1], high[1]} {
		ops = append(ops, map[string]any{"op": "put", "key": k, "value": "v-" + k})
	}
	ops = append(ops,
		map[string]any{"op": "get", "key": high[0]},
		map[string]any{"op": "get", "key": low[0]},
		map[string]any{"op": "mget", "keys": []string{high[1], low[1], "missing", low[0], high[0]}},
		map[string]any{"op": "get", "key": moved},
		map[string]any{"op": "incr", "key": low[2]},
	)
	r, res := h.postBatch(aliceToken, ops...)
	want(t, r, 200, "")
	for i := range 4 {
		wantResult(t, i, res[i], 200, "")
	}
	if res[4]["value"] != "v-"+high[0] || res[5]["value"] != "v-"+low[0] || res[7]["value"] != "moved here" || res[8]["value"] != 1.0 {
		t.Errorf("results = %v", res)
	}
	vals, _ := res[6]["values"].([]any)
	wantVals := []any{"v-" + high[1], "v-" + low[1], nil, "v-" + low[0], "v-" + high[0]}
	for i, v := range vals {
		got := any(nil)
		if m, ok := v.(map[string]any); ok {
			got = m["value"]
		}
		if got != wantVals[i] {
			t.Errorf("mget value %d = %v, want %v", i, got, wantVals[i])
		}
	}
	for _, f := range []*fakeresp.Server{a, b} {
		for _, c := range f.Log() {
			if c[0] != "MGET" {
				continue
			}
			s := upstream.Slot([]byte(c[1]))
			for _, k := range c[2:] {
				if upstream.Slot([]byte(k)) != s {
					t.Errorf("cross-slot MGET sent: %v", c)
				}
			}
		}
	}
	for _, k := range low[:2] {
		if v, _ := a.Get("app:alice:" + k); v != "v-"+k {
			t.Errorf("%s on a = %q", k, v)
		}
	}
	for _, k := range high[:2] {
		if v, _ := b.Get("app:alice:" + k); v != "v-"+k {
			t.Errorf("%s on b = %q", k, v)
		}
	}
}

// When the upstream is down every op fails with the code its route would
// use, the batch itself still answers 200, and one line is logged.
func TestBatchUpstreamDown(t *testing.T) {
	h := newHarness(t, nil)
	h.fake.Close()
	r, res := h.postBatch(aliceToken,
		map[string]any{"op": "get", "key": "a"},
		map[string]any{"op": "put", "key": "a", "value": "x"},
	)
	want(t, r, 200, "")
	wantResult(t, 0, res[0], 502, "upstream_unavailable")
	wantResult(t, 1, res[1], 502, "upstream_unavailable")
	if n := strings.Count(h.logs.String(), "upstream error"); n != 1 {
		t.Errorf("%d upstream error lines, want 1:\n%s", n, h.logs.String())
	}
}

// appendJSONString writes what encoding/json writes.
func TestAppendJSONStringMatchesEncodingJSON(t *testing.T) {
	for _, s := range []string{
		"", "plain", `quote " and \ backslash`, "<script>&amp;</script>", "\x00\x01\x1f\x7f",
		"\b\f\n\r\t", "line sep ", "ünïcödé ✓ 🎉", "bad \xff utf8 \xc3", "\xe2\x80", "end\xe2\x80\xa8",
	} {
		want, _ := json.Marshal(s)
		if got := appendJSONString(nil, s); string(got) != string(want) {
			t.Errorf("appendJSONString(%q) = %s, want %s", s, got, want)
		}
		if got := appendJSONString(nil, []byte(s)); string(got) != string(want) {
			t.Errorf("appendJSONString([]byte %q) = %s, want %s", s, got, want)
		}
	}
	for _, v := range []string{"text", "\xff\x00", "<&>"} {
		want, _ := json.Marshal(encodeValue("k<", []byte(v)))
		got := append(appendValueJSON([]byte{'{'}, "k<", []byte(v)), '}')
		if string(got) != string(want) {
			t.Errorf("appendValueJSON(%q) = %s, want %s", v, got, want)
		}
	}
}
