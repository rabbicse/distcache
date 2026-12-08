// Internal tests for the ACL registry's locking: connections revoked under
// acl.mu are closed after it is released.
package server

import (
	"net"
	"testing"
	"time"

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
