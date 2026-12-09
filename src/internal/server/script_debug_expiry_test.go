// A TTL the rolled-back script made is not a real expiry: when the key
// "expires" inside a YES session, nothing may be propagated, announced or
// counted, and the rollback restores the key.
package server_test

import (
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

func expiredKeysStat(t *testing.T, c *testutil.Client) int64 {
	t.Helper()
	return infoInt(t, c, "stats", "expired_keys")
}

func TestScriptDebugYesScriptMadeExpiryIsNotReal(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	admin.DoS("CONFIG", "SET", "notify-keyspace-events", "KEA")
	admin.DoS("SET", "k", "orig")
	sub := testutil.MustDial(t, addr)
	if got := sub.DoS("PSUBSCRIBE", "__keyevent@0__:*"); !strings.Contains(got, "psubscribe") {
		t.Fatal(got)
	}
	_ = recordStream(t, addr)
	offset := infoInt(t, admin, "replication", "master_repl_offset")
	expired := expiredKeysStat(t, admin)
	digest := admin.DoS("DEBUG", "DIGEST")

	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "YES", "redis.call('pexpire', 'k', '1')\nreturn 1", "0")
	ldbCmd(t, c, "step") // runs the PEXPIRE
	time.Sleep(30 * time.Millisecond)
	// A write that finds k logically expired deletes it.
	got := ldbCmd(t, c, "redis", "append", "k", "x")
	if len(got) < 2 {
		t.Fatalf("redis append = %q", got)
	}
	ldbFinish(t, c)

	if got := infoInt(t, admin, "replication", "master_repl_offset"); got != offset {
		t.Fatalf("a script-made expiry was propagated: offset %d, was %d", got, offset)
	}
	if got := expiredKeysStat(t, admin); got != expired {
		t.Fatalf("expired_keys = %d, was %d", got, expired)
	}
	expectSilence(t, sub, 300*time.Millisecond, "expired keyevent of a rolled-back key")
	if got := admin.DoS("GET", "k"); got != `"orig"` {
		t.Fatalf("k after the session = %s", got)
	}
	if got := admin.DoS("PTTL", "k"); got != ":-1" {
		t.Fatalf("PTTL k = %s, want no TTL", got)
	}
	if got := admin.DoS("DEBUG", "DIGEST"); got != digest {
		t.Fatal("dataset differs after the session")
	}
}

// A key that was already expired before the session is expired for real, as
// before: its deletion is propagated and counted.
func TestScriptDebugYesPreSessionExpiryStaysReal(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	admin.DoS("DEBUG", "SET-ACTIVE-EXPIRE", "0")
	admin.DoS("SET", "old", "x", "PX", "20")
	time.Sleep(60 * time.Millisecond)
	_ = recordStream(t, addr)
	offset := infoInt(t, admin, "replication", "master_repl_offset")
	expired := expiredKeysStat(t, admin)

	runSession(t, addr, "YES", "return redis.call('append', 'old', 'y')")
	if got := expiredKeysStat(t, admin); got != expired+1 {
		t.Fatalf("expired_keys = %d, want %d", got, expired+1)
	}
	if got := infoInt(t, admin, "replication", "master_repl_offset"); got <= offset {
		t.Fatalf("the real expiry was not propagated")
	}
	if got := admin.DoS("EXISTS", "old"); got != ":0" {
		t.Fatalf("old = %s", got)
	}
}
