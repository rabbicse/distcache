// Tests that reusing a read command's argument memory (Command.transientArgs)
// never changes what outlives the command: queued, stored, logged or reported
// arguments.
package server_test

import (
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// pipelineLines sends cmds, split on spaces, in one write and returns their replies rendered.
func pipelineLines(t *testing.T, c *testutil.Client, cmds ...string) []string {
	t.Helper()
	var out []byte
	for _, cmd := range cmds {
		out = resp.AppendCommandStrings(out, strings.Fields(cmd)...)
	}
	if _, err := c.Conn.Write(out); err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(cmds))
	for i := range got {
		v, err := c.Read()
		if err != nil {
			t.Fatal(err)
		}
		got[i] = testutil.Render(v, false)
	}
	return got
}

func expectPipeline(t *testing.T, c *testutil.Client, cmds, want []string) {
	t.Helper()
	got := pipelineLines(t, c, cmds...)
	for i := range cmds {
		if got[i] != want[i] {
			t.Errorf("%s: got %s, want %s", cmds[i], got[i], want[i])
		}
	}
}

// Reads queued in a transaction keep their arguments while the commands
// behind them are read from the same buffer.
func TestRecycledArgs_QueuedReadsKeepTheirKeys(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	expectPipeline(t, c,
		[]string{"SET k1 one", "SET k2 two", "GET k1", "MULTI", "GET k1", "GET k2", "STRLEN k2", "EXISTS k1 k2", "EXEC"},
		[]string{"+OK", "+OK", `"one"`, "+OK", "+QUEUED", "+QUEUED", "+QUEUED", "+QUEUED", `*["one", "two", :3, :2]`})
}

// Values and keys stored by writes pipelined between reads stay intact.
func TestRecycledArgs_StoredValuesSurviveLaterReads(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	expectPipeline(t, c,
		[]string{"GET aaaaaaaa", "SET k1 val1", "GET bbbbbbbb", "RPUSH list elem", "GET cccccccc", "SADD set member",
			"GET dddddddd", "GET k1", "LRANGE list 0 -1", "SMEMBERS set"},
		[]string{"(nil)", "+OK", "(nil)", ":1", "(nil)", ":1", "(nil)", `"val1"`, `*["elem"]`, `*["member"]`})
}

// SLOWLOG records the arguments each read ran with.
func TestRecycledArgs_SlowlogKeepsArguments(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	expectPipeline(t, c,
		[]string{"CONFIG SET slowlog-log-slower-than 0", "SLOWLOG RESET", "GET first", "GET other", "CONFIG SET slowlog-log-slower-than -1"},
		[]string{"+OK", "+OK", "(nil)", "(nil)", "+OK"})
	v, err := c.Do("SLOWLOG", "GET", "-1")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, e := range v.Elems {
		if a := e.Elems[3].Elems; string(a[0].Str) == "GET" {
			keys = append(keys, string(a[1].Str))
		}
	}
	if got := strings.Join(keys, " "); got != "other first" { // newest first
		t.Errorf("slowlog GET keys: got %q, want %q", got, "other first")
	}
}

// MONITOR shows the arguments each read ran with.
func TestRecycledArgs_MonitorShowsArguments(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	next := startMonitor(t, addr)
	c := testutil.MustDial(t, addr)
	expectPipeline(t, c, []string{"GET first", "GET other", "TTL third", "PING"},
		[]string{"(nil)", "(nil)", ":-2", "+PONG"})
	want := []string{`"GET" "first"`, `"GET" "other"`, `"TTL" "third"`, `"PING"`}
	if got := next(); strings.Join(got, "; ") != strings.Join(want, "; ") {
		t.Errorf("monitor: got %q, want %q", got, want)
	}
}

// A client tracking its reads is told about the keys it read.
func TestRecycledArgs_TrackingRemembersKeys(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	if v, err := c.Do("HELLO", "3"); err != nil || v.Type == '-' {
		t.Fatalf("HELLO 3: %v %v", v, err)
	}
	expectPipeline(t, c, []string{"CLIENT TRACKING ON", "GET first", "GET other"},
		[]string{"+OK", "(nil)", "(nil)"})
	w := testutil.MustDial(t, addr)
	if got := w.DoS("SET", "first", "x"); got != "+OK" {
		t.Fatalf("SET: %s", got)
	}
	v, err := c.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := testutil.Render(v, false); !strings.Contains(got, "first") {
		t.Errorf("invalidation: got %s, want key first", got)
	}
}

// PING and ECHO with an argument hand their memory back too: their replies,
// and what the writes pipelined around them stored, stay intact.
func TestRecycledArgs_PingAndEchoReplies(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	expectPipeline(t, c,
		[]string{"ECHO aaaaaaaa", "SET k1 val1", "PING bbbbbbbb", "RPUSH list elem", "ECHO cc", "PING",
			"SADD set member", "PING dddddddddddd", "GET k1", "LRANGE list 0 -1", "SMEMBERS set", "ECHO e"},
		[]string{`"aaaaaaaa"`, "+OK", `"bbbbbbbb"`, ":1", `"cc"`, "+PONG",
			":1", `"dddddddddddd"`, `"val1"`, `*["elem"]`, `*["member"]`, `"e"`})
}
