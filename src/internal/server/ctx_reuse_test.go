// Tests for the per-client reuse of command contexts.
package server

import (
	"reflect"
	"strings"
	"testing"
)

// isClearedCtx reports whether c is the zero context.
func isClearedCtx(c *Ctx) bool { return reflect.ValueOf(c).Elem().IsZero() }

// TestCall_ReusesClearedContext checks that a client's top-level commands
// share one context, and that between commands it holds nothing of the last
// one, so an idle client does not keep a large argument alive.
func TestCall_ReusesClearedContext(t *testing.T) {
	s := newExecServer(t)
	ss := s.NewSession()
	defer ss.Close()
	mustExec(t, ss, "SET", "k", strings.Repeat("x", 1<<20))
	spare := ss.c.spareCtx
	if spare == nil {
		t.Fatal("no context kept for reuse after a command")
	}
	if !isClearedCtx(spare) {
		t.Fatal("kept context is not cleared")
	}
	if v := mustExec(t, ss, "GET", "k"); len(v.Str) != 1<<20 {
		t.Fatalf("GET returned %d bytes", len(v.Str))
	}
	if ss.c.spareCtx != spare {
		t.Fatal("second command did not reuse the context")
	}
	// EXEC runs its queued commands in contexts of their own while its own
	// is taken; the client gets one back afterwards.
	mustExec(t, ss, "MULTI")
	mustExec(t, ss, "INCR", "n")
	mustExec(t, ss, "INCR", "n")
	if v := mustExec(t, ss, "EXEC"); len(v.Elems) != 2 || v.Elems[1].Int != 2 {
		t.Fatalf("EXEC got %+v", v)
	}
	if ss.c.spareCtx == nil || !isClearedCtx(ss.c.spareCtx) {
		t.Fatal("no cleared context after EXEC")
	}
}
