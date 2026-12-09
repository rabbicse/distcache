// Debugger session tests, fix round: MULTI, idle and send timeouts, SCRIPT
// KILL, undo-log rollback and the side effects a rolled-back session must
// not leak.
package server_test

import (
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// Redis has no guard here, but its debugger writes to the raw socket, so the
// output would precede the whole EXEC reply. DistCache writes through the
// reply buffer, which would put debugger frames inside the EXEC array, so an
// EVAL queued under MULTI is refused when debugging is on.
func TestScriptDebugRefusedInsideMulti(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	steps := []testutil.Step{
		testutil.S("+OK", "SCRIPT", "DEBUG", "SYNC"),
		testutil.S("+OK", "MULTI"),
		testutil.S("+QUEUED", "PING"),
		testutil.S("+QUEUED", "EVAL", "return 1", "0"),
		testutil.S("*[+PONG, -ERR EVAL cannot be debugged inside MULTI/EXEC]", "EXEC"),
	}
	testutil.RunScript(t, c, steps)
	// The connection is intact and debugging still on: a plain EVAL starts a session.
	if err := c.Send("EVAL", "return 1", "0"); err != nil {
		t.Fatal(err)
	}
	wantLogs(t, ldbLogs(t, c), "* Stopped at 1, stop reason = step over", "-> 1   return 1")
}

// Time spent waiting for the person at the prompt must not count towards
// busy-reply-threshold: Redis resets the script's start time after each stop.
func TestScriptDebugStopResetsBusyTimer(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	if got := c.DoS("CONFIG", "SET", "busy-reply-threshold", "150"); got != "+OK" {
		t.Fatal(got)
	}
	ldbStart(t, c, "SYNC", "redis.call('set', 'b', '1')\nlocal n = 0\nfor i = 1, 30000 do n = n + 1 end\nreturn n", "0")
	ldbCmd(t, c, "break", "4")
	time.Sleep(400 * time.Millisecond) // thinking at the prompt
	if err := c.Send("continue"); err != nil {
		t.Fatal(err)
	}
	wantLogs(t, ldbLogs(t, c), "* Stopped at 4, stop reason = break point", "->#4   return n")
	d := testutil.MustDial(t, addr)
	if got := d.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING while the debugger waits = %s, want +PONG (the idle time counted as script time)", got)
	}
	ldbFinish(t, c)
}
