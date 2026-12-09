// Test that the large COMMAND replies are well formed.
package server_test

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestCommandReplyLengthsHold checks the full COMMAND, COMMAND INFO and
// COMMAND DOCS replies are well formed: each declared length matches what is
// written, so the connection stays in step afterwards.
func TestCommandReplyLengthsHold(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	for _, args := range [][]string{{"COMMAND"}, {"COMMAND", "INFO"}, {"COMMAND", "DOCS"}} {
		v, err := c.Do(args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if len(v.Elems) == 0 {
			t.Fatalf("%v: empty reply", args)
		}
		if got := c.DoS("PING"); got != "+PONG" {
			t.Fatalf("after %v: PING = %s", args, got)
		}
	}
}
