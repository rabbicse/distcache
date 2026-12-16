// Integration tests of the access data a key keeps when SET, GETSET, SETEX,
// PSETEX, MSET or MSETEX overwrite it: OBJECT FREQ and OBJECT IDLETIME after
// the overwrite, checked against the counts Redis's lookups give and, when a
// Redis is available, against Redis itself.

package server_test

import (
	"strconv"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// accessForm is one command that overwrites (or, for SET NX, keeps) key "k",
// with the number of lookups Redis makes of the key, each of them a touch.
type accessForm struct {
	name    string
	args    []string
	touches int64
}

// accessForms lists the commands whose overwrite carries the key's access
// data over in Redis (setKey, setKeyByLink and dbSetValue in db.c).
var accessForms = []accessForm{
	{"set", []string{"SET", "k", "v2"}, 1},
	{"set keepttl", []string{"SET", "k", "v2", "KEEPTTL"}, 1},
	{"set px", []string{"SET", "k", "v2", "PX", "100000"}, 1},
	{"set xx", []string{"SET", "k", "v2", "XX"}, 1},
	{"set nx", []string{"SET", "k", "v2", "NX"}, 1},
	{"set get", []string{"SET", "k", "v2", "GET"}, 2},
	{"set ifeq", []string{"SET", "k", "v2", "IFEQ", "v1"}, 2},
	{"getset", []string{"GETSET", "k", "v2"}, 2},
	{"setex", []string{"SETEX", "k", "100", "v2"}, 1},
	{"psetex", []string{"PSETEX", "k", "100000", "v2"}, 1},
	{"mset", []string{"MSET", "k", "v2"}, 1},
	{"msetex", []string{"MSETEX", "1", "k", "v2", "EX", "100"}, 1},
	{"msetex xx", []string{"MSETEX", "1", "k", "v2", "XX", "KEEPTTL"}, 2},
}

// overwriteAccess sets the policy on the server behind c, stores "k" = "v1"
// through RESTORE with the given OBJECT option (FREQ 100 or IDLETIME 1000),
// runs args, and returns OBJECT sub of "k". noTouch runs args from a CLIENT
// NO-TOUCH connection.
func overwriteAccess(t *testing.T, c *testutil.Client, policy, restoreOpt, sub string, noTouch bool, args []string) int64 {
	t.Helper()
	must := func(args ...string) {
		t.Helper()
		if v, err := c.Do(args...); err != nil || v.Type == '-' {
			t.Fatalf("%q: %v %q", args, err, v.Str)
		}
	}
	must("CONFIG", "SET", "maxmemory-policy", policy, "lfu-log-factor", "0", "lfu-decay-time", "0")
	must("SET", "src", "v1")
	payload, err := c.Do("DUMP", "src")
	if err != nil || payload.Type == '-' {
		t.Fatalf("DUMP: %v %q", err, payload.Str)
	}
	val := "100"
	if restoreOpt == "IDLETIME" {
		val = "1000"
	}
	must("RESTORE", "k", "0", string(payload.Str), "REPLACE", restoreOpt, val)
	if noTouch {
		must("CLIENT", "NO-TOUCH", "ON")
		defer must("CLIENT", "NO-TOUCH", "OFF")
	}
	must(args...)
	v, err := c.Do("OBJECT", sub, "k")
	if err != nil || v.Type == '-' {
		t.Fatalf("OBJECT %s: %v %q", sub, err, v.Str)
	}
	return v.Int
}

// TestSetOverwrite_AccessDataMatchesRedis checks, for each form, that an
// overwritten key with LFU counter 100 reports OBJECT FREQ 100 plus one per
// lookup under allkeys-lfu (lfu-log-factor 0 makes every touch count), and
// OBJECT IDLETIME 0 after an idle time of 1000 s under allkeys-lru; and that
// a CLIENT NO-TOUCH connection leaves FREQ at 100 and the idle time at 1000
// or more. With a Redis available (REDIS_SERVER_ADDR or redis-server), Redis
// must report the same. Not parallel: REDIS_SERVER_ADDR is shared.
func TestSetOverwrite_AccessDataMatchesRedis(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	var r *testutil.Client
	if raddr, ok := testutil.StartRedis(t); ok {
		r = testutil.MustDial(t, raddr)
		t.Cleanup(func() {
			_, _ = r.Do("CONFIG", "SET", "maxmemory-policy", "noeviction", "lfu-log-factor", "10", "lfu-decay-time", "1")
		})
	} else {
		t.Log("no Redis available: checking DistCache against the expected counts only")
	}
	type check struct {
		policy, opt, sub string
		noTouch          bool
		want             func(f accessForm) (lo, hi int64)
	}
	checks := []check{
		{"allkeys-lfu", "FREQ", "FREQ", false, func(f accessForm) (int64, int64) { return 100 + f.touches, 100 + f.touches }},
		{"allkeys-lru", "IDLETIME", "IDLETIME", false, func(accessForm) (int64, int64) { return 0, 0 }},
		{"allkeys-lfu", "FREQ", "FREQ", true, func(accessForm) (int64, int64) { return 100, 100 }},
		// Idle time grows while the test runs; 10 s is ample slack.
		{"allkeys-lru", "IDLETIME", "IDLETIME", true, func(accessForm) (int64, int64) { return 1000, 1010 }},
	}
	for _, ck := range checks {
		for _, f := range accessForms {
			name := ck.policy + "/" + f.name
			if ck.noTouch {
				name += "/no-touch"
			}
			t.Run(name, func(t *testing.T) {
				lo, hi := ck.want(f)
				got := overwriteAccess(t, c, ck.policy, ck.opt, ck.sub, ck.noTouch, f.args)
				if got < lo || got > hi {
					t.Errorf("DistCache OBJECT %s = %d, want %s", ck.sub, got, span(lo, hi))
				}
				if r == nil {
					return
				}
				if rgot := overwriteAccess(t, r, ck.policy, ck.opt, ck.sub, ck.noTouch, f.args); rgot < lo || rgot > hi {
					t.Errorf("Redis OBJECT %s = %d, want %s (DistCache %d)", ck.sub, rgot, span(lo, hi), got)
				}
			})
		}
	}
}

// span formats the range lo..hi for a test message.
func span(lo, hi int64) string {
	if lo == hi {
		return strconv.FormatInt(lo, 10)
	}
	return strconv.FormatInt(lo, 10) + ".." + strconv.FormatInt(hi, 10)
}
