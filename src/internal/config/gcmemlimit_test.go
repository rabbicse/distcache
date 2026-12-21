// Tests for gc-memory-limit: auto by default, explicit sizes, off, and the
// CONFIG GET/SET/REWRITE round trip.
package config

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/gcfloor"
)

// TestGCMemoryLimit_DefaultIsAuto checks the default and how CONFIG GET
// shows it.
func TestGCMemoryLimit_DefaultIsAuto(t *testing.T) {
	c := Default()
	if got := c.GCMemoryLimit.Load(); got != gcfloor.Auto {
		t.Fatalf("default gc-memory-limit = %d, want auto (%d)", got, gcfloor.Auto)
	}
	if got := c.Get("gc-memory-limit"); len(got) != 1 || got[0][1] != "auto" {
		t.Fatalf("CONFIG GET gc-memory-limit = %v, want auto", got)
	}
	if got := c.GCMemoryLimitString(); got != "auto" {
		t.Fatalf("GCMemoryLimitString() = %q, want auto", got)
	}
}

// TestGCMemoryLimit_Set checks the accepted values and what CONFIG GET
// answers for each, and that bad values leave the setting unchanged.
func TestGCMemoryLimit_Set(t *testing.T) {
	cases := []struct {
		in, get string
		want    int64
	}{
		{"2gb", "2147483648", 2 << 30},
		{"0", "0", 0},
		{"off", "0", 0},
		{"OFF", "0", 0},
		{"1500mb", "1572864000", 1500 << 20},
		{"32mb", "33554432", 32 << 20},
		{"auto", "auto", gcfloor.Auto},
		{" Auto ", "auto", gcfloor.Auto},
	}
	c := Default()
	for _, tc := range cases {
		if err := c.Set("gc-memory-limit", tc.in, false); err != nil {
			t.Fatalf("CONFIG SET gc-memory-limit %s: %v", tc.in, err)
		}
		if got := c.GCMemoryLimit.Load(); got != tc.want {
			t.Errorf("gc-memory-limit %s stored %d, want %d", tc.in, got, tc.want)
		}
		if got := c.Get("gc-memory-limit"); got[0][1] != tc.get {
			t.Errorf("gc-memory-limit %s: CONFIG GET = %q, want %q", tc.in, got[0][1], tc.get)
		}
	}
	c.GCMemoryLimit.Store(1 << 30)
	for _, bad := range []string{"-1", "lots", "", "auto2", "offf", "1", "1mb", "31mb", "33554431"} {
		if err := c.Set("gc-memory-limit", bad, false); err == nil {
			t.Errorf("CONFIG SET gc-memory-limit %q accepted", bad)
		}
	}
	if got := c.GCMemoryLimit.Load(); got != 1<<30 {
		t.Errorf("gc-memory-limit after bad values = %d, want unchanged", got)
	}
}

// TestGCMemoryLimit_TooSmallAtStartup checks that a size below the 32 MB
// minimum in the configuration file stops the start, while 0 still loads.
func TestGCMemoryLimit_TooSmallAtStartup(t *testing.T) {
	dir := t.TempDir()
	if err := Default().LoadFile(writeFile(t, dir, "small.conf", "gc-memory-limit 1mb\n")); err == nil {
		t.Fatal("gc-memory-limit 1mb in a file was accepted")
	}
	c := Default()
	if err := c.LoadFile(writeFile(t, dir, "off.conf", "gc-memory-limit 0\n")); err != nil {
		t.Fatalf("gc-memory-limit 0 in a file: %v", err)
	}
	if got := c.GCMemoryLimit.Load(); got != 0 {
		t.Fatalf("gc-memory-limit 0 from a file stored %d", got)
	}
	if err := Default().ParseArgs([]string{"--gc-memory-limit", "16mb"}); err == nil {
		t.Fatal("--gc-memory-limit 16mb was accepted")
	}
}

// TestGCMemoryLimit_FileAndRewrite checks that the setting loads from a file
// and that CONFIG REWRITE writes each form back so that it loads again.
func TestGCMemoryLimit_FileAndRewrite(t *testing.T) {
	path := writeFile(t, t.TempDir(), "distcache.conf", "gc-memory-limit 1gb\n")
	c := Default()
	if err := c.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	if got := c.GCMemoryLimit.Load(); got != 1<<30 {
		t.Fatalf("gc-memory-limit from file = %d, want 1 GB", got)
	}
	c.ConfigFile = path
	for _, tc := range []struct {
		set  string
		want int64
	}{{"auto", gcfloor.Auto}, {"off", 0}, {"3gb", 3 << 30}} {
		if err := c.Set("gc-memory-limit", tc.set, false); err != nil {
			t.Fatal(err)
		}
		if err := c.Rewrite(); err != nil {
			t.Fatal(err)
		}
		again := Default()
		again.GCMemoryLimit.Store(12345)
		if err := again.LoadFile(path); err != nil {
			t.Fatal(err)
		}
		if got := again.GCMemoryLimit.Load(); got != tc.want {
			t.Fatalf("gc-memory-limit %s after rewrite = %d, want %d", tc.set, got, tc.want)
		}
	}
}
