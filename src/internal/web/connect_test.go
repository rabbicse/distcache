// Tests for the Connect page: every language renders with its blocks, the
// snippets carry the address the browser used and the server's RESP port, a
// hostile Host header never reaches the page, the password never appears,
// auth lines follow requirepass, the cluster variant opens in cluster mode
// and the copy script is served.

package web

import (
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
)

// connectGet serves GET path with the given Host header as the session
// behind ck (nil for none), from a loopback client.
func connectGet(c *Console, path, host string, ck *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.RemoteAddr = "127.0.0.1:5000"
	r.Host = host
	if ck != nil {
		r.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	c.Handler().ServeHTTP(rec, r)
	return rec
}

// connectBody returns the unescaped Connect page body, failing on a non-200.
func connectBody(t *testing.T, c *Console, path, host string, ck *http.Cookie) string {
	t.Helper()
	rec := connectGet(c, path, host, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s (Host %s): status %d", path, host, rec.Code)
	}
	return html.UnescapeString(rec.Body.String())
}

func TestConnect_EveryLanguageRenders(t *testing.T) {
	e := newConsoleEnv(t)
	body := connectBody(t, e.c, "/connect", "localhost:7380", e.ck)
	if !strings.Contains(body, `<a href="/connect" aria-current="page"><b>Connect your app</b>`) || !strings.Contains(body, `id="nav-docs" data-current="true"`) {
		t.Error("Connect entry of the Docs menu not current")
	}
	langs := connLangs(connTarget{Host: "localhost", Port: 7390, Auth: true})
	want := []string{"go", "java", "kotlin", "python", "node", "php", "ruby", "rust", "csharp",
		"spring-boot", "laravel", "rails", "aspnet-core", "cli", "docker"}
	if len(langs) != len(want) {
		t.Fatalf("got %d panels, want %d", len(langs), len(want))
	}
	for i, l := range langs {
		if l.ID != want[i] {
			t.Errorf("panel %d: got %s, want %s", i, l.ID, want[i])
		}
		if !strings.Contains(body, `id="lang-`+l.ID+`"`) || !strings.Contains(body, `href="/connect?lang=`+l.ID+`"`) {
			t.Errorf("%s: panel or picker link missing", l.ID)
		}
		if len(l.Blocks) == 0 {
			t.Errorf("%s: no blocks", l.ID)
		}
		for _, b := range append(l.Blocks, derefBlock(l.Cluster)...) {
			if b.Code == "" || !strings.Contains(body, `id="`+b.ID+`"`) || !strings.Contains(body, `data-copy="`+b.ID+`"`) {
				t.Errorf("%s: block %q missing or empty", l.ID, b.Title)
			}
			if strings.Contains(b.Code, codeSkip) {
				t.Errorf("%s: block %q keeps a skip marker", l.ID, b.Title)
			}
		}
		if l.Example != "" && !strings.HasPrefix(l.Example, "https://github.com/rabbicse/distcache/") {
			t.Errorf("%s: example link %s", l.ID, l.Example)
		}
		// ?lang= shows that panel and hides the default.
		pb := connectBody(t, e.c, "/connect?lang="+l.ID, "localhost:7380", e.ck)
		if strings.Contains(pb, `id="lang-`+l.ID+`" data-lang="`+l.ID+`" aria-labelledby="lang-`+l.ID+`-title" hidden`) {
			t.Errorf("?lang=%s: panel hidden", l.ID)
		}
	}
	// An unknown ?lang= falls back to Go.
	pb := connectBody(t, e.c, "/connect?lang=cobol", "localhost:7380", e.ck)
	if !strings.Contains(pb, `data-lang="go" aria-current="true"`) {
		t.Error("unknown lang: Go not current")
	}
}

// TestConnect_BlockLanguages checks every block names a language the
// highlighter knows, from its file, an install line or its panel, and that
// the page loads the highlighter and marks the code with it.
func TestConnect_BlockLanguages(t *testing.T) {
	for _, l := range connLangs(connTarget{Host: "h", Port: 1, Auth: true}) {
		for _, b := range append(l.Blocks, derefBlock(l.Cluster)...) {
			if b.LangLabel() == "" {
				t.Errorf("%s: block %q has no known language (%q)", l.ID, b.Title, b.Lang)
			}
		}
	}
	for file, want := range map[string]string{"pom.xml": "xml", "build.gradle.kts": "kotlin", ".env": "conf", "appsettings.json": "json", "src/main.rs": "rust"} {
		if got := blockLang("go", connBlock{File: file}); got != want {
			t.Errorf("blockLang(%s) = %q, want %q", file, got, want)
		}
	}
	if got := blockLang("python", connBlock{Title: "Install the client"}); got != "shell" {
		t.Errorf("install line: %q, want shell", got)
	}
	if got := blockLang("laravel", connBlock{Title: "Write a key, read it back"}); got != "php" {
		t.Errorf("Laravel code without a file: %q, want php", got)
	}
	c := newOpenConsole(t, nil)
	body := connectBody(t, c, "/connect", "localhost:7380", nil)
	for _, want := range []string{`/static/highlight.js?v=`, `<pre id="snip-go-1" tabindex="0" data-lang="go">`, `<span class="snippet-lang">Go</span>`, `class="snippet-copy" data-copy="snip-go-1"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func derefBlock(b *connBlock) []connBlock {
	if b == nil {
		return nil
	}
	return []connBlock{*b}
}

func TestConnect_HostAndPortSubstitution(t *testing.T) {
	e := newConsoleEnv(t)
	port := e.c.cfg.Port
	p := func(s string) string { return strings.ReplaceAll(s, "PORT", itoa(port)) }
	body := connectBody(t, e.c, "/connect", "cache.example.com:7380", e.ck)
	for _, want := range []string{
		p(`Addr:     "cache.example.com:PORT"`),
		p(`port=PORT`),
		`host="cache.example.com"`,
		p(`spring.data.redis.port=PORT`),
		p(`distcache-cli -h cache.example.com -p PORT GET greeting`),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "cache.example.com:7380") {
		t.Error("the web port leaked into a snippet")
	}

	// IPv6 is bracketed in host:port and URLs, bare in host fields.
	body = connectBody(t, e.c, "/connect", "[2001:db8::1]:7380", e.ck)
	for _, want := range []string{p(`"[2001:db8::1]:PORT"`), `host="2001:db8::1"`, p(`redis://[2001:db8::1]:PORT`)} {
		if !strings.Contains(body, want) {
			t.Errorf("IPv6: missing %q", want)
		}
	}

	// A server bound to one specific address is reached there.
	e.c.cfg.Bind = []string{"10.1.2.3"}
	body = connectBody(t, e.c, "/connect", "cache.example.com:7380", e.ck)
	if !strings.Contains(body, p(`"10.1.2.3:PORT"`)) || strings.Contains(body, "cache.example.com") {
		t.Error("specific bind not used")
	}
}

func itoa(n int) string { return connTarget{Port: n}.PortText() }

func TestConnect_HostileHostHeader(t *testing.T) {
	e := newConsoleEnv(t)
	fallback := "127.0.0.1:" + itoa(e.c.cfg.Port)
	for _, h := range []string{
		`evil"><script>alert(1)</script>`,
		`a b.example`,
		`x:1:2`,
		`host'quote`,
		`-bad-.example`,
		"line\nbreak",
		`[fe80::1%25eth0]:7380`,
		strings.Repeat("a", 300),
		"",
	} {
		rec := connectGet(e.c, "/connect", h, e.ck)
		if rec.Code != http.StatusOK {
			t.Fatalf("Host %q: status %d", h, rec.Code)
		}
		raw := rec.Body.String()
		if strings.Contains(raw, "<script>alert") || strings.Contains(raw, "host'quote") || strings.Contains(raw, "a b.example") {
			t.Errorf("Host %q reached the page", h)
		}
		if !strings.Contains(html.UnescapeString(raw), fallback) {
			t.Errorf("Host %q: no fallback to %s", h, fallback)
		}
	}
}

func TestConnect_RequestHost(t *testing.T) {
	for in, want := range map[string]string{
		"localhost:7380":     "localhost",
		"Cache.Example.COM":  "cache.example.com",
		"10.0.0.5:7380":      "10.0.0.5",
		"[::1]:7380":         "::1",
		"::1":                "::1",
		"[::ffff:10.0.0.1]":  "10.0.0.1",
		"evil.com:1:2":       "",
		"a_b.example":        "",
		"<x>":                "",
		"exa mple":           "",
		"[fe80::1%eth0]:1":   "",
		"label-.example.com": "",
	} {
		if got := requestHost(in); got != want {
			t.Errorf("requestHost(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"": "", "default": "", "app": "app", "svc.reader-1_x": "svc.reader-1_x", `a"b`: "", "a b": ""} {
		if got := connUser(in); got != want {
			t.Errorf("connUser(%q) = %q, want %q", in, got, want)
		}
	}
	for _, tc := range []struct {
		binds []string
		want  string
		ok    bool
	}{
		{[]string{"0.0.0.0"}, "", false},
		{[]string{"127.0.0.1", "-::1"}, "127.0.0.1", true},
		{[]string{"10.0.0.2", "::"}, "", false},
		{[]string{"* -::*"}, "", false},
		{nil, "", false},
	} {
		if got, ok := specificBind(tc.binds); got != tc.want || ok != tc.ok {
			t.Errorf("specificBind(%q) = %q %v", tc.binds, got, ok)
		}
	}
}

func TestConnect_PasswordNeverRendered(t *testing.T) {
	e := newConsoleEnv(t) // requirepass is testPass
	for _, l := range connLangs(connTarget{Host: "h", Port: 1, Auth: true}) {
		rec := connectGet(e.c, "/connect?lang="+l.ID, "localhost:7380", e.ck)
		if strings.Contains(rec.Body.String(), testPass) || strings.Contains(html.UnescapeString(rec.Body.String()), testPass) {
			t.Fatalf("%s: the password appears in the page", l.ID)
		}
	}
	body := connectBody(t, e.c, "/connect", "localhost:7380", e.ck)
	if !strings.Contains(body, "Set <code>DISTCACHE_PASSWORD</code> to your password") {
		t.Error("password note missing")
	}
	if !strings.Contains(body, `Password: os.Getenv("DISTCACHE_PASSWORD")`) {
		t.Error("Go snippet does not read DISTCACHE_PASSWORD")
	}
}

func TestConnect_AuthLinesFollowRequirepass(t *testing.T) {
	authWords := []string{"DISTCACHE_PASSWORD", "password", "Password", "REDISCLI_AUTH"}
	for _, auth := range []bool{false, true} {
		for _, l := range connLangs(connTarget{Host: "h", Port: 1, Auth: auth}) {
			if l.ID == "docker" {
				continue // the container always has a password
			}
			var code strings.Builder
			for _, b := range append(l.Blocks, derefBlock(l.Cluster)...) {
				code.WriteString(b.Code)
			}
			has := false
			for _, w := range authWords {
				has = has || strings.Contains(code.String(), w)
			}
			if has != auth {
				t.Errorf("%s with auth=%v: auth lines present=%v", l.ID, auth, has)
			}
		}
	}
	// A Go program without auth must not import os (it would not compile).
	g := goLang(connTarget{Host: "h", Port: 1})
	if strings.Contains(g.Blocks[1].Code, `"os"`) {
		t.Error("Go snippet without auth imports os")
	}

	// The page of a passwordless server says so and sends no password.
	c := newOpenConsole(t, nil)
	body := connectBody(t, c, "/connect", "localhost:7380", nil)
	if !strings.Contains(body, "This server has no password") || strings.Contains(body, `os.Getenv("DISTCACHE_PASSWORD")`) {
		t.Error("passwordless page shows auth")
	}
}

func TestConnect_ACLUserNamed(t *testing.T) {
	e := newConsoleEnv(t)
	srvDo(t, e.srv, "OK", "ACL", "SETUSER", "app", "on", ">apppw", "~app:*", "+get", "+set")
	rec := postLoginAs(t, e.c, "app", "apppw", nil)
	ck := findCookie(rec.Result().Cookies(), sessionCookie)
	if ck == nil {
		t.Fatalf("app login: %d", rec.Code)
	}
	body := connectBody(t, e.c, "/connect", "localhost:7380", ck)
	for _, want := range []string{`Username: "app"`, `username="app"`, "--user app", `<dd class="mono">app</dd>`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "apppw") {
		t.Error("the ACL password appears in the page")
	}
	// The default user is never named.
	body = connectBody(t, e.c, "/connect", "localhost:7380", e.ck)
	if strings.Contains(body, `Username: "default"`) {
		t.Error("default user named")
	}
}

func TestConnect_ClusterVariant(t *testing.T) {
	e := newConsoleEnv(t)
	body := connectBody(t, e.c, "/connect", "localhost:7380", e.ck)
	if strings.Contains(body, `<details class="connect-cluster" open>`) || !strings.Contains(body, "If you run a cluster") {
		t.Error("cluster variant open on a single server")
	}
	ce, _ := newClusterEnv(t)
	body = connectBody(t, ce.c, "/connect", "localhost:7380", ce.ck)
	for _, want := range []string{`<details class="connect-cluster" open>`, "this server runs in cluster mode", "redis.NewClusterClient", "<dd>cluster</dd>"} {
		if !strings.Contains(body, want) {
			t.Errorf("cluster mode: missing %q", want)
		}
	}
	// The cluster env's server listens, so its bound port is used.
	if !strings.Contains(body, "localhost:"+itoa(ce.c.connPort())) {
		t.Error("bound port not used")
	}
}

func TestConnect_CopyScriptServed(t *testing.T) {
	c := newOpenConsole(t, func(*config.Config) {})
	rec := connectGet(c, "/static/connect.js", "localhost:7380", nil)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("connect.js: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if b := rec.Body.String(); !strings.Contains(b, "navigator.clipboard.writeText") || !strings.Contains(b, "localStorage") {
		t.Error("connect.js lacks the clipboard or storage code")
	}
	body := connectBody(t, c, "/connect", "localhost:7380", nil)
	if !strings.Contains(body, `<script src="/static/connect.js?v=`) {
		t.Error("page does not load connect.js")
	}
	if strings.Contains(body, "<script>") {
		t.Error("inline script on the page")
	}
}
