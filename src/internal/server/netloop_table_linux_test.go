//go:build linux

// Tests for the event loop's descriptor table.

package server

import "testing"

// TestNetLoopLookup_Table checks that lookup finds what was stored, keeps
// earlier entries when the table grows, and that unregister clears only
// its own connection's entry.
func TestNetLoopLookup_Table(t *testing.T) {
	l := &netLoop{epfd: -1, conns: map[int32]*loopConn{}}
	if l.lookup(5) != nil || l.lookup(-1) != nil {
		t.Fatal("empty table returned a connection")
	}
	a := &loopConn{fd: 5}
	b := &loopConn{fd: 1000}
	l.mu.Lock()
	l.slotLocked(a.fd).Store(a)
	l.conns[int32(a.fd)] = a
	l.slotLocked(b.fd).Store(b) // grows the table past a's entry
	l.conns[int32(b.fd)] = b
	l.mu.Unlock()
	if l.lookup(5) != a || l.lookup(1000) != b {
		t.Fatal("lookup lost an entry across growth")
	}
	if l.lookup(1001) != nil || l.lookup(1<<20) != nil {
		t.Fatal("lookup past the end returned a connection")
	}

	// A stale connection on a reused descriptor must not clear the new one.
	stale := &loopConn{fd: 5}
	l.unregister(stale)
	if l.lookup(5) != a {
		t.Fatal("unregister of another connection cleared the entry")
	}
	l.unregister(a)
	if l.lookup(5) != nil {
		t.Fatal("unregister left the entry")
	}
	if _, ok := l.conns[5]; ok {
		t.Fatal("unregister left the map entry")
	}
}
