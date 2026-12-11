// Integration tests for the performance settings: threads in INFO and
// CONFIG GET/SET.

package server_test

import (
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestThreads_InfoAndConfig checks that INFO server reports threads and that
// CONFIG SET refuses it, as an immutable parameter.
func TestThreads_InfoAndConfig(t *testing.T) {
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		if err := c.Set("threads", "3", true); err != nil {
			t.Fatal(err)
		}
	})
	c := testutil.MustDial(t, addr)
	info, err := c.Do("INFO", "server")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(info.Str), "\r\nthreads:3\r\n") {
		t.Errorf("INFO server has no threads:3:\n%s", info.Str)
	}
	if got := c.DoS("CONFIG", "GET", "threads"); !strings.Contains(got, "3") {
		t.Errorf("CONFIG GET threads = %s", got)
	}
	if got := c.DoS("CONFIG", "GET", "io-threads"); !strings.Contains(got, "3") {
		t.Errorf("CONFIG GET io-threads = %s", got)
	}
	if got := c.DoS("CONFIG", "SET", "threads", "2"); !strings.Contains(got, "immutable") {
		t.Errorf("CONFIG SET threads = %s, want an immutable config error", got)
	}
}
