package main

// HTTP tests: the real handlers in an httptest server, backed by a real
// DistCache (see store_test.go for DISTCACHE_ADDR).

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

func newTestServer(t *testing.T) (*httptest.Server, *Store) {
	t.Helper()
	s := newTestStore(t)
	srv := httptest.NewServer(NewWeb(s, false).Handler())
	t.Cleanup(srv.Close)
	return srv, s
}

// browser is a stand-in for one browser: a cookie jar and form posts.
type browser struct {
	t    *testing.T
	base string
	http *http.Client
}

func newBrowser(t *testing.T, srv *httptest.Server) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, base: srv.URL, http: &http.Client{Jar: jar}}
}

func (b *browser) get(path string) (int, string) {
	b.t.Helper()
	resp, err := b.http.Get(b.base + path)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func (b *browser) post(path string, form url.Values) (int, string) {
	b.t.Helper()
	resp, err := b.http.PostForm(b.base+path, form)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func (b *browser) login(name string) {
	b.t.Helper()
	// The 303 is followed to GET /, which now shows the logged-in page.
	if code, body := b.post("/login", url.Values{"name": {name}}); code != 200 || !strings.Contains(body, "Playing as <b>"+name+"</b>") {
		b.t.Fatalf("login %s: %d", name, code)
	}
}

var boardNames = regexp.MustCompile(`<span class="name">([^<]+)</span>`)

func names(html string) []string {
	var out []string
	for _, m := range boardNames.FindAllStringSubmatch(html, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestPageAndLogin(t *testing.T) {
	srv, _ := newTestServer(t)
	b := newBrowser(t, srv)
	code, body := b.get("/")
	if code != 200 || !strings.Contains(body, `action="/login"`) || !strings.Contains(body, `sse-connect="/events"`) {
		t.Fatalf("anonymous page: %d", code)
	}
	if _, body := b.post("/login", url.Values{"name": {"<script>"}}); !strings.Contains(body, "letters, digits") {
		t.Fatal("invalid name was not rejected")
	}
	b.login("ann")
	if _, body := b.get("/"); !strings.Contains(body, `hx-post="/score"`) {
		t.Fatal("logged-in page has no score form")
	}
	b.post("/logout", nil)
	if _, body := b.get("/"); !strings.Contains(body, `action="/login"`) {
		t.Fatal("still logged in after logout")
	}
}

func TestStaticAssets(t *testing.T) {
	srv, _ := newTestServer(t)
	b := newBrowser(t, srv)
	for _, p := range []string{"/static/htmx.min.js", "/static/sse.min.js", "/static/app.css"} {
		if code, body := b.get(p); code != 200 || len(body) < 100 {
			t.Fatalf("%s: %d, %d bytes", p, code, len(body))
		}
	}
}

func TestScoreAndLeaderboard(t *testing.T) {
	srv, s := newTestServer(t)
	s.SessionLimit.N = 3
	if code, _ := newBrowser(t, srv).post("/score", url.Values{"score": {"5"}}); code != 401 {
		t.Fatalf("anonymous score: %d", code)
	}
	ann, bob := newBrowser(t, srv), newBrowser(t, srv)
	ann.login("ann")
	bob.login("bob")
	if code, body := ann.post("/score", url.Values{"score": {"50"}}); code != 200 || !strings.Contains(body, "rank #1") {
		t.Fatalf("ann: %d %s", code, body)
	}
	bob.post("/score", url.Values{"score": {"80"}})
	if code, _ := ann.post("/score", url.Values{"score": {"abc"}}); code != 400 {
		t.Fatalf("bad score: %d", code)
	}

	_, html := ann.get("/leaderboard")
	if got := names(html); len(got) != 2 || got[0] != "bob" || got[1] != "ann" {
		t.Fatalf("order = %v", got)
	}
	if !strings.Contains(html, "You are #2 with 50") || !strings.Contains(html, `class="me"`) {
		t.Fatalf("viewer rank missing:\n%s", html)
	}

	ann.post("/score", url.Values{"score": {"1"}})
	ann.post("/score", url.Values{"score": {"2"}}) // 3rd counted submit (the 400 did not count)
	if code, body := ann.post("/score", url.Values{"score": {"3"}}); code != 429 || !strings.Contains(body, "Slow down") {
		t.Fatalf("rate limit: %d %s", code, body)
	}
}

func TestChatForm(t *testing.T) {
	srv, _ := newTestServer(t)
	b := newBrowser(t, srv)
	b.login("ann")
	if code, _ := b.post("/chat", url.Values{"text": {"<b>hi</b>"}}); code != 200 {
		t.Fatalf("chat: %d", code)
	}
	_, page := b.get("/")
	if !strings.Contains(page, "&lt;b&gt;hi&lt;/b&gt;") {
		t.Fatal("chat history missing or not escaped")
	}
}

type sseEvent struct{ name, data string }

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
				if ev.name != "" {
					ch <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				if ev.data != "" {
					ev.data += "\n"
				}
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

func TestEventsCarryHTML(t *testing.T) {
	srv, _ := newTestServer(t)
	ann := newBrowser(t, srv)
	ann.login("ann")

	// ann's own stream: the leaderboard fragment is rendered for her.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/events", nil)
	resp, err := ann.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	events := readSSE(resp.Body)
	if ev := next(t, events); ev.name != "ready" {
		t.Fatalf("first event %q", ev.name)
	}

	bob := newBrowser(t, srv)
	bob.login("bob")
	ann.post("/score", url.Values{"score": {"30"}})
	bob.post("/score", url.Values{"score": {"90"}})
	bob.post("/chat", url.Values{"text": {"gg ann"}})

	// One "score" event per submit. Each fragment shows the leaderboard when
	// the event was handled, so the first may already include bob; the second
	// must. Either way the list and alice's rank must agree.
	for i := range 2 {
		ev := next(t, events)
		got := names(ev.data)
		if ev.name != "score" || !strings.Contains(ev.data, fmt.Sprintf("You are #%d with 30", len(got))) {
			t.Fatalf("score event %d: %s %v\n%s", i+1, ev.name, got, ev.data)
		}
		if i == 1 && (len(got) != 2 || got[0] != "bob") {
			t.Fatalf("2nd score event: %v", got)
		}
	}
	ev := next(t, events)
	if ev.name != "chat" || !strings.Contains(ev.data, "<b>bob</b> gg ann") || !strings.HasPrefix(ev.data, "<li") {
		t.Fatalf("chat event: %s\n%s", ev.name, ev.data)
	}
}

// A lone CR ends a line in an event stream. Chat text with one must not be
// able to start a new "event:" or "data:" field.
func TestWriteEventNeutralisesCR(t *testing.T) {
	var buf strings.Builder
	var b bytes.Buffer
	if err := render(&b, "message", &Message{ID: "1-0", Name: "ann", Text: "a\rdata: <img src=x onerror=alert(1)>\revent: score\rx"}); err != nil {
		t.Fatal(err)
	}
	writeEvent(&buf, "chat", b.Bytes())
	if strings.ContainsRune(buf.String(), '\r') {
		t.Fatalf("CR reached the event stream: %q", buf.String())
	}
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if !strings.HasPrefix(line, "data: ") && line != "event: chat" {
			t.Fatalf("unexpected stream line %q", line)
		}
	}
}

// Names are unauthenticated, so the limit must not reset when a client logs in
// again under another name: the per-IP counter still applies.
func TestRateLimitSurvivesNewName(t *testing.T) {
	srv, s := newTestServer(t)
	s.SessionLimit.N, s.IPLimit.N = 2, 3
	first := newBrowser(t, srv)
	first.login("ann")
	for i, want := range []int{200, 200, 429} {
		if code, _ := first.post("/chat", url.Values{"text": {"hi"}}); code != want {
			t.Fatalf("ann message %d: %d, want %d", i+1, code, want)
		}
	}
	second := newBrowser(t, srv) // same IP, fresh session, new name
	second.login("ann2")
	for i, want := range []int{200, 429} {
		if code, _ := second.post("/chat", url.Values{"text": {"hi"}}); code != want {
			t.Fatalf("ann2 message %d: %d, want %d (per-IP limit)", i+1, code, want)
		}
	}
}

func TestLoginLimitPerIP(t *testing.T) {
	srv, s := newTestServer(t)
	s.LoginLimit.N = 2
	for i, want := range []int{200, 200, 429} {
		b := newBrowser(t, srv)
		code, body := b.post("/login", url.Values{"name": {fmt.Sprint("p", i)}})
		if code != want {
			t.Fatalf("login %d: %d, want %d", i+1, code, want)
		}
		if want == 429 && !strings.Contains(body, "Too many logins") {
			t.Fatal("429 page has no message")
		}
	}
}

func TestBodyLimit(t *testing.T) {
	srv, _ := newTestServer(t)
	b := newBrowser(t, srv)
	b.login("ann")
	// io.MultiReader hides the length, so the body is sent chunked: only
	// MaxBytesReader, not a Content-Length check, can stop it.
	big := io.MultiReader(strings.NewReader("text="), strings.NewReader(strings.Repeat("a", 1<<20)))
	req, _ := http.NewRequest("POST", srv.URL+"/chat", big)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := b.http.Do(req)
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
			h := NewWeb(s, tc.proxy).Handler()
			for _, path := range []string{"/login", "/logout"} {
				req := httptest.NewRequest("POST", path, strings.NewReader("name=ann"))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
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
