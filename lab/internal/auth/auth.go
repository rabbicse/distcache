// Package auth guards the Bench Lab web UI: it resolves or generates the
// login password, keeps login sessions, paces failed logins, and refuses
// cross-origin writes and DNS-rebinding hosts.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rabbicse/distcache/lab/internal/config"
)

// PasswordFileName is the file in the data directory that holds a generated
// password.
const PasswordFileName = "lab.password"

// SessionLifetime is how long a login session stays valid.
const SessionLifetime = 12 * time.Hour

// CookieName is the name of the session cookie.
const CookieName = "lab_session"

// failurePace is how long a client must wait after a failed login before the
// next attempt is checked.
const failurePace = time.Second

// EnsurePassword makes sure a UI reachable from other hosts has a password.
// When the listen address is not loopback and no password was given, it reads
// <DataDir>/lab.password, or creates it (mode 0600) holding 32 random bytes in
// unpadded base64url, and sets c.Password. It returns the file's path when it
// used that file and "" otherwise. The password itself is never part of an
// error.
func EnsurePassword(c *config.Config) (generatedPath string, err error) {
	if c.Loopback() || c.Password != "" {
		return "", nil
	}
	path := filepath.Join(c.DataDir, PasswordFileName)
	pw, err := readPassword(path)
	if err == nil {
		c.Password = pw
		return path, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return "", fmt.Errorf("password: %w", err)
	}
	b := make([]byte, 32)
	rand.Read(b)
	pw = base64.RawURLEncoding.EncodeToString(b)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		// Another process created it first; use that one.
		if pw, err = readPassword(path); err != nil {
			return "", err
		}
		c.Password = pw
		return path, nil
	}
	if err != nil {
		return "", fmt.Errorf("password: %w", err)
	}
	if _, err := f.WriteString(pw + "\n"); err != nil {
		f.Close()
		return "", fmt.Errorf("password: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("password: %w", err)
	}
	c.Password = pw
	return path, nil
}

// readPassword reads a password file, dropping trailing line breaks. An empty
// file is an error.
func readPassword(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		return "", fmt.Errorf("password: %w", err)
	}
	pw := strings.TrimRight(string(b), "\r\n")
	if pw == "" {
		return "", fmt.Errorf("password file %s is empty", path)
	}
	return pw, nil
}

// Sessions holds the login sessions, each valid for SessionLifetime. It is
// safe for concurrent use.
type Sessions struct {
	now func() time.Time

	mu      sync.Mutex
	expires map[string]time.Time
}

// NewSessions returns an empty session set that reads the time from now
// (time.Now when nil).
func NewSessions(now func() time.Time) *Sessions {
	if now == nil {
		now = time.Now
	}
	return &Sessions{now: now, expires: make(map[string]time.Time)}
}

// New starts a session and returns its token: 32 random bytes in hex.
func (s *Sessions) New() string {
	b := make([]byte, 32)
	rand.Read(b)
	token := hex.EncodeToString(b)
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for t, exp := range s.expires {
		if now.After(exp) {
			delete(s.expires, t)
		}
	}
	s.expires[token] = now.Add(SessionLifetime)
	return token
}

// Valid reports whether token names a live session. An expired session is
// forgotten.
func (s *Sessions) Valid(token string) bool {
	if token == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.expires[token]
	if !ok {
		return false
	}
	if s.now().After(exp) {
		delete(s.expires, token)
		return false
	}
	return true
}

// Delete ends the session token, if it exists.
func (s *Sessions) Delete(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.expires, token)
}

// Guard protects the web UI. With a Password, every page but /login and
// /static/ needs a session; with or without one, it refuses cross-origin
// writes and, on a loopback bind, Host headers that are not loopback names.
type Guard struct {
	// Password is the login password; empty turns login off.
	Password string
	// Sessions holds the login sessions.
	Sessions *Sessions
	// Loopback is true when the UI listens on a loopback address only.
	Loopback bool
	// Now reads the time; time.Now when nil.
	Now func() time.Time
	// Render writes the login page with errMsg ("" for none); a plain HTML
	// form when nil.
	Render func(w http.ResponseWriter, errMsg string)

	mu       sync.Mutex
	failures map[string]time.Time // client host -> time of its last failed login
}

// now returns the guard's current time.
func (g *Guard) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// Wrap returns next behind the guard's checks.
func (g *Guard) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.Loopback && !loopbackHost(r) {
			http.Error(w, "misdirected request: unexpected Host header", http.StatusMisdirectedRequest)
			return
		}
		if !safeMethod(r.Method) && !sameOrigin(r) {
			http.Error(w, "forbidden: cross-origin request", http.StatusForbidden)
			return
		}
		if g.Password == "" || r.URL.Path == "/login" || strings.HasPrefix(r.URL.Path, "/static/") {
			next.ServeHTTP(w, r)
			return
		}
		if g.hasSession(r) {
			next.ServeHTTP(w, r)
			return
		}
		if safeMethod(r.Method) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
}

// hasSession reports whether r carries a valid session cookie.
func (g *Guard) hasSession(r *http.Request) bool {
	c, err := r.Cookie(CookieName)
	return err == nil && g.Sessions != nil && g.Sessions.Valid(c.Value)
}

// LoginHandler shows the login page on GET and checks the password field on
// POST. Success sets the session cookie and redirects to /runs; a wrong
// password shows the page again with "wrong password". After a failure, a
// further attempt from the same client host within a second gets 429 without
// being checked.
func (g *Guard) LoginHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		g.render(w, "")
		return
	case http.MethodPost:
	default:
		w.Header().Set("Allow", "GET, HEAD, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if g.Password == "" {
		http.Redirect(w, r, "/runs", http.StatusSeeOther)
		return
	}
	client := clientHost(r)
	now := g.now()
	if !g.reserve(client, now) {
		http.Error(w, "too many login attempts, wait a second", http.StatusTooManyRequests)
		return
	}
	given := sha256.Sum256([]byte(r.PostFormValue("password")))
	want := sha256.Sum256([]byte(g.Password))
	if subtle.ConstantTimeCompare(given[:], want[:]) != 1 {
		g.render(w, "wrong password")
		return
	}
	g.clearFailure(client)
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    g.Sessions.New(),
		Path:     "/",
		MaxAge:   int(SessionLifetime / time.Second),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, "/runs", http.StatusSeeOther)
}

// LogoutHandler ends the caller's session, clears the cookie and redirects
// to /login. Only POST is accepted (405 with Allow: POST otherwise), so a
// cross-site link or image cannot log the user out.
func (g *Guard) LogoutHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if c, err := r.Cookie(CookieName); err == nil && g.Sessions != nil {
		g.Sessions.Delete(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// render writes the login page through Render or the plain default.
func (g *Guard) render(w http.ResponseWriter, errMsg string) {
	if g.Render != nil {
		g.Render(w, errMsg)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var msg string
	if errMsg != "" {
		msg = "<p>" + html.EscapeString(errMsg) + "</p>\n"
	}
	fmt.Fprintf(w, "<!DOCTYPE html>\n<title>Bench Lab login</title>\n%s<form method=\"post\" action=\"/login\">\n<input type=\"password\" name=\"password\" autofocus>\n<button type=\"submit\">Log in</button>\n</form>\n", msg)
}

// reserve takes client's login attempt slot at now. It returns false, taking
// nothing, when the client has an attempt less than failurePace old. The check
// and the reservation are one locked step, so parallel attempts from one
// client cannot all pass; the reservation stands as the failure record until
// clearFailure removes it after a correct password. Reservations too old to
// matter are forgotten.
func (g *Guard) reserve(client string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failures == nil {
		g.failures = make(map[string]time.Time)
	}
	if last, ok := g.failures[client]; ok && now.Sub(last) < failurePace {
		return false
	}
	for c, t := range g.failures {
		if now.Sub(t) >= failurePace {
			delete(g.failures, c)
		}
	}
	g.failures[client] = now
	return true
}

// clearFailure forgets client's failed login.
func (g *Guard) clearFailure(client string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.failures, client)
}

// clientHost is the host part of r.RemoteAddr.
func clientHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// safeMethod reports whether method is GET or HEAD.
func safeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

// sameOrigin reports whether r has no Origin header or one whose host is
// r.Host.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// loopbackHost reports whether r's Host header names 127.0.0.1, localhost or
// [::1]. Any port is accepted, since an SSH tunnel or port forward changes
// it; a rebinding page still has to use a non-loopback name, which this
// refuses. This stops a DNS-rebinding page from talking to a loopback-only
// UI.
func loopbackHost(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = strings.Trim(r.Host, "[]")
	}
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}
