// Tests of compression against the fake upstream: gzip responses chosen by
// Accept-Encoding and body size, bodies never compressed (raw values,
// tickets, event streams), gzip request bodies, and the decompressed-size
// cap that refuses a zip bomb.

package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/pbcodec"
)

// gz returns s gzipped.
func gz(t *testing.T, s string) string {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if _, err := zw.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// gunzip checks that r is gzip-encoded and returns its decompressed body.
func gunzip(t *testing.T, r resp) []byte {
	t.Helper()
	if ce := r.header.Get("Content-Encoding"); ce != "gzip" {
		t.Fatalf("Content-Encoding %q, want gzip; headers %v", ce, r.header)
	}
	zr, err := gzip.NewReader(bytes.NewReader(r.body))
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// plain checks that r is not compressed.
func plain(t *testing.T, r resp) {
	t.Helper()
	if ce := r.header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("Content-Encoding %q, want none", ce)
	}
}

// varies reports whether r's Vary names Accept-Encoding.
func varies(r resp) bool {
	for _, v := range r.header.Values("Vary") {
		if strings.Contains(v, "Accept-Encoding") {
			return true
		}
	}
	return false
}

var acceptGzip = []string{"Accept-Encoding", "gzip"}

// putBig stores a value of n bytes under key.
func putBig(t *testing.T, h *harness, key string, n int) string {
	t.Helper()
	v := strings.Repeat("abcdefgh", n/8+1)[:n]
	want(t, h.do("PUT", "/v1/kv/"+key, aliceToken, v), 200, "")
	return v
}

func TestCompressResponses(t *testing.T) {
	h := newHarness(t, nil)
	big := putBig(t, h, "big", 4096)
	putBig(t, h, "small", 10)

	r := h.do("GET", "/v1/kv/big", aliceToken, "", acceptGzip...)
	want(t, r, 200, "")
	if !varies(r) {
		t.Errorf("no Vary: Accept-Encoding: %v", r.header)
	}
	if !strings.Contains(string(gunzip(t, r)), big) {
		t.Errorf("decompressed body lacks the value")
	}
	if len(r.body) >= len(big) {
		t.Errorf("gzip body %d bytes, value %d", len(r.body), len(big))
	}

	r = h.do("GET", "/v1/kv/small", aliceToken, "", acceptGzip...)
	plain(t, r)
	if !varies(r) {
		t.Errorf("a small body still varies by Accept-Encoding: %v", r.header)
	}
	if r.header.Get("Content-Length") == "" {
		t.Errorf("an uncompressed body has no Content-Length")
	}

	// A raw value is not compressed, however large.
	r = h.do("GET", "/v1/kv/big", aliceToken, "", "Accept", "application/octet-stream", "Accept-Encoding", "gzip")
	plain(t, r)
	if string(r.body) != big {
		t.Errorf("raw value changed")
	}

	// mget and batch, JSON and protobuf.
	r = h.do("POST", "/v1/mget", aliceToken, `{"keys":["big","big"]}`, "Content-Type", ctypeJSON, "Accept-Encoding", "gzip")
	if !strings.Contains(string(gunzip(t, r)), big) {
		t.Errorf("mget body lacks the value")
	}
	r = h.do("POST", "/v1/batch", aliceToken, `{"ops":[{"op":"get","key":"big"}]}`, "Content-Type", ctypeJSON, "Accept-Encoding", "gzip")
	if !strings.Contains(string(gunzip(t, r)), big) {
		t.Errorf("batch body lacks the value")
	}
	r = h.do("POST", "/v1/batch", aliceToken, protoBatch(pbcodec.Op{Kind: pbcodec.OpGet, Key: "big"}),
		"Content-Type", ctypeProto, "Accept", ctypeProto, "Accept-Encoding", "gzip")
	if r.header.Get("Content-Type") != ctypeProto || !bytes.Contains(gunzip(t, r), []byte(big)) {
		t.Errorf("protobuf batch: %v", r.header)
	}
	r = h.do("GET", "/v1/kv/big", aliceToken, "", "Accept", ctypeProto, "Accept-Encoding", "gzip")
	if !bytes.Contains(gunzip(t, r), []byte(big)) {
		t.Errorf("protobuf get lacks the value")
	}
}

func TestCompressAcceptEncoding(t *testing.T) {
	h := newHarness(t, nil)
	putBig(t, h, "big", 4096)
	for ae, zipped := range map[string]bool{
		"gzip":                 true,
		"GZIP":                 true,
		"x-gzip":               true,
		"br, gzip;q=0.5":       true,
		"*":                    true,
		"identity":             false,
		"gzip;q=0":             false,
		"gzip;q=0, *":          false,
		"*;q=0":                false,
		"br":                   false,
		"gzip;q=nonsense":      false,
		"deflate, gzip ; q=1 ": true,
	} {
		r := h.do("GET", "/v1/kv/big", aliceToken, "", "Accept-Encoding", ae)
		want(t, r, 200, "")
		if got := r.header.Get("Content-Encoding") == "gzip"; got != zipped {
			t.Errorf("Accept-Encoding %q: gzip %v, want %v", ae, got, zipped)
		}
	}
}

func TestAcceptsGzip(t *testing.T) {
	for _, c := range []struct {
		values []string
		want   bool
	}{
		{nil, false},
		{[]string{""}, false},
		{[]string{"br", "gzip"}, true},
		{[]string{"gzip;q=0", "*"}, false},
		{[]string{"*;q=0.1"}, true},
		{[]string{"gzip;q=0.001"}, true},
		{[]string{"gzip;q=2"}, false},
		{[]string{"gzip;level=1"}, true},
	} {
		if got := acceptsGzip(c.values); got != c.want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", c.values, got, c.want)
		}
	}
}

func TestCompressSettings(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.CompressMin = 10 })
	putBig(t, h, "k", 40)
	gunzip(t, h.do("GET", "/v1/kv/k", aliceToken, "", acceptGzip...))

	h = newHarness(t, func(c *Config) { c.DisableCompression = true })
	putBig(t, h, "big", 4096)
	r := h.do("GET", "/v1/kv/big", aliceToken, "", acceptGzip...)
	plain(t, r)
	if varies(r) {
		t.Errorf("Vary set with compression off: %v", r.header)
	}
}

// A ticket is never compressed, whatever the threshold.
func TestTicketsNotCompressed(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.CompressMin = 1 })
	r := h.do("POST", "/v1/tickets", aliceToken, `{"channel":"room"}`, "Content-Type", ctypeJSON, "Accept-Encoding", "gzip")
	want(t, r, 200, "")
	plain(t, r)
	if varies(r) {
		t.Errorf("ticket response varies by Accept-Encoding: %v", r.header)
	}
	if id, _ := r.json(t)["ticket"].(string); id == "" {
		t.Errorf("no ticket: %s", r.body)
	}
	// An error body that small is compressed with that threshold.
	gunzip(t, h.do("GET", "/v1/kv/missing", aliceToken, "", acceptGzip...))
}

func TestEventStreamNotCompressed(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.CompressMin = 1 })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, h.srv.URL+"/v1/subscribe/room", nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	req.Header.Set("Accept-Encoding", "gzip")
	res, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Encoding") != "" {
		t.Fatalf("subscribe: %d %v", res.StatusCode, res.Header)
	}
}

func TestGzipRequestBodies(t *testing.T) {
	h := newHarness(t, nil)
	want(t, h.do("PUT", "/v1/kv/k", aliceToken, gz(t, "hello"), "Content-Encoding", "gzip"), 200, "")
	want(t, h.do("PUT", "/v1/kv/j", aliceToken, gz(t, `{"value":"json"}`), "Content-Type", ctypeJSON, "Content-Encoding", "x-gzip"), 200, "")
	sets := setArgs(h)
	if len(sets) != 2 || sets[0][2] != "hello" || sets[1][2] != "json" {
		t.Fatalf("SETs = %v", sets)
	}
	r := h.do("POST", "/v1/mget", aliceToken, gz(t, `{"keys":["k","j"]}`), "Content-Type", ctypeJSON, "Content-Encoding", "gzip", "Accept-Encoding", "identity")
	want(t, r, 200, "")
	if !strings.Contains(string(r.body), "hello") {
		t.Errorf("mget: %s", r.body)
	}
	r = h.do("POST", "/v1/batch", aliceToken, gz(t, protoBatch(pbcodec.Op{Kind: pbcodec.OpGet, Key: "k"})),
		"Content-Type", ctypeProto, "Content-Encoding", "gzip", "Accept-Encoding", "identity")
	want(t, r, 200, "")
	if !strings.Contains(string(r.body), "hello") {
		t.Errorf("protobuf batch: %s", r.body)
	}
	want(t, h.do("PUT", "/v1/kv/i", aliceToken, "plain", "Content-Encoding", "identity"), 200, "")
}

func TestGzipRequestLimits(t *testing.T) {
	const maxBody = 64 << 10
	h := newHarness(t, func(c *Config) { c.MaxBody = maxBody; c.MaxValue = maxBody })
	bomb := gz(t, strings.Repeat("\x00", 10<<20))
	if len(bomb) >= maxBody {
		t.Fatalf("the bomb is %d bytes compressed", len(bomb))
	}
	want(t, h.do("PUT", "/v1/kv/bomb", aliceToken, bomb, "Content-Encoding", "gzip"), 413, "too_large")
	jsonBomb := gz(t, `{"ops":`+strings.Repeat(" ", 10<<20)+`[]}`)
	want(t, h.do("POST", "/v1/batch", aliceToken, jsonBomb, "Content-Type", ctypeJSON, "Content-Encoding", "gzip"), 413, "too_large")

	// Exactly MaxBody bytes decompressed is accepted; a byte more is not.
	want(t, h.do("PUT", "/v1/kv/edge", aliceToken, gz(t, strings.Repeat("a", maxBody)), "Content-Encoding", "gzip"), 200, "")
	want(t, h.do("PUT", "/v1/kv/edge", aliceToken, gz(t, strings.Repeat("a", maxBody+1)), "Content-Encoding", "gzip"), 413, "too_large")

	// A compressed body over MaxBody is refused before decompression.
	noise := make([]byte, maxBody+1024)
	_, _ = rand.NewChaCha8([32]byte{1}).Read(noise) // incompressible
	want(t, h.do("PUT", "/v1/kv/noise", aliceToken, gz(t, string(noise)), "Content-Encoding", "gzip"), 413, "too_large")

	// Malformed and unsupported encodings.
	want(t, h.do("PUT", "/v1/kv/bad", aliceToken, "not gzip at all", "Content-Encoding", "gzip"), 400, "bad_request")
	corrupt := []byte(gz(t, strings.Repeat("hello ", 100)))
	corrupt[len(corrupt)-6] ^= 0xff // the CRC
	want(t, h.do("PUT", "/v1/kv/bad", aliceToken, string(corrupt), "Content-Encoding", "gzip"), 400, "bad_request")
	want(t, h.do("PUT", "/v1/kv/bad", aliceToken, "x", "Content-Encoding", "br"), 415, "unsupported_media_type")
	want(t, h.do("PUT", "/v1/kv/bad", aliceToken, gz(t, gz(t, "x")), "Content-Encoding", "gzip, gzip"), 415, "unsupported_media_type")
	if n := len(setArgs(h)); n != 1 {
		t.Errorf("%d SETs, want only the one at the cap", n)
	}
}

// Two Content-Encoding header lines are refused like a list.
func TestGzipRequestTwoEncodings(t *testing.T) {
	h := newHarness(t, nil)
	req, _ := http.NewRequest("PUT", h.srv.URL+"/v1/kv/k", strings.NewReader(gz(t, "x")))
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	req.Header.Add("Content-Encoding", "gzip")
	req.Header.Add("Content-Encoding", "identity")
	res, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("status %d, want 415", res.StatusCode)
	}
}
