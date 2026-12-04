// Tests that turning the AOF on keeps the data that was only in the snapshot,
// at startup and with CONFIG SET appendonly yes.
package server_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// startOn starts a server on dir with the AOF on or off.
func startOn(t *testing.T, dir string, aof bool) (*server.Server, *testutil.Client) {
	t.Helper()
	s, addr := testutil.StartServer(t, func(c *config.Config) {
		c.Dir = dir
		c.AppendOnly.Store(aof)
		c.AppendFsync = "everysec"
	})
	return s, testutil.MustDial(t, addr)
}

// snapshotKeys are written before the AOF exists and must survive every
// later restart.
var snapshotKeys = [][]string{
	{"SET", "snap:str", "v1"},
	{"HSET", "snap:hash", "f", "v"},
	{"RPUSH", "snap:list", "a", "b"},
	{"SET", "snap:ttl", "v", "EX", "100000"},
}

// checkSnapshotKeys fails for every snapshot key that is missing.
func checkSnapshotKeys(t *testing.T, c *testutil.Client, when string) {
	t.Helper()
	for _, want := range []struct {
		cmd   []string
		reply string
	}{
		{[]string{"GET", "snap:str"}, `"v1"`},
		{[]string{"HGET", "snap:hash", "f"}, `"v"`},
		{[]string{"LRANGE", "snap:list", "0", "-1"}, `*["a", "b"]`},
		{[]string{"GET", "snap:ttl"}, `"v"`},
	} {
		if got := c.DoS(want.cmd...); got != want.reply {
			t.Errorf("%s: %v: got %s, want %s", when, want.cmd, got, want.reply)
		}
	}
}

// writeSnapshotOnly fills dir with a snapshot and no AOF.
func writeSnapshotOnly(t *testing.T, dir string) {
	t.Helper()
	s, c := startOn(t, dir, false)
	for _, cmd := range snapshotKeys {
		c.DoS(cmd...)
	}
	if got := c.DoS("SAVE"); got != "+OK" {
		t.Fatalf("SAVE: got %s", got)
	}
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, s.Config().AppendFilename)); !os.IsNotExist(err) {
		t.Fatalf("setup: an AOF exists before appendonly is turned on (stat: %v)", err)
	}
}

// TestAOF_StartupWithSnapshotKeepsData: a snapshot and no AOF, started with
// appendonly yes, must give an AOF that holds the snapshot's keys before any
// client is served, so the next restart keeps them.
func TestAOF_StartupWithSnapshotKeepsData(t *testing.T) {
	dir := t.TempDir()
	writeSnapshotOnly(t, dir)

	s, c := startOn(t, dir, true)
	data, err := os.ReadFile(filepath.Join(dir, s.Config().AppendFilename))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("DCSNAP")) {
		t.Errorf("AOF after first start with appendonly yes: want a DCSNAP preamble, got %d bytes starting %q",
			len(data), data[:min(len(data), 16)])
	}
	checkSnapshotKeys(t, c, "first start with appendonly yes")
	c.DoS("SET", "aof:after", "x")
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}

	_, c = startOn(t, dir, true)
	checkSnapshotKeys(t, c, "second start with appendonly yes")
	if got := c.DoS("GET", "aof:after"); got != `"x"` {
		t.Errorf("second start: GET aof:after: got %s, want \"x\"", got)
	}
}

// TestAOF_ConfigSetAppendonlyKeepsData turns the AOF on at runtime, also
// while another rewrite is running, and checks that a restart keeps the keys
// written before and after.
func TestAOF_ConfigSetAppendonlyKeepsData(t *testing.T) {
	for _, busy := range []bool{false, true} {
		name := "idle"
		if busy {
			name = "rewrite-in-progress"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeSnapshotOnly(t, dir)
			s, c := startOn(t, dir, false)
			c.DoS("SET", "before:enable", "1")
			var release func()
			if busy {
				release = s.HoldAOFRewrite()
			}
			if got := c.DoS("CONFIG", "SET", "appendonly", "yes"); got != "+OK" {
				t.Fatalf("CONFIG SET appendonly yes: got %s", got)
			}
			if release != nil {
				release()
			}
			waitInfoField(t, c, "persistence", "aof_enabled:1")
			waitInfoField(t, c, "persistence", "aof_rewrite_in_progress:0")
			c.DoS("SET", "after:enable", "2")
			if err := s.Shutdown(false); err != nil {
				t.Fatal(err)
			}

			_, c = startOn(t, dir, true)
			checkSnapshotKeys(t, c, "restart after CONFIG SET appendonly yes")
			for k, v := range map[string]string{"before:enable": `"1"`, "after:enable": `"2"`} {
				if got := c.DoS("GET", k); got != v {
					t.Errorf("restart: GET %s: got %s, want %s", k, got, v)
				}
			}
		})
	}
}
