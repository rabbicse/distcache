// Functional scenario: multiple databases and key management. SELECT, MOVE,
// COPY, RENAME(NX), TYPE, DBSIZE/FLUSHDB isolation and SCAN with MATCH, COUNT
// and TYPE visiting every key exactly once. Object encodings are not asserted.
package functional_test

import (
	"sort"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

func TestKeys_DatabasesAreIsolated(t *testing.T) {
	c, _ := newClient(t)
	expect(t, c, "+OK", "SET", "k", "db0")
	expect(t, c, "+OK", "SELECT", "1")
	expect(t, c, "(nil)", "GET", "k")
	expect(t, c, "+OK", "SET", "k", "db1")
	expect(t, c, "+OK", "SET", "only1", "x")
	expect(t, c, ":2", "DBSIZE")
	expect(t, c, "+OK", "SELECT", "0")
	expect(t, c, `"db0"`, "GET", "k")
	expect(t, c, ":1", "DBSIZE")
	if got := c.DoS("SELECT", "9999"); got[:4] != "-ERR" {
		t.Fatalf("SELECT 9999 = %s", got)
	}
	// FLUSHDB only clears the selected database.
	expect(t, c, "+OK", "FLUSHDB")
	expect(t, c, ":0", "DBSIZE")
	expect(t, c, "+OK", "SELECT", "1")
	expect(t, c, ":2", "DBSIZE")
	expect(t, c, "+OK", "FLUSHALL")
	expect(t, c, ":0", "DBSIZE")
}

func TestKeys_MoveAndCopy(t *testing.T) {
	c, _ := newClient(t)
	c.DoS("RPUSH", "src", "a", "b")
	c.DoS("EXPIRE", "src", "1000")
	expect(t, c, ":1", "MOVE", "src", "1")
	expect(t, c, ":0", "EXISTS", "src")
	expect(t, c, ":0", "MOVE", "src", "1") // nothing to move
	c.DoS("SET", "src", "blocker")
	expect(t, c, ":0", "MOVE", "src", "1") // destination already has it
	expect(t, c, `"blocker"`, "GET", "src")
	c.DoS("SELECT", "1")
	expect(t, c, `*["a", "b"]`, "LRANGE", "src", "0", "-1")
	if ttl := integer(t, c, "TTL", "src"); ttl < 900 {
		t.Fatalf("MOVE must keep the TTL, got %d", ttl)
	}

	// COPY duplicates (with TTL); the copy is independent of the original.
	expect(t, c, ":1", "COPY", "src", "dup")
	expect(t, c, ":0", "COPY", "src", "dup")
	expect(t, c, ":1", "COPY", "src", "dup", "REPLACE")
	expect(t, c, ":3", "RPUSH", "dup", "c")
	expect(t, c, ":2", "LLEN", "src")
	expect(t, c, ":3", "LLEN", "dup")
	if ttl := integer(t, c, "TTL", "dup"); ttl < 900 {
		t.Fatalf("COPY must keep the TTL, got %d", ttl)
	}
	expect(t, c, ":0", "COPY", "ghost", "x")
	// Cross-database copy.
	expect(t, c, ":1", "COPY", "dup", "dup2", "DB", "2")
	expect(t, c, ":0", "EXISTS", "dup2")
	c.DoS("SELECT", "2")
	expect(t, c, `*["a", "b", "c"]`, "LRANGE", "dup2", "0", "-1")
}

func TestKeys_RenameAndType(t *testing.T) {
	c, _ := newClient(t)
	if got := c.DoS("RENAME", "ghost", "x"); got != "-ERR no such key" {
		t.Fatalf("RENAME missing = %s", got)
	}
	c.DoS("SET", "a", "1")
	c.DoS("SET", "b", "2")
	expect(t, c, "+OK", "RENAME", "a", "c")
	expect(t, c, ":0", "EXISTS", "a")
	expect(t, c, ":0", "RENAMENX", "c", "b") // b exists
	expect(t, c, ":1", "RENAMENX", "c", "d")
	expect(t, c, "+OK", "RENAME", "d", "b") // overwrites
	expect(t, c, `"1"`, "GET", "b")
	expect(t, c, ":1", "DBSIZE")

	c.DoS("SET", "s", "x")
	c.DoS("LPUSH", "l", "x")
	c.DoS("HSET", "h", "f", "v")
	c.DoS("SADD", "set", "x")
	c.DoS("ZADD", "z", "1", "x")
	c.DoS("XADD", "x", "1-1", "f", "v")
	for key, typ := range map[string]string{"s": "string", "l": "list", "h": "hash", "set": "set", "z": "zset", "x": "stream", "none": "none"} {
		expect(t, c, "+"+typ, "TYPE", key)
	}
	expect(t, c, ":2", "EXISTS", "s", "l")
	expect(t, c, ":2", "EXISTS", "s", "s") // counted per argument
	expect(t, c, ":2", "UNLINK", "s", "l")
	expect(t, c, ":1", "DEL", "h", "ghost")
}

// scanAll drives SCAN to completion (cursor back to 0) and returns every key
// reported, duplicates included. extra holds options such as MATCH/COUNT.
func scanAll(t *testing.T, c *testutil.Client, extra ...string) []string {
	t.Helper()
	var keys []string
	cursor := "0"
	for range 100000 {
		v, err := c.Do(append([]string{"SCAN", cursor}, extra...)...)
		if err != nil || len(v.Elems) != 2 {
			t.Fatalf("SCAN %s = %s err %v", cursor, testutil.Render(v, false), err)
		}
		cursor = string(v.Elems[0].Str)
		keys = append(keys, flatten(v.Elems[1])...)
		if cursor == "0" {
			return keys
		}
	}
	t.Fatal("SCAN did not terminate")
	return nil
}

// checkVisitedOnce asserts got holds exactly want's keys, each once.
func checkVisitedOnce(t *testing.T, got []string, want map[string]bool) {
	t.Helper()
	sort.Strings(got)
	seen := map[string]bool{}
	for _, k := range got {
		if seen[k] {
			t.Fatalf("key %s returned twice", k)
		}
		seen[k] = true
		if !want[k] {
			t.Fatalf("unexpected key %s", k)
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("SCAN returned %d keys, want %d", len(seen), len(want))
	}
}

func TestKeys_ScanVisitsEveryKeyOnce(t *testing.T) {
	c, _ := newClient(t)
	all := map[string]bool{}
	users := map[string]bool{}
	hashes := map[string]bool{}
	for i := range 600 {
		k := "user:" + itoa(i)
		c.DoS("SET", k, "v")
		all[k], users[k] = true, true
	}
	for i := range 150 {
		k := "order:" + itoa(i)
		c.DoS("SET", k, "v")
		all[k] = true
	}
	for i := range 50 {
		k := "sess:" + itoa(i)
		c.DoS("HSET", k, "f", "v")
		all[k], hashes[k] = true, true
	}
	checkVisitedOnce(t, scanAll(t, c), all)
	checkVisitedOnce(t, scanAll(t, c, "COUNT", "7"), all)
	checkVisitedOnce(t, scanAll(t, c, "COUNT", "1000"), all)
	// MATCH filters after sampling, so it may return empty pages; the union
	// over the full iteration is still exact.
	checkVisitedOnce(t, scanAll(t, c, "MATCH", "user:*", "COUNT", "25"), users)
	checkVisitedOnce(t, scanAll(t, c, "TYPE", "hash", "COUNT", "25"), hashes)
	checkVisitedOnce(t, scanAll(t, c, "MATCH", "user:1?", "COUNT", "50"), map[string]bool{
		"user:10": true, "user:11": true, "user:12": true, "user:13": true, "user:14": true,
		"user:15": true, "user:16": true, "user:17": true, "user:18": true, "user:19": true})
	expect(t, c, ":800", "DBSIZE")
	// KEYS agrees with SCAN on small patterns.
	if n := len(strs(t, c, "KEYS", "sess:*")); n != 50 {
		t.Fatalf("KEYS sess:* = %d", n)
	}
	expect(t, c, `*["0", *[]]`, "SCAN", "0", "MATCH", "nothing-matches-this", "COUNT", "100000")
}

func TestKeys_CollectionScans(t *testing.T) {
	c, _ := newClient(t)
	wantMembers := map[string]bool{}
	for i := range 300 {
		m := "m" + itoa(i)
		c.DoS("SADD", "s", m)
		c.DoS("ZADD", "z", itoa(i), m)
		c.DoS("HSET", "h", m, "v")
		wantMembers[m] = true
	}
	for _, tc := range []struct {
		cmd  string
		step int // reply elements per member (hash/zset return pairs)
	}{{"SSCAN", 1}, {"ZSCAN", 2}, {"HSCAN", 2}} {
		key := map[string]string{"SSCAN": "s", "ZSCAN": "z", "HSCAN": "h"}[tc.cmd]
		var got []string
		cursor := "0"
		for {
			v, err := c.Do(tc.cmd, key, cursor, "COUNT", "20")
			if err != nil || len(v.Elems) != 2 {
				t.Fatalf("%s = %v err %v", tc.cmd, v, err)
			}
			cursor = string(v.Elems[0].Str)
			items := flatten(v.Elems[1])
			for i := 0; i < len(items); i += tc.step {
				got = append(got, items[i])
			}
			if cursor == "0" {
				break
			}
		}
		checkVisitedOnce(t, got, wantMembers)
	}
}
