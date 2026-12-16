// Tests for the lab's password, sessions and request guard.
package auth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/lab/internal/config"
)

// clock is a settable time source for tests.
type clock struct{ t time.Time }

// now returns the clock's current time.
func (c *clock) now() time.Time { return c.t }

// newClock returns a clock set to a fixed instant.
func newClock() *clock {
	return &clock{t: time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)}
}

// okHandler answers 200 "ok".
var okHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("ok"))
})

// newGuard returns a non-loopback guard with password "secret" on clk.
func newGuard(clk *clock) *Guard {
	return &Guard{Password: "secret", Sessions: NewSessions(clk.now), Now: clk.now}
}

// loginRequest builds a login POST with password pw from remote.
func loginRequest(pw, remote string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"password": {pw}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.RemoteAddr = remote
	return r
}

func TestEnsurePassword_GeneratesOnceWith0600(t *testing.T) {
	dir := t.TempDir()
	c := &config.Config{Listen: "0.0.0.0:7480", DataDir: filepath.Join(dir, "data")}
	path, err := EnsurePassword(c)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "data", PasswordFileName); path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := fi.Mode().Perm(); mode != 0o600 {
		t.Fatalf("mode = %o, want 600", mode)
	}
	if len(c.Password) != 43 {
		t.Fatalf("password length = %d, want 43", len(c.Password))
	}

	again := &config.Config{Listen: "0.0.0.0:7480", DataDir: filepath.Join(dir, "data")}
	path2, err := EnsurePassword(again)
	if err != nil {
		t.Fatal(err)
	}
	if path2 != path || again.Password != c.Password {
		t.Fatalf("second call: path %q, same password %v", path2, again.Password == c.Password)
	}
}

func TestEnsurePassword_LoopbackNoop(t *testing.T) {
	dir := t.TempDir()
	c := &config.Config{Listen: "127.0.0.1:7480", DataDir: dir}
	path, err := EnsurePassword(c)
	if err != nil {
		t.Fatal(err)
	}
	if path != "" || c.Password != "" {
		t.Fatalf("path %q, password set %v; want neither", path, c.Password != "")
	}
	if _, err := os.Stat(filepath.Join(dir, PasswordFileName)); !os.IsNotExist(err) {
		t.Fatalf("password file exists or stat failed: %v", err)
	}
}

func TestGuard_NoPasswordPassesThrough(t *testing.T) {
	g := &Guard{Sessions: NewSessions(nil)}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		w := httptest.NewRecorder()
		g.Wrap(okHandler).ServeHTTP(w, httptest.NewRequest(method, "/runs", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d, want 200", method, w.Code)
		}
	}
}

func TestGuard_RedirectsWithoutSession(t *testing.T) {
	g := newGuard(newClock())
	w := httptest.NewRecorder()
	g.Wrap(okHandler).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/runs", nil))
	if w.Code != http.StatusSeeOther {
		t.Fatalf("status %d, want 303", w.Code)
	}
	if loc := w.Header().Get("Location"); loc != "/login" {
		t.Fatalf("Location %q, want /login", loc)
	}

	for _, path := range []string{"/login", "/static/lab.css"} {
		w := httptest.NewRecorder()
		g.Wrap(okHandler).ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d, want 200", path, w.Code)
		}
	}
}

func TestGuard_PostWithoutSession401(t *testing.T) {
	g := newGuard(newClock())
	w := httptest.NewRecorder()
	g.Wrap(okHandler).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/runs", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", w.Code)
	}
}

func TestLogin_SetsCookie(t *testing.T) {
	g := newGuard(newClock())
	w := httptest.NewRecorder()
	g.LoginHandler(w, loginRequest("secret", "10.0.0.1:5000"))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/runs" {
		t.Fatalf("status %d Location %q, want 303 /runs", w.Code, w.Header().Get("Location"))
	}
	sc := w.Header().Get("Set-Cookie")
	for _, want := range []string{CookieName + "=", "HttpOnly", "SameSite=Strict"} {
		if !strings.Contains(sc, want) {
			t.Fatalf("Set-Cookie %q lacks %q", sc, want)
		}
	}

	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("got %d cookies, want 1", len(cookies))
	}
	r := httptest.NewRequest(http.MethodGet, "/runs", nil)
	r.AddCookie(cookies[0])
	w = httptest.NewRecorder()
	g.Wrap(okHandler).ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("with cookie: status %d, want 200", w.Code)
	}
}

func TestLogin_PacesFailures(t *testing.T) {
	clk := newClock()
	g := newGuard(clk)

	w := httptest.NewRecorder()
	g.LoginHandler(w, loginRequest("wrong", "10.0.0.1:5000"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "wrong password") {
		t.Fatalf("first try: status %d body %q", w.Code, w.Body.String())
	}

	clk.t = clk.t.Add(500 * time.Millisecond)
	w = httptest.NewRecorder()
	g.LoginHandler(w, loginRequest("wrong", "10.0.0.1:5001"))
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("second try: status %d, want 429", w.Code)
	}

	clk.t = clk.t.Add(time.Second)
	w = httptest.NewRecorder()
	g.LoginHandler(w, loginRequest("wrong", "10.0.0.1:5002"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "wrong password") {
		t.Fatalf("after 1s: status %d body %q", w.Code, w.Body.String())
	}
}

func TestGuard_ForeignOrigin403(t *testing.T) {
	g := newGuard(newClock())
	r := httptest.NewRequest(http.MethodPost, "/login", nil)
	r.Host = "127.0.0.1:7480"
	r.Header.Set("Origin", "http://evil.example")
	w := httptest.NewRecorder()
	g.Wrap(okHandler).ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", w.Code)
	}

	r = httptest.NewRequest(http.MethodPost, "/login", nil)
	r.Host = "127.0.0.1:7480"
	r.Header.Set("Origin", "http://127.0.0.1:7480")
	w = httptest.NewRecorder()
	g.Wrap(okHandler).ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("same origin: status %d, want 200", w.Code)
	}
}

func TestGuard_RebindingHost421(t *testing.T) {
	g := &Guard{Sessions: NewSessions(nil), Loopback: true}
	r := httptest.NewRequest(http.MethodGet, "/runs", nil)
	r.Host = "evil.example:7480"
	w := httptest.NewRecorder()
	g.Wrap(okHandler).ServeHTTP(w, r)
	if w.Code != http.StatusMisdirectedRequest {
		t.Fatalf("status %d, want 421", w.Code)
	}

	for _, host := range []string{"127.0.0.1:7480", "localhost:7480", "[::1]:7480", "localhost:9000", "127.0.0.1:50022", "[::1]:1", "localhost", "[::1]"} {
		r := httptest.NewRequest(http.MethodGet, "/runs", nil)
		r.Host = host
		w := httptest.NewRecorder()
		g.Wrap(okHandler).ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("Host %s: status %d, want 200", host, w.Code)
		}
	}
}

func TestSessions_Expire(t *testing.T) {
	clk := newClock()
	s := NewSessions(clk.now)
	token := s.New()
	if len(token) != 64 {
		t.Fatalf("token length %d, want 64", len(token))
	}
	clk.t = clk.t.Add(SessionLifetime)
	if !s.Valid(token) {
		t.Fatal("token invalid at exactly 12h")
	}
	clk.t = clk.t.Add(time.Second)
	if s.Valid(token) {
		t.Fatal("token still valid after 12h+1s")
	}
}

func TestLogin_ParallelWrongPasswordsEvaluatedOnce(t *testing.T) {
	g := newGuard(newClock())
	const n = 20
	var wg sync.WaitGroup
	var mu sync.Mutex
	evaluated, paced := 0, 0
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			w := httptest.NewRecorder()
			g.LoginHandler(w, loginRequest("wrong", "10.0.0.9:"+string(rune('0'+i%10))+"000"))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case w.Code == http.StatusTooManyRequests:
				paced++
			case strings.Contains(w.Body.String(), "wrong password"):
				evaluated++
			}
		}()
	}
	close(start)
	wg.Wait()
	if evaluated != 1 || paced != n-1 {
		t.Fatalf("evaluated %d, paced %d; want 1 and %d", evaluated, paced, n-1)
	}
}

func TestLogout_PostOnly(t *testing.T) {
	g := newGuard(newClock())
	w := httptest.NewRecorder()
	g.LogoutHandler(w, httptest.NewRequest(http.MethodGet, "/logout", nil))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET: status %d Allow %q, want 405 and POST", w.Code, w.Header().Get("Allow"))
	}
	token := g.Sessions.New()
	r := httptest.NewRequest(http.MethodPost, "/logout", nil)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: token})
	w = httptest.NewRecorder()
	g.LogoutHandler(w, r)
	if w.Code != http.StatusSeeOther || g.Sessions.Valid(token) {
		t.Fatalf("POST: status %d, session valid %v", w.Code, g.Sessions.Valid(token))
	}
}
