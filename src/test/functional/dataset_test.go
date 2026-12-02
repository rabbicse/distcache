// Shared fixture for the durability and replication scenarios: a dataset that
// holds every data type plus TTLs, with a matching verifier.
package functional_test

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// populate writes one key of each data type, plus keys with and without TTL.
func populate(t *testing.T, c *testutil.Client) {
	t.Helper()
	expect(t, c, "+OK", "SET", "str", "hello")
	expect(t, c, "+OK", "SET", "str:ttl", "temp", "EX", "1000")
	expect(t, c, ":3", "RPUSH", "list", "a", "b", "c")
	expect(t, c, ":2", "HSET", "hash", "f1", "v1", "f2", "v2")
	expect(t, c, ":3", "SADD", "set", "x", "y", "z")
	expect(t, c, ":3", "ZADD", "zset", "1", "one", "2", "two", "3", "three")
	expect(t, c, `"1-1"`, "XADD", "stream", "1-1", "k", "v")
	expect(t, c, `"2-1"`, "XADD", "stream", "2-1", "k", "w")
	expect(t, c, "+OK", "XGROUP", "CREATE", "stream", "g", "0")
	expect(t, c, ":1", "PFADD", "hll", "a", "b", "c")
	expect(t, c, ":1", "GEOADD", "geo", "13.361389", "38.115556", "Palermo")
	expect(t, c, ":0", "SETBIT", "bits", "7", "1")
	expect(t, c, ":1", "HSET", "hash:ttl", "f", "v")
	expect(t, c, ":1", "EXPIRE", "hash:ttl", "1000")
	expect(t, c, ":1", "EXPIRE", "list", "2000")
}

// verify checks that populate's dataset is fully present on c.
func verify(t *testing.T, c *testutil.Client) {
	t.Helper()
	expect(t, c, `"hello"`, "GET", "str")
	expect(t, c, `"temp"`, "GET", "str:ttl")
	if ttl := integer(t, c, "TTL", "str:ttl"); ttl < 900 || ttl > 1000 {
		t.Errorf("TTL str:ttl = %d, want ~1000", ttl)
	}
	expect(t, c, `*["a", "b", "c"]`, "LRANGE", "list", "0", "-1")
	if ttl := integer(t, c, "TTL", "list"); ttl < 1900 || ttl > 2000 {
		t.Errorf("TTL list = %d, want ~2000", ttl)
	}
	expect(t, c, `*["v1", "v2"]`, "HMGET", "hash", "f1", "f2")
	expect(t, c, ":2", "HLEN", "hash")
	expect(t, c, `"v"`, "HGET", "hash:ttl", "f")
	if ttl := integer(t, c, "TTL", "hash:ttl"); ttl < 900 || ttl > 1000 {
		t.Errorf("TTL hash:ttl = %d, want ~1000", ttl)
	}
	expect(t, c, `*["x", "y", "z"]`, "SORT_RO", "set", "ALPHA")
	expect(t, c, `*["one", "1", "two", "2", "three", "3"]`, "ZRANGE", "zset", "0", "-1", "WITHSCORES")
	expect(t, c, `*[*["1-1", *["k", "v"]], *["2-1", *["k", "w"]]]`, "XRANGE", "stream", "-", "+")
	if v, err := c.Do("XINFO", "GROUPS", "stream"); err != nil || len(v.Elems) != 1 {
		t.Errorf("XINFO GROUPS stream = %s, want one group", testutil.Render(v, false))
	}
	expect(t, c, ":3", "PFCOUNT", "hll")
	expect(t, c, `"0.0000"`, "GEODIST", "geo", "Palermo", "Palermo", "km")
	expect(t, c, ":1", "GETBIT", "bits", "7")
	expect(t, c, ":1", "BITCOUNT", "bits")
	for key, typ := range map[string]string{"str": "string", "list": "list", "hash": "hash", "set": "set",
		"zset": "zset", "stream": "stream", "hll": "string", "geo": "zset", "bits": "string"} {
		expect(t, c, "+"+typ, "TYPE", key)
	}
	expect(t, c, ":11", "DBSIZE")
}
