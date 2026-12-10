// Tests of module commands whose keys move: locking, ACL key checks and
// COMMAND GETKEYS.

package server_test

import (
	"strings"
	"sync"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// startFakeKeys starts a server with the fake key commands and returns a
// client and the address.
func startFakeKeys(t *testing.T) (*testutil.Client, string) {
	t.Helper()
	s, addr := testutil.StartServer(t, nil)
	s.RegisterFakeKeyCommands()
	return testutil.MustDial(t, addr), addr
}

func TestModuleMovableKeysGetKeys(t *testing.T) {
	c, _ := startFakeKeys(t)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`*["d", "a", "b"]`, "COMMAND", "GETKEYS", "FAKE.MERGE", "d", "2", "a", "b", "WEIGHTS", "1", "2"),
		testutil.S(`*["a", "b"]`, "COMMAND", "GETKEYS", "FAKE.MGET", "a", "b", "$.path"),
		testutil.S("-ERR Invalid arguments specified for command", "COMMAND", "GETKEYS", "FAKE.MERGE", "d", "9", "a"),
		testutil.S("-ERR Invalid arguments specified for command", "COMMAND", "GETKEYS", "FAKE.MERGE", "d", "-1", "a"),
		testutil.S("-ERR The command has no key arguments", "COMMAND", "GETKEYS", "FAKE.FIND", "p"),
		testutil.S("-ERR invalid numkeys", "FAKE.MERGE", "d", "9", "a"),
	})
	info := c.DoS("COMMAND", "INFO", "fake.merge")
	if !strings.Contains(info, "movablekeys") || !strings.Contains(info, "module") {
		t.Fatalf("COMMAND INFO fake.merge = %s", info)
	}
}

func TestModuleMovableKeysACL(t *testing.T) {
	c, addr := startFakeKeys(t)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "MSET", "ok:1", "x", "ok:2", "y", "no:1", "z"),
		testutil.S("+OK", "ACL", "SETUSER", "u", "on", ">pw", "~ok:*", "+@all"),
	})
	u := testutil.MustDial(t, addr)
	testutil.RunScript(t, u, []testutil.Step{testutil.S("+OK", "AUTH", "u", "pw")})
	denied := func(args ...string) {
		t.Helper()
		if got := u.DoS(args...); !strings.HasPrefix(got, "-NOPERM") {
			t.Errorf("%v = %s, want NOPERM", args, got)
		}
	}
	denied("FAKE.MERGE", "no:d", "1", "ok:1")
	denied("FAKE.MERGE", "ok:d", "2", "ok:1", "no:1")
	denied("FAKE.MGET", "ok:1", "no:1", "$")
	testutil.RunScript(t, u, []testutil.Step{
		testutil.S(":2", "FAKE.MERGE", "ok:d", "2", "ok:1", "ok:2"),
		// The path is not a key, so no pattern has to match it.
		testutil.S(`*["x", "y"]`, "FAKE.MGET", "ok:1", "ok:2", "no:path"),
		testutil.S(`*["ok:1", "ok:2", "ok:d"]`, "FAKE.FIND", "ok:"),
	})
	// A command that finds keys itself fails as a whole when one of them
	// is not readable, as TS.MGET does: no partial reply.
	denied("FAKE.FIND", "no:")
	denied("FAKE.FIND", "")
	testutil.RunScript(t, c, []testutil.Step{testutil.S(`*["no:1"]`, "FAKE.FIND", "no:")})
}

// Run with -race: every key the command touches must be locked, so writers
// of the same keys never race with it, alone or inside MULTI.
func TestModuleMovableKeysLocking(t *testing.T) {
	c, addr := startFakeKeys(t)
	var wg sync.WaitGroup
	for _, key := range []string{"s1", "s2", "s3", "d"} {
		w := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				w.DoS("SET", key, "v")
				w.DoS("APPEND", key, "w")
			}
		}()
	}
	for range 100 {
		if got := c.DoS("FAKE.MERGE", "d", "3", "s1", "s2", "s3"); got[0] != ':' {
			t.Fatalf("FAKE.MERGE: %s", got)
		}
		c.DoS("FAKE.MGET", "s1", "s2", "s3", "$")
		c.DoS("MULTI")
		c.DoS("FAKE.MERGE", "d", "3", "s1", "s2", "s3")
		c.DoS("EXEC")
		c.DoS("FAKE.FIND", "s")
	}
	wg.Wait()
}
