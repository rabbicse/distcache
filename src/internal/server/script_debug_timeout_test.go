// Debugger sessions that must not hold the server hostage: a write deadline
// on debugger output, an idle timeout and SCRIPT KILL.
package server_test

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// A debugging client that stops reading must not hold the server's locks
// forever: debugger output has a write deadline (5 s in Redis), after which
// the session ends and the locks are released.
func TestScriptDebugWriteDeadlineReleasesLocks(t *testing.T) {
	defer server.SetLdbSendTimeout(300 * time.Millisecond)()
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "return 1", "0")
	ldbCmd(t, c, "maxlen", "0")
	// A reply far larger than the socket buffers, then no more reading.
	if err := c.Send("eval", "string.rep('x', 64*1024*1024)"); err != nil {
		t.Fatal(err)
	}
	// Windows takes a whole send while the send buffer has any room left, so
	// the first reply never blocks there and the session waits for the next
	// command instead. The second reply finds the buffer full on every OS.
	// Where the first one already ended the session, the server may have
	// closed the connection, so this send's error is not checked.
	_ = c.Send("eval", "string.rep('y', 64*1024*1024)")
	d := testutil.MustDial(t, addr)
	done := make(chan string, 1)
	go func() { done <- d.DoS("SET", "after", "1") }()
	select {
	case got := <-done:
		if got != "+OK" {
			t.Fatalf("SET after the stalled debugger = %s", got)
		}
	case <-time.After(10 * time.Second):
		// Where the session is stuck tells a write that the deadline did not
		// stop (flush) from output the socket took whole (readMore).
		t.Fatalf("the stalled debugging client kept the server locked; debugger goroutines:\n%s", ldbStacks())
	}
}

// ldbStacks returns the stacks of the goroutines inside the debugger.
func ldbStacks() string {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	var out []string
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "ldbSession") {
			out = append(out, g)
		}
	}
	return strings.Join(out, "\n\n")
}

// readEnd reads the end of a session whose script did not return normally:
// the <endsession> output, the script's error reply, then the close.
func readEnd(t *testing.T, c *testutil.Client) (errReply string) {
	t.Helper()
	wantLogs(t, ldbLogs(t, c), "<endsession>")
	v, err := c.Read()
	if err != nil {
		t.Fatalf("read the script's error reply: %v", err)
	}
	return testutil.Render(v, false)
}

// An idle debugging client must not hold the server: after
// script-debug-idle-timeout seconds the session ends, rolling back in YES mode.
func TestScriptDebugIdleTimeoutEndsSession(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	d := testutil.MustDial(t, addr)
	if got := d.DoS("CONFIG", "GET", "script-debug-idle-timeout"); got != `*["script-debug-idle-timeout", "300"]` {
		t.Fatalf("default = %s, want 300 seconds", got)
	}
	if got := d.DoS("CONFIG", "SET", "script-debug-idle-timeout", "1"); got != "+OK" {
		t.Fatal(got)
	}
	d.DoS("SET", "keep", "1")
	before := d.DoS("DEBUG", "DIGEST")

	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "YES", "redis.call('set', 'keep', '2')\nreturn 1", "0")
	ldbCmd(t, c, "step")
	start := time.Now()
	// The idle client says nothing; another client is served once the
	// session times out.
	if got := d.DoS("GET", "keep"); got != `"1"` {
		t.Fatalf("GET keep = %s", got)
	}
	if waited := time.Since(start); waited > 5*time.Second {
		t.Fatalf("the server stayed locked for %v", waited)
	}
	if got := readEnd(t, c); !strings.HasPrefix(got, "-ERR script debug session idle") {
		t.Fatalf("idle error = %s", got)
	}
	if after := d.DoS("DEBUG", "DIGEST"); after != before {
		t.Fatalf("the idle YES session was not rolled back")
	}
}

func TestScriptDebugIdleTimeoutZeroMeansNoLimit(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	d := testutil.MustDial(t, addr)
	d.DoS("CONFIG", "SET", "script-debug-idle-timeout", "0")
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "return 1", "0")
	time.Sleep(1500 * time.Millisecond)
	wantLogs(t, ldbCmd(t, c, "print"), "No local variables in the current context.")
	ldbFinish(t, c)
}

func TestScriptKillDebugSession(t *testing.T) {
	const unkillable = "-UNKILLABLE Sorry the script already executed write commands against the dataset. You can either wait the script termination or kill the server in a hard way using the SHUTDOWN NOSAVE command."
	_, addr := testutil.StartServer(t, nil)
	k := testutil.MustDial(t, addr)

	// SYNC, no write yet: Redis rules, the kill works.
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "redis.call('set', 'ks', '1')\nreturn 1", "0")
	if got := k.DoS("SCRIPT", "KILL"); got != "+OK" {
		t.Fatalf("SCRIPT KILL of an idle SYNC session = %s", got)
	}
	if got := readEnd(t, c); !strings.HasPrefix(got, "-ERR Script killed by user with SCRIPT KILL... script: ") {
		t.Fatalf("kill error = %s", got)
	}

	// SYNC after a write: UNKILLABLE, as in Redis, because the changes stay.
	c = testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "redis.call('set', 'ks', '1')\nreturn 1", "0")
	ldbCmd(t, c, "step") // runs line 1 (the write) and stops at line 2
	if got := k.DoS("SCRIPT", "KILL"); got != unkillable {
		t.Fatalf("SCRIPT KILL of a SYNC session after a write = %s", got)
	}
	ldbFinish(t, c)

	// YES after a write: killable, the writes are rolled back anyway.
	k.DoS("SET", "yk", "orig")
	c = testutil.MustDial(t, addr)
	ldbStart(t, c, "YES", "redis.call('set', 'yk', 'changed')\nreturn 1", "0")
	ldbCmd(t, c, "step")
	if got := k.DoS("SCRIPT", "KILL"); got != "+OK" {
		t.Fatalf("SCRIPT KILL of a YES session after a write = %s", got)
	}
	readEnd(t, c)
	if got := k.DoS("GET", "yk"); got != `"orig"` {
		t.Fatalf("yk after the killed YES session = %s", got)
	}
}
