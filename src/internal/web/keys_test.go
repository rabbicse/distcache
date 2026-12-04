// Tests for the key browser: SCAN paging over the key list, type filters,
// paging and sampling of large values, odd and hostile key names, the key
// header card and the per-type viewers.

package web

import (
	"html"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Patterns that find the More link and the key page links in the key list.
var (
	moreRe    = regexp.MustCompile(`id="more-keys"><td[^>]*><a href="([^"]+)"`)
	keyLinkRe = regexp.MustCompile(`href="(/key\?k=[A-Za-z0-9_-]+)"`)
)

// must runs a command on the test session and fails on any error.
func (e *consoleEnv) must(t *testing.T, args ...string) {
	t.Helper()
	if _, err := e.s.doOK(args...); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
}

// get fetches a console path as the logged-in browser.
func (e *consoleEnv) get(path string, hdr map[string]string) (int, string) {
	rec := authedGet(e.c, path, e.ck, hdr)
	return rec.Code, rec.Body.String()
}

// TestKeys_ScanPagesThroughThousandKeys checks that the key list pages
// through a thousand keys with More links, listing each once.
func TestKeys_ScanPagesThroughThousandKeys(t *testing.T) {
	e := newConsoleEnv(t)
	for i := range 1000 {
		e.must(t, "SET", "bulk:"+strconv.Itoa(i), "v")
	}
	seen := map[string]int{}
	path := "/keys"
	for hops := 0; path != ""; hops++ {
		if hops > 200 {
			t.Fatal("cursor never reached 0")
		}
		code, body := e.get(path, nil)
		if code != http.StatusOK {
			t.Fatalf("GET %s: status %d", path, code)
		}
		for _, m := range keyLinkRe.FindAllStringSubmatch(body, -1) {
			seen[m[1]]++
		}
		path = ""
		if m := moreRe.FindStringSubmatch(body); m != nil {
			path = html.UnescapeString(m[1])
		}
	}
	if len(seen) != 1000 {
		t.Fatalf("got %d distinct keys, want 1000", len(seen))
	}
	for k, n := range seen {
		if n != 1 {
			t.Fatalf("key link %s listed %d times", k, n)
		}
	}
	v, err := e.s.doOK("INFO", "commandstats")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(v.Str), "cmdstat_keys:") {
		t.Fatal("the key list sent KEYS")
	}
}

// TestKeys_TypeFilter checks that the type filter lists only keys of that type.
func TestKeys_TypeFilter(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SET", "s1", "v")
	e.must(t, "HSET", "h1", "f", "v")
	e.must(t, "RPUSH", "l1", "a")
	_, body := e.get("/keys?type=hash", nil)
	if !strings.Contains(body, encodeKey("h1")) || strings.Contains(body, encodeKey("s1")) || strings.Contains(body, encodeKey("l1")) {
		t.Fatalf("type=hash did not filter: %s", body)
	}
	if code, _ := e.get("/keys?type=bogus", nil); code != http.StatusBadRequest {
		t.Fatalf("unknown type: got status %d, want 400", code)
	}
	_, body = e.get("/keys?pattern=s*", nil)
	if !strings.Contains(body, encodeKey("s1")) || strings.Contains(body, encodeKey("h1")) {
		t.Fatalf("pattern did not filter: %s", body)
	}
}

// TestKeys_FragmentHasNoLayout checks that an htmx request gets the list
// fragment without the page layout.
func TestKeys_FragmentHasNoLayout(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SET", "k", "v")
	_, page := e.get("/keys", nil)
	for _, want := range []string{"Dashboard", "Keys", "Console", "Pub/Sub", "Logout", "logo-mark.svg"} {
		if !strings.Contains(page, want) {
			t.Fatalf("/keys page lacks nav entry %q", want)
		}
	}
	_, body := e.get("/keys", map[string]string{"HX-Request": "true"})
	if strings.Contains(body, "<html") || !strings.Contains(body, encodeKey("k")) {
		t.Fatalf("got %s, want rows only", body)
	}
}

// TestKeys_LargeValuesArePaged checks that large values and collections
// are cut or paged on the key page.
func TestKeys_LargeValuesArePaged(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SET", "big", strings.Repeat("a", 5<<20))
	code, body := e.get("/key?k="+encodeKey("big"), nil)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if len(body) > stringCap+16<<10 {
		t.Fatalf("page is %d bytes, want at most 64 KiB plus chrome", len(body))
	}
	if !strings.Contains(body, "showing 64.0 KiB of 5.0 MiB") {
		t.Fatalf("missing truncation note")
	}

	args := []string{"HSET", "wide"}
	for i := range 10000 {
		args = append(args, "f"+strconv.Itoa(1000000+i), "v")
	}
	e.must(t, args...)
	_, body = e.get("/key?k="+encodeKey("wide"), nil)
	if n := strings.Count(body, `<td class="data hash-field">`); n != pageSize {
		t.Fatalf("hash page 1 has %d rows, want %d", n, pageSize)
	}
	m := regexp.MustCompile(`class="next" href="([^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no next-page link")
	}
	_, body2 := e.get(html.UnescapeString(m[1]), nil)
	if strings.Contains(body2, "f1000000<") || !strings.Contains(body2, "f1000100<") {
		t.Fatal("page 2 does not continue after page 1")
	}

	rargs := []string{"RPUSH", "long"}
	for i := range 250 {
		rargs = append(rargs, "item"+strconv.Itoa(i))
	}
	e.must(t, rargs...)
	_, body = e.get("/key?k="+encodeKey("long")+"&page=3", nil)
	if n := strings.Count(body, `<td class="data list-value">`); n != 50 {
		t.Fatalf("list page 3 has %d rows, want 50", n)
	}
	if !strings.Contains(body, "items 201 to 250 of 250") || strings.Contains(body, `class="next"`) {
		t.Fatal("list page 3 range or next link wrong")
	}
}

// TestKeys_OddKeyNamesRoundTrip checks that key names with odd bytes reach
// their key page through the encoded k parameter.
func TestKeys_OddKeyNamesRoundTrip(t *testing.T) {
	e := newConsoleEnv(t)
	names := []string{"", "a/b", "x?y#z", "sp ace", "ключ", "\xff\xfe", `"\xff\xfe"`}
	for _, n := range names {
		e.must(t, "SET", n, "value-of-"+encodeKey(n))
	}
	_, list := e.get("/keys", nil)
	for _, n := range names {
		href := "/key?k=" + encodeKey(n)
		if !strings.Contains(list, `href="`+href+`"`) {
			t.Fatalf("list lacks link for %q", n)
		}
		code, body := e.get(href, nil)
		if code != http.StatusOK || !strings.Contains(body, "value-of-"+encodeKey(n)) {
			t.Fatalf("key %q: status %d, value missing", n, code)
		}
	}
	if !strings.Contains(list, `<span class="empty-name">(empty)</span>`) {
		t.Fatal("empty key has no visible label")
	}
	if k, err := decodeKey(encodeKey("\xff\x00/+")); err != nil || k != "\xff\x00/+" {
		t.Fatalf("round trip: %q %v", k, err)
	}
	if _, err := decodeKey("!!"); err == nil {
		t.Fatal("decodeKey accepted garbage")
	}
	if code, _ := e.get("/key?k=!!", nil); code != http.StatusBadRequest {
		t.Fatalf("bad k: got %d, want 400", code)
	}
}

// TestKeys_HostileValuesEscaped checks that markup in names and values is
// escaped.
func TestKeys_HostileValuesEscaped(t *testing.T) {
	e := newConsoleEnv(t)
	name, val := `<script>alert(1)</script>`, `"><img src=x onerror=alert(1)>`
	e.must(t, "SET", name, val)
	e.must(t, "HSET", "hh", name, val)
	e.must(t, "RPUSH", "ll", val)
	e.must(t, "SADD", "ss", val)
	e.must(t, "SET", "js", `{"`+name+`":"`+val+`"}`)
	paths := []string{"/keys", "/key?k=" + encodeKey(name), "/key?k=" + encodeKey("hh"),
		"/key?k=" + encodeKey("ll"), "/key?k=" + encodeKey("ss"), "/key?k=" + encodeKey("js")}
	for _, p := range paths {
		code, body := e.get(p, nil)
		if code != http.StatusOK {
			t.Fatalf("%s: status %d", p, code)
		}
		for _, bad := range []string{"<script>alert", "<img src=x"} {
			if strings.Contains(body, bad) {
				t.Fatalf("%s: unescaped %q in output", p, bad)
			}
		}
	}
	_, body := e.get("/key?k="+encodeKey(name), nil)
	if !strings.Contains(body, "&lt;img src=x") {
		t.Fatal("escaped value not shown")
	}
}

// TestKeys_MissingKey404 checks that a missing key page is a 404.
func TestKeys_MissingKey404(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SET", "gone", "v")
	_, list := e.get("/keys", nil)
	m := keyLinkRe.FindStringSubmatch(list)
	if m == nil {
		t.Fatal("no key link")
	}
	e.must(t, "DEL", "gone")
	if code, _ := e.get(m[1], nil); code != http.StatusNotFound {
		t.Fatalf("got status %d, want 404", code)
	}
}

// TestKeys_EachTypeRenders checks that every key type has its viewer.
func TestKeys_EachTypeRenders(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SET", "str", "hello world")
	e.must(t, "SET", "js", `{"a":[1,2,{"b":null}],"c":"d","e":true}`)
	e.must(t, "SET", "bin", "\x00\xff\x01")
	e.must(t, "HSET", "hash", "f1", "v1", "f2", "longer value")
	e.must(t, "RPUSH", "list", "x", "y", "z")
	e.must(t, "SADD", "set", "m1", "m2", "m3")
	e.must(t, "ZADD", "zset", "1", "a")
	tests := []struct {
		key, viewer string
		want        []string
	}{
		{"str", "string", []string{`data-mode="text"`, "hello world"}},
		{"js", "string", []string{`data-mode="json"`, "<details", `class="jk"`, "true"}},
		{"bin", "string", []string{`data-mode="hex"`, "00 ff 01"}},
		{"hash", "hash", []string{"f1", "v1", `data-chart="hash value length"`}},
		{"list", "list", []string{"items 1 to 3 of 3", `data-chart="list position"`, ">y<"}},
		{"set", "set", []string{"m1", "Random sample"}},
		{"zset", "zset", []string{`data-chart="zset-bars"`}},
	}
	for _, tc := range tests {
		code, body := e.get("/key?k="+encodeKey(tc.key), nil)
		if code != http.StatusOK {
			t.Fatalf("%s: status %d", tc.key, code)
		}
		if !strings.Contains(body, `data-viewer="`+tc.viewer+`"`) {
			t.Fatalf("%s: no %s viewer marker", tc.key, tc.viewer)
		}
		for _, w := range tc.want {
			if !strings.Contains(body, w) {
				t.Fatalf("%s: missing %q", tc.key, w)
			}
		}
	}
	_, body := e.get("/key?k="+encodeKey("str")+"&view=hex", nil)
	if !strings.Contains(body, `data-mode="hex"`) || !strings.Contains(body, "68 65 6c 6c 6f") {
		t.Fatal("view=hex did not force hex")
	}
}

// TestKeys_BigCollectionsAreSampled checks that hashes and sets over the
// paging limit show a random sample.
func TestKeys_BigCollectionsAreSampled(t *testing.T) {
	e := newConsoleEnv(t)
	fill := func(cmd, key string, n int, pair bool) {
		for lo := 0; lo < n; lo += 1000 {
			args := []string{cmd, key}
			for i := lo; i < min(lo+1000, n); i++ {
				args = append(args, "e"+strconv.Itoa(1000000+i))
				if pair {
					args = append(args, "v")
				}
			}
			e.must(t, args...)
		}
	}
	fill("HSET", "bighash", maxPagedElements+1, true)
	fill("SADD", "bigset", maxPagedElements+1, false)
	fill("HSET", "edgehash", maxPagedElements, true)
	for _, tc := range []struct{ key, cell string }{{"bighash", "hash-field"}, {"bigset", "set-member"}} {
		_, body := e.get("/key?k="+encodeKey(tc.key), nil)
		if !strings.Contains(body, "random sample of 100") || !strings.Contains(body, "10001 entries") {
			t.Fatalf("%s: no sample note", tc.key)
		}
		if n := strings.Count(body, `<td class="data `+tc.cell+`">`); n != 100 {
			t.Fatalf("%s: %d rows, want 100", tc.key, n)
		}
		if strings.Contains(body, `class="next"`) || strings.Contains(body, "Random sample</h3>") {
			t.Fatalf("%s: paging link or duplicate sample shown", tc.key)
		}
	}
	_, body := e.get("/key?k="+encodeKey("edgehash"), nil)
	if strings.Contains(body, "random sample") || !strings.Contains(body, `class="next"`) {
		t.Fatal("hash at the limit should page normally")
	}
}

// TestKeys_HeaderCard checks the header card's type, TTL and TTL bar.
func TestKeys_HeaderCard(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "HSET", "h", "f", "v")
	e.must(t, "EXPIRE", "h", "3600")
	h, ok, err := loadHeader(e.s.in(0), "h")
	if err != nil || !ok {
		t.Fatalf("loadHeader: %v %v", ok, err)
	}
	if h.Type != "hash" || h.Encoding == "" || h.Memory == "" || h.Count != 1 {
		t.Fatalf("header %+v", h)
	}
	if h.TTLms <= 0 || h.TTLms > 3600_000 || h.TTLBar != 4 {
		t.Fatalf("ttl %d bar %d, want under 1h and bar 4", h.TTLms, h.TTLBar)
	}
	_, body := e.get("/key?k="+encodeKey("h"), nil)
	for _, w := range []string{">hash<", h.Encoding, h.Memory} {
		if !strings.Contains(body, w) {
			t.Fatalf("header card lacks %q", w)
		}
	}
	if !strings.Contains(body, "59 m") && !strings.Contains(body, "1 h 0 m") {
		t.Fatal("header card lacks the remaining time")
	}
	e.must(t, "SET", "long", "v", "EX", "999999")
	if h, _, _ = loadHeader(e.s.in(0), "long"); h.TTLBar != 100 {
		t.Fatalf("bar %d, want capped at 100", h.TTLBar)
	}
	e.must(t, "SET", "forever", "v")
	if h, _, _ = loadHeader(e.s.in(0), "forever"); h.TTLms != -1 || h.TTLBar != 0 {
		t.Fatalf("no-expiry header %+v", h)
	}
	if _, ok, _ := loadHeader(e.s.in(0), "nope"); ok {
		t.Fatal("missing key reported present")
	}
}

// TestKeys_FormatTTL checks the TTL wording.
func TestKeys_FormatTTL(t *testing.T) {
	for ms, want := range map[int64]string{-1: "no expiry", 500: "500 ms", 59_000: "59 s", 3_599_000: "59 m 59 s", 7_380_000: "2 h 3 m", 100_800_000: "1 d 4 h"} {
		if got := formatTTL(ms); got != want {
			t.Errorf("formatTTL(%d) = %q, want %q", ms, got, want)
		}
	}
}
