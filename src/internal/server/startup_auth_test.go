// Unit tests for the startup authentication check: bind classification, the
// open-server warning interval and the runtime view used by CONFIG SET.
package server

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
)

// TestExposedBind pins how bind lists, including Redis's optional-address
// syntax and space-separated config values, are classified.
func TestExposedBind(t *testing.T) {
	for _, tc := range []struct {
		bind []string
		want bool
	}{
		{[]string{"127.0.0.1"}, false},
		{[]string{"127.0.0.1", "-::1"}, false},
		{[]string{"localhost"}, false},
		{[]string{"::1"}, false},
		{[]string{"0.0.0.0"}, true},
		{[]string{"*"}, true},
		{[]string{"* -::*"}, true},
		{[]string{"-::*"}, true},
		{[]string{"127.0.0.1", "10.0.0.5"}, true},
		{[]string{"db.internal"}, true},
		{[]string{"127.0.0.1 -::1"}, false},
		{[]string{""}, true},
		{nil, false},
	} {
		if got := exposedBind(tc.bind); got != tc.want {
			t.Errorf("exposedBind(%q) = %v, want %v", tc.bind, got, tc.want)
		}
	}
}

// openServer returns a server bound to every interface with protected mode
// off and allow-no-auth set as given, logging into buf.
func openServer(t *testing.T, allowNoAuth bool, buf *bytes.Buffer) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.Bind = []string{"0.0.0.0"}
	cfg.ProtectedMode.Store(false)
	if allowNoAuth {
		if err := cfg.Set("allow-no-auth", "yes", true); err != nil {
			t.Fatal(err)
		}
	}
	return New(cfg, slog.New(slog.NewTextHandler(buf, nil)))
}

// TestWarnOpenServerInterval checks the open-server warning repeats every ten
// minutes and only while the server is open with allow-no-auth.
func TestWarnOpenServerInterval(t *testing.T) {
	var buf bytes.Buffer
	s := openServer(t, true, &buf)
	t0 := time.Unix(1_000_000, 0)
	count := func() int { return strings.Count(buf.String(), openServerWarning) }
	s.warnOpenServer(t0)
	s.warnOpenServer(t0.Add(time.Minute))
	s.warnOpenServer(t0.Add(9 * time.Minute))
	if n := count(); n != 1 {
		t.Fatalf("warnings after 9 minutes = %d, want 1", n)
	}
	s.warnOpenServer(t0.Add(10 * time.Minute))
	if n := count(); n != 2 {
		t.Fatalf("warnings after 10 minutes = %d, want 2", n)
	}
	s.cfg.ProtectedMode.Store(true)
	s.warnOpenServer(t0.Add(30 * time.Minute))
	if n := count(); n != 2 {
		t.Fatalf("warned while protected mode is on: %d", n)
	}

	var quiet bytes.Buffer
	closed := openServer(t, false, &quiet)
	closed.warnOpenServer(t0)
	if strings.Contains(quiet.String(), openServerWarning) {
		t.Fatal("warned without allow-no-auth")
	}
}

// TestWouldOpen checks the runtime view: a change that leaves the server
// reachable without a password and without allow-no-auth is reported.
func TestWouldOpen(t *testing.T) {
	var buf bytes.Buffer
	s := openServer(t, false, &buf)
	s.cfg.SetRequirePass("pw", config.SourceRuntime)
	s.syncDefaultPassword()
	if s.wouldOpen(nil) {
		t.Fatal("password set: wouldOpen(nil) = true")
	}
	if !s.wouldOpen(func(v *authView) { v.hasPassword = false }) {
		t.Fatal("clearing the password on an exposed server is not reported")
	}
	if s.wouldOpen(func(v *authView) { v.hasPassword = false; v.protected = true }) {
		t.Fatal("protected mode on is reported as open")
	}
	if s.wouldOpen(func(v *authView) { v.hasPassword = false; v.bind = []string{"127.0.0.1 -::1"} }) {
		t.Fatal("loopback bind is reported as open")
	}
	open := openServer(t, true, &buf)
	if open.wouldOpen(func(v *authView) { v.hasPassword = false }) {
		t.Fatal("allow-no-auth yes is reported as refused")
	}
	if !open.reachableWithoutPassword() {
		t.Fatal("reachableWithoutPassword = false for an open server")
	}
}

// TestGeneratePassword checks the generated password is 64 lowercase hex
// characters and differs between calls.
func TestGeneratePassword(t *testing.T) {
	a, err := generatePassword()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := generatePassword()
	if !isGeneratedPassword(a) || a == b {
		t.Fatalf("generatePassword = %q, %q", a, b)
	}
	for _, bad := range []string{"", strings.Repeat("a", 63), strings.Repeat("A", 64), strings.Repeat("g", 64)} {
		if isGeneratedPassword(bad) {
			t.Errorf("isGeneratedPassword(%q) = true", bad)
		}
	}
}
