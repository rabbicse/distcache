//go:build linux

// Tests for the event loop's hand-over policy.

package server

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
)

// TestLoopHandOff checks which requests leave the event loop.
func TestLoopHandOff(t *testing.T) {
	cfg := config.Default()
	cfg.Dir = t.TempDir()
	s := New(cfg, nil)
	c := &Client{s: s}
	cases := []struct {
		args []string
		want bool
	}{
		{[]string{"GET", "k"}, false},
		{[]string{"set", "k", "v"}, false},
		{[]string{"MULTI"}, false},
		{[]string{"AUTH", "pw"}, false},
		{[]string{"CLIENT", "SETNAME", "x"}, false},
		{[]string{"CLUSTER", "SLOTS"}, false},
		{[]string{"NOSUCHCMD"}, false},
		{[]string{"BLPOP", "q", "0"}, true},
		{[]string{"XREAD", "STREAMS", "s", "0"}, true},
		{[]string{"WAIT", "1", "0"}, true},
		{[]string{"SUBSCRIBE", "c"}, true},
		{[]string{"MONITOR"}, true},
		{[]string{"PSYNC", "?", "-1"}, true},
		{[]string{"EVAL", "return 1", "0"}, true},
		{[]string{"DEBUG", "SLEEP", "0"}, true},
		{[]string{"CLIENT", "PAUSE", "100"}, true},
		{[]string{"CLIENT", "TRACKING", "ON"}, true},
		{[]string{"CLIENT"}, true},
		{[]string{"CLUSTER", "FAILOVER"}, true},
	}
	for _, tc := range cases {
		args := make([][]byte, len(tc.args))
		for i, a := range tc.args {
			args[i] = []byte(a)
		}
		if _, got := s.loopHandOff(c, args); got != tc.want {
			t.Errorf("%v: hand-off %v, want %v", tc.args, got, tc.want)
		}
	}
	for _, n := range loopHandOffCommands {
		if cmd := s.commands[n]; cmd == nil || !cmd.loopHandOff {
			t.Errorf("%s: not in the table or not flagged", n)
		}
	}
	get := [][]byte{[]byte("GET"), []byte("k")}
	if cmd, _ := s.loopHandOff(c, get); cmd != s.commands["get"] {
		t.Errorf("loopHandOff returned %v, want the GET command", cmd)
	}
	s.pauseEnd.Store(1)
	if _, leave := s.loopHandOff(c, get); !leave {
		t.Error("GET during CLIENT PAUSE stays on the loop")
	}
	s.pauseEnd.Store(0)
	s.scripts.active.Add(1)
	if _, leave := s.loopHandOff(c, get); !leave {
		t.Error("GET while a script runs stays on the loop")
	}
	s.scripts.active.Add(-1)
}
