// Tests that the Unix socket listener honours unixsocketperm.
package server_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestUnixSocketPerm starts a server with unixsocketperm 700 and checks the
// socket file's permission bits.
func TestUnixSocketPerm(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket permissions do not apply on Windows")
	}
	// Short path: socket paths are limited to about 104 bytes on macOS.
	dir, err := os.MkdirTemp("", "dcsock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	testutil.StartServer(t, func(c *config.Config) {
		for k, v := range map[string]string{"unixsocket": sock, "unixsocketperm": "700"} {
			if err := c.Set(k, v, true); err != nil {
				t.Fatalf("%s: %v", k, err)
			}
		}
	})
	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o700 {
		t.Errorf("socket mode = %o, want 700", got)
	}
}
