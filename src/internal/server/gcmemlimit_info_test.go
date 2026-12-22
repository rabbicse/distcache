// Tests for the memory limit fields of INFO memory.
package server_test

import (
	"strconv"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestInfoMemory_GCMemoryLimit checks that INFO memory shows the
// gc-memory-limit setting, the limit in effect and the heap goal, and
// follows CONFIG SET.
// An in-process server runs no watcher, so nothing changes the test
// process's own memory limit.
func TestInfoMemory_GCMemoryLimit(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	info := func() string {
		t.Helper()
		v, err := c.Do("INFO", "memory")
		if err != nil {
			t.Fatalf("INFO memory: %v", err)
		}
		return string(v.Str)
	}
	s := info()
	if got := infoField(s, "gc_memory_limit"); got != "auto" {
		t.Errorf("gc_memory_limit = %q, want auto", got)
	}
	if _, err := strconv.ParseInt(infoField(s, "gc_memory_limit_effective"), 10, 64); err != nil {
		t.Errorf("gc_memory_limit_effective = %q, want an integer", infoField(s, "gc_memory_limit_effective"))
	}
	if infoField(s, "gc_memory_limit_effective_human") == "" {
		t.Error("gc_memory_limit_effective_human missing")
	}
	if n, err := strconv.ParseInt(infoField(s, "gc_heap_goal"), 10, 64); err != nil || n <= 0 {
		t.Errorf("gc_heap_goal = %q, want a byte count above 0", infoField(s, "gc_heap_goal"))
	}
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "CONFIG", "SET", "gc-memory-limit", "1gb"),
		testutil.S(`*["gc-memory-limit", "1073741824"]`, "CONFIG", "GET", "gc-memory-limit"),
	})
	if got := infoField(info(), "gc_memory_limit"); got != "1073741824" {
		t.Errorf("gc_memory_limit after CONFIG SET 1gb = %q, want 1073741824", got)
	}
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "CONFIG", "SET", "gc-memory-limit", "off"),
		testutil.S(`*["gc-memory-limit", "0"]`, "CONFIG", "GET", "gc-memory-limit"),
	})
	if got := infoField(info(), "gc_memory_limit"); got != "0" {
		t.Errorf("gc_memory_limit after CONFIG SET off = %q, want 0", got)
	}
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "CONFIG", "SET", "gc-memory-limit", "auto"),
	})
}
