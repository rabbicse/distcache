// Tests for the read-only Stats API.
package server_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

func TestServer_StatsSnapshot(t *testing.T) {
	srv, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("SET", "a", "1")
	first := srv.Stats()
	if want := srv.Config().Shards; len(first.Shards) != want {
		t.Errorf("shards: got %d, want %d", len(first.Shards), want)
	}
	if first.Role != "master" {
		t.Errorf("role: got %q, want master", first.Role)
	}
	if first.Clients < 1 {
		t.Errorf("clients: got %d, want >= 1", first.Clients)
	}
	c.DoS("GET", "a")
	second := srv.Stats()
	if second.Commands <= first.Commands {
		t.Errorf("commands: got %d then %d, want increase", first.Commands, second.Commands)
	}
	var keys int64
	for _, sh := range second.Shards {
		keys += sh.Keys
	}
	if keys != 1 {
		t.Errorf("keys: got %d, want 1", keys)
	}
}

// TestServer_StatsSnapshotDashboardFields checks the counters the dashboard
// charts: writes, command calls and run time, cores, persistence flags and
// a blocked client.
func TestServer_StatsSnapshotDashboardFields(t *testing.T) {
	srv, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	before := srv.Stats()
	c.DoS("SET", "a", "1")
	c.DoS("GET", "a")
	// A command longer than a timer tick, so run time rises where the
	// clock is coarse (Windows advances it every 0.5 to 15.6 ms).
	c.DoS("DEBUG", "SLEEP", "0.02")
	after := srv.Stats()
	if after.Writes-before.Writes != 1 {
		t.Errorf("writes: got +%d, want +1", after.Writes-before.Writes)
	}
	if after.CmdCalls-before.CmdCalls < 2 {
		t.Errorf("calls: got +%d, want at least +2", after.CmdCalls-before.CmdCalls)
	}
	if after.CmdNanos <= before.CmdNanos {
		t.Errorf("run time: got %d then %d, want an increase", before.CmdNanos, after.CmdNanos)
	}
	if after.Cores < 1 {
		t.Errorf("cores: got %d", after.Cores)
	}
	if after.AOFEnabled || after.Replicas != 0 || after.LastSave == 0 || !after.LastBgsaveOK {
		t.Errorf("persistence/replication: got %+v", after)
	}
	if after.ChangesSinceSave < 1 {
		t.Errorf("changes since save: got %d, want at least 1", after.ChangesSinceSave)
	}

	b := testutil.MustDial(t, addr)
	if err := b.Send("BLPOP", "nothing", "0"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for srv.Stats().Blocked != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("blocked: got %d, want 1", srv.Stats().Blocked)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestServer_CommandstatsMicroseconds checks that INFO commandstats still
// reports microseconds now that the run time is kept in nanoseconds.
func TestServer_CommandstatsMicroseconds(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("DEBUG", "SLEEP", "0.01")
	// Do, not DoS: DoS quotes the bulk reply, which turns its CRLFs into
	// literal backslash escapes and leaves nothing to split on.
	v, err := c.Do("INFO", "commandstats")
	if err != nil {
		t.Fatal(err)
	}
	line := ""
	for l := range strings.SplitSeq(string(v.Str), "\r\n") {
		if strings.HasPrefix(l, "cmdstat_debug:") {
			line = l
		}
	}
	_, rest, _ := strings.Cut(line, "usec=")
	usec, _, _ := strings.Cut(rest, ",")
	n, err := strconv.Atoi(usec)
	if err != nil || n < 10_000 || n > 2_000_000 {
		t.Fatalf("got %q, want usec of a 10ms sleep", line)
	}
}
