// Scripted Lua debugger sessions over TCP: SCRIPT DEBUG YES|SYNC|NO, the
// ldb command set (step, continue, break, print, eval, redis, trace, list,
// maxlen, abort, help), YES-mode rollback and the error cases.
package server_test

import (
	"io"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// ldbLogs reads one debugger output: a multi-bulk of status replies.
func ldbLogs(t *testing.T, c *testutil.Client) []string {
	t.Helper()
	v, err := c.Read()
	if err != nil {
		t.Fatalf("read debugger output: %v", err)
	}
	if v.Type != '*' {
		t.Fatalf("debugger output: got type %q (%s), want a multi-bulk", v.Type, v.Str)
	}
	out := make([]string, len(v.Elems))
	for i, e := range v.Elems {
		if e.Type != '+' {
			t.Fatalf("debugger output element %d: type %q, want a status reply", i, e.Type)
		}
		out[i] = string(e.Str)
	}
	return out
}

// ldbCmd sends one debugger command and reads its output.
func ldbCmd(t *testing.T, c *testutil.Client, args ...string) []string {
	t.Helper()
	if err := c.Send(args...); err != nil {
		t.Fatalf("send %v: %v", args, err)
	}
	return ldbLogs(t, c)
}

// ldbStart turns debugging on in the given mode and sends EVAL, returning
// the first stop.
func ldbStart(t *testing.T, c *testutil.Client, mode, script string, rest ...string) []string {
	t.Helper()
	if got := c.DoS("SCRIPT", "DEBUG", mode); got != "+OK" {
		t.Fatalf("SCRIPT DEBUG %s = %s", mode, got)
	}
	if err := c.Send(append([]string{"EVAL", script}, rest...)...); err != nil {
		t.Fatal(err)
	}
	return ldbLogs(t, c)
}

// ldbFinish resumes with continue and returns the end-of-session output and
// the script's own reply, then checks the server closed the connection.
func ldbFinish(t *testing.T, c *testutil.Client) (end []string, reply string) {
	t.Helper()
	end = ldbCmd(t, c, "continue")
	v, err := c.Read()
	if err != nil {
		t.Fatalf("read script reply: %v", err)
	}
	reply = testutil.Render(v, false)
	if _, err := c.Read(); err != io.EOF {
		t.Fatalf("connection after the session: got %v, want EOF", err)
	}
	return end, reply
}

func joinLogs(l []string) string { return strings.Join(l, "\n") }

func wantLogs(t *testing.T, got []string, want ...string) {
	t.Helper()
	if joinLogs(got) != joinLogs(want) {
		t.Fatalf("debugger output:\n%s\nwant:\n%s", joinLogs(got), joinLogs(want))
	}
}

const ldbScript = "local a = 1\nlocal b = redis.call('set', KEYS[1], ARGV[1])\nreturn a"

func TestScriptDebugStepAndContinue(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	first := ldbStart(t, c, "SYNC", ldbScript, "1", "k", "v")
	wantLogs(t, first, "* Stopped at 1, stop reason = step over", "-> 1   local a = 1")

	got := ldbCmd(t, c, "step")
	wantLogs(t, got, "* Stopped at 2, stop reason = step over",
		"-> 2   local b = redis.call('set', KEYS[1], ARGV[1])")

	// The command that runs under "step" is logged with its reply.
	got = ldbCmd(t, c, "next")
	wantLogs(t, got, "<redis> set k v", `<reply> "+OK"`,
		"* Stopped at 3, stop reason = step over", "-> 3   return a")

	end, reply := ldbFinish(t, c)
	wantLogs(t, end, "<endsession>")
	if reply != ":1" {
		t.Fatalf("script reply = %s, want :1", reply)
	}
	// SYNC keeps the script's changes.
	d := testutil.MustDial(t, addr)
	if got := d.DoS("GET", "k"); got != `"v"` {
		t.Fatalf("GET k after a SYNC session = %s", got)
	}
}

func TestScriptDebugContinueRunsQuietly(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", ldbScript, "1", "k", "v")
	end, reply := ldbFinish(t, c)
	// No <redis> lines: only stepping logs commands.
	wantLogs(t, end, "<endsession>")
	if reply != ":1" {
		t.Fatalf("reply = %s", reply)
	}
}

func TestScriptDebugBreakpoints(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", ldbScript, "1", "k", "v")

	wantLogs(t, ldbCmd(t, c, "break"), "No breakpoints set. Use 'b <line>' to add one.")
	wantLogs(t, ldbCmd(t, c, "b", "3"),
		"   2   local b = redis.call('set', KEYS[1], ARGV[1])",
		"  #3   return a")
	wantLogs(t, ldbCmd(t, c, "break"), "1 breakpoints set:", "  #3   return a")
	wantLogs(t, ldbCmd(t, c, "break", "3"), "Wrong line number.")
	wantLogs(t, ldbCmd(t, c, "break", "99"), "Wrong line number.")
	wantLogs(t, ldbCmd(t, c, "break", "x"), "Invalid argument:'x'")
	wantLogs(t, ldbCmd(t, c, "break", "-5"), "No breakpoint in the specified line.")

	// Continue stops at the breakpoint.
	if err := c.Send("continue"); err != nil {
		t.Fatal(err)
	}
	got := ldbLogs(t, c)
	wantLogs(t, got, "* Stopped at 3, stop reason = break point", "->#3   return a")
	wantLogs(t, ldbCmd(t, c, "break", "-3"), "Breakpoint removed.")
	wantLogs(t, ldbCmd(t, c, "break", "1"),
		"  #1   local a = 1", "   2   local b = redis.call('set', KEYS[1], ARGV[1])")
	wantLogs(t, ldbCmd(t, c, "break", "0"), "All breakpoints removed.")
	ldbFinish(t, c)
}
