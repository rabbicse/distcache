//go:build smoke

// This file holds the smoke test: RESP, web console, login, key page, one
// confirmed edit, the Server pages and a one-second Monitor against a running
// server, or against one it builds and starts.
// SMOKE_ADDR, SMOKE_WEB_URL, SMOKE_PASSWORD and SMOKE_INSECURE_TLS select the target.
// With SMOKE_PASSWORD_FROM_LOGS=1 the password is the generated one in the
// startup banner of the server log saved in SMOKE_LOGS_FILE (docker logs
// output), and the test first checks that a client without AUTH is refused.

package smoke_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// maxRun is the time the whole smoke run must stay under.
const maxRun = 30 * time.Second

var (
	// confirmIDRe finds the confirm id in the fragment POST /key/edit returns.
	confirmIDRe = regexp.MustCompile(`name="id" value="([^"]+)"`)
	// oldSumRe finds the guard checksum in an edit form.
	oldSumRe = regexp.MustCompile(`name="oldsum" value="([^"]+)"`)
	// csrfRe finds the session CSRF token in the page's hx-headers attribute.
	csrfRe = regexp.MustCompile(`hx-headers="([^"]*)"`)
	// loginCSRFRe finds the login form's hidden csrf field.
	loginCSRFRe = regexp.MustCompile(`name="csrf" value="([^"]+)"`)
	// monitorStreamRe finds the stream path in the fragment POST /server/monitor/start returns.
	monitorStreamRe = regexp.MustCompile(`sse-connect="(/events/monitor\?t=[^"]+)"`)
)

// generatedPasswordLineRe finds the banner line that holds the generated
// password: 64 lowercase hex characters alone on a line, indented.
var generatedPasswordLineRe = regexp.MustCompile(`(?m)^[ \t]+([0-9a-f]{64})[ \t]*\r?$`)

// passwordFromLogs returns the generated password printed in the banner of
// the server log at path.
func passwordFromLogs(t *testing.T, path string) string {
	t.Helper()
	if path == "" {
		t.Fatal("SMOKE_PASSWORD_FROM_LOGS=1 needs SMOKE_LOGS_FILE")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := generatedPasswordLineRe.FindSubmatch(data)
	if m == nil {
		t.Fatalf("no generated password banner line in %s", path)
	}
	return string(m[1])
}

// target is the server under test.
type target struct {
	addr     string // RESP host:port
	webURL   string // console base URL, no trailing slash
	password string
	insecure bool // accept a self-signed console certificate
}

// freePort returns a TCP port that was free a moment ago.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// startLocal builds distcache-server and starts it on free ports.
func startLocal(t *testing.T) target {
	t.Helper()
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "distcache-server")
	build := exec.Command("go", "build", "-o", bin, "./src/cmd/distcache-server")
	build.Dir = filepath.Join("..", "..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	port, web := freePort(t), freePort(t)
	cmd := exec.Command(bin, "--port", fmt.Sprint(port), "--web-port", fmt.Sprint(web),
		"--dir", tmp, "--enable-debug-command", "no")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	tg := target{addr: fmt.Sprintf("127.0.0.1:%d", port), webURL: fmt.Sprintf("http://127.0.0.1:%d", web)}
	for i := 0; i < 100; i++ {
		if c, err := testutil.Dial(tg.addr); err == nil {
			_ = c.Close()
			return tg
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("server did not start")
	return tg
}

// targetFromEnv reads the SMOKE_* variables, or starts a local server.
func targetFromEnv(t *testing.T) target {
	if addr := os.Getenv("SMOKE_ADDR"); addr != "" {
		password := os.Getenv("SMOKE_PASSWORD")
		if os.Getenv("SMOKE_PASSWORD_FROM_LOGS") == "1" {
			password = passwordFromLogs(t, os.Getenv("SMOKE_LOGS_FILE"))
		}
		return target{
			addr:     addr,
			webURL:   strings.TrimRight(os.Getenv("SMOKE_WEB_URL"), "/"),
			password: password,
			insecure: os.Getenv("SMOKE_INSECURE_TLS") == "1",
		}
	}
	return startLocal(t)
}

// browser is a minimal console client: cookies kept, redirects not followed.
type browser struct {
	t    *testing.T
	base string
	hc   *http.Client
	csrf string // session token for POSTs
}

// newBrowser returns a client for the console at tg.
func newBrowser(t *testing.T, tg target) *browser {
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: tg.insecure}} //nolint:gosec // opt-in for the container's self-signed certificate
	return &browser{t: t, base: tg.webURL, hc: &http.Client{
		Jar: jar, Transport: tr, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// do sends req and returns the status and body.
func (b *browser) do(req *http.Request) (int, string, *http.Response) {
	b.t.Helper()
	resp, err := b.hc.Do(req)
	if err != nil {
		b.t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp
}

// get fetches path.
func (b *browser) get(path string) (int, string) {
	b.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, b.base+path, nil)
	code, body, _ := b.do(req)
	return code, body
}

// post sends a form with the session CSRF token as an htmx request would.
func (b *browser) post(path string, form url.Values) (int, string) {
	b.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, b.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-CSRF-Token", b.csrf)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("Origin", b.base)
	code, body, _ := b.do(req)
	return code, body
}

// login signs in with password and returns the status of the login POST.
func (b *browser) login(password string) int {
	b.t.Helper()
	code, page := b.get("/login")
	if code != 200 {
		b.t.Fatalf("GET /login: %d", code)
	}
	m := loginCSRFRe.FindStringSubmatch(page)
	if m == nil {
		b.t.Fatal("login page has no csrf field")
	}
	form := url.Values{"csrf": {html.UnescapeString(m[1])}, "username": {"default"}, "password": {password}}
	req, _ := http.NewRequest(http.MethodPost, b.base+"/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", b.base)
	status, _, _ := b.do(req)
	return status
}

// readCSRF takes the session token from a console page's hx-headers.
func (b *browser) readCSRF(page string) {
	b.t.Helper()
	m := csrfRe.FindStringSubmatch(page)
	if m == nil {
		b.t.Fatal("page has no hx-headers")
	}
	tok := regexp.MustCompile(`"X-CSRF-Token"\s*:\s*"([^"]+)"`).FindStringSubmatch(html.UnescapeString(m[1]))
	if tok == nil {
		b.t.Fatalf("no CSRF token in %q", m[1])
	}
	b.csrf = tok[1]
}

// openStream opens the event stream at path with the browser's session and
// returns its response; the caller closes the body. cancel ends the request.
func (b *browser) openStream(path string, timeout time.Duration) (*http.Response, context.CancelFunc) {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.base+path, nil)
	if err != nil {
		cancel()
		b.t.Fatal(err)
	}
	resp, err := (&http.Client{Jar: b.hc.Jar, Transport: b.hc.Transport}).Do(req)
	if err != nil {
		cancel()
		b.t.Fatalf("GET %s: %v", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		cancel()
		b.t.Fatalf("GET %s: %d", path, resp.StatusCode)
	}
	return resp, cancel
}

// TestSmoke runs the smoke steps in order; the first failure stops the run.
func TestSmoke(t *testing.T) {
	start := time.Now()
	tg := targetFromEnv(t)
	if os.Getenv("SMOKE_PASSWORD_FROM_LOGS") == "1" {
		pre := testutil.MustDial(t, tg.addr)
		if got := pre.DoS("GET", "smoke:noauth"); got != "-NOAUTH Authentication required." {
			t.Fatalf("GET without AUTH: %s, want -NOAUTH Authentication required.", got)
		}
		_ = pre.Close()
	}
	c := testutil.MustDial(t, tg.addr)
	if tg.password != "" {
		if got := c.DoS("AUTH", tg.password); got != "+OK" {
			t.Fatalf("AUTH: %s", got)
		}
	}
	rb := make([]byte, 6)
	_, _ = rand.Read(rb)
	prefix := "smoke:" + hex.EncodeToString(rb)
	hashKey := prefix + ":h"
	deleteAll := func() {
		v, err := c.Do("KEYS", prefix+"*")
		if err != nil {
			return
		}
		for _, k := range v.Elems {
			_, _ = c.Do("DEL", string(k.Str))
		}
	}
	t.Cleanup(deleteAll)

	step := func(name string, f func(t *testing.T)) {
		if !t.Run(name, f) {
			t.FailNow()
		}
	}
	web := newBrowser(t, tg)

	step("resp", func(t *testing.T) {
		if got := c.DoS("PING"); got != "+PONG" {
			t.Fatalf("PING: %s", got)
		}
		k := prefix + ":s"
		if got := c.DoS("SET", k, "v"); got != "+OK" {
			t.Fatalf("SET: %s", got)
		}
		if got := c.DoS("GET", k); got != `"v"` {
			t.Fatalf("GET: %s", got)
		}
		if got := c.DoS("DEL", k); got != ":1" {
			t.Fatalf("DEL: %s", got)
		}
	})
	step("console-up", func(t *testing.T) {
		// Without a password /login redirects to the console itself.
		code, _ := web.get("/login")
		if code == http.StatusSeeOther {
			code, _ = web.get("/")
		}
		if code != 200 {
			t.Fatalf("console answered %d, want 200", code)
		}
	})
	step("login", func(t *testing.T) {
		if tg.password != "" {
			if code := web.login(tg.password); code != http.StatusSeeOther {
				t.Fatalf("POST /login: %d, want 303", code)
			}
		}
		code, page := web.get("/")
		if code != 200 {
			t.Fatalf("GET / after login: %d", code)
		}
		web.readCSRF(page)
	})
	enc := base64.RawURLEncoding.EncodeToString([]byte(hashKey))
	step("key-page", func(t *testing.T) {
		if got := c.DoS("HSET", hashKey, "f", "old"); got != ":1" {
			t.Fatalf("HSET: %s", got)
		}
		code, page := web.get("/key?k=" + enc)
		if code != 200 || !strings.Contains(page, ">f<") && !strings.Contains(page, "f</") {
			t.Fatalf("GET /key: %d, field not shown", code)
		}
	})
	step("edit", func(t *testing.T) {
		q := url.Values{"k": {enc}, "kind": {"hash"}, "field": {"f"}, "db": {"0"}}
		code, form := web.get("/key/form?" + q.Encode())
		sum := oldSumRe.FindStringSubmatch(form)
		if code != 200 || sum == nil {
			t.Fatalf("GET /key/form: %d, no oldsum", code)
		}
		code, frag := web.post("/key/edit", url.Values{"k": {enc}, "db": {"0"}, "kind": {"hash-set"}, "field": {"f"}, "value": {"new"}, "oldsum": {html.UnescapeString(sum[1])}})
		id := confirmIDRe.FindStringSubmatch(frag)
		if code != 200 || id == nil {
			t.Fatalf("POST /key/edit: %d, no confirm id", code)
		}
		if code, body := web.post("/key/confirm", url.Values{"id": {html.UnescapeString(id[1])}}); code != 200 {
			t.Fatalf("POST /key/confirm: %d %s", code, body)
		}
		if got := c.DoS("HGET", hashKey, "f"); got != `"new"` {
			t.Fatalf("HGET after edit: %s, want \"new\"", got)
		}
	})
	step("server-pages", func(t *testing.T) {
		for _, p := range []string{"/server/slowlog", "/server/clients", "/server/config", "/server/replication", "/server/monitor"} {
			if code, _ := web.get(p); code != 200 {
				t.Errorf("GET %s: %d, want 200", p, code)
			}
		}
	})
	step("monitor", func(t *testing.T) {
		code, frag := web.post("/server/monitor/start", url.Values{"limit": {"1"}})
		m := monitorStreamRe.FindStringSubmatch(frag)
		if code != 200 || m == nil {
			t.Fatalf("POST /server/monitor/start: %d, no stream path", code)
		}
		resp, cancel := web.openStream(html.UnescapeString(m[1]), 3*time.Second)
		defer cancel()
		defer resp.Body.Close()
		// The first bytes arrive, then the one-second run ends with a stopped event.
		sc := bufio.NewScanner(resp.Body)
		if !sc.Scan() {
			t.Fatalf("no bytes from the stream: %v", sc.Err())
		}
		for sc.Scan() {
			if sc.Text() == "event: stopped" {
				return
			}
		}
		t.Fatalf("no `event: stopped` within 3 s (stream error: %v)", sc.Err())
	})
	step("cleanup", func(t *testing.T) {
		deleteAll()
		if got := c.DoS("EXISTS", hashKey); got != ":0" {
			t.Fatalf("key left behind: %s", got)
		}
	})
	if d := time.Since(start); d >= maxRun {
		t.Fatalf("smoke took %s, want < 30s", d)
	}
}
