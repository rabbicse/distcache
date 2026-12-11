// Tests of rdbcompression end to end: SAVE files, the AOF rewrite preamble,
// restarts with the other setting, and replica full sync.
package server_test

import (
	"bufio"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// Version bytes after the "DCSNAP" magic.
const (
	plainSnapshot      = 1
	compressedSnapshot = 2
)

// startCompression starts a server on dir with rdbcompression and appendonly
// as given.
func startCompression(t *testing.T, dir string, compress, aof bool) (*server.Server, *testutil.Client) {
	t.Helper()
	s, addr := testutil.StartServer(t, func(c *config.Config) {
		c.Dir = dir
		c.RDBCompression.Store(compress)
		c.AppendOnly.Store(aof)
	})
	return s, testutil.MustDial(t, addr)
}

// snapshotVersion returns the version byte of the snapshot that starts data.
func snapshotVersion(t *testing.T, data []byte) byte {
	t.Helper()
	if len(data) < 7 || string(data[:6]) != "DCSNAP" {
		t.Fatalf("not a snapshot: %q", data[:min(len(data), 16)])
	}
	return data[6]
}

// fileVersion returns the version byte of the snapshot that starts the file.
func fileVersion(t *testing.T, path string) byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return snapshotVersion(t, data)
}

func TestRDBCompression_SaveAndLoadEitherSetting(t *testing.T) {
	for _, tc := range []struct{ write, read bool }{{true, false}, {true, true}, {false, true}} {
		dir := t.TempDir()
		s, c := startCompression(t, dir, tc.write, false)
		for _, cmd := range snapshotKeys {
			c.DoS(cmd...)
		}
		c.DoS("SET", "big", strings.Repeat("compressible ", 100_000))
		if got := c.DoS("SAVE"); got != "+OK" {
			t.Fatalf("SAVE: got %s", got)
		}
		path := filepath.Join(dir, s.Config().DBFilename)
		want := byte(plainSnapshot)
		if tc.write {
			want = compressedSnapshot
		}
		if got := fileVersion(t, path); got != want {
			t.Errorf("rdbcompression %v: snapshot version %d, want %d", tc.write, got, want)
		}
		if err := s.Shutdown(false); err != nil {
			t.Fatal(err)
		}
		_, c = startCompression(t, dir, tc.read, false)
		checkSnapshotKeys(t, c, "after restart")
		if got := c.DoS("STRLEN", "big"); got != ":1300000" {
			t.Errorf("STRLEN big: got %s", got)
		}
	}
}

func TestRDBCompression_ConfigSetAndDebugReload(t *testing.T) {
	dir := t.TempDir()
	s, c := startCompression(t, dir, false, false)
	if got := c.DoS("CONFIG", "GET", "rdbcompression"); got != `*["rdbcompression", "no"]` {
		t.Errorf("CONFIG GET: got %s", got)
	}
	if got := c.DoS("CONFIG", "SET", "rdbcompression", "yes"); got != "+OK" {
		t.Fatalf("CONFIG SET: got %s", got)
	}
	for _, cmd := range snapshotKeys {
		c.DoS(cmd...)
	}
	if got := c.DoS("SAVE"); got != "+OK" {
		t.Fatalf("SAVE: got %s", got)
	}
	if got := fileVersion(t, filepath.Join(dir, s.Config().DBFilename)); got != compressedSnapshot {
		t.Errorf("after CONFIG SET: snapshot version %d, want %d", got, compressedSnapshot)
	}
	if got := c.DoS("DEBUG", "RELOAD"); got != "+OK" {
		t.Fatalf("DEBUG RELOAD: got %s", got)
	}
	checkSnapshotKeys(t, c, "after DEBUG RELOAD")
}

// TestRDBCompression_DumpUnchanged: DUMP payloads do not depend on the
// setting.
func TestRDBCompression_DumpUnchanged(t *testing.T) {
	_, c := startCompression(t, t.TempDir(), false, false)
	c.DoS("SET", "k", strings.Repeat("a", 1000))
	plain := c.DoS("DUMP", "k")
	c.DoS("CONFIG", "SET", "rdbcompression", "yes")
	if got := c.DoS("DUMP", "k"); got != plain {
		t.Errorf("DUMP changed with rdbcompression yes:\n%s\n%s", got, plain)
	}
}

// TestRDBCompression_AOFPreamble: the rewritten AOF has a compressed preamble
// followed by commands, and loads with either setting.
func TestRDBCompression_AOFPreamble(t *testing.T) {
	dir := t.TempDir()
	s, c := startCompression(t, dir, true, true)
	for _, cmd := range snapshotKeys {
		c.DoS(cmd...)
	}
	c.DoS("BGREWRITEAOF")
	waitInfoField(t, c, "persistence", "aof_rewrite_in_progress:0")
	c.DoS("SET", "aof:after", "x")
	path := filepath.Join(dir, s.Config().AppendFilename)
	if got := fileVersion(t, path); got != compressedSnapshot {
		t.Errorf("AOF preamble version %d, want %d", got, compressedSnapshot)
	}
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	for _, compress := range []bool{false, true} {
		s, c = startCompression(t, dir, compress, true)
		checkSnapshotKeys(t, c, "restart from the AOF")
		if got := c.DoS("GET", "aof:after"); got != `"x"` {
			t.Errorf("command after the preamble: GET got %s", got)
		}
		if err := s.Shutdown(false); err != nil {
			t.Fatal(err)
		}
	}
}

// fullSyncVersion runs a PSYNC handshake on addr, announcing capas, and
// returns the version of the snapshot the master sends.
func fullSyncVersion(t *testing.T, addr string, capas ...string) byte {
	t.Helper()
	c := testutil.MustDial(t, addr)
	args := []string{"REPLCONF"}
	for _, capa := range capas {
		args = append(args, "capa", capa)
	}
	if got := c.DoS(args...); got != "+OK" {
		t.Fatalf("%v: got %s", args, got)
	}
	if got := c.DoS("PSYNC", "?", "-1"); !strings.HasPrefix(got, "+FULLRESYNC") {
		t.Fatalf("PSYNC: got %s", got)
	}
	data, err := c.ReadSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	return snapshotVersion(t, data)
}

// TestRDBCompression_FullSyncNeedsCapability: only a replica that says it can
// read a compressed snapshot is sent one, so an older replica keeps working.
func TestRDBCompression_FullSyncNeedsCapability(t *testing.T) {
	for _, tc := range []struct {
		compress bool
		capas    []string
		want     byte
	}{
		{true, []string{"eof", "psync2"}, plainSnapshot},
		{true, []string{"eof", "psync2", "dcsnap-compression"}, compressedSnapshot},
		{true, []string{"DCSNAP-COMPRESSION"}, compressedSnapshot},
		{false, []string{"eof", "psync2", "dcsnap-compression"}, plainSnapshot},
	} {
		m, addr := testutil.StartServer(t, func(c *config.Config) { c.RDBCompression.Store(tc.compress) })
		// No keepalive line before the reply, however slow the machine.
		m.SetReplKeepalive(time.Hour)
		testutil.MustDial(t, addr).DoS("SET", "k", "v")
		if got := fullSyncVersion(t, addr, tc.capas...); got != tc.want {
			t.Errorf("rdbcompression %v, capa %v: version %d, want %d", tc.compress, tc.capas, got, tc.want)
		}
	}
}

// TestRDBCompression_ReplicaAnnouncesCapability reads the handshake a replica
// sends, with its own compression off.
func TestRDBCompression_ReplicaAnnouncesCapability(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	capas := make(chan []string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		r := resp.NewReader(bufio.NewReader(conn), 4096)
		var seen []string
		for {
			args, err := r.ReadCommand()
			if err != nil {
				return
			}
			if len(args) == 0 {
				continue
			}
			switch strings.ToUpper(string(args[0])) {
			case "PSYNC":
				capas <- seen
				return
			case "REPLCONF":
				for i := 1; i+1 < len(args); i += 2 {
					if strings.EqualFold(string(args[i]), "capa") {
						seen = append(seen, string(args[i+1]))
					}
				}
			}
			if _, err := conn.Write([]byte("+OK\r\n")); err != nil {
				return
			}
		}
	}()
	_, c := startCompression(t, t.TempDir(), false, false)
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	c.DoS("REPLICAOF", "127.0.0.1", port)
	var got []string
	waitFor(t, "the replica's PSYNC", func() bool {
		select {
		case got = <-capas:
			return true
		default:
			return false
		}
	})
	c.DoS("REPLICAOF", "NO", "ONE")
	if !slices.Contains(got, "dcsnap-compression") {
		t.Errorf("capabilities announced: %v, want dcsnap-compression", got)
	}
}

// TestRDBCompression_Replication: full sync and the stream after it work with
// the setting on at either end only.
func TestRDBCompression_Replication(t *testing.T) {
	for _, masterOn := range []bool{true, false} {
		m, mc := startCompression(t, t.TempDir(), masterOn, false)
		for _, cmd := range snapshotKeys {
			mc.DoS(cmd...)
		}
		for i := range 500 {
			mc.DoS("SET", "k:"+strconv.Itoa(i), strings.Repeat("value ", 50))
		}
		_, rc := startCompression(t, t.TempDir(), !masterOn, false)
		_, port, _ := net.SplitHostPort(m.Addr())
		rc.DoS("REPLICAOF", "127.0.0.1", port)
		waitInfoField(t, rc, "replication", "master_link_status:up")
		checkSnapshotKeys(t, rc, "replica after full sync")
		if got := rc.DoS("DBSIZE"); got != ":504" {
			t.Errorf("master compression %v: replica DBSIZE %s, want :504", masterOn, got)
		}
		mc.DoS("SET", "after:sync", "1")
		waitFor(t, "the write after the full sync", func() bool { return rc.DoS("GET", "after:sync") == `"1"` })
	}
}
