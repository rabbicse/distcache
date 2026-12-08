// Internal tests for the ACL registry: connections revoked under acl.mu are
// closed after it is released, and nopass users on an exposed server are
// warned about.
package server

import (
	"bytes"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/acl"
	"github.com/rabbicse/distcache/src/internal/config"
)

// slowConn is a connection whose Close blocks until release is closed, like
// a TLS close_notify to a stalled peer.
type slowConn struct {
	net.Conn
	closing, release chan struct{}
}

// Close signals closing, then waits for release.
func (c *slowConn) Close() error {
	close(c.closing)
	<-c.release
	return nil
}

// TestACLWarnNoPassUsers checks the warning for a named nopass user on a
// server other hosts can reach: such a user takes any password, which the
// startup password rule (about the default user) does not cover.
func TestACLWarnNoPassUsers(t *testing.T) {
	var buf bytes.Buffer
	cfg := config.Default()
	cfg.Bind = []string{"0.0.0.0"}
	s := New(cfg, slog.New(slog.NewTextHandler(&buf, nil)))
	env := s.aclEnv()
	add := func(name string, rules ...string) {
		u, err := acl.NewUser(env, name).ApplyRules(env, rules)
		if err != nil {
			t.Fatal(err)
		}
		s.acl.mu.Lock()
		s.aclSetLocked(name, u, nil)
		s.aclUnlock()
	}
	add("open", "on", "nopass", "+@all", "~*")
	add("off", "off", "nopass")
	add("pw", "on", ">x")
	s.acl.mu.RLock()
	s.warnNoPassUsersLocked(nil)
	s.acl.mu.RUnlock()
	out := buf.String()
	if !strings.Contains(out, "user 'open' has nopass") || strings.Contains(out, "'off'") || strings.Contains(out, "'pw'") ||
		strings.Contains(out, "'default'") {
		t.Fatalf("log:\n%s", out)
	}
	// Bound to loopback, nothing is logged.
	buf.Reset()
	cfg.Bind = []string{"127.0.0.1"}
	s.acl.mu.RLock()
	s.warnNoPassUsersLocked(nil)
	s.acl.mu.RUnlock()
	if buf.Len() != 0 {
		t.Fatalf("log on loopback:\n%s", buf.String())
	}
}

// TestACLRevokeClosesAfterUnlock checks that closing a revoked connection
// does not hold acl.mu, which every new connection, AUTH and RESET take.
func TestACLRevokeClosesAfterUnlock(t *testing.T) {
	s := New(config.Default(), nil)
	conn := &slowConn{closing: make(chan struct{}), release: make(chan struct{})}
	c := &Client{s: s, conn: conn}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.acl.mu.Lock()
		s.revokeClient(c, nil)
		s.aclUnlock()
	}()
	select {
	case <-conn.closing:
	case <-time.After(5 * time.Second):
		t.Fatal("the revoked connection was not closed")
	}
	locked := !s.acl.mu.TryRLock()
	if !locked {
		s.acl.mu.RUnlock()
	}
	close(conn.release)
	<-done
	if locked {
		t.Fatal("acl.mu is held while the revoked connection closes")
	}
	if !c.revoked.Load() || c.perms.Load() != s.acl.denyAll {
		t.Fatal("the connection was not revoked")
	}
}

// TestRedactRuleError checks that startup and ACL LOAD errors quote a rule
// only when it cannot hold a secret.
func TestRedactRuleError(t *testing.T) {
	for in, want := range map[string]string{
		"f:1: Error in applying operation '#topsecret': bad":                            "f:1: Error in applying operation '(redacted)': bad",
		"Error in applying operation '!topsecret': bad":                                 "Error in applying operation '(redacted)': bad",
		"Error loading ACL rule '(~x >topsecret)' for the user":                         "Error loading ACL rule '(redacted)' for the user",
		"Error in ACL SETUSER modifier '>topsecret': x":                                 "Error in ACL SETUSER modifier '(redacted)': x",
		"selector starting at '(>topsecret'.":                                           "selector starting at '(redacted)'.",
		"Error in applying operation '+nosuch': Unknown command":                        "Error in applying operation '+nosuch': Unknown command",
		"rule '<x' and operation '<y'":                                                  "rule '(redacted)' and operation '(redacted)'",
		"Error loading ACL rule '(~x >topsecret)' for the user named 'a': Syntax error": "Error loading ACL rule '(redacted)' for the user named 'a': Syntax error",
	} {
		if got := redactRuleError(in); got != want {
			t.Errorf("redactRuleError(%q) = %q, want %q", in, got, want)
		}
	}
}
