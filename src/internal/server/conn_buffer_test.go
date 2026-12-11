package server_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// readBufferSize returns the rbs field of the client's own CLIENT INFO line.
func readBufferSize(t *testing.T, c *testutil.Client) int {
	t.Helper()
	info := c.DoS("CLIENT", "INFO")
	for _, f := range strings.Fields(info) {
		if v, ok := strings.CutPrefix(f, "rbs="); ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				t.Fatalf("bad rbs in %q", info)
			}
			return n
		}
	}
	t.Fatalf("no rbs in %q", info)
	return 0
}

// A connection that sends small requests keeps a small read buffer, so ten
// thousand of them cost little memory; one that sends more gets a large one.
func TestConnection_ReadBufferGrowsOnDemand(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("SET", "k", "v")
	if got := readBufferSize(t, c); got > 2048 {
		t.Fatalf("read buffer of an idle connection = %d bytes, want at most 2048", got)
	}
	big := strings.Repeat("x", 1<<20)
	if got := c.DoS("SET", "big", big); got != "+OK" {
		t.Fatalf("SET of 1 MiB: %.80s", got)
	}
	if got, err := c.Do("GET", "big"); err != nil || string(got.Str) != big {
		t.Fatalf("GET of 1 MiB returned %d bytes", len(got.Str))
	}
	if got := readBufferSize(t, c); got != 16384 {
		t.Fatalf("read buffer after a large request = %d bytes, want 16384", got)
	}
	// And it still serves small requests.
	if got, err := c.Do("GET", "k"); err != nil || string(got.Str) != "v" {
		t.Fatalf("GET k = %q, %v", got.Str, err)
	}
}
