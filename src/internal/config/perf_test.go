// Tests for the performance settings in perf.go: threads and its io-threads
// alias.

package config

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// TestThreadsParam checks parsing, bounds, the default and that CONFIG SET
// refuses threads at run time.
func TestThreadsParam(t *testing.T) {
	c := Default()
	if c.Threads() != 0 {
		t.Fatalf("default threads = %d, want 0", c.Threads())
	}
	if got := c.EffectiveThreads(); got != runtime.GOMAXPROCS(0) {
		t.Errorf("EffectiveThreads = %d, want GOMAXPROCS %d", got, runtime.GOMAXPROCS(0))
	}
	if err := c.ParseArgs([]string{"--threads", "3"}); err != nil {
		t.Fatal(err)
	}
	if c.Threads() != 3 || c.EffectiveThreads() != 3 {
		t.Errorf("threads = %d effective %d, want 3", c.Threads(), c.EffectiveThreads())
	}
	if g := c.Get("threads"); len(g) != 1 || g[0][1] != "3" {
		t.Errorf("CONFIG GET threads = %v", g)
	}
	for _, bad := range []string{"-1", "x", "1025"} {
		if err := Default().Set("threads", bad, true); err == nil {
			t.Errorf("threads %q accepted", bad)
		}
	}
	if err := c.Set("threads", "2", false); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Errorf("CONFIG SET threads: %v, want immutable error", err)
	}
}

// TestIOThreadsAlias checks that io-threads maps onto threads, with Redis's
// default of 1 meaning automatic.
func TestIOThreadsAlias(t *testing.T) {
	c := Default()
	p := writeFile(t, t.TempDir(), "redis.conf", "io-threads 4\nio-threads-do-reads yes\n")
	if err := c.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	if c.Threads() != 4 {
		t.Errorf("io-threads 4: threads = %d", c.Threads())
	}
	if g := c.Get("io-threads"); len(g) != 1 || g[0][1] != "4" {
		t.Errorf("CONFIG GET io-threads = %v", g)
	}
	c = Default()
	if err := c.ParseArgs([]string{"--io-threads", "1"}); err != nil {
		t.Fatal(err)
	}
	if c.Threads() != 0 {
		t.Errorf("io-threads 1: threads = %d, want 0 (automatic)", c.Threads())
	}
	if g := c.Get("io-threads"); g[0][1] != strconv.Itoa(runtime.GOMAXPROCS(0)) {
		t.Errorf("CONFIG GET io-threads = %v, want GOMAXPROCS", g)
	}
	if err := Default().Set("io-threads", "0", true); err == nil {
		t.Error("io-threads 0 accepted; Redis's minimum is 1")
	}
}

// TestIOThreadsRewrite checks that CONFIG REWRITE turns an io-threads line
// into threads instead of writing both.
func TestIOThreadsRewrite(t *testing.T) {
	p := writeFile(t, t.TempDir(), "redis.conf", "io-threads 4\n")
	c := Default()
	if err := c.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	if err := c.Rewrite(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, "io-threads") || !strings.Contains(s, `threads "4"`) {
		t.Errorf("rewritten file:\n%s", s)
	}
}

// TestExpectedKeysParam checks the expected-keys hint: default 0 (no
// presizing), parsing, bounds, CONFIG GET and that CONFIG SET refuses it at
// run time.
func TestExpectedKeysParam(t *testing.T) {
	c := Default()
	if c.ExpectedKeys() != 0 {
		t.Fatalf("default expected-keys = %d, want 0", c.ExpectedKeys())
	}
	if err := c.ParseArgs([]string{"--expected-keys", "5000000"}); err != nil {
		t.Fatal(err)
	}
	if c.ExpectedKeys() != 5_000_000 {
		t.Errorf("expected-keys = %d, want 5000000", c.ExpectedKeys())
	}
	if g := c.Get("expected-keys"); len(g) != 1 || g[0][1] != "5000000" {
		t.Errorf("CONFIG GET expected-keys = %v", g)
	}
	for _, bad := range []string{"-1", "x", "1.5", "4294967297"} {
		if err := Default().Set("expected-keys", bad, true); err == nil {
			t.Errorf("expected-keys %q accepted", bad)
		}
	}
	if err := c.Set("expected-keys", "10", false); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Errorf("CONFIG SET expected-keys: %v, want immutable error", err)
	}
	if info, ok := c.Info("expected-keys"); !ok || info.Kind != KindInt || info.Mutable {
		t.Errorf("Info(expected-keys) = %+v, %v; want an immutable int", info, ok)
	}
}
