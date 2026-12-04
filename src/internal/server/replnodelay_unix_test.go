//go:build unix

// Test of repl-disable-tcp-nodelay on a replica link's socket.

package server

import (
	"net"
	"syscall"
	"testing"
)

// nodelayOpt reads TCP_NODELAY from conn's socket.
func nodelayOpt(t *testing.T, conn net.Conn) int {
	t.Helper()
	rc, err := conn.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var v int
	var gerr error
	if err := rc.Control(func(fd uintptr) {
		v, gerr = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_NODELAY)
	}); err != nil || gerr != nil {
		t.Fatalf("getsockopt: %v %v", err, gerr)
	}
	return v
}

// TestReplDisableTCPNoDelay checks applyReplicaNoDelay toggles TCP_NODELAY.
func TestReplDisableTCPNoDelay(t *testing.T) {
	ln := listen(t)
	local, _ := tcpPair(t, ln)
	applyReplicaNoDelay(local, true)
	if got := nodelayOpt(t, local); got != 0 {
		t.Fatalf("disable: TCP_NODELAY = %d, want 0", got)
	}
	applyReplicaNoDelay(local, false)
	if got := nodelayOpt(t, local); got == 0 {
		t.Fatal("enable: TCP_NODELAY = 0")
	}
}
