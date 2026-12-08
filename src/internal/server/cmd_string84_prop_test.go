// Propagation, transaction, scripting and keyspace-notification tests for the
// Redis 8.4 string additions (see cmd_string84_test.go for the replies).
package server_test

import (
	"net"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// string84Workload exercises every propagating form of the new commands.
var string84Workload = [][]string{
	{"SET", "a", "Hello"},
	{"SET", "a", "v1", "IFEQ", "Hello", "EX", "1000"},
	{"SET", "b", "x"},
	{"SET", "b", "y", "IFDEQ", helloDigest}, // fails, not propagated
	{"SET", "b", "z", "IFDNE", helloDigest, "GET"},
	{"SET", "c", "1", "IFNE", "q", "KEEPTTL"},
	{"MSETEX", "3", "m1", "1", "m2", "2", "m3", "3", "EX", "1000"},
	{"MSETEX", "2", "m1", "9", "n1", "9", "NX"}, // fails
	{"MSETEX", "1", "m2", "kept", "XX", "KEEPTTL"},
	{"MSETEX", "1", "px", "v", "PX", "500000"},
	{"MSETEX", "1", "exat", "v", "EXAT", farFuture},
	{"MSETEX", "2", "gone1", "v", "gone2", "v", "EXAT", "1"},
	{"SET", "del1", "d"},
	{"SET", "del2", "d"},
	{"DELEX", "del1", "IFEQ", "d"},
	{"DELEX", "del2", "IFEQ", "nope"}, // fails, not propagated
	{"SET", "del3", "d"},
	{"DELEX", "del3"},
}

// string84Keys are the keys string84Workload touches.
var string84Keys = []string{"a", "b", "c", "m1", "m2", "m3", "n1", "px", "exat", "gone1", "gone2", "del1", "del2", "del3"}

// string84State renders every touched key's value and absolute expiry.
func string84State(c *testutil.Client) string {
	var sb strings.Builder
	for _, k := range string84Keys {
		sb.WriteString(k + "=" + c.DoS("GET", k) + " " + c.DoS("PEXPIRETIME", k) + "\n")
	}
	return sb.String()
}

// wantString84State is the state string84Workload must leave on the master.
// Relative expiries are not listed; they are compared across nodes instead.
func checkString84Master(t *testing.T, c *testutil.Client) {
	t.Helper()
	for k, want := range map[string]string{
		"a": `"v1"`, "b": `"z"`, "c": `"1"`, "m1": `"1"`, "m2": `"kept"`, "m3": `"3"`,
		"n1": "(nil)", "px": `"v"`, "exat": `"v"`, "gone1": "(nil)", "gone2": "(nil)",
		"del1": "(nil)", "del2": `"d"`, "del3": "(nil)",
	} {
		if got := c.DoS("GET", k); got != want {
			t.Errorf("GET %s: got %s want %s", k, got, want)
		}
	}
	if got := c.DoS("PEXPIRETIME", "exat"); got != ":"+farFutureMS {
		t.Errorf("PEXPIRETIME exat: got %s", got)
	}
	if got := c.DoS("PEXPIRETIME", "m2"); got == ":-1" {
		t.Errorf("MSETEX KEEPTTL dropped the TTL of m2")
	}
	if got := c.DoS("PEXPIRETIME", "c"); got != ":-1" {
		t.Errorf("PEXPIRETIME c: got %s", got)
	}
}

func TestStrings84_PropagationReplica(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	_, raddr := testutil.StartServer(t, nil)
	r := testutil.MustDial(t, raddr)
	host, port, _ := net.SplitHostPort(maddr)
	if got := r.DoS("REPLICAOF", host, port); got != "+OK" {
		t.Fatalf("REPLICAOF: %s", got)
	}
	for _, cmd := range string84Workload {
		if _, err := m.Do(cmd...); err != nil {
			t.Fatalf("%v: %v", cmd, err)
		}
	}
	checkString84Master(t, m)
	want := string84State(m)
	waitFor(t, "replica converges", func() bool { return string84State(r) == want })
}

func TestStrings84_PropagationAOF(t *testing.T) {
	dir := t.TempDir()
	s, c := startAOFServer(t, dir)
	for _, cmd := range string84Workload {
		if _, err := c.Do(cmd...); err != nil {
			t.Fatalf("%v: %v", cmd, err)
		}
	}
	checkString84Master(t, c)
	want := string84State(c)
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, c = startAOFServer(t, dir)
	if got := string84State(c); got != want {
		t.Fatalf("state after AOF reload differs:\n got:\n%s want:\n%s", got, want)
	}
}

func TestStrings84_TxAndLua(t *testing.T) {
	run84(t, []testutil.Step{
		testutil.S("+OK", "MULTI"),
		testutil.S("+QUEUED", "SET", "k", "v"),
		testutil.S("+QUEUED", "SET", "k", "w", "IFEQ", "v"),
		testutil.S("+QUEUED", "DIGEST", "k"),
		testutil.S("+QUEUED", "MSETEX", "2", "a", "1", "b", "2", "EX", "100"),
		testutil.S("+QUEUED", "DELEX", "k", "IFEQ", "w"),
		testutil.S(`*[+OK, +OK, "`+hexDigest("w")+`", :1, :1]`, "EXEC"),
		testutil.S("(nil)", "GET", "k"),
		testutil.S(`*["1", "2"]`, "MGET", "a", "b"),
		testutil.S(":100", "TTL", "b"),
		// Lua: the commands are callable and lock the keys they touch.
		testutil.S("+OK", "SET", "s", "lua"),
		testutil.S(`"`+hexDigest("lua")+`"`, "EVAL", "return redis.call('DIGEST', KEYS[1])", "1", "s"),
		testutil.S(":0", "EVAL", "return redis.call('DELEX', KEYS[1], 'IFEQ', 'nope')", "1", "s"),
		testutil.S(`(nil)`, "EVAL", "return redis.call('SET', KEYS[1], 'x', 'IFEQ', 'nope')", "1", "s"),
		testutil.S("+OK", "EVAL", "return redis.call('SET', KEYS[1], 'x', 'IFEQ', 'lua')", "1", "s"),
		testutil.S(":1", "EVAL", "return redis.call('MSETEX', 2, KEYS[1], 'p', KEYS[2], 'q', 'PX', 100000)", "2", "s", "t"),
		testutil.S(`*["p", "q"]`, "MGET", "s", "t"),
		testutil.S(":1", "EVAL", "return redis.call('DELEX', KEYS[1], 'IFDEQ', ARGV[1])", "1", "s", hexDigest("p")),
		testutil.S(":0", "EXISTS", "s"),
		// COMMAND GETKEYS sees the numkeys key positions.
		testutil.S(`*["t", "u"]`, "COMMAND", "GETKEYS", "MSETEX", "2", "t", "1", "u", "2", "NX"),
	})
}

func TestStrings84_Notifications(t *testing.T) {
	_, mk := newSession(t)
	sub, w := mk(), mk()
	expectReply(t, w, "+OK", "CONFIG", "SET", "notify-keyspace-events", "KEA")
	expectReply(t, sub, `*["subscribe", "__keyevent@0__:set", :1]`, "SUBSCRIBE", "__keyevent@0__:set")
	expectReply(t, sub, `*["subscribe", "__keyevent@0__:expire", :2]`, "SUBSCRIBE", "__keyevent@0__:expire")
	expectReply(t, sub, `*["subscribe", "__keyevent@0__:del", :3]`, "SUBSCRIBE", "__keyevent@0__:del")
	expectReply(t, w, ":1", "MSETEX", "2", "a", "1", "b", "2", "EX", "100")
	push := func(want string) {
		t.Helper()
		if got := sessionPush(t, sub); got != want {
			t.Fatalf("got %s want %s", got, want)
		}
	}
	push(`*["message", "__keyevent@0__:expire", "a"]`)
	push(`*["message", "__keyevent@0__:set", "a"]`)
	push(`*["message", "__keyevent@0__:expire", "b"]`)
	push(`*["message", "__keyevent@0__:set", "b"]`)
	// An expiry in the past is stored like any other: expire and set are
	// emitted, and the key is gone on the next lookup.
	expectReply(t, w, ":1", "MSETEX", "1", "p", "v", "PXAT", "1")
	push(`*["message", "__keyevent@0__:expire", "p"]`)
	push(`*["message", "__keyevent@0__:set", "p"]`)
	expectReply(t, w, "(nil)", "GET", "p")
	// A failed NX writes and notifies nothing.
	expectReply(t, w, ":0", "MSETEX", "1", "a", "x", "NX")
	sessionNoPush(t, sub)
	// SET with a passing condition notifies "set"; a failing one does not.
	expectReply(t, w, "(nil)", "SET", "a", "x", "IFEQ", "nope")
	sessionNoPush(t, sub)
	expectReply(t, w, "+OK", "SET", "a", "x", "IFEQ", "1")
	push(`*["message", "__keyevent@0__:set", "a"]`)
	// DELEX notifies "del" only when it deletes.
	expectReply(t, w, ":0", "DELEX", "a", "IFEQ", "nope")
	sessionNoPush(t, sub)
	expectReply(t, w, ":1", "DELEX", "a", "IFEQ", "x")
	push(`*["message", "__keyevent@0__:del", "a"]`)
}
