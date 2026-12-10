// Tests of the keyspace hook of module states: after every kind of change a
// mirror built only from KeyChanged, FlushDB, SwapDB and Reset must equal the
// keyspace.

package server_test

import (
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// checkMirror fails unless the fake's documents equal the dataset.
func checkMirror(t *testing.T, s *server.Server, f *server.FakeModule, after string) {
	t.Helper()
	if got, want := f.Docs(), s.ActualDocs(); !maps.Equal(got, want) {
		t.Fatalf("after %s:\nmirror   %v\nkeyspace %v", after, got, want)
	}
}

// runMirrored runs each command (split at spaces) and checks the mirror
// after it.
func runMirrored(t *testing.T, s *server.Server, f *server.FakeModule, c *testutil.Client, cmds ...string) {
	t.Helper()
	for _, line := range cmds {
		if got := c.DoS(strings.Fields(line)...); strings.HasPrefix(got, "-") {
			t.Fatalf("%s: %s", line, got)
		}
		checkMirror(t, s, f, line)
	}
}

func TestKeyHookCommands(t *testing.T) {
	s, f, c := startFake(t, t.TempDir(), nil)
	runMirrored(t, s, f, c,
		"SET s v",
		"APPEND s w",
		"HSET h a 1 b 2",
		"HSET h a 3",
		"HINCRBY h b 5",
		"HDEL h a",
		"HDEL h b",
		"HSET h a 1",
		"RENAME h h2",
		"COPY h2 h3",
		"COPY h2 h2 DB 2",
		"MOVE h3 4",
		"SET gone v",
		"DEL gone",
		"GETDEL s",
		"MSET a 1 b 2",
		"SADD set1 x y",
		"SADD set2 y",
		"SINTERSTORE dst set1 set2",
		"SMOVE set1 set2 x",
		"LPUSH l 1",
		"LPOP l",
		"SET e v PXAT 1",
		"PEXPIRE a -1",
		"SWAPDB 0 2",
		"SWAPDB 0 2",
		"SELECT 2",
		"FLUSHDB",
		"SELECT 0",
		"DEBUG RELOAD",
	)
	for _, cmds := range [][]string{{"MULTI", "HSET tx f 1", "DEL b", "EXEC"}} {
		runMirrored(t, s, f, c, cmds[0])
		for _, line := range cmds[1 : len(cmds)-1] {
			c.DoS(strings.Fields(line)...)
		}
		runMirrored(t, s, f, c, cmds[len(cmds)-1])
	}
	if got := c.DoS("EVAL", "redis.call('hset', KEYS[1], 'f', '1') return redis.call('del', KEYS[2])", "2", "lua", "tx"); got != ":1" {
		t.Fatalf("EVAL: %s", got)
	}
	checkMirror(t, s, f, "EVAL")
	dump, err := c.Do("DUMP", "lua")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.DoS("RESTORE", "restored", "0", string(dump.Str)); got != "+OK" {
		t.Fatalf("RESTORE: %s", got)
	}
	checkMirror(t, s, f, "RESTORE")
	runMirrored(t, s, f, c, "FLUSHALL")
}

// Keys that go away without a command naming them: expiry (active and lazy),
// hash field expiry, and eviction.
func TestKeyHookExpiryAndEviction(t *testing.T) {
	s, f, c := startFake(t, t.TempDir(), nil)
	runMirrored(t, s, f, c, "HSET h keep 1 short 2", "HSET all short 1", "SET x v")
	c.DoS("HPEXPIRE", "h", "20", "FIELDS", "1", "short")
	c.DoS("HPEXPIRE", "all", "20", "FIELDS", "1", "short")
	c.DoS("PEXPIRE", "x", "20")
	waitFor(t, "the expiries", func() bool {
		c.DoS("HGET", "h", "keep")
		// A write command purges the expired fields.
		c.DoS("HDEL", "h", "none")
		c.DoS("HDEL", "all", "none")
		c.DoS("GET", "x")
		d := f.Docs()
		return len(d) == 1 && d["0/h"] == "hash:keep=1"
	})
	for i := range 200 {
		c.DoS("SET", "k"+strconv.Itoa(i), strings.Repeat("v", 1000))
	}
	c.DoS("CONFIG", "SET", "maxmemory-policy", "allkeys-random")
	used := s.Keyspace().UsedMemory()
	c.DoS("CONFIG", "SET", "maxmemory", strconv.FormatInt(used/2, 10))
	c.DoS("SET", "trigger", "v")
	c.DoS("CONFIG", "SET", "maxmemory", "0")
	if n := s.Keyspace().DBSize(0); n >= 200 {
		t.Fatalf("nothing was evicted: %d keys", n)
	}
	checkMirror(t, s, f, "eviction")
}

func TestKeyHookLoadAndReplica(t *testing.T) {
	dir := t.TempDir()
	aof := func(c *config.Config) { c.AppendOnly.Store(true) }
	s, f, c := startFake(t, dir, aof)
	runMirrored(t, s, f, c, "FAKE.CREATE idx", "HSET pre a 1", "BGREWRITEAOF")
	waitInfoField(t, c, "persistence", "aof_rewrite_in_progress:0")
	runMirrored(t, s, f, c, "HSET post a 1", "SET gone v", "DEL gone")
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	s, f, c = startFake(t, dir, aof)
	checkMirror(t, s, f, "AOF load")
	if len(f.Docs()) != 2 {
		t.Fatalf("documents after AOF load = %v", f.Docs())
	}
	if f.AuxLoadedLate() {
		t.Fatal("the definitions were restored after the keys")
	}

	rs, rf, rc := startFake(t, t.TempDir(), nil)
	runMirrored(t, rs, rf, rc, "SET stale v")
	replicaOf(t, rc, s.Addr())
	waitFor(t, "the full sync", func() bool { return maps.Equal(rf.Docs(), s.ActualDocs()) })
	runMirrored(t, s, f, c, "HSET live b 2", "HSET pre a 9", "DEL post")
	waitFor(t, "the stream", func() bool { return maps.Equal(rf.Docs(), s.ActualDocs()) })
	checkMirror(t, rs, rf, "replication")
}

func TestKeyHookRollback(t *testing.T) {
	s, f, c := startFake(t, t.TempDir(), nil)
	runMirrored(t, s, f, c, "HSET h a 1")
	if err := s.RollbackModuleStateForTest(func() { f.FlushDB(-1) }); err != nil {
		t.Fatal(err)
	}
	checkMirror(t, s, f, "rollback")
}
