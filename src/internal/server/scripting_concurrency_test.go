// Behaviour of scripts that are sent concurrently: atomicity (also over keys
// they do not declare), replies reaching their own clients, SCRIPT KILL with
// other scripts waiting, propagation order, WATCH, and reply conversion.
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
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// transferScript increments a counter and moves one unit between two
// accounts, all with plain reads and writes of keys it does not declare, so a
// command running in between would lose an update or see a wrong total. It
// appends its tag to a log and returns the tag.
const transferScript = `
local n = tonumber(redis.call('GET','counter') or '0')
local a = tonumber(redis.call('GET','acct:a') or '0')
local b = tonumber(redis.call('GET','acct:b') or '0')
redis.call('SET','acct:a', a - 1)
redis.call('SET','counter', n + 1)
redis.call('SET','acct:b', b + 1)
redis.call('RPUSH','log', ARGV[1])
return ARGV[1]`

const transferLib = "#!lua name=transfer\nredis.register_function('transfer', function(KEYS, ARGV)" +
	transferScript + "\nend)"

// TestScripting_ConcurrentScriptsAreAtomic sends EVAL, EVALSHA and FCALL
// pipelines from many clients while others read and write the same keys
// without scripts, then checks that a replica fed during the run applied the
// effects in execution order.
func TestScripting_ConcurrentScriptsAreAtomic(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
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
	v, err := admin.Do("SCRIPT", "LOAD", transferScript)
	if err != nil || v.Type == '-' {
		t.Fatal(err, string(v.Str))
	}
	sha := string(v.Str)
	if got := admin.DoS("FUNCTION", "LOAD", transferLib); got != `"transfer"` {
		t.Fatal(got)
	}

	const clients, rounds, depth = 24, 20, 8
	var wg, readers sync.WaitGroup
	var stop atomic.Bool
	for range 4 {
		c := testutil.MustDial(t, addr)
		readers.Add(1)
		go func() {
			defer readers.Done()
			for !stop.Load() {
				v, err := c.Do("MGET", "acct:a", "acct:b", "counter")
				if err != nil || len(v.Elems) != 3 {
					t.Error("MGET", err)
					return
				}
				a, _ := strconv.Atoi(string(v.Elems[0].Str))
				b, _ := strconv.Atoi(string(v.Elems[1].Str))
				n, _ := strconv.Atoi(string(v.Elems[2].Str))
				if a+b != 0 || b != n {
					t.Errorf("saw a script half done: a=%d b=%d counter=%d", a, b, n)
					return
				}
				if got := c.DoS("INCR", "unrelated"); !strings.HasPrefix(got, ":") {
					t.Error("INCR", got)
					return
				}
			}
		}()
	}
	for id := range clients {
		c := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range rounds {
				var batch []byte
				tags := make([]string, depth)
				for i := range depth {
					tags[i] = fmt.Sprintf("%d-%d-%d", id, r, i)
					switch (id + i) % 3 {
					case 0:
						batch = resp.AppendCommandStrings(batch, "EVAL", transferScript, "0", tags[i])
					case 1:
						batch = resp.AppendCommandStrings(batch, "EVALSHA", sha, "0", tags[i])
					default:
						batch = resp.AppendCommandStrings(batch, "FCALL", "transfer", "0", tags[i])
					}
				}
				if _, err := c.Conn.Write(batch); err != nil {
					t.Error(err)
					return
				}
				for i := range depth {
					v, err := c.Read()
					if err != nil || string(v.Str) != tags[i] {
						t.Errorf("reply %s: got %q, %v", tags[i], v.Str, err)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	stop.Store(true)
	readers.Wait()

	total := strconv.Itoa(clients * rounds * depth)
	if got := admin.DoS("GET", "counter"); got != `"`+total+`"` {
		t.Fatalf("counter = %s, want %s", got, total)
	}
	want := admin.DoS("LRANGE", "log", "0", "-1")
	deadline := time.Now().Add(15 * time.Second)
	for replica.DoS("GET", "counter") != `"`+total+`"` {
		if time.Now().After(deadline) {
			t.Fatalf("replica counter = %s, want %s", replica.DoS("GET", "counter"), total)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := replica.DoS("LRANGE", "log", "0", "-1"); got != want {
		t.Fatal("replica log differs: propagation order is not execution order")
	}
}

// TestScripting_KillWithScriptsWaiting: scripts sent while an endless script
// runs wait for it, and all run once it is killed.
func TestScripting_KillWithScriptsWaiting(t *testing.T) {
	_, addr := testutil.StartServer(t, func(c *config.Config) { c.BusyReplyThreshold.Store(500) })
	runner := testutil.MustDial(t, addr)
	if err := runner.Send("EVAL", "while true do end", "0"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond) // the endless script now holds the keyspace
	var waiting []*testutil.Client
	for range 8 {
		c := testutil.MustDial(t, addr)
		if err := c.Send("EVAL", "return redis.call('INCR','n')", "0"); err != nil {
			t.Fatal(err)
		}
		waiting = append(waiting, c)
	}
	other := testutil.MustDial(t, addr)
	deadline := time.Now().Add(5 * time.Second)
	for !strings.HasPrefix(other.DoS("PING"), "-BUSY") {
		if time.Now().After(deadline) {
			t.Fatal("server never reported BUSY")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := other.DoS("SCRIPT", "KILL"); got != "+OK" {
		t.Fatalf("SCRIPT KILL: %s", got)
	}
	if v, err := runner.Read(); err != nil || !strings.HasPrefix(string(v.Str), "ERR Script killed") {
		t.Fatalf("killed script: %q %v", v.Str, err)
	}
	seen := map[int64]bool{}
	for _, c := range waiting {
		v, err := c.Read()
		if err != nil || v.Type != ':' {
			t.Fatalf("waiting script: %q %v", v.Str, err)
		}
		seen[v.Int] = true
	}
	if len(seen) != len(waiting) {
		t.Fatalf("waiting scripts ran %d distinct increments, want %d", len(seen), len(waiting))
	}
}

// TestScripting_WriteInvalidatesWatch: a key a script writes without
// declaring it still fails a WATCHing transaction.
func TestScripting_WriteInvalidatesWatch(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	a, b := testutil.MustDial(t, addr), testutil.MustDial(t, addr)
	a.DoS("WATCH", "w")
	a.DoS("MULTI")
	a.DoS("PING")
	if got := b.DoS("EVAL", "return redis.call('SET','w','1')", "0"); got != "+OK" {
		t.Fatal(got)
	}
	if got := a.DoS("EXEC"); got != "(nil-array)" {
		t.Fatalf("EXEC after a script wrote the watched key: %s", got)
	}
}

// TestScripting_ReplyConversionAcrossCalls runs reply types of very
// different sizes through one script and then repeats it, so state kept
// between redis.call replies would show.
func TestScripting_ReplyConversionAcrossCalls(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("SET", "big", strings.Repeat("x", 300_000))
	c.DoS("RPUSH", "list", "a", "b")
	c.DoS("HSET", "hash", "f", "v")
	c.DoS("ZADD", "z", "1.5", "m")
	script := `
local big = redis.call('GET','big')
local ok = redis.call('SET','s','1')
local int = redis.call('INCR','s')
local list = redis.call('LRANGE','list',0,-1)
local err = redis.pcall('INCR','list')
local missing = redis.call('GET','nosuch')
redis.setresp(3)
local map = redis.call('HGETALL','hash')
local dbl = redis.call('ZSCORE','z','m')
local null = redis.call('GET','nosuch')
redis.setresp(2)
local small = redis.call('GET','s')
return {#big, ok.ok, int, list[1], list[2], err.err, tostring(missing),
        map.map.f, tostring(dbl.double), tostring(null), small}`
	want := `*[:300000, "OK", :2, "a", "b", "WRONGTYPE Operation against a key holding the wrong kind of value", "false", "v", "1.5", "nil", "2"]`
	for range 3 {
		if got := c.DoS("EVAL", script, "0"); got != want {
			t.Fatalf("got  %s\nwant %s", got, want)
		}
		if got := c.DoS("EVAL", "return redis.call('PING')", "0"); got != "+PONG" {
			t.Fatal(got)
		}
	}
}

// TestScripting_CachedBodyAndFlush: a script run by EVAL can be run by
// EVALSHA, SCRIPT FLUSH forgets it, and EVAL brings it back.
func TestScripting_CachedBodyAndFlush(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	const body = "return 'cached'"
	const sha = "952f49ffc8f7b098d8ab5da45d3164ca36ed18b1"
	for range 2 {
		if got := c.DoS("EVAL", body, "0"); got != `"cached"` {
			t.Fatal(got)
		}
		if got := c.DoS("SCRIPT", "EXISTS", sha); got != "*[:1]" {
			t.Fatalf("SCRIPT EXISTS after EVAL: %s (is the sha right? %s)", got, c.DoS("SCRIPT", "LOAD", body))
		}
		if got := c.DoS("EVALSHA", strings.ToUpper(sha), "0"); got != `"cached"` {
			t.Fatal(got)
		}
		c.DoS("SCRIPT", "FLUSH")
		if got := c.DoS("EVALSHA", sha, "0"); !strings.HasPrefix(got, "-NOSCRIPT") {
			t.Fatal(got)
		}
	}
	// A script that does not compile is never cached, however often sent.
	for range 2 {
		if got := c.DoS("EVAL", "return +", "0"); !strings.HasPrefix(got, "-ERR Error compiling script") {
			t.Fatal(got)
		}
	}
}
