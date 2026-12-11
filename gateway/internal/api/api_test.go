// Tests of the API against the fake upstream: the key endpoints, prefix
// enforcement (including attempts to escape the prefix), authentication,
// rate limiting, limits, CORS, Server-Sent Events, tickets, error mapping
// and what reaches the log.

package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/fakeresp"
)

func want(t *testing.T, r resp, status int, code string) {
	t.Helper()
	if r.status != status {
		t.Fatalf("status %d, want %d; body %s", r.status, status, r.body)
	}
	if code != "" {
		if got := r.code(t); got != code {
			t.Fatalf("error code %q, want %q; body %s", got, code, r.body)
		}
	}
}

func TestKVRoundTripOverHTTP2(t *testing.T) {
	h := newHarness(t, nil)
	r := h.do("PUT", "/v1/kv/greeting", aliceToken, "hello")
	want(t, r, 200, "")
	if r.proto != "HTTP/2.0" {
		t.Errorf("protocol %s, want HTTP/2.0", r.proto)
	}
	if v, _ := h.fake.Get("app:alice:greeting"); v != "hello" {
		t.Fatalf("stored %q under app:alice:greeting", v)
	}
	r = h.do("GET", "/v1/kv/greeting", aliceToken, "")
	want(t, r, 200, "")
	m := r.json(t)
	if m["key"] != "greeting" || m["value"] != "hello" || m["encoding"] != "utf8" {
		t.Errorf("GET = %v", m)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q", ct)
	}
	if r.header.Get("Cache-Control") != "no-store" || r.header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("missing security headers: %v", r.header)
	}
	r = h.do("DELETE", "/v1/kv/greeting", aliceToken, "")
	want(t, r, 200, "")
	if r.json(t)["deleted"] != 1.0 {
		t.Errorf("DELETE = %s", r.body)
	}
	want(t, h.do("GET", "/v1/kv/greeting", aliceToken, ""), 404, "not_found")
	if r := h.do("DELETE", "/v1/kv/greeting", aliceToken, ""); r.json(t)["deleted"] != 0.0 {
		t.Errorf("second DELETE = %s", r.body)
	}
}

func TestValuesJSONAndBinary(t *testing.T) {
	h := newHarness(t, nil)
	want(t, h.do("PUT", "/v1/kv/j", aliceToken, `{"value":"aGk=","encoding":"base64"}`, "Content-Type", "application/json"), 200, "")
	if v, _ := h.fake.Get("app:alice:j"); v != "hi" {
		t.Errorf("base64 JSON stored %q", v)
	}
	want(t, h.do("PUT", "/v1/kv/t", aliceToken, `{"value":"plain ✓"}`, "Content-Type", "application/json; charset=utf-8"), 200, "")
	if v, _ := h.fake.Get("app:alice:t"); v != "plain ✓" {
		t.Errorf("text JSON stored %q", v)
	}
	want(t, h.do("PUT", "/v1/kv/bin", aliceToken, "\xff\x00\x01"), 200, "")
	m := h.do("GET", "/v1/kv/bin", aliceToken, "").json(t)
	if m["encoding"] != "base64" || m["value"] != base64.StdEncoding.EncodeToString([]byte("\xff\x00\x01")) {
		t.Errorf("binary GET = %v", m)
	}
	r := h.do("GET", "/v1/kv/bin", aliceToken, "", "Accept", "application/octet-stream")
	if r.status != 200 || string(r.body) != "\xff\x00\x01" || r.header.Get("Content-Type") != "application/octet-stream" {
		t.Errorf("raw GET = %d %q %v", r.status, r.body, r.header)
	}
	for _, body := range []string{`{"value":1}`, `{"value":"x","encoding":"hex"}`, `{"value":"!!","encoding":"base64"}`, `{"val":"x"}`, `{}`, `not json`, `{"value":"a"} {"value":"b"}`} {
		want(t, h.do("PUT", "/v1/kv/j", aliceToken, body, "Content-Type", "application/json"), 400, "bad_request")
	}
}

func setArgs(h *harness) [][]string {
	var out [][]string
	for _, c := range h.fake.Log() {
		if c[0] == "SET" {
			out = append(out, c)
		}
	}
	return out
}

func TestPutOptions(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.MaxTTL = 3600 })
	want(t, h.do("PUT", "/v1/kv/k?ttl=60", aliceToken, "v"), 200, "")
	sets := setArgs(h)
	if got := sets[len(sets)-1]; !slices.Equal(got, []string{"SET", "app:alice:k", "v", "EX", "60"}) {
		t.Errorf("SET with ttl = %v", got)
	}
	want(t, h.do("PUT", "/v1/kv/k?nx", aliceToken, "v2"), 412, "precondition_failed")
	want(t, h.do("PUT", "/v1/kv/new?xx=true", aliceToken, "v"), 412, "precondition_failed")
	want(t, h.do("PUT", "/v1/kv/new?nx=1&ttl=5", aliceToken, "v"), 200, "")
	sets = setArgs(h)
	if got := sets[len(sets)-1]; !slices.Equal(got, []string{"SET", "app:alice:new", "v", "EX", "5", "NX"}) {
		t.Errorf("SET nx ttl = %v", got)
	}
	for _, q := range []string{"?nx&xx", "?ttl=0", "?ttl=-3", "?ttl=abc", "?ttl=", "?ttl=3601", "?TTL=60", "?nx=maybe", "?ex=5"} {
		want(t, h.do("PUT", "/v1/kv/k"+q, aliceToken, "v"), 400, "bad_request")
	}
}

func TestIncr(t *testing.T) {
	h := newHarness(t, nil)
	r := h.do("POST", "/v1/kv/counter/incr", aliceToken, "")
	want(t, r, 200, "")
	if r.json(t)["value"] != 1.0 {
		t.Errorf("incr = %s", r.body)
	}
	if r := h.do("POST", "/v1/kv/counter/incr?by=-5", aliceToken, ""); r.json(t)["value"] != -4.0 {
		t.Errorf("incr by -5 = %s", r.body)
	}
	if v, _ := h.fake.Get("app:alice:counter"); v != "-4" {
		t.Errorf("stored counter %q", v)
	}
	h.fake.Set("app:alice:text", "abc")
	want(t, h.do("POST", "/v1/kv/text/incr", aliceToken, ""), 409, "not_integer")
	want(t, h.do("POST", "/v1/kv/counter/incr?by=x", aliceToken, ""), 400, "bad_request")
	want(t, h.do("POST", "/v1/kv/counter/incr?by=99999999999999999999", aliceToken, ""), 400, "bad_request")
	want(t, h.do("POST", "/v1/kv/counter", aliceToken, ""), 404, "not_found")
	want(t, h.do("POST", "/v1/kv/incr", aliceToken, ""), 404, "not_found")
}

func TestMGet(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.MaxMGet = 3 })
	h.fake.Set("app:alice:a", "1")
	h.fake.Set("app:alice:b", "\xfe")
	h.fake.Set("app:bob:a", "bob's")
	r := h.do("POST", "/v1/mget", aliceToken, `{"keys":["a","b","missing"]}`, "Content-Type", "application/json")
	want(t, r, 200, "")
	var body struct {
		Values []*valueJSON `json:"values"`
	}
	if err := json.Unmarshal(r.body, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Values) != 3 || body.Values[0].Value != "1" || body.Values[1].Encoding != "base64" || body.Values[2] != nil {
		t.Errorf("mget = %s", r.body)
	}
	want(t, h.do("POST", "/v1/mget", aliceToken, `{"keys":["a","b","c","d"]}`, "Content-Type", "application/json"), 400, "bad_request")
	want(t, h.do("POST", "/v1/mget", aliceToken, `{"keys":[]}`, "Content-Type", "application/json"), 400, "bad_request")
	want(t, h.do("POST", "/v1/mget", aliceToken, `{"keys":["a"],"prefix":""}`, "Content-Type", "application/json"), 400, "bad_request")
	want(t, h.do("POST", "/v1/mget", aliceToken, `{"keys":["a"]}`), 415, "unsupported_media_type")
	want(t, h.do("GET", "/v1/mget", aliceToken, ""), 405, "method_not_allowed")
}

// Every command the fake received must name only keys and channels under
// alice's prefixes.
func assertConfined(t *testing.T, h *harness) {
	t.Helper()
	for _, c := range h.fake.Log() {
		var names []string
		switch c[0] {
		case "GET", "SET", "DEL", "INCRBY":
			names = c[1:2]
		case "MGET":
			names = c[1:]
		case "PUBLISH", "SUBSCRIBE":
			names = c[1:2]
			for _, n := range names {
				if !strings.HasPrefix(n, "chat:alice:") {
					t.Errorf("channel outside the prefix reached the upstream: %q", c)
				}
			}
			continue
		default:
			continue
		}
		for _, n := range names {
			if !strings.HasPrefix(n, "app:alice:") {
				t.Errorf("key outside the prefix reached the upstream: %q", c)
			}
		}
	}
}

func TestPrefixCannotBeEscaped(t *testing.T) {
	h := newHarness(t, nil)
	h.fake.Set("app:bob:secret", "bob's secret")
	h.fake.Set("secret", "global secret")
	attempts := []string{
		"/v1/kv/..%2Fbob%3Asecret",
		"/v1/kv/%2e%2e/%2e%2e/app:bob:secret",
		"/v1/kv/a/../../app:bob:secret",
		"/v1/kv/../secret",
		"/v1/kv/%2F%2Fsecret",
		"/v1/kv/*",
		"/v1/kv/{app:bob:}secret",
		"/v1/kv/%20secret",
		"/v1/kv/app:bob:secret",
	}
	for _, p := range attempts {
		r := h.do("GET", p, aliceToken, "")
		if r.status == 200 && strings.Contains(string(r.body), "secret") {
			t.Errorf("GET %s read another key: %s", p, r.body)
		}
	}
	// Control characters, NUL, empty and overlong keys are refused.
	for _, p := range []string{"/v1/kv/a%00b", "/v1/kv/a%0d%0aFLUSHALL", "/v1/kv/a%7fb", "/v1/kv/", "/v1/kv/" + strings.Repeat("k", 513), "/v1/kv/%ff%fe"} {
		want(t, h.do("GET", p, aliceToken, ""), 400, "bad_request")
	}
	// ServeMux cleans the escaped path, so "..%2F" and "%2e%2e" are not dot
	// segments to it and reach the handler inside the name. The name check
	// refuses them on every method.
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/v1/kv/..%2F..%2Fsecret", ""},
		{"PUT", "/v1/kv/..%2F..%2Fsecret", "overwritten"},
		{"PUT", "/v1/kv/a%2F..%2F..%2Fsecret", "overwritten"},
		{"PUT", "/v1/kv/%2e%2e%2Fsecret", "overwritten"},
		{"PUT", "/v1/kv/a%2F.", "overwritten"},
		{"PUT", "/v1/kv/%2e%2e/%2e%2e/secret", "overwritten"},
		{"DELETE", "/v1/kv/..%2Fsecret", ""},
		{"POST", "/v1/kv/..%2Fsecret/incr", ""},
		{"POST", "/v1/publish/..%2Fchat%3Abob%3Aroom", "x"},
	} {
		if r := h.do(c.method, c.path, aliceToken, c.body); r.status != http.StatusBadRequest || r.code(t) != "bad_request" {
			t.Errorf("%s %s: %d %s, want 400 bad_request", c.method, c.path, r.status, r.body)
		}
	}
	// Literal dot segments are cleaned by the router, which redirects
	// (307 since Go 1.22) instead of serving the request.
	for _, m := range []string{"GET", "PUT", "DELETE"} {
		switch r := h.do(m, "/v1/kv/a/../../secret", aliceToken, "overwritten"); r.status {
		case http.StatusMovedPermanently, http.StatusTemporaryRedirect, http.StatusPermanentRedirect, http.StatusBadRequest:
		default:
			t.Errorf("%s with literal dot segments: %d, want a redirect or 400", m, r.status)
		}
	}
	// Names with dots that are not whole segments are ordinary keys.
	want(t, h.do("PUT", "/v1/kv/a..b%2F...", aliceToken, "dots"), 200, "")
	if v, _ := h.fake.Get("app:alice:a..b/..."); v != "dots" {
		t.Errorf("a key with dots was not stored: %v", h.fake.Keys())
	}
	if _, ok := h.fake.Get("app:alice:../../secret"); ok {
		t.Error("a name with dot segments was stored")
	}
	// A key that looks like another prefix is just a name under alice's.
	want(t, h.do("PUT", "/v1/kv/app:bob:secret", aliceToken, "overwritten"), 200, "")
	if v, _ := h.fake.Get("app:alice:app:bob:secret"); v != "overwritten" {
		t.Errorf("the key was not stored under the prefix: %v", h.fake.Keys())
	}
	if v, _ := h.fake.Get("secret"); v != "global secret" {
		t.Error("a PUT escaped the prefix")
	}
	h.do("POST", "/v1/mget", aliceToken, `{"keys":["../bob:secret","app:bob:secret","*"]}`, "Content-Type", "application/json")
	h.do("POST", "/v1/kv/..%2Fbob%3Asecret/incr", aliceToken, "")
	h.do("DELETE", "/v1/kv/..%2Fbob%3Asecret", aliceToken, "")
	h.do("POST", "/v1/publish/..%2F..%2Fchat%3Abob%3Aroom", aliceToken, "x")
	if v, _ := h.fake.Get("app:bob:secret"); v != "bob's secret" {
		t.Error("bob's key changed")
	}
	assertConfined(t, h)
	// No other command than the fixed set ever reaches the upstream.
	for _, c := range h.fake.Log() {
		switch c[0] {
		case "GET", "SET", "DEL", "INCRBY", "MGET", "PUBLISH", "CLUSTER":
		default:
			t.Errorf("unexpected upstream command %q", c)
		}
	}
}

func TestAuthentication(t *testing.T) {
	h := newHarness(t, nil)
	r := h.do("GET", "/v1/kv/k", "", "")
	want(t, r, 401, "unauthorized")
	if ch := r.header.Get("WWW-Authenticate"); !strings.HasPrefix(ch, "Bearer") || strings.Contains(ch, "invalid_token") {
		t.Errorf("challenge without a token = %q", ch)
	}
	r = h.do("GET", "/v1/kv/k", "nope", "")
	want(t, r, 401, "unauthorized")
	if ch := r.header.Get("WWW-Authenticate"); !strings.Contains(ch, `error="invalid_token"`) {
		t.Errorf("challenge for a bad token = %q", ch)
	}
	want(t, h.do("GET", "/v1/kv/k", "", "", "Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("a:"+aliceToken))), 401, "unauthorized")
	want(t, h.do("GET", "/v1/kv/k", "", "", "Authorization", "bearer "+aliceToken), 404, "not_found") // scheme is case-insensitive
	want(t, h.do("PUT", "/v1/kv/k", readerToken, "v"), 403, "forbidden")
	want(t, h.do("DELETE", "/v1/kv/k", readerToken, ""), 403, "forbidden")
	want(t, h.do("POST", "/v1/kv/k/incr", readerToken, ""), 403, "forbidden")
	want(t, h.do("POST", "/v1/publish/room", readerToken, "x"), 403, "forbidden")
	want(t, h.do("POST", "/v1/tickets", readerToken, `{"channel":"room"}`, "Content-Type", "application/json"), 403, "forbidden")
	want(t, h.do("GET", "/v1/subscribe/room", readerToken, ""), 403, "forbidden")
	want(t, h.do("GET", "/v1/kv/k", readerToken, ""), 404, "not_found")
	if n := h.fake.Count("SET") + h.fake.Count("DEL") + h.fake.Count("INCRBY") + h.fake.Count("PUBLISH"); n != 0 {
		t.Errorf("%d writes reached the upstream for denied requests", n)
	}
}

func TestRateLimit(t *testing.T) {
	h := newHarness(t, nil)
	for range 2 {
		want(t, h.do("GET", "/v1/kv/k", slowToken, ""), 404, "")
	}
	r := h.do("GET", "/v1/kv/k", slowToken, "")
	want(t, r, 429, "rate_limited")
	if ra := r.header.Get("Retry-After"); ra != "1" {
		t.Errorf("Retry-After = %q, want 1", ra)
	}
	// Other tokens are unaffected.
	want(t, h.do("GET", "/v1/kv/k", aliceToken, ""), 404, "not_found")
	h.advance(time.Second)
	want(t, h.do("GET", "/v1/kv/k", slowToken, ""), 404, "not_found")
	want(t, h.do("GET", "/v1/kv/k", slowToken, ""), 429, "rate_limited")
}

func TestSizeLimits(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.MaxBody = 1024; c.MaxValue = 100; c.MaxKey = 10 })
	want(t, h.do("PUT", "/v1/kv/k", aliceToken, strings.Repeat("x", 100)), 200, "")
	want(t, h.do("PUT", "/v1/kv/k", aliceToken, strings.Repeat("x", 101)), 413, "too_large")
	want(t, h.do("PUT", "/v1/kv/k", aliceToken, strings.Repeat("x", 5000)), 413, "too_large")
	want(t, h.do("PUT", "/v1/kv/k", aliceToken, `{"value":"`+strings.Repeat("x", 2000)+`"}`, "Content-Type", "application/json"), 413, "too_large")
	want(t, h.do("POST", "/v1/publish/room", aliceToken, strings.Repeat("x", 101)), 413, "too_large")
	want(t, h.do("GET", "/v1/kv/"+strings.Repeat("k", 10), aliceToken, ""), 404, "not_found")
	want(t, h.do("GET", "/v1/kv/"+strings.Repeat("k", 11), aliceToken, ""), 400, "bad_request")
}

func TestCORS(t *testing.T) {
	h := newHarness(t, nil)
	r := h.do("OPTIONS", "/v1/kv/k", "", "", "Origin", "https://app.example", "Access-Control-Request-Method", "PUT", "Access-Control-Request-Headers", "authorization")
	if r.status != 204 || r.header.Get("Access-Control-Allow-Origin") != "https://app.example" ||
		!strings.Contains(r.header.Get("Access-Control-Allow-Headers"), "Authorization") ||
		!strings.Contains(r.header.Get("Access-Control-Allow-Methods"), "PUT") {
		t.Errorf("allowed preflight = %d %v", r.status, r.header)
	}
	if r.header.Get("Access-Control-Allow-Credentials") != "" {
		t.Error("credentials allowed")
	}
	r = h.do("OPTIONS", "/v1/kv/k", "", "", "Origin", "https://evil.example", "Access-Control-Request-Method", "PUT")
	want(t, r, 403, "origin_not_allowed")
	if r.header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("disallowed origin got CORS headers")
	}
	r = h.do("GET", "/v1/kv/k", aliceToken, "", "Origin", "https://app.example")
	if r.header.Get("Access-Control-Allow-Origin") != "https://app.example" || !strings.Contains(r.header.Get("Vary"), "Origin") {
		t.Errorf("allowed GET headers %v", r.header)
	}
	r = h.do("GET", "/v1/kv/k", aliceToken, "", "Origin", "https://evil.example")
	if r.header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("disallowed origin got Access-Control-Allow-Origin")
	}

	wild := newHarness(t, func(c *Config) { c.CORSOrigins = []string{"*"} })
	r = wild.do("GET", "/v1/kv/k", aliceToken, "", "Origin", "https://whoever.example")
	if r.header.Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("wildcard origin: %v", r.header)
	}
}

func TestSubscribeAndPublish(t *testing.T) {
	h := newHarness(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, r := h.openStream(ctx, "/v1/subscribe/room", aliceToken)
	if s == nil {
		t.Fatalf("subscribe: %d %s", r.status, r.body)
	}
	if ct := s.res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type %q", ct)
	}
	if ev := s.next(t); ev.event != "subscribed" || ev.data != `{"channel":"room"}` {
		t.Fatalf("first event = %+v", ev)
	}
	if n := h.fake.Subscribers("chat:alice:room"); n != 1 {
		t.Fatalf("upstream subscribers of chat:alice:room = %d", n)
	}
	r = h.do("POST", "/v1/publish/room", aliceToken, "hi there")
	want(t, r, 200, "")
	if r.json(t)["receivers"] != 1.0 {
		t.Errorf("publish = %s", r.body)
	}
	ev := s.next(t)
	if ev.event != "message" || ev.data != `{"channel":"room","data":"hi there","encoding":"utf8"}` {
		t.Errorf("message event = %+v", ev)
	}
	h.do("POST", "/v1/publish/room", aliceToken, `{"message":"/wA=","encoding":"base64"}`, "Content-Type", "application/json")
	if ev := s.next(t); ev.data != `{"channel":"room","data":"/wA=","encoding":"base64"}` {
		t.Errorf("binary message event = %+v", ev)
	}
	// A third stream for a token capped at two is refused.
	s2, _ := h.openStream(ctx, "/v1/subscribe/other", aliceToken)
	if s2 == nil {
		t.Fatal("second stream refused")
	}
	s2.next(t)
	if _, r := h.openStream(ctx, "/v1/subscribe/third", aliceToken); r.status != 429 || r.code(t) != "too_many_streams" {
		t.Errorf("third stream: %d %s", r.status, r.body)
	}
	// Shutdown ends the streams with an error event.
	h.api.CloseStreams()
	if ev := s.next(t); ev.event != "error" || !strings.Contains(ev.data, "shutting_down") {
		t.Errorf("event at shutdown = %+v", ev)
	}
	assertConfined(t, h)
}

// An idle stream outlives its write deadline margin: over HTTP/2 an expired
// deadline would reset the stream, so the deadline must reach past the next
// keep-alive.
func TestIdleStreamSurvivesWriteDeadline(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.KeepAlive = 600 * time.Millisecond; c.StallTimeout = 200 * time.Millisecond })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, r := h.openStream(ctx, "/v1/subscribe/quiet", aliceToken)
	if s == nil {
		t.Fatalf("subscribe: %d %s", r.status, r.body)
	}
	s.next(t)
	time.Sleep(2 * time.Second) // several keep-alives, each longer than the margin
	h.do("POST", "/v1/publish/quiet", aliceToken, "still here")
	if ev := s.next(t); ev.event != "message" || !strings.Contains(ev.data, "still here") {
		t.Errorf("event after an idle period = %+v", ev)
	}
}

func TestSubscribeWithTicket(t *testing.T) {
	h := newHarness(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r := h.do("POST", "/v1/tickets", aliceToken, `{"channel":"room"}`, "Content-Type", "application/json")
	want(t, r, 200, "")
	ticket, _ := r.json(t)["ticket"].(string)
	if ticket == "" || r.json(t)["expires_in"] != 30.0 {
		t.Fatalf("ticket = %s", r.body)
	}
	if _, r := h.openStream(ctx, "/v1/subscribe/other?ticket="+ticket, ""); r.status != 401 || r.code(t) != "invalid_ticket" {
		t.Errorf("ticket for another channel: %d %s", r.status, r.body)
	}
	// That attempt consumed it.
	if _, r := h.openStream(ctx, "/v1/subscribe/room?ticket="+ticket, ""); r.status != 401 {
		t.Errorf("used ticket: %d %s", r.status, r.body)
	}
	ticket, _ = h.do("POST", "/v1/tickets", aliceToken, `{"channel":"room"}`, "Content-Type", "application/json").json(t)["ticket"].(string)
	s, r := h.openStream(ctx, "/v1/subscribe/room?ticket="+ticket, "")
	if s == nil {
		t.Fatalf("subscribe with ticket: %d %s", r.status, r.body)
	}
	if ev := s.next(t); ev.event != "subscribed" {
		t.Errorf("first event %+v", ev)
	}
	ticket, _ = h.do("POST", "/v1/tickets", aliceToken, `{"channel":"room"}`, "Content-Type", "application/json").json(t)["ticket"].(string)
	h.advance(31 * time.Second)
	if _, r := h.openStream(ctx, "/v1/subscribe/room?ticket="+ticket, ""); r.status != 401 {
		t.Errorf("expired ticket: %d", r.status)
	}
	if _, r := h.openStream(ctx, "/v1/subscribe/room?ticket=made-up", ""); r.status != 401 {
		t.Errorf("made-up ticket: %d", r.status)
	}
}

func TestUpstreamErrors(t *testing.T) {
	h := newHarness(t, nil)
	want(t, h.do("GET", "/healthz", "", ""), 200, "")
	h.fake.SetIntercept(func(_ *fakeresp.Conn, args []string) []byte {
		if len(args) < 2 {
			return nil
		}
		switch args[1] {
		case "app:alice:list":
			return fakeresp.Err("WRONGTYPE Operation against a key holding the wrong kind of value")
		case "app:alice:denied":
			return fakeresp.Err("NOPERM User app has no permissions to access the 'app:alice:denied' key")
		case "app:alice:loading":
			return fakeresp.Err("LOADING DistCache is loading the dataset in memory")
		case "app:alice:weird":
			return fakeresp.Err("ERR something internal with a detail")
		}
		return nil
	})
	want(t, h.do("GET", "/v1/kv/list", aliceToken, ""), 409, "wrong_type")
	want(t, h.do("GET", "/v1/kv/denied", aliceToken, ""), 403, "forbidden")
	want(t, h.do("GET", "/v1/kv/loading", aliceToken, ""), 503, "upstream_unavailable")
	r := h.do("GET", "/v1/kv/weird", aliceToken, "")
	want(t, r, 502, "upstream_error")
	if strings.Contains(string(r.body), "internal with a detail") {
		t.Error("upstream error text leaked to the client")
	}
	h.fake.Close()
	want(t, h.do("GET", "/v1/kv/k", aliceToken, ""), 502, "upstream_unavailable")
	want(t, h.do("GET", "/healthz", "", ""), 503, "")
}

func TestRoutingErrors(t *testing.T) {
	h := newHarness(t, nil)
	want(t, h.do("GET", "/v2/kv/k", aliceToken, ""), 404, "not_found")
	want(t, h.do("GET", "/", "", ""), 404, "not_found")
	r := h.do("PATCH", "/v1/kv/k", aliceToken, "")
	want(t, r, 405, "method_not_allowed")
	if r.header.Get("Allow") == "" {
		t.Error("405 without Allow")
	}
	want(t, h.do("GET", "/v1/publish/room", aliceToken, ""), 405, "method_not_allowed")
	want(t, h.do("POST", "/v1/subscribe/room", aliceToken, ""), 405, "method_not_allowed")
}

func TestLogsHoldNoSecrets(t *testing.T) {
	h := newHarness(t, nil)
	h.do("PUT", "/v1/kv/very-private-key", aliceToken, "very-private-value")
	h.do("GET", "/v1/kv/very-private-key?x=1", aliceToken, "")
	h.do("GET", "/v1/kv/k", "wrong-token-value", "")
	r := h.do("POST", "/v1/tickets", aliceToken, `{"channel":"room"}`, "Content-Type", "application/json")
	ticket, _ := r.json(t)["ticket"].(string)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if s, _ := h.openStream(ctx, "/v1/subscribe/room?ticket="+ticket, ""); s != nil {
		s.next(t)
	}
	cancel()
	time.Sleep(100 * time.Millisecond) // let the stream's log line land
	logs := h.logs.String()
	for _, secret := range []string{aliceToken, "wrong-token-value", "very-private-key", "very-private-value", ticket} {
		if strings.Contains(logs, secret) {
			t.Errorf("log contains %q:\n%s", secret, logs)
		}
	}
	if !strings.Contains(logs, "token=t-alice") || !strings.Contains(logs, "route=/v1/kv/{key...}") || !strings.Contains(logs, "proto=HTTP/2.0") {
		t.Errorf("log lacks the token name, route or protocol:\n%s", logs)
	}
}

func TestHealthNeedsNoToken(t *testing.T) {
	h := newHarness(t, nil)
	r := h.do("GET", "/healthz", "", "")
	want(t, r, 200, "")
	if m := r.json(t); m["status"] != "ok" || m["protocol"] != "HTTP/2.0" {
		t.Errorf("healthz = %v", m)
	}
	if r := h.do("HEAD", "/healthz", "", ""); r.status != 200 {
		t.Errorf("HEAD /healthz = %d", r.status)
	}
}
