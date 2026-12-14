// Tests that the state an interpreter reuses from one script run to the next
// (its script client, the client's spare command context, its run record and
// the script cache entry) carries nothing of one run into the next.
package server_test

import (
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestScripting_ReusedClientStartsClean runs, many times and alternately on
// two connections (so pooled interpreters are reused across callers), a
// script that changes its script client's database and one that reads in
// the caller's: the second must always run in its caller's database 0.
func TestScripting_ReusedClientStartsClean(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	a := testutil.MustDial(t, addr)
	b := testutil.MustDial(t, addr)
	a.DoS("SET", "k", "db0")
	for i := range 50 {
		c, other := a, b
		if i%2 == 1 {
			c, other = b, a
		}
		if got := c.DoS("EVAL", "redis.call('SELECT', 1) redis.call('SET', KEYS[1], 'db1') return redis.call('GET', KEYS[1])", "1", "k"); got != `"db1"` {
			t.Fatalf("round %d: script in db 1 = %s", i, got)
		}
		if got := other.DoS("EVAL", "return redis.call('GET', KEYS[1])", "1", "k"); got != `"db0"` {
			t.Fatalf("round %d: next script read %s, want the caller's db 0", i, got)
		}
		if got := other.DoS("GET", "k"); got != `"db0"` {
			t.Fatalf("round %d: caller's database changed: %s", i, got)
		}
	}
}

// TestScripting_ReusedClientTakesCallersUser checks that a script run by a
// restricted user, then one by the default user, then the restricted user's
// again, each run with their own caller's permissions.
func TestScripting_ReusedClientTakesCallersUser(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	if got := admin.DoS("ACL", "SETUSER", "ro", "on", ">pw", "+eval", "+get", "~*"); got != "+OK" {
		t.Fatal(got)
	}
	ro := testutil.MustDial(t, addr)
	if got := ro.DoS("AUTH", "ro", "pw"); got != "+OK" {
		t.Fatal(got)
	}
	const write = "return redis.call('SET', KEYS[1], 'v')"
	for range 20 {
		if got := ro.DoS("EVAL", write, "1", "k"); !strings.Contains(got, "NOPERM") && !strings.Contains(got, "ACL failure") {
			t.Fatalf("restricted user's write = %s, want an ACL failure", got)
		}
		if got := admin.DoS("EVAL", write, "1", "k"); got != "+OK" {
			t.Fatalf("default user's write = %s", got)
		}
	}
}

// TestScripting_KilledRunDoesNotKillTheNext kills an endless script, then
// runs more scripts: the reused run record must start each one unkilled.
func TestScripting_KilledRunDoesNotKillTheNext(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	runner := testutil.MustDial(t, addr)
	other := testutil.MustDial(t, addr)
	if err := runner.Send("EVAL", "while true do end", "0"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for other.DoS("SCRIPT", "KILL") != "+OK" {
		if time.Now().After(deadline) {
			t.Fatal("SCRIPT KILL never succeeded")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if v, err := runner.Read(); err != nil || !strings.Contains(string(v.Str), "Script killed") {
		t.Fatalf("killed script: %v %q", err, v.Str)
	}
	// Long enough to pass several hook checks (one per 10000 statements).
	const loop = "local n = 0 for i = 1, 100000 do n = n + 1 end return n"
	for range 20 {
		for _, c := range []*testutil.Client{runner, other} {
			if got := c.DoS("EVAL", loop, "0"); got != ":100000" {
				t.Fatalf("script after a kill = %s", got)
			}
		}
	}
}

// TestScripting_LoadedFlagsApplyToEvalSha checks that the shebang flags of a
// script cached by SCRIPT LOAD, not only of one cached by EVAL, apply when
// EVALSHA runs it.
func TestScripting_LoadedFlagsApplyToEvalSha(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	body := "#!lua flags=no-writes\nreturn redis.call('SET', KEYS[1], 'v')"
	sha := strings.Trim(c.DoS("SCRIPT", "LOAD", body), `"`)
	for range 3 {
		if got := c.DoS("EVALSHA", sha, "1", "k"); !strings.Contains(got, "Write commands are not allowed from read-only scripts") {
			t.Fatalf("EVALSHA of a no-writes script that writes = %s", got)
		}
		if got := c.DoS("EVAL", body, "1", "k"); !strings.Contains(got, "Write commands are not allowed from read-only scripts") {
			t.Fatalf("EVAL of a no-writes script that writes = %s", got)
		}
	}
	if got := c.DoS("EXISTS", "k"); got != ":0" {
		t.Fatalf("EXISTS k = %s", got)
	}
}
