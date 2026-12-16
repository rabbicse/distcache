// Tests for scripts that run on their declared keys' shards only
// (scripting_keys.go): which scripts qualify, that they skip the snapshot
// barrier and the shards of other keys while every other script still waits
// for them, that a command outside the held shards is refused, and that
// atomicity, WATCH, replication and BGSAVE's point-in-time view hold with
// writers on declared and undeclared shards running alongside.
package server_test

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// keysScriptTransfer moves one unit from KEYS[1] to KEYS[2] and counts the
// move in KEYS[3], with plain reads and writes, so anything running in the
// middle would lose an update or see a wrong total.
const keysScriptTransfer = `
local a = tonumber(redis.call('GET', KEYS[1]) or '0')
local b = tonumber(redis.call('GET', KEYS[2]) or '0')
local n = tonumber(redis.call('GET', KEYS[3]) or '0')
redis.call('SET', KEYS[1], a - 1)
redis.call('SET', KEYS[3], n + 1)
redis.call('SET', KEYS[2], b + 1)
return n + 1`

// undeclaredTransfer is keysScriptTransfer naming its keys in ARGV, which
// Redis allows: it must keep running under every lock.
const undeclaredTransfer = `
local a = tonumber(redis.call('GET', ARGV[1]) or '0')
local b = tonumber(redis.call('GET', ARGV[2]) or '0')
local n = tonumber(redis.call('GET', ARGV[3]) or '0')
redis.call('SET', ARGV[1], a - 1)
redis.call('SET', ARGV[3], n + 1)
redis.call('SET', ARGV[2], b + 1)
return n + 1`

// distinctShardKeys returns n keys with prefix, each in a shard of its own.
func distinctShardKeys(s *server.Server, prefix string, n int) []string {
	var keys []string
	for i := 0; len(keys) < n; i++ {
		k := prefix + strconv.Itoa(i)
		fresh := true
		for _, o := range keys {
			if s.SameShard(k, o) {
				fresh = false
				break
			}
		}
		if fresh {
			keys = append(keys, k)
		}
	}
	return keys
}

// sameShardKey returns a key other than k in k's shard.
func sameShardKey(s *server.Server, k string) string {
	for i := 0; ; i++ {
		o := k + ":" + strconv.Itoa(i)
		if s.SameShard(k, o) {
			return o
		}
	}
}

// doAsync sends args on c from a new goroutine and delivers the rendered
// reply.
func doAsync(c *testutil.Client, args ...string) <-chan string {
	ch := make(chan string, 1)
	go func() { ch <- c.DoS(args...) }()
	return ch
}

// mustWait returns the reply ch delivers within a few seconds.
func mustWait(t *testing.T, what string, ch <-chan string) string {
	t.Helper()
	select {
	case got := <-ch:
		return got
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not finish", what)
		return ""
	}
}

// mustStillWait checks that ch delivers nothing for a while: the command is
// waiting for a lock.
func mustStillWait(t *testing.T, what string, ch <-chan string) {
	t.Helper()
	select {
	case got := <-ch:
		t.Fatalf("%s finished (%s), want it waiting for a lock", what, got)
	case <-time.After(150 * time.Millisecond):
	}
}

// TestScriptKeys_Analysis pins which loaded scripts may run on their
// declared keys' shards against the server's real command table.
func TestScriptKeys_Analysis(t *testing.T) {
	s, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	for _, tc := range []struct {
		body string
		want bool
	}{
		{keysScriptTransfer, true},
		{"return redis.call('MGET', unpack(KEYS))", true},
		{"redis.call('HSET', KEYS[1], 'f', ARGV[1]) return redis.call('EXPIRE', KEYS[1], 10)", true},
		{"#!lua flags=no-writes\nreturn redis.call('GET', KEYS[1])", true},
		{undeclaredTransfer, false},
		{"return redis.call('GET', 'literal')", false},
		{"return redis.call('KEYS', '*')", false},
		{"return redis.call('SCAN', 0)", false},
		{"return redis.call('DBSIZE')", false},
		{"return redis.call('RANDOMKEY')", false},
		{"redis.call('SELECT', 1) return redis.call('GET', KEYS[1])", false},
		{"return redis.call('FLUSHDB')", false},
		{"return redis.call('SORT', KEYS[1], 'BY', 'w_*')", false},
		{"return redis.call('ZUNIONSTORE', KEYS[1], 1, KEYS[2])", false},
		{"return redis.call('PUBLISH', 'ch', ARGV[1])", false},
		{"local c = redis.call return c('GET', KEYS[1])", false},
	} {
		sha := loadScript(t, c, tc.body)
		got, cached := s.ScriptKeysOnly(sha)
		if !cached || got != tc.want {
			t.Errorf("keysOnly = %v (cached %v), want %v:\n%s", got, cached, tc.want, tc.body)
		}
	}
	// EVAL caches the analysis the first time it runs a body.
	body := "return redis.call('INCR', KEYS[1])"
	if got := c.DoS("EVAL", body, "1", "n"); got != ":1" {
		t.Fatal(got)
	}
	if got, cached := s.ScriptKeysOnly(loadScript(t, c, body)); !got || !cached {
		t.Fatalf("after EVAL: keysOnly %v cached %v", got, cached)
	}
}

// TestScriptKeys_SkipsBarrierAndOtherShards holds the snapshot barrier, then
// another key's shard, and checks that a script on its declared keys runs
// through both while a script that does not declare its keys, and a script
// on the held shard, wait.
func TestScriptKeys_SkipsBarrierAndOtherShards(t *testing.T) {
	s, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	keys := distinctShardKeys(s, "k", 2)
	a, b := keys[0], keys[1]
	incr := loadScript(t, admin, "return redis.call('INCR', KEYS[1])")
	read := loadScript(t, admin, "return redis.call('GET', KEYS[1])")
	undeclared := loadScript(t, admin, "return redis.call('INCR', ARGV[1])")

	// The barrier BGSAVE and the script gate take.
	release := s.HoldScripts()
	if got := mustWait(t, "EVALSHA on keys", doAsync(testutil.MustDial(t, addr), "EVALSHA", incr, "1", a)); got != ":1" {
		release()
		t.Fatal(got)
	}
	if got := mustWait(t, "EVALSHA_RO on keys", doAsync(testutil.MustDial(t, addr), "EVALSHA_RO", read, "1", a)); got != `"1"` {
		release()
		t.Fatal(got)
	}
	gated := doAsync(testutil.MustDial(t, addr), "EVALSHA", undeclared, "1", a, a)
	mustStillWait(t, "script naming its key in ARGV", gated)
	// A body EVAL has not run yet is analysed on its first run, which takes
	// every lock.
	fresh := doAsync(testutil.MustDial(t, addr), "EVAL", "return redis.call('INCR', KEYS[1]) + 0", "1", a)
	mustStillWait(t, "first EVAL of a body", fresh)
	release()
	if got := mustWait(t, "script naming its key in ARGV", gated); got != ":2" && got != ":3" {
		t.Fatal(got)
	}
	if got := mustWait(t, "first EVAL of a body", fresh); got != ":2" && got != ":3" {
		t.Fatal(got)
	}

	// A command holding b's shard.
	release = s.HoldShardOf(b)
	if got := mustWait(t, "EVALSHA on another shard", doAsync(testutil.MustDial(t, addr), "EVALSHA", incr, "1", a)); got != ":4" {
		release()
		t.Fatal(got)
	}
	onB := doAsync(testutil.MustDial(t, addr), "EVALSHA", incr, "1", b)
	mustStillWait(t, "EVALSHA on the held shard", onB)
	both := doAsync(testutil.MustDial(t, addr), "EVALSHA", read, "2", a, b)
	mustStillWait(t, "EVALSHA declaring a key of the held shard", both)
	gated = doAsync(testutil.MustDial(t, addr), "EVALSHA", undeclared, "1", a, a)
	mustStillWait(t, "script under every lock", gated)
	release()
	if got := mustWait(t, "EVALSHA on the held shard", onB); got != ":1" {
		t.Fatal(got)
	}
	mustWait(t, "EVALSHA declaring a key of the held shard", both)
	if got := mustWait(t, "script under every lock", gated); got != ":5" {
		t.Fatal(got)
	}
}

// TestScriptKeys_UndeclaredKeyRefused makes a script that names a key in
// ARGV run as if it named only KEYS (which the analysis never allows) and
// checks that the server refuses its command on a shard it does not hold
// instead of running it unlocked, while the same key in a held shard works.
// The same script, not forced, runs normally under every lock.
func TestScriptKeys_UndeclaredKeyRefused(t *testing.T) {
	s, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	keys := distinctShardKeys(s, "u", 2)
	a, b := keys[0], keys[1]
	near := sameShardKey(s, a)
	body := "return redis.call('SET', ARGV[1], 'x')"
	sha := loadScript(t, c, body)
	if got := c.DoS("EVALSHA", sha, "1", a, b); got != "+OK" {
		t.Fatalf("under every lock: %s", got)
	}
	if !s.ForceKeysOnly(sha) {
		t.Fatal("script not cached")
	}
	if got := c.DoS("EVALSHA", sha, "1", a, b); !strings.Contains(got, "outside the keys it declared") {
		t.Fatalf("key of another shard: %s", got)
	}
	if got := c.DoS("EVALSHA", sha, "1", a, near); got != "+OK" {
		t.Fatalf("key of the held shard: %s", got)
	}
	for _, cmd := range []string{"KEYS", "FLUSHALL", "DBSIZE"} {
		forced := loadScript(t, c, fmt.Sprintf("return redis.pcall('%s'%s)", cmd, map[string]string{"KEYS": ", '*'"}[cmd]))
		s.ForceKeysOnly(forced)
		if got := c.DoS("EVALSHA", forced, "1", a); !strings.Contains(got, "outside the keys it declared") {
			t.Fatalf("%s: %s", cmd, got)
		}
	}
	if got := c.DoS("EXISTS", b); got != ":1" {
		t.Fatalf("FLUSHALL ran: EXISTS %s = %s", b, got)
	}
}

// TestScriptKeys_ConcurrentWritersStayAtomic runs, from many clients at
// once, transfers on declared keys, the same transfers by a script that
// names its keys in ARGV (under every lock), and plain INCRs of other keys in
// the declared keys' shards and in other shards, while readers check the
// transfer invariant with MGET. A replica fed during the run must end with
// the same data, and every count must be exact.
func TestScriptKeys_ConcurrentWritersStayAtomic(t *testing.T) {
	s, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	_, replicaAddr := testutil.StartServer(t, nil)
	replica := testutil.MustDial(t, replicaAddr)
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	if got := replica.DoS("REPLICAOF", host, port); got != "+OK" {
		t.Fatal(got)
	}
	keys := distinctShardKeys(s, "acct", 4)
	from, to, count, other := keys[0], keys[1], keys[2], keys[3]
	near := []string{sameShardKey(s, from), sameShardKey(s, to), other}
	declared := loadScript(t, admin, keysScriptTransfer)
	undeclared := loadScript(t, admin, undeclaredTransfer)
	if ok, _ := s.ScriptKeysOnly(declared); !ok {
		t.Fatal("transfer script does not run on its keys")
	}

	const scripters, writers, rounds, depth = 16, 6, 25, 8
	var wg, readers sync.WaitGroup
	var stop atomic.Bool
	for range 3 {
		c := testutil.MustDial(t, addr)
		readers.Add(1)
		go func() {
			defer readers.Done()
			for !stop.Load() {
				v, err := c.Do("MGET", from, to, count)
				if err != nil || len(v.Elems) != 3 {
					t.Error("MGET", err)
					return
				}
				a, _ := strconv.Atoi(string(v.Elems[0].Str))
				b, _ := strconv.Atoi(string(v.Elems[1].Str))
				n, _ := strconv.Atoi(string(v.Elems[2].Str))
				if a+b != 0 || b != n {
					t.Errorf("MGET saw a transfer in progress: %d %d %d", a, b, n)
					return
				}
			}
		}()
	}
	for i := range scripters {
		c := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range rounds {
				for d := range depth {
					var err error
					if (i+d)%4 == 0 {
						err = c.Send("EVALSHA", undeclared, "0", from, to, count)
					} else {
						err = c.Send("EVALSHA", declared, "3", from, to, count)
					}
					if err != nil {
						t.Error(err)
						return
					}
				}
				for range depth {
					v, err := c.Read()
					if err != nil || v.Type != ':' {
						t.Errorf("transfer: %v %s", err, testutil.Render(v, false))
						return
					}
				}
			}
		}()
	}
	for i := range writers {
		c := testutil.MustDial(t, addr)
		k := near[i%len(near)]
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range rounds * depth {
				if got := c.DoS("INCR", k); !strings.HasPrefix(got, ":") {
					t.Errorf("INCR %s: %s", k, got)
					return
				}
			}
		}()
	}
	wg.Wait()
	stop.Store(true)
	readers.Wait()

	moves := scripters * rounds * depth
	quote := func(n int) string { return strconv.Quote(strconv.Itoa(n)) }
	want := map[string]string{from: quote(-moves), to: quote(moves), count: quote(moves)}
	for i, k := range near {
		n := 0
		for w := range writers {
			if w%len(near) == i {
				n += rounds * depth
			}
		}
		want[k] = quote(n)
	}
	for k, v := range want {
		if got := admin.DoS("GET", k); got != v {
			t.Errorf("%s = %s, want %s", k, got, v)
		}
	}
	waitFor(t, "the replica to catch up", func() bool {
		for k, v := range want {
			if replica.DoS("GET", k) != v {
				return false
			}
		}
		return true
	})
}

// TestScriptKeys_WatchSeesScriptWrite checks that a write by a script on
// its declared keys aborts a transaction watching the key.
func TestScriptKeys_WatchSeesScriptWrite(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	other := testutil.MustDial(t, addr)
	sha := loadScript(t, c, "return redis.call('SET', KEYS[1], ARGV[1])")
	c.DoS("SET", "w", "0")
	if got := c.DoS("WATCH", "w"); got != "+OK" {
		t.Fatal(got)
	}
	if got := other.DoS("EVALSHA", sha, "1", "w", "1"); got != "+OK" {
		t.Fatal(got)
	}
	c.DoS("MULTI")
	c.DoS("SET", "w", "2")
	if got := c.DoS("EXEC"); got != "(nil-array)" {
		t.Fatalf("EXEC = %s, want an aborted transaction", got)
	}
	// The same script inside MULTI runs under the transaction's locks.
	c.DoS("MULTI")
	c.DoS("EVALSHA", sha, "1", "w", "3")
	if got := c.DoS("EXEC"); got != "*[+OK]" {
		t.Fatal(got)
	}
	if got := c.DoS("GET", "w"); got != `"3"` {
		t.Fatal(got)
	}
}

// TestScriptKeys_KillWhileOtherShardsServe runs an endless read loop on one
// declared key and checks that a write to another shard is served while it
// runs, and that SCRIPT KILL stops it.
func TestScriptKeys_KillWhileOtherShardsServe(t *testing.T) {
	s, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	keys := distinctShardKeys(s, "loop", 2)
	sha := loadScript(t, admin, "while true do redis.call('GET', KEYS[1]) end")
	running := doAsync(testutil.MustDial(t, addr), "EVALSHA_RO", sha, "1", keys[0])
	waitFor(t, "the script to start", func() bool { return admin.DoS("SCRIPT", "KILL") == "+OK" })
	if got := mustWait(t, "the killed script", running); !strings.Contains(got, "killed") {
		t.Fatalf("killed script replied %s", got)
	}

	// Under every lock the SET would wait for the endless script; SCRIPT KILL
	// answering +OK first time after it shows the script was still running.
	running = doAsync(testutil.MustDial(t, addr), "EVALSHA_RO", sha, "1", keys[0])
	time.Sleep(200 * time.Millisecond)
	if got := mustWait(t, "a write to another shard", doAsync(testutil.MustDial(t, addr), "SET", keys[1], "v")); got != "+OK" {
		t.Fatal(got)
	}
	if got := admin.DoS("SCRIPT", "KILL"); got != "+OK" {
		t.Fatalf("SCRIPT KILL after the write: %s", got)
	}
	mustWait(t, "the killed script", running)
}

// TestScriptKeys_SnapshotIsPointInTime runs transfers on declared keys while
// BGSAVE runs again and again, then loads the last snapshot in a second
// server: it must hold a state between two whole transfers.
func TestScriptKeys_SnapshotIsPointInTime(t *testing.T) {
	dir := t.TempDir()
	s, addr := testutil.StartServer(t, func(c *config.Config) { c.Dir = dir })
	admin := testutil.MustDial(t, addr)
	keys := distinctShardKeys(s, "snap", 3)
	sha := loadScript(t, admin, keysScriptTransfer)
	for i := range 2000 {
		admin.DoS("SET", "filler:"+strconv.Itoa(i), strings.Repeat("x", 64))
	}

	var wg sync.WaitGroup
	var stop atomic.Bool
	for range 8 {
		c := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				if got := c.DoS("EVALSHA", sha, "3", keys[0], keys[1], keys[2]); !strings.HasPrefix(got, ":") {
					t.Errorf("transfer: %s", got)
					return
				}
			}
		}()
	}
	for range 5 {
		waitFor(t, "BGSAVE to start", func() bool { return strings.Contains(admin.DoS("BGSAVE"), "started") })
		waitFor(t, "BGSAVE to finish", func() bool { return infoInt(t, admin, "persistence", "rdb_bgsave_in_progress") == 0 })
	}
	stop.Store(true)
	wg.Wait()

	_, addr2 := testutil.StartServer(t, func(c *config.Config) { c.Dir = dir })
	c2 := testutil.MustDial(t, addr2)
	v, err := c2.Do("MGET", keys[0], keys[1], keys[2])
	if err != nil || len(v.Elems) != 3 {
		t.Fatal(err)
	}
	a, _ := strconv.Atoi(string(v.Elems[0].Str))
	b, _ := strconv.Atoi(string(v.Elems[1].Str))
	n, _ := strconv.Atoi(string(v.Elems[2].Str))
	if a+b != 0 || b != n || n == 0 {
		t.Fatalf("snapshot holds a transfer in progress: %d %d %d", a, b, n)
	}
}
