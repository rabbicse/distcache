// Tests of the module state registry: persistence of non-key module state
// and its FLUSHDB, FLUSHALL and SWAPDB behaviour.

package server_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// startFake starts a server in dir with the fake module and its command.
func startFake(t *testing.T, dir string, mutate func(*config.Config)) (*server.Server, *server.FakeModule, *testutil.Client) {
	t.Helper()
	f := server.EnableFakeModule(dir)
	s, addr := testutil.StartServer(t, func(c *config.Config) {
		c.Dir = dir
		if mutate != nil {
			mutate(c)
		}
	})
	s.RegisterFakeCommands()
	return s, f, testutil.MustDial(t, addr)
}

// wantDefs fails unless the fake holds exactly the definitions want.
func wantDefs(t *testing.T, f *server.FakeModule, want ...string) {
	t.Helper()
	if got := f.Defs(); !slices.Equal(got, want) {
		t.Fatalf("definitions = %v, want %v", got, want)
	}
}

func TestModuleAuxSnapshotRestart(t *testing.T) {
	dir := t.TempDir()
	s, _, c := startFake(t, dir, nil)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "FAKE.CREATE", "a"),
		testutil.S("+OK", "FAKE.CREATE", "b"),
		testutil.S("+OK", "SET", "k", "v"),
		testutil.S("+OK", "SAVE"),
	})
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, f, c := startFake(t, dir, nil)
	wantDefs(t, f, "a", "b")
	testutil.RunScript(t, c, []testutil.Step{testutil.S(`"v"`, "GET", "k")})
}

func TestModuleAuxDebugReload(t *testing.T) {
	_, f, c := startFake(t, t.TempDir(), nil)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "FAKE.CREATE", "a"),
		testutil.S("+OK", "DEBUG", "RELOAD"),
	})
	wantDefs(t, f, "a")
}

func TestModuleAuxAOFRewritePreamble(t *testing.T) {
	dir := t.TempDir()
	aof := func(c *config.Config) { c.AppendOnly.Store(true) }
	s, _, c := startFake(t, dir, aof)
	testutil.RunScript(t, c, []testutil.Step{testutil.S("+OK", "FAKE.CREATE", "a")})
	if got := c.DoS("BGREWRITEAOF"); got[0] != '+' {
		t.Fatalf("BGREWRITEAOF: %s", got)
	}
	waitInfoField(t, c, "persistence", "aof_rewrite_in_progress:0")
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	// FAKE.CREATE is not registered while the AOF loads, so the definition
	// can only come from the preamble's auxiliary record.
	_, f, _ := startFake(t, dir, aof)
	wantDefs(t, f, "a")
}

func TestModuleAuxReplica(t *testing.T) {
	ms, _, mc := startFake(t, t.TempDir(), nil)
	testutil.RunScript(t, mc, []testutil.Step{testutil.S("+OK", "FAKE.CREATE", "full")})
	_, rf, rc := startFake(t, t.TempDir(), nil)
	// Stale state on the replica must be replaced by the full sync.
	testutil.RunScript(t, rc, []testutil.Step{testutil.S("+OK", "FAKE.CREATE", "stale")})
	replicaOf(t, rc, ms.Addr())
	waitFor(t, "full sync of the definitions", func() bool { return slices.Equal(rf.Defs(), []string{"full"}) })
	testutil.RunScript(t, mc, []testutil.Step{testutil.S("+OK", "FAKE.CREATE", "streamed")})
	waitFor(t, "the streamed definition", func() bool { return slices.Equal(rf.Defs(), []string{"full", "streamed"}) })
}

// FLUSHDB (of any database) and FLUSHALL reach the module; SWAPDB too. The
// fake follows RediSearch 8.4: a flush drops every index, a swap none.
func TestModuleStateFlushAndSwap(t *testing.T) {
	_, f, c := startFake(t, t.TempDir(), nil)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "FAKE.CREATE", "a"),
		testutil.S("+OK", "SWAPDB", "0", "1"),
	})
	wantDefs(t, f, "a")
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "SELECT", "3"),
		testutil.S("+OK", "FLUSHDB"),
	})
	wantDefs(t, f)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "FAKE.CREATE", "b"),
		testutil.S("+OK", "FLUSHALL"),
	})
	wantDefs(t, f)
}

func TestModuleAuxSaveErrorFailsSave(t *testing.T) {
	_, f, c := startFake(t, t.TempDir(), nil)
	f.SetSaveErr(errors.New("boom"))
	if got := c.DoS("SAVE"); got[0] != '-' {
		t.Fatalf("SAVE = %s, want an error", got)
	}
	if got := c.DoS("BGREWRITEAOF"); got[0] != '+' {
		t.Fatalf("BGREWRITEAOF: %s", got)
	}
	waitInfoField(t, c, "persistence", "aof_last_bgrewrite_status:err")
	f.SetSaveErr(nil)
	testutil.RunScript(t, c, []testutil.Step{testutil.S("+OK", "SAVE")})
}

func TestModuleStateRollback(t *testing.T) {
	s, f, c := startFake(t, t.TempDir(), nil)
	testutil.RunScript(t, c, []testutil.Step{testutil.S("+OK", "FAKE.CREATE", "kept")})
	if err := s.RollbackModuleStateForTest(func() { f.FlushDB(-1) }); err != nil {
		t.Fatal(err)
	}
	wantDefs(t, f, "kept")
}

// A rollback leaves alone a state it could not restore: one that is neither
// persisted nor rebuilt from the keys.
func TestModuleStateRollbackKeepsPlainState(t *testing.T) {
	dir := t.TempDir()
	plain := server.EnableFakePlain(dir)
	s, _, _ := startFake(t, dir, nil)
	before := plain.Resets()
	if err := s.RollbackModuleStateForTest(func() {}); err != nil {
		t.Fatal(err)
	}
	if got := plain.Resets(); got != before {
		t.Fatalf("Reset called %d times by the rollback", got-before)
	}
}

// noModule is the load error for saved data of a module the server lacks.
const noModule = "no matching module 'fake'"

// wantLoadRefused fails unless a server without the fake refuses to start
// from dir, and one with it still finds the definition there.
func wantLoadRefused(t *testing.T, dir string, mutate func(*config.Config)) {
	t.Helper()
	server.DisableFakeModule(dir)
	err := testutil.StartServerErr(t, testutil.Options{Mutate: func(c *config.Config) {
		c.Dir = dir
		if mutate != nil {
			mutate(c)
		}
	}})
	if err == nil || !strings.Contains(err.Error(), noModule) {
		t.Fatalf("start without the module = %v, want an error with %q", err, noModule)
	}
	_, f, _ := startFake(t, dir, mutate)
	wantDefs(t, f, "a")
}

func TestModuleAuxUnknownModuleSnapshot(t *testing.T) {
	dir := t.TempDir()
	s, _, c := startFake(t, dir, nil)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "FAKE.CREATE", "a"),
		testutil.S("+OK", "SAVE"),
	})
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	wantLoadRefused(t, dir, nil)
}

func TestModuleAuxUnknownModuleAOFPreamble(t *testing.T) {
	dir := t.TempDir()
	aof := func(c *config.Config) { c.AppendOnly.Store(true) }
	s, _, c := startFake(t, dir, aof)
	testutil.RunScript(t, c, []testutil.Step{testutil.S("+OK", "FAKE.CREATE", "a")})
	if got := c.DoS("BGREWRITEAOF"); got[0] != '+' {
		t.Fatalf("BGREWRITEAOF: %s", got)
	}
	waitInfoField(t, c, "persistence", "aof_rewrite_in_progress:0")
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	wantLoadRefused(t, dir, aof)
}

// A replica without the module refuses the full sync before it touches its
// own data, so neither the dataset nor the saved dump is lost.
func TestModuleAuxUnknownModuleReplica(t *testing.T) {
	ms, _, mc := startFake(t, t.TempDir(), nil)
	testutil.RunScript(t, mc, []testutil.Step{
		testutil.S("+OK", "FAKE.CREATE", "a"),
		testutil.S("+OK", "SET", "theirs", "v"),
	})
	var logs testutil.LogBuffer
	dir := t.TempDir()
	inDir := func(c *config.Config) { c.Dir = dir }
	rs, addr := testutil.StartServerOpts(t, testutil.Options{Log: logs.Logger(), Mutate: inDir})
	rc := testutil.MustDial(t, addr)
	own := []testutil.Step{
		testutil.S(":2", "DBSIZE"),
		testutil.S(`"1"`, "GET", "mine:1"),
		testutil.S(`"2"`, "GET", "mine:2"),
	}
	testutil.RunScript(t, rc, []testutil.Step{
		testutil.S("+OK", "MSET", "mine:1", "1", "mine:2", "2"),
		testutil.S("+OK", "SAVE"),
	})
	dump := filepath.Join(dir, "dump.dcs")
	saved, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	replicaOf(t, rc, ms.Addr())
	waitFor(t, "the full sync to fail", func() bool { return strings.Contains(logs.String(), noModule) })
	if got := rc.DoS("INFO", "replication"); !strings.Contains(got, "master_link_status:down") {
		t.Errorf("replica link is not down: %s", got)
	}
	testutil.RunScript(t, rc, own)
	if now, err := os.ReadFile(dump); err != nil || !bytes.Equal(now, saved) {
		t.Errorf("the dump changed: %d bytes, was %d (%v)", len(now), len(saved), err)
	}
	// Shutdown saves what is in memory, as SIGTERM does.
	if err := rs.Shutdown(true); err != nil {
		t.Fatal(err)
	}
	_, addr = testutil.StartServer(t, inDir)
	testutil.RunScript(t, testutil.MustDial(t, addr), own)
}
