//go:build unix

// Tests that data files are created 0600 whatever the umask and that loose
// modes on existing files are warned about, not changed.
package server_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// mustMode fails the test unless path has exactly the permission bits want.
func mustMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Mode().Perm(); got != want {
		t.Fatalf("%s mode = %04o, want %04o", path, got, want)
	}
}

// TestDataFilesAre0600 checks SAVE, the AOF and BGREWRITEAOF files with a
// umask of 0. It changes the process umask, so it must not run in parallel.
func TestDataFilesAre0600(t *testing.T) {
	old := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(old) })
	dir := t.TempDir()
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		c.Dir = dir
		if err := c.Set("appendonly", "yes", true); err != nil {
			t.Fatal(err)
		}
	})
	c := testutil.MustDial(t, addr)
	if got := c.DoS("SET", "k", "v"); got != "+OK" {
		t.Fatal(got)
	}
	if got := c.DoS("SAVE"); got != "+OK" {
		t.Fatal(got)
	}
	mustMode(t, filepath.Join(dir, "dump.dcs"), 0o600)
	mustMode(t, filepath.Join(dir, "appendonly.aof"), 0o600)
	c.DoS("BGREWRITEAOF")
	c.DoS("SET", "k2", "v")
	c.DoS("DEBUG", "SLEEP", "0.3")
	mustMode(t, filepath.Join(dir, "appendonly.aof"), 0o600)
}

// TestLooseModeWarned starts a server over a 0644 snapshot and expects a
// chmod hint in the log and the mode left alone.
func TestLooseModeWarned(t *testing.T) {
	dir := t.TempDir()
	s, addr := testutil.StartServer(t, func(c *config.Config) { c.Dir = dir })
	if got := testutil.MustDial(t, addr).DoS("SAVE"); got != "+OK" {
		t.Fatal(got)
	}
	_ = s.Shutdown(false)
	path := filepath.Join(dir, "dump.dcs")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	var logs testutil.LogBuffer
	testutil.StartServerOpts(t, testutil.Options{
		Log:    logs.Logger(),
		Mutate: func(c *config.Config) { c.Dir = dir },
	})
	out := logs.String()
	if !strings.Contains(out, "chmod 600 "+path) || !strings.Contains(out, "mode 0644") {
		t.Fatalf("no loose-mode warning in log:\n%s", out)
	}
	mustMode(t, path, 0o644)
}
