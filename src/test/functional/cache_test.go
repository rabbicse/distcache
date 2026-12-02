// Functional scenario: read-through cache with TTLs. Covers SET EX/PX, GET
// hits and misses, TTL/PTTL countdown, observed expiry, PERSIST and GETEX.
package functional_test

import (
	"testing"
	"time"
)

func TestCache_ReadThroughWithTTL(t *testing.T) {
	c, _ := newClient(t)
	loads := 0
	// get is a read-through lookup: on miss it "loads" from the origin and
	// stores the value with a short TTL.
	get := func(key string) string {
		v := c.DoS("GET", key)
		if v != "(nil)" {
			return v
		}
		loads++
		expect(t, c, "+OK", "SET", key, "origin-"+key, "PX", "300")
		return `"origin-` + key + `"`
	}
	for range 5 {
		if got := get("user:1"); got != `"origin-user:1"` {
			t.Fatalf("get = %s", got)
		}
	}
	if loads != 1 {
		t.Fatalf("origin loads = %d, want 1 (the rest must be cache hits)", loads)
	}
	waitFor(t, "user:1 to expire", func() bool { return c.DoS("EXISTS", "user:1") == ":0" })
	get("user:1")
	if loads != 2 {
		t.Fatalf("origin loads after expiry = %d, want 2", loads)
	}
}

func TestCache_TTLCountdown(t *testing.T) {
	c, _ := newClient(t)
	expect(t, c, ":-2", "TTL", "missing")
	expect(t, c, ":-2", "PTTL", "missing")
	expect(t, c, "+OK", "SET", "plain", "v")
	expect(t, c, ":-1", "TTL", "plain")
	expect(t, c, "+OK", "SET", "k", "v", "EX", "100")
	if ttl := integer(t, c, "TTL", "k"); ttl < 98 || ttl > 100 {
		t.Fatalf("TTL = %d, want ~100", ttl)
	}
	if p := integer(t, c, "PTTL", "k"); p < 98000 || p > 100000 {
		t.Fatalf("PTTL = %d, want ~100000", p)
	}
	expect(t, c, "+OK", "SET", "short", "v", "PX", "2000")
	first := integer(t, c, "PTTL", "short")
	waitFor(t, "PTTL to count down", func() bool { return integer(t, c, "PTTL", "short") < first })
	// Overwriting without KEEPTTL drops the TTL; KEEPTTL retains it.
	expect(t, c, "+OK", "SET", "k", "v2")
	expect(t, c, ":-1", "TTL", "k")
	expect(t, c, "+OK", "SET", "k", "v3", "EX", "100")
	expect(t, c, "+OK", "SET", "k", "v4", "KEEPTTL")
	if ttl := integer(t, c, "TTL", "k"); ttl < 98 {
		t.Fatalf("TTL after KEEPTTL = %d", ttl)
	}
}

func TestCache_PersistAndExpireOptions(t *testing.T) {
	c, _ := newClient(t)
	expect(t, c, "+OK", "SET", "k", "v", "PX", "150")
	expect(t, c, ":1", "PERSIST", "k")
	expect(t, c, ":0", "PERSIST", "k")
	expect(t, c, ":-1", "TTL", "k")
	time.Sleep(250 * time.Millisecond) // well past the removed TTL
	expect(t, c, `"v"`, "GET", "k")

	// EXPIRE NX/XX/GT/LT semantics.
	expect(t, c, ":1", "EXPIRE", "k", "100", "NX")
	expect(t, c, ":0", "EXPIRE", "k", "200", "NX")
	expect(t, c, ":1", "EXPIRE", "k", "200", "GT")
	expect(t, c, ":0", "EXPIRE", "k", "100", "GT")
	expect(t, c, ":1", "EXPIRE", "k", "100", "LT")
	expect(t, c, ":1", "EXPIRE", "k", "300", "XX")
	expect(t, c, ":0", "EXPIRE", "nokey", "10")
	// A non-positive TTL deletes immediately.
	expect(t, c, ":1", "EXPIRE", "k", "0")
	expect(t, c, "(nil)", "GET", "k")
}

func TestCache_GetEx(t *testing.T) {
	c, _ := newClient(t)
	expect(t, c, "(nil)", "GETEX", "none", "EX", "10")
	expect(t, c, "+OK", "SET", "k", "v")
	expect(t, c, `"v"`, "GETEX", "k", "EX", "100")
	if ttl := integer(t, c, "TTL", "k"); ttl < 98 || ttl > 100 {
		t.Fatalf("TTL after GETEX EX = %d", ttl)
	}
	expect(t, c, `"v"`, "GETEX", "k")
	if ttl := integer(t, c, "TTL", "k"); ttl < 98 {
		t.Fatalf("plain GETEX must not change TTL, got %d", ttl)
	}
	expect(t, c, `"v"`, "GETEX", "k", "PERSIST")
	expect(t, c, ":-1", "TTL", "k")
	// Sliding expiry: GETEX PX refreshes, then the key finally lapses.
	expect(t, c, `"v"`, "GETEX", "k", "PX", "200")
	waitFor(t, "sliding key to expire", func() bool { return c.DoS("GET", "k") == "(nil)" })
	// SET GET returns the old value; SET NX does not overwrite.
	expect(t, c, "+OK", "SET", "a", "1")
	expect(t, c, `"1"`, "SET", "a", "2", "GET")
	expect(t, c, "(nil)", "SET", "a", "3", "NX")
	expect(t, c, `"2"`, "GETDEL", "a")
	expect(t, c, "(nil)", "GET", "a")
}
