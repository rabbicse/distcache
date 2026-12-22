// Tests for the heap floor fields of INFO memory.
package server_test

import (
	"strconv"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestInfoMemory_GCHeapFloor checks that INFO memory shows the gc-heap-floor
// setting, the floor in effect and GOGC, and follows CONFIG SET.
func TestInfoMemory_GCHeapFloor(t *testing.T) {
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
	if got := infoField(s, "gc_heap_floor"); got != "auto" {
		t.Errorf("gc_heap_floor = %q, want auto", got)
	}
	for _, name := range []string{"gc_heap_floor_effective", "gc_percent"} {
		if _, err := strconv.ParseInt(infoField(s, name), 10, 64); err != nil {
			t.Errorf("%s = %q, want an integer", name, infoField(s, name))
		}
	}
	if infoField(s, "gc_heap_floor_effective_human") == "" {
		t.Error("gc_heap_floor_effective_human missing")
	}
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "CONFIG", "SET", "gc-heap-floor", "1gb"),
		testutil.S(`*["gc-heap-floor", "1073741824"]`, "CONFIG", "GET", "gc-heap-floor"),
	})
	if got := infoField(info(), "gc_heap_floor"); got != "1073741824" {
		t.Errorf("gc_heap_floor after CONFIG SET 1gb = %q, want 1073741824", got)
	}
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "CONFIG", "SET", "gc-heap-floor", "auto"),
	})
}
