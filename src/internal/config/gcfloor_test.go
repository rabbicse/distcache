// Tests for gc-heap-floor: auto by default, explicit sizes, and off.
package config

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/gcfloor"
)

// TestGCHeapFloor_DefaultIsAuto checks the default and how CONFIG GET shows it.
func TestGCHeapFloor_DefaultIsAuto(t *testing.T) {
	c := Default()
	if got := c.GCHeapFloor.Load(); got != gcfloor.Auto {
		t.Fatalf("default gc-heap-floor = %d, want auto (%d)", got, gcfloor.Auto)
	}
	if got := c.Get("gc-heap-floor"); len(got) != 1 || got[0][1] != "auto" {
		t.Fatalf("CONFIG GET gc-heap-floor = %v, want auto", got)
	}
}

// TestGCHeapFloor_Set checks the accepted values and what CONFIG GET answers
// for each, and that bad values leave the setting unchanged.
func TestGCHeapFloor_Set(t *testing.T) {
	cases := []struct {
		in, get string
		want    int64
	}{
		{"2gb", "2147483648", 2 << 30},
		{"0", "0", 0},
		{"off", "0", 0},
		{"OFF", "0", 0},
		{"64mb", "67108864", 64 << 20},
		{"auto", "auto", gcfloor.Auto},
		{"AUTO", "auto", gcfloor.Auto},
	}
	c := Default()
	for _, tc := range cases {
		if err := c.Set("gc-heap-floor", tc.in, false); err != nil {
			t.Fatalf("CONFIG SET gc-heap-floor %s: %v", tc.in, err)
		}
		if got := c.GCHeapFloor.Load(); got != tc.want {
			t.Errorf("gc-heap-floor %s stored %d, want %d", tc.in, got, tc.want)
		}
		if got := c.Get("gc-heap-floor"); got[0][1] != tc.get {
			t.Errorf("gc-heap-floor %s: CONFIG GET = %q, want %q", tc.in, got[0][1], tc.get)
		}
	}
	c.GCHeapFloor.Store(1 << 30)
	for _, bad := range []string{"-1", "lots", "", "auto2"} {
		if err := c.Set("gc-heap-floor", bad, false); err == nil {
			t.Errorf("CONFIG SET gc-heap-floor %q accepted", bad)
		}
	}
	if got := c.GCHeapFloor.Load(); got != 1<<30 {
		t.Errorf("gc-heap-floor after bad values = %d, want unchanged", got)
	}
}

// TestGCHeapFloor_FileAndRewrite checks that the setting loads from a file
// and that CONFIG REWRITE writes it back in a form that loads again.
func TestGCHeapFloor_FileAndRewrite(t *testing.T) {
	path := writeFile(t, t.TempDir(), "distcache.conf", "gc-heap-floor 1gb\n")
	c := Default()
	if err := c.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	if got := c.GCHeapFloor.Load(); got != 1<<30 {
		t.Fatalf("gc-heap-floor from file = %d, want 1 GB", got)
	}
	if err := c.Set("gc-heap-floor", "auto", false); err != nil {
		t.Fatal(err)
	}
	c.ConfigFile = path
	if err := c.Rewrite(); err != nil {
		t.Fatal(err)
	}
	again := Default()
	again.GCHeapFloor.Store(0)
	if err := again.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	if got := again.GCHeapFloor.Load(); got != gcfloor.Auto {
		t.Fatalf("gc-heap-floor after rewrite = %d, want auto", got)
	}
}
