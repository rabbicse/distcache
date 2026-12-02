// Functional scenario: a session store built on hashes. Covers HSET,
// HGETALL, HINCRBY, HDEL, key-level EXPIRE and per-field HEXPIRE/HTTL.
package functional_test

import (
	"testing"
)

func TestSession_HashLifecycle(t *testing.T) {
	c, _ := newClient(t)
	expect(t, c, ":3", "HSET", "sess:abc", "user", "42", "visits", "0", "theme", "dark")
	expect(t, c, ":0", "HSET", "sess:abc", "theme", "light") // update, no new field
	expect(t, c, ":1", "HINCRBY", "sess:abc", "visits", "1")
	expect(t, c, ":3", "HINCRBY", "sess:abc", "visits", "2")
	expect(t, c, `"light"`, "HGET", "sess:abc", "theme")
	expect(t, c, `*["42", (nil)]`, "HMGET", "sess:abc", "user", "nope")
}

func TestSession_GetAllAndDelete(t *testing.T) {
	c, _ := newClient(t)
	c.DoS("HSET", "sess:1", "user", "7", "cart", "3")
	v, err := c.Do("HGETALL", "sess:1")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for i := 0; i+1 < len(v.Elems); i += 2 {
		got[string(v.Elems[i].Str)] = string(v.Elems[i+1].Str)
	}
	if len(got) != 2 || got["user"] != "7" || got["cart"] != "3" {
		t.Fatalf("HGETALL = %v", got)
	}
	expect(t, c, ":2", "HLEN", "sess:1")
	expect(t, c, ":1", "HEXISTS", "sess:1", "cart")
	expect(t, c, ":1", "HDEL", "sess:1", "cart", "ghost")
	expect(t, c, ":0", "HEXISTS", "sess:1", "cart")
	// Removing the last field removes the key itself.
	expect(t, c, ":1", "HDEL", "sess:1", "user")
	expect(t, c, ":0", "EXISTS", "sess:1")
	expect(t, c, "*[]", "HGETALL", "sess:1")
	// A string key is not a hash.
	c.DoS("SET", "str", "x")
	if got := c.DoS("HGET", "str", "f"); got[:10] != "-WRONGTYPE" {
		t.Fatalf("HGET on string = %s", got)
	}
}

func TestSession_ExpiresWithKey(t *testing.T) {
	c, _ := newClient(t)
	c.DoS("HSET", "sess:x", "user", "1")
	expect(t, c, ":1", "PEXPIRE", "sess:x", "150")
	expect(t, c, ":1", "HINCRBY", "sess:x", "hits", "1") // touching fields keeps the TTL
	if p := integer(t, c, "PTTL", "sess:x"); p <= 0 || p > 150 {
		t.Fatalf("PTTL = %d", p)
	}
	waitFor(t, "session to expire", func() bool { return c.DoS("EXISTS", "sess:x") == ":0" })
	expect(t, c, "*[]", "HGETALL", "sess:x")
}

func TestSession_FieldTTL(t *testing.T) {
	c, _ := newClient(t)
	c.DoS("HSET", "sess:f", "token", "t", "user", "u")
	expect(t, c, "*[:1]", "HPEXPIRE", "sess:f", "150", "FIELDS", "1", "token")
	expect(t, c, "*[:-1]", "HTTL", "sess:f", "FIELDS", "1", "user")
	expect(t, c, "*[:-2]", "HTTL", "sess:f", "FIELDS", "1", "ghost")
	waitFor(t, "token field to expire", func() bool { return c.DoS("HEXISTS", "sess:f", "token") == ":0" })
	expect(t, c, `"u"`, "HGET", "sess:f", "user")
	expect(t, c, ":1", "HLEN", "sess:f")
	// HPERSIST removes a field TTL.
	expect(t, c, "*[:1]", "HPEXPIRE", "sess:f", "100000", "FIELDS", "1", "user")
	expect(t, c, "*[:1]", "HPERSIST", "sess:f", "FIELDS", "1", "user")
	expect(t, c, "*[:-1]", "HTTL", "sess:f", "FIELDS", "1", "user")
}
