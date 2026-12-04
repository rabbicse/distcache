// Functional scenario: durability. Data of every type (with TTLs) is written,
// the server is stopped and a new one is started on the same directory, via
// either a SAVE snapshot or an append-only file.
package functional_test

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// startOn boots a server whose data directory is dir.
func startOn(t *testing.T, dir string, aof bool) (*server.Server, *testutil.Client) {
	t.Helper()
	s, addr := testutil.StartServer(t, func(c *config.Config) {
		c.Dir = dir
		c.AppendOnly.Store(aof)
	})
	return s, testutil.MustDial(t, addr)
}

func TestDurability_SaveAndRestart(t *testing.T) {
	dir := t.TempDir()
	s, c := startOn(t, dir, false)
	populate(t, c)
	expect(t, c, "+OK", "SAVE")
	// Stop without the shutdown save: the explicit SAVE alone must suffice.
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, c2 := startOn(t, dir, false)
	verify(t, c2)
}

func TestDurability_SnapshotOnShutdown(t *testing.T) {
	dir := t.TempDir()
	s, c := startOn(t, dir, false)
	populate(t, c)
	if err := s.Shutdown(true); err != nil { // like SHUTDOWN SAVE
		t.Fatal(err)
	}
	_, c2 := startOn(t, dir, false)
	verify(t, c2)
}

func TestDurability_BGSaveSnapshotIsPointInTime(t *testing.T) {
	dir := t.TempDir()
	s, c := startOn(t, dir, false)
	populate(t, c)
	expect(t, c, "+Background saving started", "BGSAVE")
	waitFor(t, "BGSAVE to finish", func() bool { return infoField(c, "persistence", "rdb_bgsave_in_progress") == "0" })
	c.DoS("SET", "after", "bgsave") // not in the snapshot
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, c2 := startOn(t, dir, false)
	expect(t, c2, "(nil)", "GET", "after")
	expect(t, c2, `"hello"`, "GET", "str")
}

func TestDurability_AppendOnlyReplay(t *testing.T) {
	dir := t.TempDir()
	s, c := startOn(t, dir, true)
	populate(t, c)
	// Mutations after the initial writes must replay in order too.
	c.DoS("SET", "gone", "x")
	c.DoS("DEL", "gone")
	c.DoS("INCR", "counter")
	c.DoS("INCR", "counter")
	expect(t, c, "+OK", "SET", "short", "v", "PX", "100000")
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, c2 := startOn(t, dir, true)
	expect(t, c2, `"2"`, "GET", "counter")
	expect(t, c2, "(nil)", "GET", "gone")
	if p := integer(t, c2, "PTTL", "short"); p < 50000 || p > 100000 {
		t.Errorf("PTTL short = %d after replay", p)
	}
	c2.DoS("DEL", "counter", "short")
	verify(t, c2)
}

// TestDurability_SwitchSnapshotToAppendOnly: an operator who ran on snapshots
// restarts with appendonly yes. The snapshot's data must be served and must
// still be there after the next restart, which loads only the AOF.
func TestDurability_SwitchSnapshotToAppendOnly(t *testing.T) {
	dir := t.TempDir()
	s, c := startOn(t, dir, false)
	populate(t, c)
	expect(t, c, "+OK", "SAVE")
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}

	s, c = startOn(t, dir, true)
	verify(t, c)
	expect(t, c, "+OK", "SET", "written-with-aof", "1")
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}

	_, c = startOn(t, dir, true)
	expect(t, c, `"1"`, "GET", "written-with-aof")
	c.DoS("DEL", "written-with-aof")
	verify(t, c)
}

func TestDurability_RewriteThenRestart(t *testing.T) {
	dir := t.TempDir()
	s, c := startOn(t, dir, true)
	populate(t, c)
	for range 50 {
		c.DoS("INCR", "churn")
	}
	expect(t, c, "+Background append only file rewriting started", "BGREWRITEAOF")
	waitFor(t, "AOF rewrite to finish", func() bool { return infoField(c, "persistence", "aof_rewrite_in_progress") == "0" })
	c.DoS("INCR", "churn") // written after the rewrite
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, c2 := startOn(t, dir, true)
	expect(t, c2, `"51"`, "GET", "churn")
	c2.DoS("DEL", "churn")
	verify(t, c2)
}

func TestDurability_ExpiredWhileDownStaysGone(t *testing.T) {
	dir := t.TempDir()
	s, c := startOn(t, dir, false)
	c.DoS("SET", "short", "v", "PX", "150")
	c.DoS("SET", "long", "v", "EX", "1000")
	expect(t, c, "+OK", "SAVE")
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, c2 := startOn(t, dir, false)
	waitFor(t, "short key to be gone after restart", func() bool { return c2.DoS("GET", "short") == "(nil)" })
	expect(t, c2, `"v"`, "GET", "long")
}
