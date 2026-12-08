// Integration tests for the Redis 8.4 string additions: DIGEST, DELEX,
// MSETEX and the SET conditions IFEQ, IFNE, IFDEQ and IFDNE. Expected replies
// come from the Redis 8.4 source (t_string.c) and the command pages.
package server_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
	"github.com/rabbicse/distcache/src/internal/xxh3"
)

// hexDigest is what DIGEST must reply for value v.
func hexDigest(v string) string { return fmt.Sprintf("%016x", xxh3.Sum64([]byte(v))) }

const (
	errNotStrCond = "-ERR Key should be of string type if conditions are specified"
	errBadCond    = "-ERR Invalid condition. Use IFEQ, IFNE, IFDEQ, or IFDNE"
)

const errDigestLen = "-ERR must be exactly 16 hexadecimal characters"

// helloDigest is the digest the Redis documentation shows for "Hello".
const helloDigest = "38e23bf5a2a77616"

// run starts a server and runs steps against it.
func run84(t *testing.T, steps []testutil.Step) {
	t.Helper()
	_, addr := testutil.StartServer(t, nil)
	testutil.RunScript(t, testutil.MustDial(t, addr), steps)
}

func TestStrings84_Digest(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "SET", "k", "Hello"),
		testutil.S(`"`+helloDigest+`"`, "DIGEST", "k"),
		testutil.S("(nil)", "DIGEST", "missing"),
		testutil.S(arityErr("digest"), "DIGEST"),
		testutil.S(arityErr("digest"), "DIGEST", "a", "b"),
		testutil.S("+OK", "SET", "empty", ""),
		testutil.S(`"2d06800538d394c2"`, "DIGEST", "empty"),
		// Integer-looking values hash their decimal text.
		testutil.S("+OK", "SET", "n", "12345"),
		testutil.S(`"`+hexDigest("12345")+`"`, "DIGEST", "n"),
		testutil.S(":12346", "INCR", "n"),
		testutil.S(`"`+hexDigest("12346")+`"`, "DIGEST", "n"),
		testutil.S(":1", "LPUSH", "l", "x"),
		testutil.S(wrongType, "DIGEST", "l"),
	})
	// Every hash length branch, including values large enough for the long path.
	for _, n := range []int{1, 3, 4, 8, 9, 16, 17, 128, 129, 240, 241, 1025, 5000} {
		v := strings.Repeat("x", n)
		testutil.RunScript(t, c, []testutil.Step{
			testutil.S("+OK", "SET", "big", v),
			testutil.S(`"`+hexDigest(v)+`"`, "DIGEST", "big"),
		})
	}
}

func TestStrings84_DelEx(t *testing.T) {
	run84(t, []testutil.Step{
		testutil.S("+OK", "SET", "k", "Hello"),
		testutil.S(":0", "DELEX", "k", "IFEQ", "World"),
		testutil.S(":0", "DELEX", "k", "IFNE", "Hello"),
		testutil.S(":0", "DELEX", "k", "IFDEQ", hexDigest("World")),
		testutil.S(":0", "DELEX", "k", "IFDNE", helloDigest),
		testutil.S(`"Hello"`, "GET", "k"),
		testutil.S(":1", "DELEX", "k", "IFEQ", "Hello"),
		testutil.S("(nil)", "GET", "k"),
		testutil.S("+OK", "SET", "k", "Hello"),
		testutil.S(":1", "DELEX", "k", "IFNE", "World"),
		testutil.S("+OK", "SET", "k", "Hello"),
		testutil.S(":1", "DELEX", "k", "IFDNE", hexDigest("World")),
		testutil.S("+OK", "SET", "k", "Hello"),
		// Digests compare case-insensitively.
		testutil.S(":1", "DELEX", "k", "IFDEQ", strings.ToUpper(helloDigest)),
		testutil.S("+OK", "SET", "k", "Hello"),
		testutil.S(":1", "DELEX", "k"),
		testutil.S(":0", "DELEX", "k"),
		// A missing key is 0 for every condition, even a malformed digest.
		testutil.S(":0", "DELEX", "k", "IFEQ", "x"),
		testutil.S(":0", "DELEX", "k", "IFNE", "x"),
		testutil.S(":0", "DELEX", "k", "IFDEQ", "short"),
		testutil.S(":0", "DELEX", "k", "IFDNE", "short"),
		// Digest length is checked when the key exists.
		testutil.S("+OK", "SET", "k", "Hello"),
		testutil.S(errDigestLen, "DELEX", "k", "IFDEQ", "short"),
		testutil.S(errDigestLen, "DELEX", "k", "IFDNE", helloDigest+"0"),
		testutil.S(`"Hello"`, "GET", "k"),
		// A well-sized, non-hex digest simply fails to match.
		testutil.S(":0", "DELEX", "k", "IFDEQ", "zzzzzzzzzzzzzzzz"),
		// Syntax and arity.
		testutil.S(arityErr("delex"), "DELEX"),
		testutil.S(arityErr("delex"), "DELEX", "k", "IFEQ"),
		testutil.S(arityErr("delex"), "DELEX", "k", "IFEQ", "a", "IFNE", "b"),
		testutil.S(arityErr("delex"), "DELEX", "k", "IFEQ", "a", "b"),
		// Order: a missing key is 0 before the condition name is looked at; an
		// existing string with an unknown condition is an error.
		testutil.S(":0", "DELEX", "nokey", "FOO", "x"),
		testutil.S(errBadCond, "DELEX", "k", "FOO", "x"),
		testutil.S(`"Hello"`, "GET", "k"),
		// Non-string with a condition: Redis's own error, checked before the
		// condition name; only unconditional DELEX deletes any type.
		testutil.S(":1", "LPUSH", "l", "x"),
		testutil.S(errNotStrCond, "DELEX", "l", "IFEQ", "x"),
		testutil.S(errNotStrCond, "DELEX", "l", "IFNE", "x"),
		testutil.S(errNotStrCond, "DELEX", "l", "IFDEQ", helloDigest),
		testutil.S(errNotStrCond, "DELEX", "l", "IFDNE", helloDigest),
		testutil.S(errNotStrCond, "DELEX", "l", "FOO", "x"),
		testutil.S(":1", "DELEX", "l"),
		testutil.S(":0", "EXISTS", "l"),
		// A key with a TTL is deleted like any other.
		testutil.S("+OK", "SET", "t", "v", "EX", "100"),
		testutil.S(":1", "DELEX", "t", "IFEQ", "v"),
		testutil.S(":0", "EXISTS", "t"),
	})
}

func TestStrings84_SetConditions(t *testing.T) {
	run84(t, []testutil.Step{
		testutil.S("+OK", "SET", "k", "Hello"),
		// IFEQ
		testutil.S("(nil)", "SET", "k", "x", "IFEQ", "World"),
		testutil.S(`"Hello"`, "GET", "k"),
		testutil.S("+OK", "SET", "k", "v1", "IFEQ", "Hello"),
		// IFNE
		testutil.S("(nil)", "SET", "k", "x", "IFNE", "v1"),
		testutil.S("+OK", "SET", "k", "v2", "IFNE", "other"),
		testutil.S(`"v2"`, "GET", "k"),
		// IFDEQ / IFDNE (case-insensitive digest)
		testutil.S("(nil)", "SET", "k", "x", "IFDEQ", helloDigest),
		testutil.S("+OK", "SET", "k", "Hello", "IFDEQ", hexDigest("v2")),
		testutil.S("(nil)", "SET", "k", "x", "IFDNE", strings.ToUpper(helloDigest)),
		testutil.S("+OK", "SET", "k", "v3", "IFDNE", hexDigest("other")),
		testutil.S(`"v3"`, "GET", "k"),
		testutil.S("+OK", "SET", "k", "v4", "IFDEQ", strings.ToUpper(hexDigest("v3"))),
		// Missing key: IFEQ/IFDEQ fail (and do not validate the digest), IFNE/IFDNE
		// succeed (and do not validate the digest).
		testutil.S("(nil)", "SET", "m1", "x", "IFEQ", "a"),
		testutil.S("(nil)", "SET", "m1", "x", "IFDEQ", "bad"),
		testutil.S(":0", "EXISTS", "m1"),
		testutil.S("+OK", "SET", "m2", "x", "IFNE", "a"),
		testutil.S("+OK", "SET", "m3", "x", "IFDNE", "bad"),
		testutil.S(":1", "EXISTS", "m2"),
		testutil.S(":1", "EXISTS", "m3"),
		// Wrong-length digest on an existing key.
		testutil.S(errDigestLen, "SET", "k", "x", "IFDEQ", "bad"),
		testutil.S(errDigestLen, "SET", "k", "x", "IFDNE", "bad"),
		testutil.S(errDigestLen, "SET", "k", "x", "IFDEQ", "bad", "GET"),
		testutil.S(`"v4"`, "GET", "k"),
		// Existing non-string value: WRONGTYPE for every condition.
		testutil.S(":1", "LPUSH", "l", "x"),
		testutil.S(wrongType, "SET", "l", "x", "IFEQ", "x"),
		testutil.S(wrongType, "SET", "l", "x", "IFNE", "x"),
		testutil.S(wrongType, "SET", "l", "x", "IFDEQ", helloDigest),
		testutil.S(wrongType, "SET", "l", "x", "IFDNE", helloDigest),
		// ... but a missing key needs no type check, and a plain SET still replaces.
		testutil.S("+OK", "SET", "l", "x"),
		// Mutual exclusion and syntax.
		testutil.S(errSyntax, "SET", "k", "x", "NX", "IFEQ", "v4"),
		testutil.S(errSyntax, "SET", "k", "x", "XX", "IFNE", "v4"),
		testutil.S(errSyntax, "SET", "k", "x", "IFEQ", "v4", "IFNE", "v4"),
		// A repeat of the same option is accepted and the last operand wins.
		testutil.S("(nil)", "SET", "k", "x", "IFEQ", "nope", "IFEQ", "nope2"),
		testutil.S("+OK", "SET", "k", "v4", "IFEQ", "nope", "IFEQ", "v4"),
		testutil.S("+OK", "SET", "k", "v4", "IFDNE", hexDigest("v4")+"", "IFDNE", hexDigest("zz")),
		testutil.S(errSyntax, "SET", "k", "x", "IFEQ"),
		testutil.S(errSyntax, "SET", "k", "x", "IFDEQ"),
		// IFEQ ... NX parses (Redis does not cross-check in that direction) but
		// can never succeed: an existing key fails NX, a missing key fails IFEQ.
		testutil.S("(nil)", "SET", "k", "x", "IFEQ", "v4", "NX"),
		testutil.S("(nil)", "SET", "none", "x", "IFEQ", "v4", "NX"),
		testutil.S(`"v4"`, "GET", "k"),
		// GET returns the old value whether or not the condition passes.
		testutil.S(`"v4"`, "SET", "k", "v5", "IFEQ", "nope", "GET"),
		testutil.S(`"v4"`, "GET", "k"),
		testutil.S(`"v4"`, "SET", "k", "v5", "IFEQ", "v4", "GET"),
		testutil.S(`"v5"`, "GET", "k"),
		testutil.S(`"v5"`, "SET", "k", "v6", "IFNE", "v5", "GET"),
		testutil.S(`"v5"`, "SET", "k", "v6", "IFNE", "zzz", "GET"),
		testutil.S(`"v6"`, "SET", "k", "v7", "GET", "IFEQ", "v6"),
		testutil.S("(nil)", "SET", "gm", "x", "IFEQ", "a", "GET"),
		testutil.S(":0", "EXISTS", "gm"),
		testutil.S("(nil)", "SET", "gm", "x", "IFNE", "a", "GET"),
		testutil.S(`"x"`, "GET", "gm"),
	})
}

func TestStrings84_SetConditionsExpiry(t *testing.T) {
	run84(t, []testutil.Step{
		testutil.S("+OK", "SET", "k", "a", "EX", "100"),
		// KEEPTTL keeps the TTL on a passing condition.
		testutil.S("+OK", "SET", "k", "b", "IFEQ", "a", "KEEPTTL"),
		testutil.S(`"b"`, "GET", "k"),
		testutil.S(":100", "TTL", "k"),
		// A passing condition with an absolute expiry sets it.
		testutil.S("+OK", "SET", "k", "c", "IFNE", "zzz", "PXAT", farFutureMS),
		testutil.S(":"+farFuture, "EXPIRETIME", "k"),
		// A failing condition changes neither value nor TTL.
		testutil.S("(nil)", "SET", "k", "d", "IFEQ", "zzz", "EX", "5"),
		testutil.S(":"+farFuture, "EXPIRETIME", "k"),
		// Without KEEPTTL a passing condition clears the TTL.
		testutil.S("+OK", "SET", "k", "e", "IFEQ", "c"),
		testutil.S(":-1", "EXPIRETIME", "k"),
		// Expiry option errors still apply.
		testutil.S("-ERR invalid expire time in 'set' command", "SET", "k", "f", "IFEQ", "e", "EX", "0"),
		testutil.S(errSyntax, "SET", "k", "f", "IFEQ", "e", "KEEPTTL", "EX", "5"),
		testutil.S(`"e"`, "GET", "k"),
	})
}

func TestStrings84_MSetEX(t *testing.T) {
	run84(t, []testutil.Step{
		testutil.S(":1", "MSETEX", "2", "a", "1", "b", "2"),
		testutil.S(`*["1", "2"]`, "MGET", "a", "b"),
		testutil.S(":-1", "TTL", "a"),
		// NX is all-or-nothing: one existing key fails the whole command.
		testutil.S(":0", "MSETEX", "2", "a", "x", "c", "3", "NX"),
		testutil.S(`*["1", "2", (nil)]`, "MGET", "a", "b", "c"),
		testutil.S(":1", "MSETEX", "2", "c", "3", "d", "4", "NX"),
		// XX needs every key to exist.
		testutil.S(":0", "MSETEX", "2", "a", "x", "zz", "3", "XX"),
		testutil.S(`"1"`, "GET", "a"),
		testutil.S(":1", "MSETEX", "2", "a", "x", "b", "y", "XX"),
		testutil.S(`*["x", "y"]`, "MGET", "a", "b"),
		// Expiry options.
		testutil.S(":1", "MSETEX", "2", "e1", "v", "e2", "v", "EX", "100"),
		testutil.S(":100", "TTL", "e1"),
		testutil.S(":100", "TTL", "e2"),
		testutil.S(":1", "MSETEX", "1", "e3", "v", "PX", "100000"),
		testutil.S(":100", "TTL", "e3"),
		testutil.S(":1", "MSETEX", "1", "e4", "v", "EXAT", farFuture),
		testutil.S(":"+farFuture, "EXPIRETIME", "e4"),
		testutil.S(":1", "MSETEX", "1", "e5", "v", "PXAT", farFutureMS),
		testutil.S(":"+farFutureMS, "PEXPIRETIME", "e5"),
		testutil.S(":1", "MSETEX", "1", "e5", "w", "KEEPTTL"),
		testutil.S(":"+farFutureMS, "PEXPIRETIME", "e5"),
		testutil.S(":1", "MSETEX", "1", "e5", "w2"),
		testutil.S(":-1", "PEXPIRETIME", "e5"),
		testutil.S(":1", "MSETEX", "1", "e6", "v", "NX", "EX", "100"),
		testutil.S(":0", "MSETEX", "1", "e6", "v", "EX", "100", "NX"),
		testutil.S(":1", "MSETEX", "1", "e6", "v", "XX", "KEEPTTL"),
		// Overwrites any existing type.
		testutil.S(":1", "LPUSH", "l", "x"),
		testutil.S(":1", "MSETEX", "1", "l", "now-a-string"),
		testutil.S(`"now-a-string"`, "GET", "l"),
		// Errors.
		testutil.S(arityErr("msetex"), "MSETEX"),
		testutil.S(arityErr("msetex"), "MSETEX", "1", "a"),
		testutil.S("-ERR invalid numkeys value", "MSETEX", "x", "a", "b"),
		testutil.S("-ERR invalid numkeys value", "MSETEX", "0", "a", "b"),
		testutil.S("-ERR invalid numkeys value", "MSETEX", "-1", "a", "b"),
		testutil.S("-ERR invalid numkeys value", "MSETEX", "2147483648", "a", "b"),
		testutil.S("-ERR wrong number of key-value pairs", "MSETEX", "2", "a", "b"),
		testutil.S("-ERR wrong number of key-value pairs", "MSETEX", "3", "a", "b", "c", "d"),
		testutil.S(errSyntax, "MSETEX", "1", "a", "b", "FOO"),
		testutil.S(errSyntax, "MSETEX", "1", "a", "b", "EX"),
		testutil.S(errSyntax, "MSETEX", "1", "a", "b", "NX", "XX"),
		testutil.S(errSyntax, "MSETEX", "1", "a", "b", "EX", "10", "PX", "10"),
		testutil.S(errSyntax, "MSETEX", "1", "a", "b", "KEEPTTL", "EX", "10"),
		testutil.S(errSyntax, "MSETEX", "1", "a", "b", "GET"),
		testutil.S(errSyntax, "MSETEX", "1", "a", "b", "IFEQ", "x"),
		testutil.S(errSyntax, "MSETEX", "1", "a", "b", "extra", "extra2"),
		testutil.S("-ERR invalid expire time in 'msetex' command", "MSETEX", "1", "a", "b", "EX", "0"),
		testutil.S("-ERR invalid expire time in 'msetex' command", "MSETEX", "1", "a", "b", "PX", "-5"),
		testutil.S(errNotInt, "MSETEX", "1", "a", "b", "EX", "abc"),
		// All options are parsed before the expiry value is checked.
		testutil.S(errSyntax, "MSETEX", "1", "a", "b", "EX", "abc", "BOGUS"),
		testutil.S(errSyntax, "MSETEX", "1", "a", "b", "EX", "0", "BOGUS"),
		testutil.S(errSyntax, "SET", "a", "b", "EX", "abc", "BOGUS"),
		// A repeat of the same expiry unit is accepted; the last value wins.
		testutil.S(":1", "MSETEX", "1", "r", "v", "EX", "10", "EX", "100"),
		testutil.S(":100", "TTL", "r"),
		testutil.S("+OK", "SET", "r", "v", "EX", "10", "EX", "200"),
		testutil.S(":200", "TTL", "r"),
		testutil.S(errSyntax, "SET", "r", "v", "EX", "10", "PX", "200"),
		testutil.S(`"x"`, "GET", "a"),
		// An expiry already in the past leaves the keys absent.
		testutil.S(":1", "MSETEX", "2", "p1", "v", "p2", "v", "EXAT", "1"),
		testutil.S(":0", "EXISTS", "p1", "p2"),
		// Duplicate keys: the last value wins.
		testutil.S(":1", "MSETEX", "2", "dup", "1", "dup", "2"),
		testutil.S(`"2"`, "GET", "dup"),
	})
}
