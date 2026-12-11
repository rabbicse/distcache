// Tests for the console's HTTP server: security headers, embedded static
// assets, navigation, panic recovery, unknown routes and the listener
// lifecycle.

package web

import (
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
)

const wantCSP = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; frame-ancestors 'none'"

func newTestConsole(t *testing.T) *Console {
	t.Helper()
	cfg := config.Default()
	if err := cfg.Set("requirepass", testPass, true); err != nil {
		t.Fatal(err)
	}
	c, err := New(Options{Config: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestServer_SecurityHeaders(t *testing.T) {
	h := newTestConsole(t).Handler()
	for _, tc := range []struct {
		name, path string
		noStore    bool
	}{
		{"static", "/static/app.css", false},
		{"login", "/login", true},
		{"notfound", "/nope", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := get(t, h, tc.path)
			hd := rec.Header()
			if got := hd.Get("Content-Security-Policy"); got != wantCSP {
				t.Errorf("CSP: got %q, want %q", got, wantCSP)
			}
			if got := hd.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options: got %q, want nosniff", got)
			}
			if got := hd.Get("Referrer-Policy"); got != "no-referrer" {
				t.Errorf("Referrer-Policy: got %q, want no-referrer", got)
			}
			if got := hd.Get("Cache-Control") == "no-store"; got != tc.noStore {
				t.Errorf("no-store: got %v, want %v", got, tc.noStore)
			}
		})
	}
}

func TestServer_StaticAssetsEmbedded(t *testing.T) {
	h := newTestConsole(t).Handler()
	for path, ct := range map[string]string{
		"/static/htmx.min.js":     "text/javascript; charset=utf-8",
		"/static/htmx-ext-sse.js": "text/javascript; charset=utf-8",
		"/static/app.css":         "text/css; charset=utf-8",
		"/static/logo-mark.svg":   "image/svg+xml",
	} {
		rec := get(t, h, path)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: got status %d, want 200", path, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != ct {
			t.Errorf("%s: got Content-Type %q, want %q", path, got, ct)
		}
	}
}

func TestServer_PagesRenderNav(t *testing.T) {
	e := newConsoleEnv(t)
	c, ck := e.c, e.ck
	for _, p := range []string{"/", "/keys", "/keyspace", "/explore", "/console", "/pubsub"} {
		rec := authedGet(c, p, ck, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: got status %d, want 200", p, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{"Dashboard", "Keys", "Keyspace", "Explore", "Console", "Pub/Sub", "Logout", "logo-mark.svg"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: body missing %q", p, want)
			}
		}
		for _, href := range []string{"/", "/keys", "/keyspace", "/explore", "/console", "/pubsub"} {
			if !strings.Contains(body, `<a href="`+href+`"`) {
				t.Errorf("%s: nav missing link to %s", p, href)
			}
		}
	}
}

func TestServer_PanicRecovered(t *testing.T) {
	c := newTestConsole(t)
	c.mux.HandleFunc("GET /boom", func(http.ResponseWriter, *http.Request) { panic("boom") })
	h := c.Handler()
	ck := loginCookieOK(t, c)
	if rec := authedGet(c, "/boom", ck, nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("panic route: got status %d, want 500", rec.Code)
	}
	rec := authedGet(c, "/boom", ck, nil)
	body := strings.ToLower(rec.Body.String())
	if strings.Contains(body, "goroutine") || strings.Contains(body, "panic") || strings.Contains(body, ".go:") {
		t.Errorf("panic response leaks stack text: %q", body)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != wantCSP {
		t.Errorf("CSP on 500: got %q, want %q", got, wantCSP)
	}
	if rec := get(t, h, "/login"); rec.Code != http.StatusOK {
		t.Fatalf("after panic: got status %d, want 200", rec.Code)
	}
}

func TestServer_UnknownRoute404(t *testing.T) {
	c := newTestConsole(t)
	rec := authedGet(c, "/does/not/exist", loginCookieOK(t, c), nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got status %d, want 404", rec.Code)
	}
}

func TestServer_StartCloseAddr(t *testing.T) {
	cfg := config.Default()
	cfg.WebBind, cfg.WebPort, cfg.WebTLS, cfg.WebInsecure = "127.0.0.1", 0, "off", true
	c, err := New(Options{Config: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	resp, err := http.Get("http://" + c.Addr() + "/login")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("got status %d, want 200", resp.StatusCode)
	}
}

func TestServer_StaticDirectoryListing404(t *testing.T) {
	h := newTestConsole(t).Handler()
	for _, p := range []string{"/static/", "/static/sub/"} {
		if rec := get(t, h, p); rec.Code != http.StatusNotFound {
			t.Errorf("%s: got status %d, want 404", p, rec.Code)
		}
	}
}

func TestServer_CloseFreesPort(t *testing.T) {
	cfg := config.Default()
	cfg.WebBind, cfg.WebPort, cfg.WebTLS, cfg.WebInsecure = "127.0.0.1", 0, "off", true
	c, err := New(Options{Config: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	addr := c.Addr()
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("re-listen %s: %v", addr, err)
	}
	_ = ln.Close()
}

// TestStatic_VersionedAssets checks that pages link to versioned assets and
// that only the current version is cached long term.
func TestStatic_VersionedAssets(t *testing.T) {
	if !strings.HasPrefix(assetURL("app.css"), "/static/app.css?v=") || len(assetVersion) != 12 {
		t.Fatalf("assetURL = %q", assetURL("app.css"))
	}
	if hashStatic(staticFS) != assetVersion {
		t.Fatal("hashStatic is not stable")
	}
	h := staticHandler(mustSub(t))
	for _, tc := range []struct{ url, want string }{
		{"/app.css?v=" + assetVersion, "public, max-age=31536000, immutable"},
		{"/app.css?v=old", "no-cache"},
		{"/app.css", "no-cache"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.url, nil))
		if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != tc.want {
			t.Errorf("%s: code %d, Cache-Control %q, want %q", tc.url, rec.Code, rec.Header().Get("Cache-Control"), tc.want)
		}
	}
}

func mustSub(t *testing.T) fs.FS {
	t.Helper()
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		t.Fatal(err)
	}
	return sub
}
