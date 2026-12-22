//go:build linux

// Tests for the event loop's hand-over policy.

package server

import (
	"slices"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
)

// loopArgs turns a request's words into its arguments.
func loopArgs(words ...string) [][]byte {
	args := make([][]byte, len(words))
	for i, a := range words {
		args[i] = []byte(a)
	}
	return args
}

// TestLoopHandOff checks which requests leave the event loop, and why.
func TestLoopHandOff(t *testing.T) {
	cfg := config.Default()
	cfg.Dir = t.TempDir()
	s := New(cfg, nil)
	c := &Client{s: s}
	cases := []struct {
		args []string
		want loopReason
	}{
		{[]string{"GET", "k"}, loopStay},
		{[]string{"set", "k", "v"}, loopStay},
		{[]string{"MULTI"}, loopStay},
		{[]string{"EXEC"}, loopStay},
		{[]string{"AUTH", "pw"}, loopStay},
		{[]string{"CLIENT", "SETNAME", "x"}, loopStay},
		{[]string{"CLUSTER", "SLOTS"}, loopStay},
		{[]string{"NOSUCHCMD"}, loopStay},
		{[]string{"SCAN", "0"}, loopStay},
		{[]string{"RANDOMKEY"}, loopStay},
		{[]string{"LRANGE", "l", "0", "-1"}, loopStay},
		{[]string{"BLPOP", "q", "0"}, loopLeaveWait},
		{[]string{"XREAD", "STREAMS", "s", "0"}, loopLeaveWait},
		{[]string{"WAIT", "1", "0"}, loopLeaveWait},
		{[]string{"SUBSCRIBE", "c"}, loopLeaveWait},
		{[]string{"MONITOR"}, loopLeaveWait},
		{[]string{"PSYNC", "?", "-1"}, loopLeaveWait},
		{[]string{"EVAL", "return 1", "0"}, loopLeaveWait},
		{[]string{"DEBUG", "SLEEP", "0"}, loopLeaveWait},
		{[]string{"CLIENT", "PAUSE", "100"}, loopLeaveWait},
		{[]string{"CLIENT", "TRACKING", "ON"}, loopLeaveWait},
		{[]string{"CLIENT"}, loopLeaveWait},
		{[]string{"CLUSTER", "FAILOVER"}, loopLeaveWait},
		{[]string{"KEYS", "*"}, loopLeavePredicted},
		{[]string{"FLUSHALL"}, loopLeavePredicted},
		{[]string{"SWAPDB", "0", "1"}, loopLeavePredicted},
		{[]string{"SORT", "l"}, loopLeavePredicted},
		{[]string{"SUNION", "a", "b"}, loopLeavePredicted},
		{[]string{"ZINTERSTORE", "d", "1", "a"}, loopLeavePredicted},
	}
	for _, tc := range cases {
		if _, got := s.loopHandOff(c, loopArgs(tc.args...)); got != tc.want {
			t.Errorf("%v: hand-off %v, want %v", tc.args, got, tc.want)
		}
	}
	for _, n := range loopHandOffCommands {
		if cmd := s.commands[n]; cmd == nil || cmd.loopLeave != loopLeaveWait {
			t.Errorf("%s: not in the table or not flagged to wait", n)
		}
	}
	for _, n := range loopSlowCommands {
		if cmd := s.commands[n]; cmd == nil || cmd.loopLeave != loopLeavePredicted {
			t.Errorf("%s: not in the table or not flagged as predicted slow", n)
		}
	}
	// Every command that walks the keyspace or locks every shard leaves,
	// unless listed as bounded, so a new one cannot be forgotten.
	for n, cmd := range s.commands {
		if (cmd.Has(FlagGlobal) || cmd.Has(FlagLockAll)) && cmd.loopLeave == loopStay &&
			!slices.Contains(loopBoundedGlobal, cmd.Name) {
			t.Errorf("%s: global or lockall but stays on the loop", n)
		}
	}
	get := loopArgs("GET", "k")
	if cmd, _ := s.loopHandOff(c, get); cmd != s.commands["get"] {
		t.Errorf("loopHandOff returned %v, want the GET command", cmd)
	}
	s.pauseEnd.Store(1)
	if _, why := s.loopHandOff(c, get); why != loopLeaveWait {
		t.Error("GET during CLIENT PAUSE stays on the loop")
	}
	s.pauseEnd.Store(0)
	s.scripts.active.Add(1)
	if _, why := s.loopHandOff(c, get); why != loopLeaveWait {
		t.Error("GET while a script runs stays on the loop")
	}
	s.scripts.active.Add(-1)
}

// TestLoopHandOff_AOFAlways checks that under appendfsync always with the
// AOF open, writes and EXEC leave the loop and reads stay, and that
// everysec or a closed AOF keeps writes on it.
func TestLoopHandOff_AOFAlways(t *testing.T) {
	cfg := config.Default()
	cfg.Dir = t.TempDir()
	s := New(cfg, nil)
	c := &Client{s: s}
	set, exec, get := loopArgs("SET", "k", "v"), loopArgs("EXEC"), loopArgs("GET", "k")
	s.propagator.setAppendFsync("always")
	if _, why := s.loopHandOff(c, set); why != loopStay {
		t.Error("SET leaves the loop under always with no AOF open")
	}
	s.propagator.aofOn.Store(true)
	defer s.propagator.aofOn.Store(false)
	for _, args := range [][][]byte{set, exec} {
		if _, why := s.loopHandOff(c, args); why != loopLeavePredicted {
			t.Errorf("%s under appendfsync always: %v, want predicted", args[0], why)
		}
	}
	if _, why := s.loopHandOff(c, get); why != loopStay {
		t.Error("GET leaves the loop under appendfsync always")
	}
	s.propagator.setAppendFsync("everysec")
	if _, why := s.loopHandOff(c, set); why != loopStay {
		t.Error("SET leaves the loop under everysec")
	}
}

// TestLoopHandOffVSIM checks a VSIM ... TRUTH leaves the loop to wait for
// the helper only while one is connected and vset-gpu is not off, and that
// every other VSIM stays: the loop never waits on the helper.
func TestLoopHandOffVSIM(t *testing.T) {
	cfg := config.Default()
	cfg.Dir = t.TempDir()
	s := New(cfg, nil)
	c := &Client{s: s}
	truth := loopArgs("VSIM", "k", "VALUES", "2", "1", "0", "COUNT", "5", "truth")
	plain := loopArgs("VSIM", "k", "VALUES", "2", "1", "0", "COUNT", "5")
	if _, why := s.loopHandOff(c, truth); why != loopStay {
		t.Errorf("VSIM TRUTH without a helper: %v, want stay", why)
	}
	f := StartFakeGPU(t)
	s.gpu.start(gpuTarget{path: f.Path, explicit: true})
	t.Cleanup(s.gpu.stop)
	deadline := time.Now().Add(3 * time.Second)
	for !s.gpu.connected() {
		if time.Now().After(deadline) {
			t.Fatal("helper not connected after 3s")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, why := s.loopHandOff(c, truth); why != loopLeaveWait {
		t.Errorf("VSIM TRUTH with a helper: %v, want wait", why)
	}
	if _, why := s.loopHandOff(c, plain); why != loopStay {
		t.Errorf("VSIM without TRUTH with a helper: %v, want stay", why)
	}
	if err := cfg.Set("vset-gpu", "off", true); err != nil {
		t.Fatal(err)
	}
	if _, why := s.loopHandOff(c, truth); why != loopStay {
		t.Errorf("VSIM TRUTH with vset-gpu off: %v, want stay", why)
	}
}
