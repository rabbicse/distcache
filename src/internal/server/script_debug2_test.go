// Debugger session tests, continued: locals and stack, eval/redis, maxlen,
// abort, YES-mode rollback and the error cases.
package server_test

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

func TestScriptDebugPrintOuterListTrace(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	script := "local function f(x)\n  local y = x * 2\n  return y\nend\nlocal t = {1, 2, 'x'}\nlocal s = 'a\\nb'\nreturn f(21)"
	ldbStart(t, c, "SYNC", script, "1", "key1", "arg1")
	ldbCmd(t, c, "break", "3")
	if err := c.Send("continue"); err != nil {
		t.Fatal(err)
	}
	ldbLogs(t, c)

	// Outer locals are reachable through the call stack.
	wantLogs(t, ldbCmd(t, c, "print", "t"), `<value> {1; 2; "x"}`)
	wantLogs(t, ldbCmd(t, c, "print", "s"), `<value> "a\nb"`)
	wantLogs(t, ldbCmd(t, c, "print", "KEYS"), `<value> {"key1"}`)
	wantLogs(t, ldbCmd(t, c, "print", "ARGV"), `<value> {"arg1"}`)
	wantLogs(t, ldbCmd(t, c, "print", "nosuch"), "No such variable.")

	wantLogs(t, ldbCmd(t, c, "trace"),
		"In f:", "->#3     return y",
		"From top level:", "   7   return f(21)")

	wantLogs(t, ldbCmd(t, c, "list"),
		"   1   local function f(x)", "   2     local y = x * 2", "->#3     return y",
		"   4   end", "   5   local t = {1, 2, 'x'}", `   6   local s = 'a\nb'`,
		"   7   return f(21)")
	wantLogs(t, ldbCmd(t, c, "list", "3", "1"),
		"   2     local y = x * 2", "->#3     return y", "   4   end")
	whole := ldbCmd(t, c, "whole")
	if len(whole) != 7 || whole[6] != "   7   return f(21)" {
		t.Fatalf("whole = %q", whole)
	}
	_, reply := ldbFinish(t, c)
	if reply != ":42" {
		t.Fatalf("reply = %s", reply)
	}
}

func TestScriptDebugEvalAndRedis(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "local a = 5\nreturn a", "0")

	wantLogs(t, ldbCmd(t, c, "eval", "1", "+", "2"), "<retval> 3")
	wantLogs(t, ldbCmd(t, c, "e", "{1,2,{x=1}}"), `<retval> {1; 2; {["x"]=1}}`)
	wantLogs(t, ldbCmd(t, c, "eval", "'it'", "..", "'s'"), `<retval> "its"`)
	// A statement instead of an expression.
	wantLogs(t, ldbCmd(t, c, "eval", "local z = 1"), "<retval> nil")
	// The script's own locals are not visible to eval: it has its own frame.
	got := ldbCmd(t, c, "eval", "a")
	if len(got) != 1 || !strings.Contains(got[0], "nonexistent global variable 'a'") {
		t.Fatalf("eval of the script's local = %q", got)
	}
	got = ldbCmd(t, c, "eval", "1 +")
	if len(got) != 1 || !strings.HasPrefix(got[0], "<error> ldb_eval:1:") {
		t.Fatalf("eval syntax error = %q", got)
	}
	got = ldbCmd(t, c, "eval", "error('boom')")
	if len(got) != 1 || !strings.HasSuffix(got[0], "boom") || !strings.HasPrefix(got[0], "<error> ") {
		t.Fatalf("eval runtime error = %q", got)
	}

	wantLogs(t, ldbCmd(t, c, "redis", "set", "x", "1"), "<redis> set x 1", `<reply> "+OK"`)
	wantLogs(t, ldbCmd(t, c, "r", "get", "x"), "<redis> get x", `<reply> "1"`)
	wantLogs(t, ldbCmd(t, c, "r", "get", "nokey"), "<redis> get nokey", "<reply> NULL")
	wantLogs(t, ldbCmd(t, c, "r", "rpush", "l", "a", "b"), "<redis> rpush l a b", "<reply> 2")
	wantLogs(t, ldbCmd(t, c, "r", "lrange", "l", "0", "-1"), "<redis> lrange l 0 -1", `<reply> ["a","b"]`)
	got = ldbCmd(t, c, "r", "bogus")
	if len(got) != 2 || got[0] != "<redis> bogus" || !strings.HasPrefix(got[1], "<error> ") {
		t.Fatalf("redis bogus = %q", got)
	}
	got = ldbCmd(t, c, "r", "incr", "l")
	if len(got) != 3 || !strings.HasPrefix(got[1], "<error> WRONGTYPE") || !strings.HasPrefix(got[2], `<reply> "-WRONGTYPE`) {
		t.Fatalf("redis incr on a list = %q", got)
	}
	// "redis" alone is not a command.
	wantLogs(t, ldbCmd(t, c, "redis"),
		"<error> Unknown Redis Lua debugger command or wrong number of arguments.")
	_, reply := ldbFinish(t, c)
	if reply != ":5" {
		t.Fatalf("reply = %s", reply)
	}
	d := testutil.MustDial(t, addr)
	if got := d.DoS("GET", "x"); got != `"1"` {
		t.Fatalf("GET x = %s", got)
	}
}

func TestScriptDebugMaxlen(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "return 1", "0")
	long := strings.Repeat("x", 300)
	// Default maxlen is 256: the dump is cut and the hint comes once.
	got := ldbCmd(t, c, "eval", "'"+long+"'")
	if len(got) != 2 || !strings.HasSuffix(got[0], " ...") || len(got[0]) != 260 ||
		got[1] != "<hint> The above reply was trimmed. Use 'maxlen 0' to disable trimming." {
		t.Fatalf("trimmed output = %q", got)
	}
	got = ldbCmd(t, c, "eval", "'"+long+"'")
	if len(got) != 1 || !strings.HasSuffix(got[0], " ...") {
		t.Fatalf("second trimmed output = %q", got)
	}
	wantLogs(t, ldbCmd(t, c, "maxlen"), "<value> replies are truncated at 256 bytes.")
	wantLogs(t, ldbCmd(t, c, "maxlen", "10"), "<value> replies are truncated at 60 bytes.")
	wantLogs(t, ldbCmd(t, c, "maxlen", "0"), "<value> replies are unlimited.")
	wantLogs(t, ldbCmd(t, c, "eval", "'"+long+"'"), `<retval> "`+long+`"`)
	ldbFinish(t, c)

	// "maxlen" tells Redis the user knows the command: no hint afterwards.
	c = testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "return 1", "0")
	ldbCmd(t, c, "maxlen", "70")
	got = ldbCmd(t, c, "eval", "'"+long+"'")
	if len(got) != 1 || len(got[0]) != 74 {
		t.Fatalf("output after maxlen = %q", got)
	}
	ldbFinish(t, c)
}

func TestScriptDebugHelpAndUnknown(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "return 1", "0")
	help := ldbCmd(t, c, "help")
	if len(help) != 30 || help[0] != "Redis Lua debugger help:" || help[1] != "[h]elp               Show this help." {
		t.Fatalf("help = %d lines, first %q", len(help), help[0])
	}
	wantLogs(t, ldbCmd(t, c, "frobnicate"),
		"<error> Unknown Redis Lua debugger command or wrong number of arguments.")
	// Upper case works too; stepping off the last line ends the session.
	wantLogs(t, ldbCmd(t, c, "S"), "<endsession>")
	if v, err := c.Read(); err != nil || testutil.Render(v, false) != ":1" {
		t.Fatalf("script reply = %v, %v", v, err)
	}
}

func TestScriptDebugAbort(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "redis.call('set', 'ab', '1')\nredis.call('set', 'ab', '2')", "0")
	wantLogs(t, ldbCmd(t, c, "step"), "<redis> set ab 1", `<reply> "+OK"`,
		"* Stopped at 2, stop reason = step over", "-> 2   redis.call('set', 'ab', '2')")
	if err := c.Send("abort"); err != nil {
		t.Fatal(err)
	}
	wantLogs(t, ldbLogs(t, c), "<endsession>")
	v, err := c.Read()
	if err != nil {
		t.Fatal(err)
	}
	got := testutil.Render(v, false)
	if !strings.HasPrefix(got, "-ERR script aborted for user request script: ") {
		t.Fatalf("abort reply = %s", got)
	}
	if _, err := c.Read(); err != io.EOF {
		t.Fatalf("after abort: %v, want EOF", err)
	}
	// SYNC: the first write stays.
	d := testutil.MustDial(t, addr)
	if got := d.DoS("GET", "ab"); got != `"1"` {
		t.Fatalf("GET ab = %s, want 1", got)
	}
}

func TestScriptDebugRedisBreakpointAndDebug(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "local v = 7\nredis.debug('v is', v, {1})\nredis.breakpoint()\nreturn v", "0")
	if err := c.Send("continue"); err != nil {
		t.Fatal(err)
	}
	// redis.breakpoint() stops at the next line, with the pending debug log.
	wantLogs(t, ldbLogs(t, c), `<debug> line 2: "v is", 7, {1}`,
		"* Stopped at 4, stop reason = redis.breakpoint() called", "-> 4   return v")
	_, reply := ldbFinish(t, c)
	if reply != ":7" {
		t.Fatalf("reply = %s", reply)
	}
	// Outside a session both are inert.
	d := testutil.MustDial(t, addr)
	if got := d.DoS("EVAL", "redis.debug('x'); return tostring(redis.breakpoint())", "0"); got != `"false"` {
		t.Fatalf("EVAL outside a session = %s", got)
	}
}

func TestScriptDebugLoops(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "local n = 0\nfor i = 1, 2 do\n  n = n + i\nend\nreturn n", "0")
	var stops []string
	for {
		out := ldbCmd(t, c, "step")
		last := out[len(out)-2]
		stops = append(stops, last)
		if strings.Contains(last, "Stopped at 5") {
			break
		}
		if len(stops) > 20 {
			t.Fatalf("too many stops: %q", stops)
		}
	}
	want := []string{"* Stopped at 2, stop reason = step over", "* Stopped at 3, stop reason = step over",
		"* Stopped at 2, stop reason = step over", "* Stopped at 3, stop reason = step over",
		"* Stopped at 2, stop reason = step over", "* Stopped at 5, stop reason = step over"}
	if joinLogs(stops) != joinLogs(want) {
		t.Fatalf("stops:\n%s\nwant:\n%s", joinLogs(stops), joinLogs(want))
	}
	ldbFinish(t, c)
}

func TestScriptDebugTimeout(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	if got := c.DoS("CONFIG", "SET", "busy-reply-threshold", "50"); got != "+OK" {
		t.Fatal(got)
	}
	ldbStart(t, c, "SYNC", "local i = 0\nwhile true do\n  i = i + 1\nend", "0")
	if err := c.Send("continue"); err != nil {
		t.Fatal(err)
	}
	got := ldbLogs(t, c)
	if len(got) < 2 || !strings.HasPrefix(got[0], "* Stopped at ") ||
		!strings.HasSuffix(got[0], "stop reason = timeout reached, infinite loop?") {
		t.Fatalf("timeout stop = %q", got)
	}
	if err := c.Send("abort"); err != nil {
		t.Fatal(err)
	}
	wantLogs(t, ldbLogs(t, c), "<endsession>")
}

func TestScriptDebugYesRollsBack(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	d := testutil.MustDial(t, addr)
	for _, cmd := range [][]string{{"SET", "keep", "1"}, {"RPUSH", "lst", "a", "b"},
		{"HSET", "h", "f", "v"}, {"SETEX", "ttl", "1000", "x"}} {
		if got := d.DoS(cmd...); got[0] == '-' {
			t.Fatalf("%v = %s", cmd, got)
		}
	}
	before := d.DoS("DEBUG", "DIGEST")
	_ = recordStream(t, addr)
	offsetBefore := infoInt(t, d, "replication", "master_repl_offset")

	c := testutil.MustDial(t, addr)
	script := "redis.call('set', 'keep', '2')\nredis.call('del', 'lst')\nredis.call('set', 'new', '1')\n" +
		"redis.call('hdel', 'h', 'f')\nredis.call('persist', 'ttl')\nreturn redis.call('dbsize')"
	ldbStart(t, c, "YES", script, "0")
	_, reply := ldbFinish(t, c)
	if reply != ":3" { // keep, new, ttl: the script saw its own changes
		t.Fatalf("script saw dbsize %s, want :3", reply)
	}
	if after := d.DoS("DEBUG", "DIGEST"); after != before {
		t.Fatalf("digest after a YES session = %s, before = %s", after, before)
	}
	if got := d.DoS("GET", "keep"); got != `"1"` {
		t.Fatalf("keep = %s", got)
	}
	if got := d.DoS("EXISTS", "new"); got != ":0" {
		t.Fatalf("new = %s", got)
	}
	if got := d.DoS("LLEN", "lst"); got != ":2" {
		t.Fatalf("lst = %s", got)
	}
	if got := d.DoS("TTL", "ttl"); got == ":-1" {
		t.Fatalf("ttl lost its expiry")
	}
	if got := infoInt(t, d, "replication", "master_repl_offset"); got != offsetBefore {
		t.Fatalf("a YES session was propagated: offset %d, was %d", got, offsetBefore)
	}
}

func TestScriptDebugSyncPropagates(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	d := testutil.MustDial(t, addr)
	_ = recordStream(t, addr)
	before := infoInt(t, d, "replication", "master_repl_offset")
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "return redis.call('set', 'p', '1')", "0")
	ldbFinish(t, c)
	if got := infoInt(t, d, "replication", "master_repl_offset"); got <= before {
		t.Fatalf("a SYNC session's write was not propagated: offset %d, was %d", got, before)
	}
}

func TestScriptDebugErrorsInSession(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)

	// A runtime error: the session ends first, then the error reply.
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "local x = nil\nreturn x.y", "0")
	ldbCmd(t, c, "step")
	wantLogs(t, ldbCmd(t, c, "continue"), "<endsession>")
	v, err := c.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := testutil.Render(v, false); !strings.HasPrefix(got, "-ERR user_script:2: attempt to index local 'x' (a nil value) script: ") {
		t.Fatalf("error reply = %s", got)
	}

	// A compile error is also bracketed by <endsession>.
	c = testutil.MustDial(t, addr)
	if got := c.DoS("SCRIPT", "DEBUG", "YES"); got != "+OK" {
		t.Fatal(got)
	}
	if err := c.Send("EVAL", "return +", "0"); err != nil {
		t.Fatal(err)
	}
	wantLogs(t, ldbLogs(t, c), "<endsession>")
	v, err = c.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := testutil.Render(v, false); !strings.HasPrefix(got, "-ERR Error compiling script") {
		t.Fatalf("compile error reply = %s", got)
	}

	// So is a bad numkeys.
	c = testutil.MustDial(t, addr)
	c.DoS("SCRIPT", "DEBUG", "YES")
	if err := c.Send("EVAL", "return 1", "5"); err != nil {
		t.Fatal(err)
	}
	wantLogs(t, ldbLogs(t, c), "<endsession>")
	v, _ = c.Read()
	if got := testutil.Render(v, false); got != "-ERR Number of keys can't be greater than number of args" {
		t.Fatalf("numkeys reply = %s", got)
	}
}

func TestScriptDebugProtocolError(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "return 1", "0")
	if _, err := c.Conn.Write([]byte("garbage\r\n")); err != nil {
		t.Fatal(err)
	}
	wantLogs(t, ldbLogs(t, c), "<endsession>")
	v, err := c.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := testutil.Render(v, false); !strings.HasPrefix(got, "-ERR protocol error script: ") {
		t.Fatalf("reply = %s", got)
	}
}

func TestScriptDebugClientGoneReleasesServer(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	ldbStart(t, c, "SYNC", "redis.call('set', 'gone', '1')\nreturn 1", "0")
	_ = c.Close()
	d := testutil.MustDial(t, addr)
	done := make(chan string, 1)
	go func() { done <- d.DoS("GET", "gone") }()
	select {
	case got := <-done:
		// The debugger switched itself off, so the script ran to its end.
		if got != `"1"` {
			t.Fatalf("GET gone = %s", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server stayed blocked after the debugging client left")
	}
}

func TestScriptDebugCommandErrors(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	steps := []testutil.Step{
		testutil.S("-ERR Use SCRIPT DEBUG YES/SYNC/NO", "SCRIPT", "DEBUG", "MAYBE"),
		testutil.S("-ERR wrong number of arguments for 'script|debug' command", "SCRIPT", "DEBUG"),
		testutil.S("-ERR wrong number of arguments for 'script|debug' command", "SCRIPT", "DEBUG", "YES", "X"),
		testutil.S("+OK", "SCRIPT", "DEBUG", "no"),
		testutil.S("+OK", "SCRIPT", "DEBUG", "Sync"),
		// Debug mode refuses EVALSHA, but a wrong-length sha is NOSCRIPT first.
		testutil.S("-ERR Please use EVAL instead of EVALSHA for debugging", "EVALSHA", sha1Return1, "0"),
		testutil.S(noScript, "EVALSHA", "abc", "0"),
		testutil.S("+OK", "SCRIPT", "DEBUG", "NO"),
		testutil.S(":1", "EVAL", "return 1", "0"),
	}
	testutil.RunScript(t, c, steps)
}

func TestScriptDebugPipelineRefused(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	// Both commands in one write: PING's reply is still pending when
	// SCRIPT DEBUG runs.
	raw := "*1\r\n$4\r\nPING\r\n*3\r\n$6\r\nSCRIPT\r\n$5\r\nDEBUG\r\n$3\r\nYES\r\n"
	if _, err := c.Conn.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"+PONG", "-ERR SCRIPT DEBUG must be called outside a pipeline"} {
		v, err := c.Read()
		if err != nil {
			t.Fatal(err)
		}
		if got := testutil.Render(v, false); got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
	// The refused command left debugging off.
	if got := c.DoS("EVAL", "return 1", "0"); got != ":1" {
		t.Fatalf("EVAL after a refused SCRIPT DEBUG = %s", got)
	}
}

func TestScriptDebugACLAndFlags(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	got := c.DoS("COMMAND", "INFO", "script")
	if !strings.Contains(got, `"script|debug"`) {
		t.Fatalf("COMMAND INFO script lacks the debug subcommand: %s", got)
	}
	if got := c.DoS("COMMAND", "LIST", "FILTERBY", "ACLCAT", "scripting"); !strings.Contains(got, "script|debug") {
		t.Fatalf("script|debug is not in @scripting: %s", got)
	}
	// A user without @scripting may not use SCRIPT DEBUG.
	if got := c.DoS("ACL", "SETUSER", "nodebug", "on", ">pw", "+@all", "-@scripting"); got != "+OK" {
		t.Fatal(got)
	}
	d := testutil.MustDial(t, addr)
	if got := d.DoS("AUTH", "nodebug", "pw"); got != "+OK" {
		t.Fatal(got)
	}
	if got := d.DoS("SCRIPT", "DEBUG", "YES"); !strings.HasPrefix(got, "-NOPERM") {
		t.Fatalf("SCRIPT DEBUG without @scripting = %s", got)
	}
}
