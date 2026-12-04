package main

// HTTP tests: the real handlers in an httptest server, backed by a real
// DistCache (see store_test.go for DISTCACHE_ADDR).

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newTestServer(t *testing.T) (*httptest.Server, *Store) {
	t.Helper()
	s := newTestStore(t)
	srv := httptest.NewServer(NewAPI(s, false).Handler())
	t.Cleanup(srv.Close)
	return srv, s
}

// client is a browser stand-in with its own cookie jar.
type client struct {
	t    *testing.T
	base string
	http *http.Client
}

func newClient(t *testing.T, srv *httptest.Server) *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: t, base: srv.URL, http: &http.Client{Jar: jar}}
}

// do sends a JSON request and decodes a JSON reply into out (if non-nil).
func (c *client) do(method, path string, body, out any) int {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode < 300 {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			c.t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	return resp.StatusCode
}

func (c *client) login(name string) {
	c.t.Helper()
	if code := c.do("POST", "/api/login", map[string]string{"name": name}, nil); code != 200 {
		c.t.Fatalf("login %s: %d", name, code)
	}
}

func TestLoginFlow(t *testing.T) {
	srv, _ := newTestServer(t)
	c := newClient(t, srv)
	if code := c.do("GET", "/api/me", nil, nil); code != 401 {
		t.Fatalf("me before login: %d", code)
	}
	if code := c.do("POST", "/api/login", map[string]string{"name": "bad name!"}, nil); code != 400 {
		t.Fatalf("invalid name: %d", code)
	}
	c.login("ann")
	var me struct{ Name string }
	if code := c.do("GET", "/api/me", nil, &me); code != 200 || me.Name != "ann" {
		t.Fatalf("me = %d %+v", code, me)
	}
	c.do("POST", "/api/logout", nil, nil)
	if code := c.do("GET", "/api/me", nil, nil); code != 401 {
		t.Fatalf("me after logout: %d", code)
	}
}

func TestScoreAndLeaderboard(t *testing.T) {
	srv, _ := newTestServer(t)
	if code := newClient(t, srv).do("POST", "/api/score", map[string]int{"score": 5}, nil); code != 401 {
		t.Fatalf("anonymous score: %d", code)
	}
	ann, bob := newClient(t, srv), newClient(t, srv)
	ann.login("ann")
	bob.login("bob")
	var res struct{ Best, Rank int64 }
	ann.do("POST", "/api/score", map[string]int{"score": 50}, &res)
	if res.Best != 50 || res.Rank != 1 {
		t.Fatalf("ann score: %+v", res)
	}
	bob.do("POST", "/api/score", map[string]int{"score": 80}, &res)
	if code := ann.do("POST", "/api/score", map[string]int{"score": -1}, nil); code != 400 {
		t.Fatalf("negative score: %d", code)
	}

	var lb struct {
		Top []Entry
		Me  *Entry
	}
	ann.do("GET", "/api/leaderboard", nil, &lb)
	if len(lb.Top) != 2 || lb.Top[0].Name != "bob" || lb.Top[1].Name != "ann" {
		t.Fatalf("top = %+v", lb.Top)
	}
	if lb.Me == nil || lb.Me.Rank != 2 || lb.Me.Score != 50 {
		t.Fatalf("me = %+v", lb.Me)
	}
}

func TestChatAndRateLimit(t *testing.T) {
	srv, s := newTestServer(t)
	s.SessionLimit.N = 2
	c := newClient(t, srv)
	c.login("ann")
	var m Message
	if code := c.do("POST", "/api/chat", map[string]string{"text": "  hello  "}, &m); code != 200 || m.Text != "hello" {
		t.Fatalf("chat: %d %+v", code, m)
	}
	if code := c.do("POST", "/api/chat", map[string]string{"text": "   "}, nil); code != 400 {
		t.Fatalf("blank chat: %d", code)
	}
	c.do("POST", "/api/chat", map[string]string{"text": "second"}, nil)
	// Third message in the window: the limit is 2.
	req, _ := http.NewRequest("POST", srv.URL+"/api/chat", strings.NewReader(`{"text":"third"}`))
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("over the limit: %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}

	var hist []Message
	c.do("GET", "/api/chat", nil, &hist)
	if len(hist) != 2 || hist[0].Text != "second" || hist[1].Text != "hello" {
		t.Fatalf("history = %+v", hist)
	}
}

func TestStatusEndpoint(t *testing.T) {
	srv, _ := newTestServer(t)
	var st Status
	if code := newClient(t, srv).do("GET", "/api/status", nil, &st); code != 200 || st.RedisVersion == "" {
		t.Fatalf("status = %d %+v", code, st)
	}
}

// sseEvent is one parsed Server-Sent Event.
type sseEvent struct{ name, data string }

// readSSE parses an event stream into a channel until the body closes.
func readSSE(body io.Reader) <-chan sseEvent {
	ch := make(chan sseEvent, 16)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(body)
		var ev sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if ev.name != "" || ev.data != "" {
					ch <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.data += strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return ch
}

func next(t *testing.T, ch <-chan sseEvent) sseEvent {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("event stream closed")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for an event")
	}
	return sseEvent{}
}

func TestEventsStream(t *testing.T) {
	srv, _ := newTestServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type %q", ct)
	}
	events := readSSE(resp.Body)
	if ev := next(t, events); ev.name != "ready" {
		t.Fatalf("first event %q, want ready", ev.name)
	}

	c := newClient(t, srv)
	c.login("ann")
	c.do("POST", "/api/score", map[string]int{"score": 42}, nil)
	c.do("POST", "/api/chat", map[string]string{"text": "gg"}, nil)

	ev := next(t, events)
	var e Event
	json.Unmarshal([]byte(ev.data), &e)
	if ev.name != "score" || e.Name != "ann" || e.Score != 42 {
		t.Fatalf("score event = %s %s", ev.name, ev.data)
	}
	ev = next(t, events)
	json.Unmarshal([]byte(ev.data), &e)
	if ev.name != "chat" || e.Message == nil || e.Message.Text != "gg" || e.Message.Name != "ann" {
		t.Fatalf("chat event = %s %s", ev.name, ev.data)
	}
}

// Names are unauthenticated, so the limit must not reset when a client logs in
// again under another name: the per-IP counter still applies.
func TestRateLimitSurvivesNewName(t *testing.T) {
	srv, s := newTestServer(t)
	s.SessionLimit.N, s.IPLimit.N = 2, 3
	first := newClient(t, srv)
	first.login("ann")
	for i, want := range []int{200, 200, 429} {
		if code := first.do("POST", "/api/chat", map[string]string{"text": "hi"}, nil); code != want {
			t.Fatalf("ann message %d: %d, want %d", i+1, code, want)
		}
	}
	second := newClient(t, srv) // same IP, fresh session, new name
	second.login("ann2")
	for i, want := range []int{200, 429} {
		if code := second.do("POST", "/api/chat", map[string]string{"text": "hi"}, nil); code != want {
			t.Fatalf("ann2 message %d: %d, want %d (per-IP limit)", i+1, code, want)
		}
	}
}

func TestLoginLimitPerIP(t *testing.T) {
	srv, s := newTestServer(t)
	s.LoginLimit.N = 2
	for i, want := range []int{200, 200, 429} {
		c := newClient(t, srv)
		if code := c.do("POST", "/api/login", map[string]string{"name": fmt.Sprint("p", i)}, nil); code != want {
			t.Fatalf("login %d: %d, want %d", i+1, code, want)
		}
	}
}

func TestBodyLimit(t *testing.T) {
	srv, _ := newTestServer(t)
	c := newClient(t, srv)
	c.login("ann")
	// io.MultiReader hides the length, so the body is sent chunked: only
	// MaxBytesReader, not a Content-Length check, can stop it.
	big := io.MultiReader(strings.NewReader(`{"text":"`), strings.NewReader(strings.Repeat("a", 1<<20)), strings.NewReader(`"}`))
	req, _ := http.NewRequest("POST", srv.URL+"/api/chat", big)
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("1 MiB chat body: %d, want 413", resp.StatusCode)
	}
}

func TestCookieFlags(t *testing.T) {
	s := newTestStore(t)
	for _, tc := range []struct {
		name       string
		proxy      Proxy
		tls        bool
		fwdProto   string
		wantSecure bool
	}{
		{"plain http", false, false, "", false},
		{"tls", false, true, "", true},
		{"forwarded https, proxy not trusted", false, false, "https", false},
		{"forwarded https, proxy trusted", true, false, "https", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewAPI(s, tc.proxy).Handler()
			for _, path := range []string{"/api/login", "/api/logout"} {
				req := httptest.NewRequest("POST", path, strings.NewReader(`{"name":"ann"}`))
				if tc.tls {
					req.TLS = &tls.ConnectionState{}
				}
				if tc.fwdProto != "" {
					req.Header.Set("X-Forwarded-Proto", tc.fwdProto)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				cookies := rec.Result().Cookies()
				if len(cookies) != 1 {
					t.Fatalf("%s: %d cookies", path, len(cookies))
				}
				ck := cookies[0]
				if ck.Secure != tc.wantSecure || !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode || ck.Path != "/" {
					t.Fatalf("%s cookie: %s", path, rec.Header().Get("Set-Cookie"))
				}
			}
		})
	}
}

func TestClientIP(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.5:4321"
	r.Header.Set("X-Forwarded-For", "1.2.3.4, 10.0.0.9")
	if got := Proxy(false).ClientIP(r); got != "10.0.0.5" {
		t.Fatalf("untrusted proxy: %s", got)
	}
	if got := Proxy(true).ClientIP(r); got != "10.0.0.9" {
		t.Fatalf("trusted proxy: %s", got)
	}
}
