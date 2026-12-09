// Tests for console login through the server's ACL users: the credentials
// AUTH accepts are the ones the login form accepts, sessions run as the user
// that logged in, and the default user's ACL state decides whether a login
// is needed at all.

package web

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
)

// srvDo runs a command on srv and fails the test unless the reply is want
// (as text: a simple string, an integer or an error message).
func srvDo(t *testing.T, srv *server.Server, want string, args ...string) {
	t.Helper()
	v, err := srv.Exec(args...)
	if err != nil {
		t.Fatal(err)
	}
	got := string(v.Str)
	if v.Type == ':' {
		got = ":" + string(rune('0'+v.Int))
	}
	if got != want {
		t.Fatalf("%q = %q, want %q", args, got, want)
	}
}

// TestAuth_LoginThroughACL checks that a named user logs in with its own
// password and that its sessions carry its permissions; that rotating the
// default user's password with ACL SETUSER changes the console password;
// that turning the default user off locks it out; and that deleting a user
// ends its console sessions.
func TestAuth_LoginThroughACL(t *testing.T) {
	e := newConsoleEnv(t)
	srvDo(t, e.srv, "OK", "ACL", "SETUSER", "app", "on", ">apppw", "~app:*", "+get", "+set")

	if rec := postLoginAs(t, e.c, "app", "wrong", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password: got %d, want 401", rec.Code)
	}
	if rec := postLoginAs(t, e.c, "app", testPass, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("app with the default password: got %d, want 401", rec.Code)
	}
	rec := postLoginAs(t, e.c, "app", "apppw", nil)
	ck := findCookie(rec.Result().Cookies(), sessionCookie)
	if rec.Code != http.StatusSeeOther || ck == nil {
		t.Fatalf("app login: got %d", rec.Code)
	}
	s := e.c.sessionByID(ck.Value)
	if s == nil || s.user != "app" {
		t.Fatalf("app session: %+v", s)
	}
	if v := dataDo(t, s, "SET", "app:1", "v"); string(v.Str) != "OK" {
		t.Errorf("SET app:1 = %q", v.Str)
	}
	if v := dataDo(t, s, "GET", "other"); !strings.HasPrefix(string(v.Str), "NOPERM") {
		t.Errorf("GET other = %c %q, want NOPERM", v.Type, v.Str)
	}
	if v := dataDo(t, s, "ACL", "WHOAMI"); !strings.HasPrefix(string(v.Str), "NOPERM User app") {
		t.Errorf("ACL WHOAMI = %q", v.Str)
	}

	// ACL SETUSER default resetpass changes the console password.
	srvDo(t, e.srv, "OK", "ACL", "SETUSER", "default", "resetpass", ">new-pass")
	if rec := postLogin(t, e.c, testPass, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("old default password: got %d, want 401", rec.Code)
	}
	if rec := postLoginAs(t, e.c, "", "new-pass", nil); rec.Code != http.StatusSeeOther {
		t.Errorf("new default password without a username: got %d, want 303", rec.Code)
	}
	// off locks the default user out of the console; app still logs in.
	srvDo(t, e.srv, "OK", "ACL", "SETUSER", "default", "off")
	if rec := postLogin(t, e.c, "new-pass", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("default user off: got %d, want 401", rec.Code)
	}
	if rec := postLoginAs(t, e.c, "app", "apppw", nil); rec.Code != http.StatusSeeOther {
		t.Errorf("app after default off: got %d, want 303", rec.Code)
	}
	// Deleting app ends its sessions, as it closes its connections.
	srvDo(t, e.srv, ":1", "ACL", "DELUSER", "app")
	if rec := authedGet(e.c, "/", ck, nil); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Errorf("deleted user's session: got %d to %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
	}
}

// TestAuth_CredentialChangeEndsSessions checks that a console session ends
// when its user's passwords or on/off state change, since a session cookie
// outlives a connection: a rule change keeps it, a password change, or
// turning the user off, ends it.
func TestAuth_CredentialChangeEndsSessions(t *testing.T) {
	e := newConsoleEnv(t)
	srvDo(t, e.srv, "OK", "ACL", "SETUSER", "app", "on", ">apppw", "~app:*", "+get")
	login := func() *http.Cookie {
		t.Helper()
		rec := postLoginAs(t, e.c, "app", "apppw", nil)
		ck := findCookie(rec.Result().Cookies(), sessionCookie)
		if rec.Code != http.StatusSeeOther || ck == nil {
			t.Fatalf("app login: got %d", rec.Code)
		}
		return ck
	}
	alive := func(ck *http.Cookie) bool { return authedGet(e.c, "/", ck, nil).Code == http.StatusOK }
	ck := login()
	srvDo(t, e.srv, "OK", "ACL", "SETUSER", "app", "+set")
	if !alive(ck) {
		t.Fatal("a rule change ended the session")
	}
	srvDo(t, e.srv, "OK", "ACL", "SETUSER", "app", ">second")
	if alive(ck) {
		t.Fatal("the session survived a password change")
	}
	ck = login()
	srvDo(t, e.srv, "OK", "ACL", "SETUSER", "app", "off")
	if alive(ck) {
		t.Fatal("the session survived the user turned off")
	}
	// The default user's own session (from newConsoleEnv) ends when
	// CONFIG SET requirepass changes its password.
	if !alive(e.ck) {
		t.Fatal("default session not alive")
	}
	srvDo(t, e.srv, "OK", "CONFIG", "SET", "requirepass", "rotated")
	if alive(e.ck) {
		t.Fatal("the default session survived a requirepass change")
	}
}

// TestAuth_LoginRacingUserCreation checks that a login whose user is
// created between the credential snapshot and the password check gets no
// lasting session: it ends at once, as for any credential change in that
// window, so it cannot outlive a later password change either.
func TestAuth_LoginRacingUserCreation(t *testing.T) {
	e := newConsoleEnv(t)
	check := e.c.checkPass
	e.c.checkPass = func(user, pass string) bool {
		srvDo(t, e.srv, "OK", "ACL", "SETUSER", "late", "on", ">latepw", "~*", "+get")
		return check(user, pass)
	}
	rec := postLoginAs(t, e.c, "late", "latepw", nil)
	e.c.checkPass = check
	ck := findCookie(rec.Result().Cookies(), sessionCookie)
	if rec.Code != http.StatusSeeOther || ck == nil {
		t.Fatalf("late login: got %d", rec.Code)
	}
	srvDo(t, e.srv, "OK", "ACL", "SETUSER", "late", ">second")
	if authedGet(e.c, "/", ck, nil).Code == http.StatusOK {
		t.Fatal("the session survived a password change")
	}
}

// TestAccess_DefaultUserOffNeedsLogin checks that without requirepass the
// console gives this machine a passwordless session only while the default
// user is on with nopass: turning it off ends that session and needs a
// login, which the off user cannot pass.
func TestAccess_DefaultUserOffNeedsLogin(t *testing.T) {
	cfg := config.Default()
	cfg.Dir = t.TempDir()
	srv := server.New(cfg, nil)
	c, err := New(Options{Server: srv, Config: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	rec := accessGet(c, "/", "127.0.0.1:5000", nil, nil)
	ck := findCookie(rec.Result().Cookies(), sessionCookie)
	if rec.Code != http.StatusOK || ck == nil {
		t.Fatalf("passwordless: got %d", rec.Code)
	}
	srvDo(t, srv, "OK", "ACL", "SETUSER", "default", "off")
	rec = accessGet(c, "/", "127.0.0.1:5000", nil, ck)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("default off: got %d to %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
	}
	if rec := postLoginAs(t, c, "default", "", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("login as the off default user: got %d, want 401", rec.Code)
	}
}
