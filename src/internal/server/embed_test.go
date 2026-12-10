// Tests of the mirror server hooks (embed.go).

package server_test

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// newTestMirror returns a mirror with the default configuration.
func newTestMirror() *server.Server {
	cfg := config.Default()
	cfg.Save = nil
	return server.NewMirror(cfg, nil)
}

// argv turns strings into the argument form of a replicated command.
func argv(args ...string) [][]byte {
	out := make([][]byte, len(args))
	for i, a := range args {
		out[i] = []byte(a)
	}
	return out
}

// mirrorApply applies each command line, split on spaces, and fails the test
// on an error.
func mirrorApply(t *testing.T, m *server.Server, lines ...string) {
	t.Helper()
	for _, l := range lines {
		if err := m.ApplyReplicated(argv(strings.Fields(l)...)); err != nil {
			t.Fatalf("ApplyReplicated(%q): %v", l, err)
		}
	}
}

// mirrorDo runs one command on ss and renders its reply.
func mirrorDo(t *testing.T, ss *server.Session, args ...string) string {
	t.Helper()
	v, err := ss.Exec(args...)
	if err != nil {
		t.Fatalf("Exec(%q): %v", args, err)
	}
	return testutil.Render(v, false)
}

// wantReply runs one command on ss and compares its rendered reply.
func wantReply(t *testing.T, ss *server.Session, want string, args ...string) {
	t.Helper()
	if got := mirrorDo(t, ss, args...); got != want {
		t.Errorf("%q = %s, want %s", args, got, want)
	}
}

func TestMirrorAppliesStream(t *testing.T) {
	m := newTestMirror()
	mirrorApply(t, m,
		"PING",
		"SELECT 1",
		"SET k v PXAT 1",
		"MULTI",
		"HSET h f 1",
		"EXEC",
		"REPLCONF GETACK *",
	)
	ss := m.NewSession()
	defer ss.Close()
	wantReply(t, ss, "+OK", "SELECT", "1")
	// The expiry is long past, but a mirror never expires keys itself.
	wantReply(t, ss, `"v"`, "GET", "k")
	wantReply(t, ss, `"1"`, "HGET", "h", "f")
	wantReply(t, ss, ":2", "DBSIZE")
}

func TestMirrorKeepsExpiredFieldsAndKeys(t *testing.T) {
	m := newTestMirror()
	mirrorApply(t, m,
		"HSET h f 1",
		"HPEXPIREAT h 1 FIELDS 1 f",
		"SET k v",
		"PEXPIREAT k 1",
		"APPEND k w",
	)
	ss := m.NewSession()
	defer ss.Close()
	wantReply(t, ss, `"1"`, "HGET", "h", "f")
	wantReply(t, ss, `"vw"`, "GET", "k")
	// Only the master's DEL removes it.
	mirrorApply(t, m, "DEL k")
	wantReply(t, ss, "(nil)", "GET", "k")
}

func TestMirrorRefusesSessionWrites(t *testing.T) {
	m := newTestMirror()
	ss := m.NewSession()
	defer ss.Close()
	if got := mirrorDo(t, ss, "SET", "k", "v"); !strings.HasPrefix(got, "-READONLY") {
		t.Errorf("SET on a mirror session = %s, want READONLY", got)
	}
}

func TestMirrorLoadsSnapshot(t *testing.T) {
	src, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	for _, cmd := range [][]string{
		{"SET", "a", "1"},
		{"SET", "soon", "x", "PX", "20"},
		{"HSET", "h", "f", "1"},
		{"RPUSH", "l", "a", "b"},
		{"SELECT", "2"},
		{"SET", "b", "2"},
		{"SELECT", "0"},
		{"SAVE"},
	} {
		if got := c.DoS(cmd...); strings.HasPrefix(got, "-") {
			t.Fatalf("%q: %s", cmd, got)
		}
	}
	cfg := src.Config()
	snap, err := os.ReadFile(filepath.Join(cfg.Dir, cfg.DBFilename))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond) // "soon" is now past its expiry

	m := newTestMirror()
	// A key and an open transaction that the full sync must discard.
	mirrorApply(t, m, "SET stale 1", "SELECT 3", "SET stale 1", "MULTI")
	for range 2 {
		if err := m.LoadMirror(bufio.NewReader(bytes.NewReader(snap))); err != nil {
			t.Fatalf("LoadMirror: %v", err)
		}
	}
	// The stream after a full sync starts afresh: database 0, no transaction.
	mirrorApply(t, m, "SET after 1")

	ss := m.NewSession()
	defer ss.Close()
	wantReply(t, ss, ":5", "DBSIZE") // a, soon, h, l and after
	wantReply(t, ss, `"x"`, "GET", "soon")
	wantReply(t, ss, "(nil)", "GET", "stale")
	wantReply(t, ss, "+OK", "SELECT", "2")
	wantReply(t, ss, ":1", "DBSIZE")
	wantReply(t, ss, "+OK", "SELECT", "3")
	wantReply(t, ss, ":0", "DBSIZE")
}

func TestMirrorLoadSnapshotError(t *testing.T) {
	m := newTestMirror()
	mirrorApply(t, m, "SET k v")
	if err := m.LoadMirror(bufio.NewReader(strings.NewReader("not a snapshot"))); err == nil {
		t.Fatal("LoadMirror of garbage succeeded")
	}
	ss := m.NewSession()
	defer ss.Close()
	wantReply(t, ss, ":0", "DBSIZE")
}

func TestApplyReplicatedReportsError(t *testing.T) {
	m := newTestMirror()
	if err := m.ApplyReplicated(argv("NOSUCHCMD")); err == nil {
		t.Error("ApplyReplicated(NOSUCHCMD) = nil, want an error")
	}
	mirrorApply(t, m, "SET s v")
	if err := m.ApplyReplicated(argv("LPUSH", "s", "x")); err == nil || !strings.Contains(err.Error(), "WRONGTYPE") {
		t.Errorf("LPUSH on a string = %v, want WRONGTYPE", err)
	}
	// An error inside a transaction only shows in EXEC's reply.
	mirrorApply(t, m, "MULTI", "LPUSH s x", "SET t 1")
	if err := m.ApplyReplicated(argv("EXEC")); err == nil || !strings.Contains(err.Error(), "WRONGTYPE") {
		t.Errorf("EXEC with a failing command = %v, want WRONGTYPE", err)
	}
	// The mirror keeps working after an error.
	mirrorApply(t, m, "SET u 1")
	ss := m.NewSession()
	defer ss.Close()
	wantReply(t, ss, ":3", "DBSIZE")

	if err := newTestServerNotMirror().ApplyReplicated(argv("SET", "k", "v")); err == nil {
		t.Error("ApplyReplicated on a server that is not a mirror = nil, want an error")
	}
}

// newTestServerNotMirror returns an unstarted ordinary server.
func newTestServerNotMirror() *server.Server { return server.New(config.Default(), nil) }

func TestCommandKeysForMirror(t *testing.T) {
	for _, tc := range []struct {
		line string
		keys []string
		ok   bool
	}{
		{"RENAME a b", []string{"a", "b"}, true},
		{"set k v", []string{"k"}, true},
		{"MSET a 1 b 2", []string{"a", "b"}, true},
		{"ZUNIONSTORE d 2 a b", []string{"d", "a", "b"}, true},
		{"SORT s STORE d", []string{"s", "d"}, true},
		{"BF.ADD f x", []string{"f"}, true},
		{"PING", nil, true},
		{"FLUSHALL", nil, true},
		{"NOSUCHCMD a", nil, false},
		{"RENAME a", nil, false},
		{"", nil, false},
	} {
		keys, ok := server.CommandKeys(argv(strings.Fields(tc.line)...))
		if ok != tc.ok || !slices.Equal(keys, tc.keys) {
			t.Errorf("CommandKeys(%q) = %q, %v; want %q, %v", tc.line, keys, ok, tc.keys, tc.ok)
		}
	}
}
