// Internal test of the failover pause gate for commands that change data
// without being writes.
package server

import (
	"testing"
	"time"
)

// TestFailoverPauseHoldsExclusiveCommands checks that a failover pause holds
// an exclusive command (CF.COMPACT), alone and queued in a transaction.
func TestFailoverPauseHoldsExclusiveCommands(t *testing.T) {
	compact := &Command{Name: "cf.compact", Flags: parseFlags("readonly fast exclusive")}
	exec := &Command{Name: "exec", Flags: parseFlags("txctl")}
	queued := &Client{multi: &multiState{cmds: []queuedCmd{{cmd: compact}}}}
	for _, tc := range []struct {
		c   *Client
		cmd *Command
	}{{&Client{}, compact}, {queued, exec}} {
		s := &Server{}
		s.failoverPaused.Store(true)
		done := make(chan bool, 1)
		go func() {
			_, waited := s.enterWrite(tc.c, tc.cmd)
			done <- waited
		}()
		select {
		case <-done:
			t.Fatalf("%s ran during a failover pause", tc.cmd.Name)
		case <-time.After(50 * time.Millisecond):
		}
		s.failoverPaused.Store(false)
		if !<-done {
			t.Fatalf("%s did not report that it waited", tc.cmd.Name)
		}
	}
}
