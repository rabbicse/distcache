// Integration tests for ACL users together with the wave-1 commands: the key
// access MSETEX, SET IF*, DELEX, DIGEST, the stream deletions, MIGRATE,
// RESTORE-ASKING and the Bloom filter commands ask for; module ACL
// categories in rules; and client-side caching for deleted users.
package server_test

import (
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// nokey is the dispatcher's reply to a key the user's patterns refuse.
const nokey = "-NOPERM No permissions to access a key"

func TestACLWave1CommandKeys(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	testutil.RunScript(t, admin, []testutil.Step{
		testutil.S("+OK", "ACL", "SETUSER", "u", "on", ">pw", "+@all", "%R~r:*", "%W~w:*", "~rw:*"),
		testutil.S("+OK", "SET", "r:1", "v"),
		testutil.S("+OK", "SET", "secret", "s"),
	})
	u := asUser(t, addr, "u", "pw")
	testutil.RunScript(t, u, []testutil.Step{
		// MSETEX's keys are every other argument after numkeys: all of
		// them are checked, not just the first numkeys arguments.
		testutil.S(nokey, "MSETEX", "2", "rw:1", "v", "secret", "x"),
		testutil.S(nokey, "MSETEX", "3", "w:1", "v", "w:2", "v", "secret", "x", "EX", "100"),
		testutil.S(":1", "MSETEX", "2", "w:1", "v", "w:2", "v"),
		testutil.S(nokey, "MSETEX", "2", "r:1", "v", "w:2", "v"),
		// SET with a condition reads the old value as Redis's setGetKeys
		// says: write access to the key is enough, read access is not.
		testutil.S(nokey, "SET", "r:1", "v", "IFEQ", "v"),
		testutil.S("(nil)", "SET", "w:3", "v", "IFEQ", "v"),
		testutil.S(nokey, "SET", "w:1", "v", "IFEQ", "v", "GET"),
		// DELEX deletes; DIGEST reads.
		testutil.S(nokey, "DELEX", "r:1"),
		testutil.S(nokey, "DELEX", "r:1", "IFEQ", "v"),
		testutil.S(":1", "DELEX", "w:2"),
		testutil.S(nokey, "DIGEST", "w:1"),
		testutil.S(nokey, "DIGEST", "secret"),
		// Stream deletions and trimming need write access.
		testutil.S(nokey, "XADD", "r:s", "*", "f", "v"),
		testutil.S(nokey, "XDELEX", "r:s", "IDS", "1", "1-0"),
		testutil.S(nokey, "XACKDEL", "r:s", "g", "IDS", "1", "1-0"),
		testutil.S(nokey, "XTRIM", "r:s", "MAXLEN", "0", "ACKED"),
		testutil.S(":0", "XTRIM", "w:s", "MAXLEN", "0", "ACKED"),
		// PFMERGE with its destination alone: Redis's key specs fail on it
		// and Redis checks no key; DistCache checks the destination.
		testutil.S(nokey, "PFMERGE", "secret"),
		testutil.S("+OK", "PFMERGE", "rw:h"),
		// MIGRATE reads and deletes each key, also in its KEYS form; the
		// check runs before any connection is made.
		testutil.S(nokey, "MIGRATE", "127.0.0.1", "1", "", "0", "5", "KEYS", "rw:1", "secret"),
		testutil.S(nokey, "MIGRATE", "127.0.0.1", "1", "", "0", "5", "AUTH2", "a", "b", "KEYS", "w:1"),
		testutil.S(nokey, "MIGRATE", "127.0.0.1", "1", "secret", "0", "5"),
		testutil.S(nokey, "RESTORE-ASKING", "r:2", "0", "x"),
		// GEORADIUS stores into its last STORE or STOREDIST, which the key
		// spec (the first one) does not name.
		testutil.S(":1", "GEOADD", "rw:g", "0", "0", "m"),
		testutil.S(nokey, "GEORADIUS", "rw:g", "0", "0", "10", "km", "STORE", "w:g1", "STORE", "secret"),
		testutil.S(nokey, "GEORADIUS", "rw:g", "0", "0", "10", "km", "STORE", "w:g1", "STOREDIST", "secret"),
		testutil.S(nokey, "GEORADIUSBYMEMBER", "rw:g", "m", "10", "km", "STOREDIST", "w:g1", "STORE", "secret"),
		// The first STORE is checked too, as in Redis.
		testutil.S(nokey, "GEORADIUS", "rw:g", "0", "0", "10", "km", "STORE", "secret", "STORE", "w:g1"),
		testutil.S(":1", "GEORADIUS", "rw:g", "0", "0", "10", "km", "STORE", "w:g3", "STORE", "w:g1"),
		testutil.S(":1", "GEORADIUSBYMEMBER", "rw:g", "m", "10", "km", "STORE", "w:g2"),
		// Bloom filters: writes need read and write access, reads read
		// access (stricter than RedisBloom's RO/RW-only key specs).
		testutil.S(nokey, "BF.ADD", "r:b", "x"),
		testutil.S(nokey, "BF.ADD", "w:b", "x"),
		testutil.S(":1", "BF.ADD", "rw:b", "x"),
		testutil.S(nokey, "BF.MADD", "secret", "x"),
		testutil.S(nokey, "BF.RESERVE", "w:b2", "0.1", "10"),
		testutil.S(":0", "BF.EXISTS", "r:b", "x"),
		testutil.S(nokey, "BF.EXISTS", "w:b", "x"),
		testutil.S(nokey, "BF.SCANDUMP", "secret", "0"),
	})
	mustDo(t, admin, `"s"`, "GET", "secret")
}

func TestACLModuleCategoryRules(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	testutil.RunScript(t, admin, []testutil.Step{
		testutil.S("+OK", "ACL", "SETUSER", "nobloom", "on", ">pw", "+@all", "-@bloom", "~*"),
		testutil.S("+OK", "ACL", "SETUSER", "onlybloom", "on", ">pw", "+@bloom", "~*"),
		testutil.S("+OK", "ACL", "SETUSER", "readbloom", "on", ">pw", "+@bloom", "-@write", "~*"),
		testutil.S("-ERR Error in ACL SETUSER modifier '+@nosuch': Unknown command or category name in ACL",
			"ACL", "SETUSER", "x", "+@nosuch"),
		testutil.S(":1", "BF.ADD", "f", "a"),
	})
	if got := admin.DoS("ACL", "GETUSER", "nobloom"); !strings.Contains(got, `"commands", "+@all -@bloom"`) {
		t.Fatalf("GETUSER nobloom: %s", got)
	}
	if got := admin.DoS("ACL", "LIST"); !strings.Contains(got, "user onlybloom on") || !strings.Contains(got, "+@bloom") {
		t.Fatalf("ACL LIST: %s", got)
	}
	testutil.RunScript(t, admin, []testutil.Step{
		testutil.S(`"User nobloom has no permissions to run the 'bf.add' command"`, "ACL", "DRYRUN", "nobloom", "BF.ADD", "f", "a"),
		testutil.S("+OK", "ACL", "DRYRUN", "nobloom", "GET", "f"),
		testutil.S("+OK", "ACL", "DRYRUN", "onlybloom", "BF.EXISTS", "f", "a"),
		testutil.S(`"User onlybloom has no permissions to run the 'get' command"`, "ACL", "DRYRUN", "onlybloom", "GET", "f"),
	})
	nb := asUser(t, addr, "nobloom", "pw")
	testutil.RunScript(t, nb, []testutil.Step{
		testutil.S("-NOPERM User nobloom has no permissions to run the 'bf.exists' command", "BF.EXISTS", "f", "a"),
		testutil.S("(nil)", "GET", "f2"),
	})
	ob := asUser(t, addr, "onlybloom", "pw")
	testutil.RunScript(t, ob, []testutil.Step{
		testutil.S(":1", "BF.EXISTS", "f", "a"),
		testutil.S(":1", "BF.ADD", "f", "b"),
		testutil.S("-NOPERM User onlybloom has no permissions to run the 'get' command", "GET", "f"),
	})
	rb := asUser(t, addr, "readbloom", "pw")
	testutil.RunScript(t, rb, []testutil.Step{
		testutil.S(":1", "BF.EXISTS", "f", "a"),
		testutil.S("-NOPERM User readbloom has no permissions to run the 'bf.add' command", "BF.ADD", "f", "c"),
		testutil.S(":2", "BF.CARD", "f"),
	})
	// A script runs BF.* under the caller's rules too.
	testutil.RunScript(t, admin, []testutil.Step{
		testutil.S("+OK", "ACL", "SETUSER", "nobloom", "+eval"),
	})
	if got := nb.DoS("EVAL", "return redis.call('BF.ADD', KEYS[1], 'z')", "1", "f"); !strings.Contains(got, "no permissions to run the 'bf.add' command") {
		t.Fatalf("EVAL BF.ADD as nobloom: %s", got)
	}
}

func TestACLTrackingDeletedUser(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	testutil.RunScript(t, admin, []testutil.Step{
		testutil.S("+OK", "ACL", "SETUSER", "t", "on", ">pw", "+@all", "~*"),
		testutil.S("+OK", "ACL", "SETUSER", "nt", "on", ">pw", "+@all", "-client|tracking", "~*"),
	})
	nt := asUser(t, addr, "nt", "pw")
	mustDo(t, nt, "-NOPERM User nt has no permissions to run the 'client|tracking' command", "CLIENT", "TRACKING", "ON")

	// tc tracks keys itself; r, the default user, sends its invalidations
	// to tc's connection, as Redis allows across users.
	tc := dialTrack(t, addr, true)
	tc.do("+OK", "AUTH", "t", "pw")
	tcID := tc.id()
	tc.do("+OK", "CLIENT", "TRACKING", "ON")
	tc.do("(nil)", "GET", "k1")
	r := dialTrack(t, addr, true)
	r.do("+OK", "CLIENT", "TRACKING", "ON", "REDIRECT", tcID)
	r.do("(nil)", "GET", "k2")

	// Deleting t closes tc: its tracking ends, and r's redirect breaks.
	mustDo(t, admin, ":1", "ACL", "DELUSER", "t")
	deadline := time.Now().Add(5 * time.Second)
	for strings.Contains(admin.DoS("CLIENT", "LIST"), "id="+tcID+" ") {
		if time.Now().After(deadline) {
			t.Fatal("the deleted user's connection is still open")
		}
		time.Sleep(5 * time.Millisecond)
	}
	mustDo(t, admin, "+OK", "SET", "k1", "v")
	mustDo(t, admin, "+OK", "SET", "k2", "v")
	r.expect(`>["tracking-redir-broken", :` + tcID + `]`)
	r.do(`%["flags", ~["on", "broken_redirect"], "redirect", :`+tcID+`, "prefixes", *[]]`, "CLIENT", "TRACKINGINFO")
	if got := admin.DoS("INFO", "clients"); !strings.Contains(got, "tracking_clients:1") {
		t.Fatalf("INFO clients: %s", got)
	}
}
