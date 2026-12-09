// Expiry inside a YES session across SWAPDB and key re-creation.
package server_test

import (
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// The rollback restores, for a key touched before and after a SWAPDB, the
// OLDEST record, so that one decides whether an expiry is script-made. Here
// db1 k=other must survive: PEXPIRE hits db0's k, SWAPDB moves it to db1,
// and its later "expiry" in db1 must not be propagated as a DEL of db1 k.
func TestScriptDebugYesSwapdbExpiryDoesNotDeleteOtherKey(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	admin.DoS("SET", "k", "orig")
	admin.DoS("SELECT", "1")
	admin.DoS("SET", "k", "other")
	admin.DoS("SELECT", "0")
	_ = recordStream(t, addr)
	offset := infoInt(t, admin, "replication", "master_repl_offset")
	expired := expiredKeysStat(t, admin)

	c := testutil.MustDial(t, addr)
	script := "redis.call('pexpire', 'k', '1')\nredis.call('swapdb', '0', '1')\nredis.call('select', '1')\nredis.call('append', 'k', 'x')\nreturn 1"
	ldbStart(t, c, "YES", script, "0")
	ldbCmd(t, c, "step") // pexpire
	ldbCmd(t, c, "step") // swapdb
	ldbCmd(t, c, "step") // select
	time.Sleep(30 * time.Millisecond)
	ldbCmd(t, c, "step") // append finds the script-made expiry
	ldbFinish(t, c)

	if got := infoInt(t, admin, "replication", "master_repl_offset"); got != offset {
		t.Fatalf("the session propagated something: offset %d, was %d", got, offset)
	}
	if got := expiredKeysStat(t, admin); got != expired {
		t.Fatalf("expired_keys = %d, was %d", got, expired)
	}
	if got := admin.DoS("GET", "k"); got != `"orig"` {
		t.Fatalf("db0 k = %s", got)
	}
	admin.DoS("SELECT", "1")
	if got := admin.DoS("GET", "k"); got != `"other"` {
		t.Fatalf("db1 k = %s", got)
	}
}

// A key expired before the session and re-created by the script with a short
// TTL expires for real once (the old one) and not again for the script's TTL.
func TestScriptDebugYesRecreatedKeyExpiresRealOnce(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	admin.DoS("DEBUG", "SET-ACTIVE-EXPIRE", "0")
	admin.DoS("SET", "old", "x", "PX", "20")
	time.Sleep(60 * time.Millisecond)
	_ = recordStream(t, addr)
	expired := expiredKeysStat(t, admin)

	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "YES", "redis.call('set', 'old', 'v', 'PX', '1')\nredis.call('append', 'old', 'x')\nreturn 1", "0")
	ldbCmd(t, c, "step") // set: reclaims the pre-session expiry (real), re-creates
	time.Sleep(30 * time.Millisecond)
	ldbCmd(t, c, "step") // append: the script's own TTL ran out
	ldbFinish(t, c)
	if got := expiredKeysStat(t, admin); got != expired+1 {
		t.Fatalf("expired_keys = %d, want %d", got, expired+1)
	}
}
