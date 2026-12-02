// This file tests the console access rule: without a password the console
// answers only browsers on the same machine, and a password always requires
// login.
package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
)

const remoteMessage = "This console only answers browsers on the same machine until a password is set. Set requirepass (for example --requirepass &lt;password&gt;) and log in."

// newOpenConsole builds a console with no password; mutate may adjust the config.
func newOpenConsole(t *testing.T, mutate func(*config.Config)) *Console {
	t.Helper()
	cfg := config.Default()
	if mutate != nil {
		mutate(cfg)
	}
	c, err := New(Options{Config: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// accessGet serves GET path from remote with extra headers.
func accessGet(c *Console, path, remote string, hdr map[string]string, ck *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.RemoteAddr = remote
	r.Host = "localhost:7380"
	for k, v := range hdr {
		if k == "Host" {
			r.Host = v
			continue
		}
		r.Header.Set(k, v)
	}
	if ck != nil {
		r.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	c.Handler().ServeHTTP(rec, r)
	return rec
}

func wantForbidden(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got status %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), remoteMessage) {
		t.Errorf("body lacks the refusal message: %s", rec.Body.String())
	}
}

func TestAccess_LocalWithoutPasswordGetsConsole(t *testing.T) {
	c := newOpenConsole(t, nil)
	rec := accessGet(c, "/", "127.0.0.1:5000", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got status %d, want 200", rec.Code)
	}
	if findCookie(rec.Result().Cookies(), sessionCookie) == nil {
		t.Error("no session cookie issued")
	}
}

func TestAccess_LocalLoginRedirectsHome(t *testing.T) {
	c := newOpenConsole(t, nil)
	rec := accessGet(c, "/login", "127.0.0.1:5000", nil, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("got %d to %q, want 303 to /", rec.Code, rec.Header().Get("Location"))
	}
}

func TestAccess_RemoteWithoutPasswordForbidden(t *testing.T) {
	for _, insecure := range []bool{false, true} {
		c := newOpenConsole(t, func(cfg *config.Config) { cfg.WebInsecure = insecure })
		for _, path := range []string{"/", "/login"} {
			wantForbidden(t, accessGet(c, path, "192.0.2.1:5000", nil, nil))
		}
	}
}

func TestAccess_ForwardedHeaderIsRemote(t *testing.T) {
	c := newOpenConsole(t, nil)
	for _, h := range []map[string]string{
		{"X-Forwarded-For": "127.0.0.1"},
		{"Forwarded": "for=127.0.0.1"},
	} {
		wantForbidden(t, accessGet(c, "/", "127.0.0.1:5000", h, nil))
	}
}

func TestAccess_TrustedProxyUsesForwardedAddress(t *testing.T) {
	c := newOpenConsole(t, func(cfg *config.Config) { cfg.WebTrustedProxy = []string{"10.0.0.1"} })
	if rec := accessGet(c, "/", "10.0.0.1:5000", map[string]string{"X-Forwarded-For": "127.0.0.1"}, nil); rec.Code != http.StatusOK {
		t.Errorf("forwarded loopback: got %d, want 200", rec.Code)
	}
	wantForbidden(t, accessGet(c, "/", "10.0.0.1:5000", map[string]string{"X-Forwarded-For": "192.0.2.9"}, nil))
}

func TestAccess_LoopbackForms(t *testing.T) {
	c := newOpenConsole(t, nil)
	for _, remote := range []string{"[::1]:5000", "[::ffff:127.0.0.1]:5000"} {
		if rec := accessGet(c, "/", remote, nil, nil); rec.Code != http.StatusOK {
			t.Errorf("%s: got %d, want 200", remote, rec.Code)
		}
	}
}

func TestAccess_PasswordSetEndsPasswordlessSessions(t *testing.T) {
	c := newOpenConsole(t, nil)
	ck := findCookie(accessGet(c, "/", "127.0.0.1:5000", nil, nil).Result().Cookies(), sessionCookie)
	if ck == nil {
		t.Fatal("no session cookie")
	}
	if err := c.cfg.Set("requirepass", "pw", true); err != nil {
		t.Fatal(err)
	}
	rec := accessGet(c, "/", "127.0.0.1:5000", nil, ck)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("got %d to %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
	}
	c.authMu.Lock()
	_, alive := c.sessions[ck.Value]
	c.authMu.Unlock()
	if alive {
		t.Error("passwordless session survived requirepass")
	}
	// The stale cookie must not trap /login in a redirect loop.
	if rec := accessGet(c, "/login", "127.0.0.1:5000", nil, ck); rec.Code != http.StatusOK {
		t.Errorf("/login with stale cookie: got %d, want 200", rec.Code)
	}
}

func TestAccess_PasswordRequiresLoginEverywhere(t *testing.T) {
	c := newOpenConsole(t, func(cfg *config.Config) {
		if err := cfg.Set("requirepass", "pw", true); err != nil {
			t.Fatal(err)
		}
	})
	for _, remote := range []string{"127.0.0.1:5000", "192.0.2.1:5000"} {
		rec := accessGet(c, "/", remote, nil, nil)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
			t.Errorf("%s: got %d to %q, want 303 to /login", remote, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestAccess_StartWarnsOnNonLoopbackBindWithoutPassword(t *testing.T) {
	for _, tc := range []struct {
		bind string
		want bool
	}{{"127.0.0.1", false}, {"0.0.0.0", true}} {
		log, lb := newBufLogger()
		cfg := config.Default()
		cfg.WebBind, cfg.WebPort, cfg.WebTLS, cfg.WebInsecure = tc.bind, 0, "off", true
		cfg.Dir = t.TempDir()
		c, err := New(Options{Config: cfg, Log: log})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
		got := strings.Contains(lb.String(), "web console answers only this machine until requirepass is set")
		if got != tc.want {
			t.Errorf("bind %s: warned=%v, want %v", tc.bind, got, tc.want)
		}
	}
}

func TestAccess_HostHeaderMustNameThisMachine(t *testing.T) {
	c := newOpenConsole(t, func(cfg *config.Config) { cfg.WebTLSHosts = []string{"Console.Example"} })
	wantForbidden(t, accessGet(c, "/", "127.0.0.1:5000", map[string]string{"Host": "evil.example:7380"}, nil))
	wantForbidden(t, accessGet(c, "/login", "127.0.0.1:5000", map[string]string{"Host": "evil.example"}, nil))
	for _, h := range []string{"localhost:7380", "LOCALHOST", "127.0.0.1:7380", "127.9.9.9", "[::1]:7380", "[::1]", "console.example:7380"} {
		if rec := accessGet(c, "/", "127.0.0.1:5000", map[string]string{"Host": h}, nil); rec.Code != http.StatusOK {
			t.Errorf("Host %s: got %d, want 200", h, rec.Code)
		}
	}
}

func TestAccess_LoopbackTrustedProxyDoesNotFailOpen(t *testing.T) {
	c := newOpenConsole(t, func(cfg *config.Config) { cfg.WebTrustedProxy = []string{"127.0.0.1"} })
	for _, h := range []map[string]string{
		{"Forwarded": "for=192.0.2.9"},
		{"X-Forwarded-For": "unknown"},
		{"X-Forwarded-For": "127.0.0.1", "Forwarded": "for=192.0.2.9"},
		nil,
	} {
		wantForbidden(t, accessGet(c, "/", "127.0.0.1:5000", h, nil))
	}
	if rec := accessGet(c, "/", "127.0.0.1:5000", map[string]string{"X-Forwarded-For": "::1"}, nil); rec.Code != http.StatusOK {
		t.Errorf("forwarded loopback: got %d, want 200", rec.Code)
	}
}
