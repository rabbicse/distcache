// YES-mode debugger sessions on the undo log: what rolls back, what must not
// leak while it runs, and the fail-closed setup.
package server_test

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// runSession runs a whole debugging session of script in the given mode and
// returns the script's reply.
func runSession(t *testing.T, addr, mode, script string) string {
	t.Helper()
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, mode, script, "0")
	_, reply := ldbFinish(t, c)
	return reply
}

// expectSilence fails if c receives anything within d.
func expectSilence(t *testing.T, c *testutil.Client, d time.Duration, what string) {
	t.Helper()
	_ = c.Conn.SetReadDeadline(time.Now().Add(d))
	defer func() { _ = c.Conn.SetReadDeadline(time.Time{}) }()
	buf := make([]byte, 256)
	n, err := c.Conn.Read(buf)
	if err == nil {
		t.Fatalf("%s: got %q, want nothing", what, buf[:n])
	}
	if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
		t.Fatalf("%s: read error %v", what, err)
	}
}

// LRU data of untouched keys, and keys that were logically expired but not
// yet deleted, must survive a YES session (a snapshot reload resets the
// first and drops the second).
func TestScriptDebugYesKeepsLRUAndExpiredKeys(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	d := testutil.MustDial(t, addr)
	if got := d.DoS("DEBUG", "SET-ACTIVE-EXPIRE", "0"); got != "+OK" {
		t.Fatal(got)
	}
	d.DoS("SET", "old", "1")
	d.DoS("SET", "touched", "1")
	d.DoS("SET", "gone", "x", "PX", "30")
	time.Sleep(2200 * time.Millisecond)
	idle := func(k string) string { return d.DoS("OBJECT", "IDLETIME", k) }
	if idle("old") == ":0" {
		t.Skip("idle time did not advance")
	}
	digest := d.DoS("DEBUG", "DIGEST")
	runSession(t, addr, "YES", "redis.call('set', 'touched', '2')\nredis.call('set', 'gone', 'y')\nreturn redis.call('set', 'fresh', '1')")
	if got := idle("old"); got == ":0" {
		t.Fatalf("OBJECT IDLETIME of an untouched key was reset by the session: %s", got)
	}
	if got := idle("touched"); got == ":0" {
		t.Fatalf("OBJECT IDLETIME of a rolled-back key was reset: %s", got)
	}
	if got := d.DoS("DEBUG", "DIGEST"); got != digest {
		t.Fatal("the dataset differs after the session (the expired key must stay until deleted)")
	}
}

func TestScriptDebugYesRollsBackFlushAndSwapDB(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	d := testutil.MustDial(t, addr)
	d.DoS("SET", "a", "1")
	d.DoS("SELECT", "1")
	d.DoS("SET", "b", "2")
	d.DoS("SELECT", "0")
	digest := d.DoS("DEBUG", "DIGEST")
	runSession(t, addr, "YES", "redis.call('swapdb', '0', '1')\nredis.call('set', 'x', '1')\nredis.call('flushdb')\nredis.call('swapdb', '0', '1')\nreturn redis.call('flushall')")
	if got := d.DoS("DEBUG", "DIGEST"); got != digest {
		t.Fatal("SWAPDB and FLUSHALL were not rolled back")
	}
	if got := d.DoS("GET", "a"); got != `"1"` {
		t.Fatalf("a = %s", got)
	}
}

// sideEffectProbe watches key k, listens for keyspace events and tracks k.
type sideEffectProbe struct {
	watcher, sub, tracker *testutil.Client
}

func newProbe(t *testing.T, addr string) *sideEffectProbe {
	t.Helper()
	p := &sideEffectProbe{watcher: testutil.MustDial(t, addr), sub: testutil.MustDial(t, addr), tracker: testutil.MustDial(t, addr)}
	admin := testutil.MustDial(t, addr)
	admin.DoS("SET", "k", "v")
	admin.DoS("CONFIG", "SET", "notify-keyspace-events", "KEA")
	if got := p.watcher.DoS("WATCH", "k"); got != "+OK" {
		t.Fatal(got)
	}
	if got := p.sub.DoS("PSUBSCRIBE", "__keyevent@0__:*"); !strings.Contains(got, "psubscribe") {
		t.Fatal(got)
	}
	p.tracker.DoS("HELLO", "3")
	if got := p.tracker.DoS("CLIENT", "TRACKING", "ON"); got != "+OK" {
		t.Fatal(got)
	}
	if got := p.tracker.DoS("GET", "k"); got != `"v"` {
		t.Fatal(got)
	}
	return p
}

const sideEffectScript = "redis.call('set', 'k', 'changed')\nreturn redis.call('get', 'k')"

func cmdstatCalls(t *testing.T, c *testutil.Client, cmd string) string {
	t.Helper()
	v, err := c.Do("INFO", "commandstats")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(v.Str), "\r\n") {
		if strings.HasPrefix(line, "cmdstat_"+cmd+":") {
			return strings.SplitN(line, ",", 2)[0]
		}
	}
	return ""
}

func TestScriptDebugYesLeaksNoSideEffects(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	p := newProbe(t, addr)
	admin := testutil.MustDial(t, addr)
	setBefore := cmdstatCalls(t, admin, "set")
	dirty := admin.DoS("INFO", "persistence")

	if got := runSession(t, addr, "YES", sideEffectScript); got != `"changed"` {
		t.Fatalf("the script's own view = %s", got)
	}

	// WATCH: the key is back to its old value, so EXEC must not abort.
	steps := []testutil.Step{testutil.S("+OK", "MULTI"), testutil.S("+QUEUED", "PING"), testutil.S("*[+PONG]", "EXEC")}
	testutil.RunScript(t, p.watcher, steps)
	expectSilence(t, p.sub, 400*time.Millisecond, "keyspace event of a rolled-back write")
	expectSilence(t, p.tracker, 200*time.Millisecond, "client-side caching invalidation of a rolled-back write")
	if got := cmdstatCalls(t, admin, "set"); got != setBefore {
		t.Fatalf("commandstats of SET moved: %q -> %q", setBefore, got)
	}
	if got := admin.DoS("INFO", "persistence"); !sameField(got, dirty, "rdb_changes_since_last_save") {
		t.Fatalf("rdb_changes_since_last_save moved")
	}
}

func sameField(a, b, field string) bool {
	find := func(s string) string {
		for _, l := range strings.Split(s, "\r\n") {
			if strings.HasPrefix(l, field+":") {
				return l
			}
		}
		return ""
	}
	return find(a) == find(b)
}

// The same session in SYNC mode really changes the key, so everything fires.
func TestScriptDebugSyncSideEffectsFire(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	p := newProbe(t, addr)
	admin := testutil.MustDial(t, addr)
	setBefore := cmdstatCalls(t, admin, "set")

	runSession(t, addr, "SYNC", sideEffectScript)

	// The watcher's EXEC aborts.
	if got := p.watcher.DoS("MULTI"); got != "+OK" {
		t.Fatal(got)
	}
	p.watcher.DoS("PING")
	v, err := p.watcher.Do("EXEC")
	if err != nil || !v.Null {
		t.Fatalf("EXEC after a SYNC write to a watched key = %+v, %v; want a null reply", v, err)
	}
	// The keyevent notification and the invalidation arrive.
	ev, err := p.sub.Read()
	if err != nil || !strings.Contains(testutil.Render(ev, false), "__keyevent@0__:set") {
		t.Fatalf("keyspace event = %s, %v", testutil.Render(ev, false), err)
	}
	inv, err := p.tracker.Read()
	if err != nil || !strings.Contains(testutil.Render(inv, false), "invalidate") {
		t.Fatalf("invalidation = %s, %v", testutil.Render(inv, false), err)
	}
	if got := cmdstatCalls(t, admin, "set"); got == setBefore {
		t.Fatalf("commandstats of SET did not move in a SYNC session")
	}
}

// If the undo log cannot start, the session is refused with an error and
// nothing changes; the client stays connected and debugging is turned off.
func TestScriptDebugRefusedWhenUndoCannotStart(t *testing.T) {
	defer server.FailLdbUndo()()
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("SET", "safe", "1")
	if got := c.DoS("SCRIPT", "DEBUG", "YES"); got != "+OK" {
		t.Fatal(got)
	}
	got := c.DoS("EVAL", "return redis.call('set', 'safe', '2')", "0")
	if !strings.HasPrefix(got, "-ERR Can't run EVAL in debugging mode:") {
		t.Fatalf("EVAL = %s", got)
	}
	if got := c.DoS("GET", "safe"); got != `"1"` {
		t.Fatalf("GET safe = %s: the script ran", got)
	}
	// Debugging was switched off for the client, as after a failed fork in Redis.
	if got := c.DoS("EVAL", "return 7", "0"); got != ":7" {
		t.Fatalf("plain EVAL afterwards = %s", got)
	}
}
