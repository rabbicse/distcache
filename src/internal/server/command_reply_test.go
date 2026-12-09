// Test that the large COMMAND replies are well formed.
package server_test

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestCommandInfoRESP3Types checks COMMAND INFO's subcommand slot is a set
// when a command has no subcommands and an array when it has some, as
// Redis's addReplyCommandSubCommands does.
func TestCommandInfoRESP3Types(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	if got := c.DoS("HELLO", "3"); got[0] != '%' {
		t.Fatalf("HELLO 3: %s", got)
	}
	v, err := c.Do("COMMAND", "INFO", "get", "client", "client|id")
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Elems[0].Elems[9].Type; got != '~' {
		t.Errorf("get subcommands type %q, want '~'", got)
	}
	if got := v.Elems[1].Elems[9].Type; got != '*' {
		t.Errorf("client subcommands type %q, want '*'", got)
	}
	if got := v.Elems[2].Elems[9].Type; got != '~' {
		t.Errorf("client|id subcommands type %q, want '~'", got)
	}
}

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
