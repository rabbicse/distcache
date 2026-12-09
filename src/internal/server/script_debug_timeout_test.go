// Debugger sessions that must not hold the server hostage: a write deadline
// on debugger output, an idle timeout and SCRIPT KILL.
package server_test

import (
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
	d := testutil.MustDial(t, addr)
	done := make(chan string, 1)
	go func() { done <- d.DoS("SET", "after", "1") }()
	select {
	case got := <-done:
		if got != "+OK" {
			t.Fatalf("SET after the stalled debugger = %s", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stalled debugging client kept the server locked")
	}
}
