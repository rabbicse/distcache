// Tests for the built-in docs: the Docs menu in the top bar, Getting
// started, the guide index and every guide page render behind login, carry
// this server's address, never the password, and survive a hostile Host
// header; the menu script is served.

package web

import (
	"html"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func TestDocs_PagesRender(t *testing.T) {
	e := newConsoleEnv(t)
	body := connectBody(t, e.c, "/docs", "localhost:7380", e.ck)
	for _, g := range docGuides {
		if !strings.Contains(body, `href="/docs/`+g.Slug+`"`) || !strings.Contains(body, g.Title) {
			t.Errorf("index lacks %s", g.Slug)
		}
		if e.c.tmpl.Lookup("guide-"+g.Slug) == nil {
			t.Errorf("no template guide-%s", g.Slug)
		}
		gb := connectBody(t, e.c, "/docs/"+g.Slug, "localhost:7380", e.ck)
		if !strings.Contains(gb, "<h1>"+g.Title+"</h1>") || !strings.Contains(gb, `href="`+g.Source+`"`) || !strings.Contains(gb, `class="docs-article"`) {
			t.Errorf("%s: title, source link or article missing", g.Slug)
		}
		if !strings.Contains(gb, `<h2 id=`) {
			t.Errorf("%s: no sections", g.Slug)
		}
		if !strings.Contains(gb, `id="nav-docs" data-current="true"`) {
			t.Errorf("%s: Docs menu not current", g.Slug)
		}
		// Every outline entry lands on a heading of the page, and the index
		// card lists it.
		if len(g.Sections) == 0 {
			t.Errorf("%s: no sections for the outline", g.Slug)
		}
		for _, s := range g.Sections {
			if !strings.Contains(gb, `<h2 id="`+s.ID+`">`+s.Title+`</h2>`) || !strings.Contains(gb, `<a href="#`+s.ID+`">`+s.Title+`</a>`) {
				t.Errorf("%s: section #%s missing from the page or its outline", g.Slug, s.ID)
			}
			if !strings.Contains(body, s.Title) {
				t.Errorf("index card of %s lacks section %q", g.Slug, s.Title)
			}
		}
	}
	for _, p := range []string{"/docs/start", "/docs"} {
		pb := connectBody(t, e.c, p, "localhost:7380", e.ck)
		for _, js := range []string{"connect.js", "docs.js", "highlight.js"} {
			if !strings.Contains(pb, `/static/`+js+`?v=`) {
				t.Errorf("%s does not load %s", p, js)
			}
		}
	}
	for _, js := range []string{"docs.js", "highlight.js"} {
		rec := connectGet(e.c, "/static/"+js, "localhost:7380", nil)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
			t.Errorf("%s: %d %s", js, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	if rec := connectGet(e.c, "/docs/nope", "localhost:7380", e.ck); rec.Code != http.StatusNotFound {
		t.Errorf("/docs/nope: got %d, want 404", rec.Code)
	}
}

func TestDocs_StartStepsAndSnippets(t *testing.T) {
	e := newConsoleEnv(t)
	port := strconv.Itoa(e.c.cfg.Port)
	body := connectBody(t, e.c, "/docs/start", "cache.example.com:7380", e.ck)
	for _, id := range []string{"run", "console", "app", "commands", "tour", "production"} {
		if !strings.Contains(body, `<li id="`+id+`">`) {
			t.Errorf("step %s missing", id)
		}
	}
	for _, id := range []string{"run-docker", "run-binary", "run-compose", "cli-open", "first-strings", "first-hash", "first-list"} {
		if !strings.Contains(body, `data-copy="doc-`+id+`"`) || !strings.Contains(body, `<pre id="doc-`+id+`"`) {
			t.Errorf("snippet %s has no Copy button", id)
		}
	}
	// The ways to run it are tabs: a tab list (shown by docs.js) whose tabs
	// control panels that also stand alone without JavaScript.
	if !strings.Contains(body, `role="tablist" aria-label="Ways to run DistCache" hidden`) {
		t.Error("Run DistCache has no tab list")
	}
	for _, p := range []string{"docker", "binary", "compose"} {
		if !strings.Contains(body, `role="tab" id="run-tab-`+p+`" aria-controls="run-panel-`+p+`"`) || !strings.Contains(body, `<section class="docs-tabpanel" id="run-panel-`+p+`"`) {
			t.Errorf("tab or panel %s missing", p)
		}
	}
	// Code blocks name their language for the highlighter.
	for _, want := range []string{`<pre id="doc-run-docker" tabindex="0" data-lang="shell">`, `<pre id="doc-first-hash" tabindex="0" data-lang="redis">`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	// The "You are here" card shows both addresses.
	if !strings.Contains(body, `<dt>Console</dt><dd class="mono">http://cache.example.com:7380</dd>`) || !strings.Contains(body, `<dt>Client address (RESP)</dt><dd class="mono">cache.example.com:`+port+`</dd>`) {
		t.Error("You are here card lacks the console or client address")
	}
	for _, l := range connLangs(connTarget{Host: "h", Port: 1}) {
		if !strings.Contains(body, `href="/connect?lang=`+l.ID+`"`) {
			t.Errorf("no language link for %s", l.ID)
		}
	}
	for _, want := range []string{
		"distcache-cli -h cache.example.com -p " + port,
		"-p 127.0.0.1:" + port + ":7390",
		"http://cache.example.com:7380",
		`export REDISCLI_AUTH="$DISTCACHE_PASSWORD"`,
		"SET greeting \"hello\"\nGET greeting\nEXPIRE greeting 60",
		`href="/docs/security#password"`, `href="/docs/security#tls"`, `href="/docs/persistence#aof"`,
		`href="/docs/persistence#memory"`, `href="/docs/cluster"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	// The production links land on real anchors.
	for page, anchors := range map[string][]string{"security": {"password", "tls"}, "persistence": {"aof", "memory"}} {
		gb := connectBody(t, e.c, "/docs/"+page, "localhost:7380", e.ck)
		for _, a := range anchors {
			if !strings.Contains(gb, `id="`+a+`"`) {
				t.Errorf("/docs/%s has no #%s", page, a)
			}
		}
	}
}

func TestDocs_PasswordNeverRendered(t *testing.T) {
	e := newConsoleEnv(t) // requirepass is testPass
	paths := []string{"/docs", "/docs/start"}
	for _, g := range docGuides {
		paths = append(paths, "/docs/"+g.Slug)
	}
	for _, p := range paths {
		rec := connectGet(e.c, p, "localhost:7380", e.ck)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", p, rec.Code)
		}
		if b := rec.Body.String(); strings.Contains(b, testPass) || strings.Contains(html.UnescapeString(b), testPass) {
			t.Fatalf("%s: the password appears in the page", p)
		}
	}
	// Without a password the CLI lines send none.
	c := newOpenConsole(t, nil)
	body := connectBody(t, c, "/docs/start", "localhost:7380", nil)
	if strings.Contains(body, "REDISCLI_AUTH") {
		t.Error("passwordless server: CLI snippet exports REDISCLI_AUTH")
	}
}

func TestDocs_LoginRequired(t *testing.T) {
	e := newConsoleEnv(t)
	for _, p := range []string{"/docs", "/docs/start", "/docs/cli"} {
		rec := authedGet(e.c, p, nil, nil)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
			t.Errorf("%s without a session: got %d to %q, want 303 to /login", p, rec.Code, rec.Header().Get("Location"))
		}
	}
	rec := authedGet(e.c, "/login", nil, nil)
	if !strings.Contains(rec.Body.String(), "docs/getting-started/README.md") {
		t.Error("login page lacks the getting-started link")
	}
}

func TestDocs_HostileHostHeader(t *testing.T) {
	e := newConsoleEnv(t)
	for _, h := range []string{`evil"><script>alert(1)</script>`, `cache.example.com:<b>`, `x:1:2`, ""} {
		rec := connectGet(e.c, "/docs/start", h, e.ck)
		if rec.Code != http.StatusOK {
			t.Fatalf("Host %q: status %d", h, rec.Code)
		}
		b := rec.Body.String()
		if strings.Contains(b, "<script>alert") || strings.Contains(html.UnescapeString(b), ":<b>") {
			t.Errorf("Host %q reached the page", h)
		}
	}
	// A bad port falls back to web-port.
	b := connectBody(t, e.c, "/docs/start", "cache.example.com:<b>", e.ck)
	if !strings.Contains(b, "http://cache.example.com:"+strconv.Itoa(e.c.cfg.WebPort)) {
		t.Error("bad Host port: no fallback to web-port")
	}
}

func TestDocs_NavMenu(t *testing.T) {
	e := newConsoleEnv(t)
	body := connectBody(t, e.c, "/", "localhost:7380", e.ck)
	for _, want := range []string{
		`<details class="nav-menu" id="nav-docs">`, "<summary>Docs</summary>",
		`href="/docs/start"`, `href="/connect"`, `href="/docs"`,
		"docs/getting-started/README.md", `/static/nav.js?v=`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard: missing %q", want)
		}
	}
	if strings.Contains(body, `<a href="/connect">Connect</a>`) {
		t.Error("separate top-level Connect link still present")
	}
	if !strings.Contains(body, `<a href="/docs/start"><b>Getting started</b></a>`) {
		t.Error("welcome strip lacks Getting started")
	}
	if !strings.Contains(body, `<a href="/connect"><b>Connect your app</b></a>`) {
		t.Error("welcome strip lacks Connect your app")
	}
	// The current page is marked inside the menu.
	start := connectBody(t, e.c, "/docs/start", "localhost:7380", e.ck)
	if !strings.Contains(start, `<a href="/docs/start" aria-current="page"><b>Getting started</b>`) {
		t.Error("Getting started not current in the menu")
	}

	rec := connectGet(e.c, "/static/nav.js", "localhost:7380", nil)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("nav.js: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if js := rec.Body.String(); !strings.Contains(js, `"Escape"`) || !strings.Contains(js, "focusin") {
		t.Error("nav.js lacks Escape or outside-focus handling")
	}
	if strings.Contains(body, "<script>") || strings.Contains(body, " style=") {
		t.Error("inline script or style on the page")
	}
}
