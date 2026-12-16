// Tests for the multi-key string commands' bookkeeping: MSET overwriting
// entries in place, its memory accounting, and MGET's keyspace statistics.
package server_test

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestMSet_OverwriteMatchesFreshKeys checks that MSET over existing keys
// (persistent, with a TTL, of another type, repeated in one call) leaves
// values, TTLs, the key count and per-key memory as MSET of new keys does,
// and that the dataset's accounted memory returns to its starting value once
// every key is deleted, so no key's memory is counted twice or lost.
func TestMSet_OverwriteMatchesFreshKeys(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	empty := infoInt(t, c, "memory", "used_memory_dataset")
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "SET", "a", "old-value-that-is-much-longer-than-the-new-one"),
		testutil.S("+OK", "SET", "b", "old", "EX", "1000"),
		testutil.S(":1", "RPUSH", "c", "x"),
		testutil.S("+OK", "MSET", "a", "1", "b", "2", "c", "3", "a", "4"),
		testutil.S(`"4"`, "GET", "a"),
		testutil.S(`"2"`, "GET", "b"),
		testutil.S(`"3"`, "GET", "c"),
		testutil.S(":-1", "TTL", "b"),
		testutil.S(":3", "DBSIZE"),
		testutil.S("+OK", "MSET", "x", "4", "y", "2", "z", "3"),
		testutil.S(":0", "MSETNX", "a", "9", "nx", "9"),
		testutil.S(":1", "MSETNX", "nx1", "9", "nx2", "9"),
		testutil.S(":-1", "TTL", "nx1"),
		testutil.S(":8", "DBSIZE"),
	})
	// MEMORY USAGE counts the key name, so each fresh key has a name of the
	// same length as the overwritten key it is compared with.
	for k, fresh := range map[string]string{"a": "x", "b": "y", "c": "z"} {
		if got, want := c.DoS("MEMORY", "USAGE", k), c.DoS("MEMORY", "USAGE", fresh); got != want {
			t.Errorf("MEMORY USAGE %s = %s, fresh key %s = %s", k, got, fresh, want)
		}
	}
	c.DoS("DEL", "a", "b", "c", "x", "y", "z", "nx1", "nx2")
	if got := infoInt(t, c, "memory", "used_memory_dataset"); got != empty {
		t.Fatalf("used_memory_dataset = %d after deleting every key, want %d", got, empty)
	}
}

// TestMGet_KeyspaceStats checks that MGET counts one hit or miss per key, as
// Redis's lookupKeyRead does (a key of another type is a hit), and that an
// MGET a script runs counts nothing.
func TestMGet_KeyspaceStats(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("MSET", "a", "1", "b", "2")
	c.DoS("RPUSH", "l", "x")
	c.DoS("CONFIG", "RESETSTAT")
	if got := c.DoS("MGET", "a", "nope", "b", "l", "nope2"); got != `*["1", (nil), "2", (nil), (nil)]` {
		t.Fatalf("MGET = %s", got)
	}
	if h, m := infoInt(t, c, "stats", "keyspace_hits"), infoInt(t, c, "stats", "keyspace_misses"); h != 3 || m != 2 {
		t.Fatalf("hits=%d misses=%d, want 3 and 2", h, m)
	}
	if got := c.DoS("EVAL", "return redis.call('MGET', KEYS[1], KEYS[2])", "2", "a", "nope"); got != `*["1", (nil)]` {
		t.Fatalf("scripted MGET = %s", got)
	}
	if h, m := infoInt(t, c, "stats", "keyspace_hits"), infoInt(t, c, "stats", "keyspace_misses"); h != 3 || m != 2 {
		t.Fatalf("after a scripted MGET: hits=%d misses=%d, want 3 and 2", h, m)
	}
}
