// Package functional_test is the functional (black-box scenario) suite for
// DistCache.
//
// Unlike the per-command integration tests in internal/server, each test here
// models how an application really uses a cache server: a read-through cache,
// a session store, a job queue, a leaderboard, a rate limiter, a distributed
// lock and so on. Several commands cooperate, often from concurrent clients,
// and everything is observed only through the RESP wire protocol. Every test
// boots its own in-process server on a random port. Anything time based uses
// short TTLs and deadline polling instead of fixed sleeps.
//
// This file holds the shared helpers.
package functional_test

import (
	"encoding/base64"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
	"github.com/rabbicse/distcache/src/internal/web"
)

// newClient starts a default server and returns a client plus the address.
func newClient(t *testing.T) (*testutil.Client, string) {
	t.Helper()
	_, addr := testutil.StartServer(t, nil)
	return testutil.MustDial(t, addr), addr
}

// waitFor polls cond every few milliseconds until it holds, failing the test
// with msg after the deadline.
func waitFor(t *testing.T, msg string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for: %s", msg)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// expect fails the test unless the rendered reply to args equals want.
func expect(t *testing.T, c *testutil.Client, want string, args ...string) {
	t.Helper()
	if got := c.DoS(args...); got != want {
		t.Fatalf("%s = %s, want %s", strings.Join(args, " "), got, want)
	}
}

// integer runs a command that must reply with an integer.
func integer(t *testing.T, c *testutil.Client, args ...string) int64 {
	t.Helper()
	v, err := c.Do(args...)
	if err != nil || v.Type != ':' {
		t.Fatalf("%s = %v (err %v), want integer", strings.Join(args, " "), v.Type, err)
	}
	return v.Int
}

// strs runs a command that must reply with an array of bulk strings (nil
// elements become "").
func strs(t *testing.T, c *testutil.Client, args ...string) []string {
	t.Helper()
	v, err := c.Do(args...)
	if err != nil || (v.Type != '*' && v.Type != '~') {
		t.Fatalf("%s = %q (err %v), want array", strings.Join(args, " "), testutil.Render(v, false), err)
	}
	return flatten(v)
}

// flatten converts the elements of an array reply to strings.
func flatten(v resp.Value) []string {
	out := make([]string, len(v.Elems))
	for i, e := range v.Elems {
		out[i] = string(e.Str)
	}
	return out
}

// join comma-separates a string slice for readable comparisons.
func join(s []string) string { return strings.Join(s, ",") }

// itoa is a short strconv.Itoa.
func itoa(i int) string { return strconv.Itoa(i) }

// infoField reads one "name:value" field from INFO section.
func infoField(c *testutil.Client, section, name string) string {
	v, err := c.Do("INFO", section)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(v.Str), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), name+":"); ok {
			return rest
		}
	}
	return ""
}

var (
	// consoleCSRFRe finds the session CSRF token in a page's hx-headers.
	consoleCSRFRe = regexp.MustCompile(`"X-CSRF-Token"\s*:\s*"([^"]+)"`)
	// consoleOldSumRe finds the guard checksum in an edit form.
	consoleOldSumRe = regexp.MustCompile(`name="oldsum" value="([^"]+)"`)
	// consoleConfirmRe finds the confirm id in the fragment POST /key/edit returns.
	consoleConfirmRe = regexp.MustCompile(`name="id" value="([^"]+)"`)
)

// consoleClient is one developer's browser on the web console: its own
// cookie jar (so its own session) and the CSRF token read from the page.
type consoleClient struct {
	t    *testing.T
	base string
	hc   *http.Client
	csrf string
}

// startConsole starts a server and a passwordless loopback web console over
// it, and returns the server, its RESP address and a first console client.
func startConsole(t *testing.T) (srv *server.Server, addr string, web *consoleClient) {
	t.Helper()
	var cfg *config.Config
	srv, addr = testutil.StartServer(t, func(c *config.Config) { cfg = c })
	console, err := newConsole(srv, cfg)
	if err != nil {
		t.Fatalf("web.New: %v", err)
	}
	t.Cleanup(func() { _ = console.Close() })
	hs := httptest.NewServer(console.Handler())
	t.Cleanup(hs.Close)
	return srv, addr, newConsoleClient(t, hs.URL)
}

// newConsole builds the web console over srv.
func newConsole(srv *server.Server, cfg *config.Config) (*web.Console, error) {
	return web.New(web.Options{Server: srv, Config: cfg})
}

// newConsoleClient returns a browser with a fresh session on the console at
// base, with the CSRF token taken from the dashboard.
func newConsoleClient(t *testing.T, base string) *consoleClient {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	cc := &consoleClient{t: t, base: base, hc: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
	code, page := cc.get("/")
	if code != http.StatusOK {
		t.Fatalf("GET /: %d", code)
	}
	m := consoleCSRFRe.FindStringSubmatch(html.UnescapeString(page))
	if m == nil {
		t.Fatal("dashboard has no CSRF token")
	}
	cc.csrf = m[1]
	return cc
}

// another returns a second developer's browser on the same console.
func (cc *consoleClient) another() *consoleClient {
	return newConsoleClient(cc.t, cc.base)
}

// get fetches path and returns the status and body.
func (cc *consoleClient) get(path string) (int, string) {
	cc.t.Helper()
	resp, err := cc.hc.Get(cc.base + path)
	if err != nil {
		cc.t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// post sends form to path the way htmx does, with the CSRF token.
func (cc *consoleClient) post(path string, form url.Values) (int, string) {
	cc.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, cc.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-CSRF-Token", cc.csrf)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("Origin", cc.base)
	resp, err := cc.hc.Do(req)
	if err != nil {
		cc.t.Fatalf("POST %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// encodeKey is the console's URL form of a key name.
func encodeKey(key string) string { return base64.RawURLEncoding.EncodeToString([]byte(key)) }

// loadField opens the edit form of a hash field, as a click on its row does,
// and returns the form body and its guard checksum.
func (cc *consoleClient) loadField(key, field string) (form, oldSum string) {
	cc.t.Helper()
	q := url.Values{"k": {encodeKey(key)}, "kind": {"hash"}, "field": {field}, "db": {"0"}}
	code, form := cc.get("/key/form?" + q.Encode())
	m := consoleOldSumRe.FindStringSubmatch(form)
	if code != http.StatusOK || m == nil {
		cc.t.Fatalf("GET /key/form: %d, no oldsum: %s", code, form)
	}
	return form, html.UnescapeString(m[1])
}

// save posts /key/edit and returns the response body and the confirm id.
func (cc *consoleClient) save(key string, form url.Values) (body, id string) {
	cc.t.Helper()
	form.Set("k", encodeKey(key))
	if !form.Has("db") {
		form.Set("db", "0")
	}
	code, body := cc.post("/key/edit", form)
	m := consoleConfirmRe.FindStringSubmatch(body)
	if code != http.StatusOK || m == nil {
		cc.t.Fatalf("POST /key/edit %v: %d, no confirm id: %s", form, code, body)
	}
	return body, html.UnescapeString(m[1])
}

// confirm posts /key/confirm for id and returns the status and body.
func (cc *consoleClient) confirm(id string) (int, string) {
	cc.t.Helper()
	return cc.post("/key/confirm", url.Values{"id": {id}})
}

// saveAndConfirm runs a whole edit that must succeed.
func (cc *consoleClient) saveAndConfirm(key string, form url.Values) {
	cc.t.Helper()
	_, id := cc.save(key, form)
	if code, body := cc.confirm(id); code != http.StatusOK {
		cc.t.Fatalf("POST /key/confirm %v: %d %s", form, code, body)
	}
}
