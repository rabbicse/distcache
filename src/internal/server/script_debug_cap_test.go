// The limits on how long one debugging client may hold the server: the idle
// timeout counts silence between complete commands, and
// script-debug-max-session caps the whole session.
package server_test

import (
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// A client that drips one byte at a time of a command that never completes
// is idle: the timer restarts only when a whole command has been parsed.
func TestScriptDebugIdleTimeoutSlowDrip(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	d := testutil.MustDial(t, addr)
	d.DoS("CONFIG", "SET", "script-debug-idle-timeout", "1")
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "return 1", "0")
	go func() {
		_, _ = c.Conn.Write([]byte("*1\r\n$100\r\n"))
		for i := 0; i < 40; i++ {
			time.Sleep(300 * time.Millisecond)
			if _, err := c.Conn.Write([]byte("a")); err != nil {
				return
			}
		}
	}()
	start := time.Now()
	if got := d.DoS("SET", "after", "1"); got != "+OK" {
		t.Fatalf("SET = %s", got)
	}
	if waited := time.Since(start); waited > 5*time.Second {
		t.Fatalf("a slow drip kept the session alive for %v", waited)
	}
	if got := readEnd(t, c); !strings.HasPrefix(got, "-ERR script debug session idle") {
		t.Fatalf("error = %s", got)
	}
}

// A client that keeps issuing real commands is not idle, but the session
// still ends after script-debug-max-session seconds.
func TestScriptDebugMaxSessionCap(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	d := testutil.MustDial(t, addr)
	if got := d.DoS("CONFIG", "GET", "script-debug-max-session"); got != `*["script-debug-max-session", "3600"]` {
		t.Fatalf("default = %s", got)
	}
	d.DoS("CONFIG", "SET", "script-debug-max-session", "1")
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "for i = 1, 1000 do local x = i end\nreturn 1", "0")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		logs := ldbCmd(t, c, "step")
		if len(logs) == 1 && logs[0] == "<endsession>" {
			v, err := c.Read()
			if err != nil {
				t.Fatal(err)
			}
			if got := testutil.Render(v, false); !strings.HasPrefix(got, "-ERR script debug session longer than 1 seconds") {
				t.Fatalf("error = %s", got)
			}
			return
		}
	}
	t.Fatal("the session outlived script-debug-max-session")
}

// 0 turns the cap off.
func TestScriptDebugMaxSessionZeroMeansNoLimit(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	d := testutil.MustDial(t, addr)
	d.DoS("CONFIG", "SET", "script-debug-max-session", "0")
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "return 1", "0")
	time.Sleep(1200 * time.Millisecond)
	wantLogs(t, ldbCmd(t, c, "print"), "No local variables in the current context.")
	ldbFinish(t, c)
}
