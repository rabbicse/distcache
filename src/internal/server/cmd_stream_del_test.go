// Integration tests for the Redis 8.2 stream additions: XDELEX, XACKDEL and
// the KEEPREF / DELREF / ACKED options of XADD and XTRIM. Expected replies
// follow Redis 8.4's t_stream.c (xdelexCommand, xackdelCommand, streamTrim
// and streamParseAddOrTrimArgsOrReply).

package server_test

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

const (
	errNumIDs      = "-ERR Number of IDs must be a positive integer"
	errNumIDsMatch = "-ERR The `numids` parameter must match the number of arguments"
	errNoTrimStrat = "-ERR syntax error, LIMIT cannot be used without specifying a trimming strategy"
)

// TestStreamCommands_XDelEx covers XDELEX: every strategy, the per-ID
// results, options after the IDs, and the errors.
func TestStreamCommands_XDelEx(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	testutil.RunScript(t, testutil.MustDial(t, addr), []testutil.Step{
		testutil.S(`"1-0"`, "XADD", "s", "1-0", "f", "1"),
		testutil.S(`"2-0"`, "XADD", "s", "2-0", "f", "2"),
		testutil.S(`"3-0"`, "XADD", "s", "3-0", "f", "3"),
		testutil.S(`"4-0"`, "XADD", "s", "4-0", "f", "4"),
		testutil.S(`"5-0"`, "XADD", "s", "5-0", "f", "5"),
		// Without groups nothing is referenced, so ACKED deletes.
		testutil.S("*[:1, :-1]", "XDELEX", "s", "ACKED", "IDS", "2", "5-0", "5-0"),
		testutil.S("+OK", "XGROUP", "CREATE", "s", "g", "0"),
		testutil.S(`*[*["s", *[*["1-0", *["f", "1"]], *["2-0", *["f", "2"]]]]]`, "XREADGROUP", "GROUP", "g", "c", "COUNT", "2", "STREAMS", "s", ">"),
		testutil.S("*[:-1]", "XDELEX", "s", "IDS", "1", "9-0"),
		// 1-0 is pending; 3-0 and the absent 9-0 lie past g's last-delivered
		// ID, so ACKED reports them referenced without looking them up.
		testutil.S("*[:2, :2, :2]", "XDELEX", "s", "ACKED", "IDS", "3", "1-0", "3-0", "9-0"),
		testutil.S(":4", "XLEN", "s"),
		// KEEPREF (the default) deletes and leaves the pending entry dangling.
		testutil.S("*[:1]", "xdelex", "s", "keepref", "ids", "1", "1-0"),
		testutil.S(`*[:2, "1-0", "2-0", *[*["c", "2"]]]`, "XPENDING", "s", "g"),
		// DELREF deletes and drops the pending entry; a repeat finds nothing.
		testutil.S("*[:1, :-1]", "XDELEX", "s", "DELREF", "IDS", "2", "2-0", "2-0"),
		testutil.S(`*[:1, "1-0", "1-0", *[*["c", "1"]]]`, "XPENDING", "s", "g"),
		// DELREF on an entry already gone still drops its references.
		testutil.S("*[:-1]", "XDELEX", "s", "DELREF", "IDS", "1", "1-0"),
		testutil.S("*[:0, (nil), (nil), (nil-array)]", "XPENDING", "s", "g"),
		testutil.S(`*[*["3-0", *["f", "3"]], *["4-0", *["f", "4"]]]`, "XRANGE", "s", "-", "+"),
		testutil.S(`*[*["s", *[*["3-0", *["f", "3"]], *["4-0", *["f", "4"]]]]]`, "XREADGROUP", "GROUP", "g", "c", "STREAMS", "s", ">"),
		testutil.S(":1", "XACK", "s", "g", "3-0"),
		// Options may follow the IDs, and the last IDS block counts.
		testutil.S("*[:2]", "XDELEX", "s", "IDS", "1", "3-0", "IDS", "1", "4-0", "ACKED"),
		testutil.S("*[:1]", "XDELEX", "s", "IDS", "1", "3-0", "ACKED"),
		testutil.S(":1", "XLEN", "s"),
		// Deletions raise max-deleted-entry-id; 5-0 is the largest so far.
		testutil.S(`"5-0"`, "EVAL", "local r = redis.call('XINFO', 'STREAM', KEYS[1]) for i = 1, #r, 2 do if r[i] == 'max-deleted-entry-id' then return r[i+1] end end", "1", "s"),
		// A missing key answers -1 for every ID without checking them.
		testutil.S("*[:-1, :-1]", "XDELEX", "missing", "IDS", "2", "1-0", "bad"),
		testutil.S(errNumIDs, "XDELEX", "s", "IDS", "0", "1-0"),
		testutil.S(errNumIDs, "XDELEX", "s", "IDS", "-1", "1-0"),
		testutil.S(errNumIDs, "XDELEX", "s", "IDS", "x", "1-0"),
		testutil.S(errNumIDsMatch, "XDELEX", "s", "IDS", "2", "1-0"),
		testutil.S(errSyntax, "XDELEX", "s", "IDS", "1", "1-0", "2-0"),
		testutil.S(errSyntax, "XDELEX", "s", "KEEPREF", "KEEPREF", "IDS", "1", "1-0"),
		testutil.S(errSyntax, "XDELEX", "s", "KEEPREF", "ACKED", "IDS", "1", "1-0"),
		testutil.S(errSyntax, "XDELEX", "s", "FOO", "IDS", "1", "1-0"),
		testutil.S(errSyntax, "XDELEX", "s", "KEEPREF", "1", "IDS"),
		testutil.S(errInvalidStreamID, "XDELEX", "s", "IDS", "2", "4-0", "bad"),
		testutil.S(errInvalidStreamID, "XDELEX", "s", "IDS", "1", "-"),
		testutil.S(errInvalidStreamID, "XDELEX", "s", "IDS", "1", "4-*"),
		testutil.S(":1", "XLEN", "s"), // the invalid ID aborted the whole command
		testutil.S(arityErr("xdelex"), "XDELEX", "s", "IDS", "1"),
		testutil.S("+OK", "SET", "str", "v"),
		testutil.S(wrongType, "XDELEX", "str", "IDS", "1", "1-0"),
		// The type is checked before the options.
		testutil.S(wrongType, "XDELEX", "str", "FOO", "IDS", "1"),
	})
}

// TestStreamCommands_XAckDel covers XACKDEL with two groups sharing a
// stream, every strategy, and the errors.
func TestStreamCommands_XAckDel(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	testutil.RunScript(t, testutil.MustDial(t, addr), []testutil.Step{
		testutil.S(`"1-0"`, "XADD", "a", "1-0", "f", "1"),
		testutil.S(`"2-0"`, "XADD", "a", "2-0", "f", "2"),
		testutil.S(`"3-0"`, "XADD", "a", "3-0", "f", "3"),
		testutil.S(`"4-0"`, "XADD", "a", "4-0", "f", "4"),
		testutil.S("+OK", "XGROUP", "CREATE", "a", "g1", "0"),
		testutil.S("+OK", "XGROUP", "CREATE", "a", "g2", "0"),
		testutil.S(`*[*["a", *[*["1-0", *["f", "1"]], *["2-0", *["f", "2"]], *["3-0", *["f", "3"]], *["4-0", *["f", "4"]]]]]`, "XREADGROUP", "GROUP", "g1", "c", "STREAMS", "a", ">"),
		testutil.S(`*[*["a", *[*["1-0", *["f", "1"]], *["2-0", *["f", "2"]]]]]`, "XREADGROUP", "GROUP", "g2", "c", "COUNT", "2", "STREAMS", "a", ">"),
		// 1-0 is still pending in g2 and 3-0 not yet delivered to g2, so
		// ACKED acknowledges both in g1 but keeps them; 9-0 is not pending.
		testutil.S("*[:2, :2, :-1]", "XACKDEL", "a", "g1", "ACKED", "IDS", "3", "1-0", "3-0", "9-0"),
		testutil.S(`*[:2, "2-0", "4-0", *[*["c", "2"]]]`, "XPENDING", "a", "g1"),
		testutil.S(":4", "XLEN", "a"),
		// KEEPREF deletes although g2 still has 2-0 pending.
		testutil.S("*[:1]", "XACKDEL", "a", "g1", "IDS", "1", "2-0"),
		testutil.S(`*[:2, "1-0", "2-0", *[*["c", "2"]]]`, "XPENDING", "a", "g2"),
		// Acknowledging an entry already gone from the stream answers 1.
		testutil.S("*[:1]", "XACKDEL", "a", "g2", "IDS", "1", "2-0"),
		testutil.S(`*[*["a", *[*["3-0", *["f", "3"]], *["4-0", *["f", "4"]]]]]`, "XREADGROUP", "GROUP", "g2", "c", "STREAMS", "a", ">"),
		// DELREF also drops 4-0 from g2's pending list.
		testutil.S("*[:1]", "XACKDEL", "a", "g1", "DELREF", "IDS", "1", "4-0"),
		testutil.S(`*[:2, "1-0", "3-0", *[*["c", "2"]]]`, "XPENDING", "a", "g2"),
		testutil.S("*[:0, (nil), (nil), (nil-array)]", "XPENDING", "a", "g1"),
		// Nobody references 1-0 and 3-0 once g2 acknowledges them.
		testutil.S("*[:1, :1]", "XACKDEL", "a", "g2", "ACKED", "IDS", "2", "1-0", "3-0"),
		testutil.S(":0", "XLEN", "a"),
		testutil.S(":1", "EXISTS", "a"),
		testutil.S(`"4-0"`, "EVAL", "local r = redis.call('XINFO', 'STREAM', KEYS[1]) for i = 1, #r, 2 do if r[i] == 'max-deleted-entry-id' then return r[i+1] end end", "1", "a"),
		// A missing key or group answers -1 for every ID without checking them.
		testutil.S("*[:-1, :-1]", "XACKDEL", "a", "nog", "IDS", "2", "1-0", "bad"),
		testutil.S("*[:-1]", "XACKDEL", "missing", "g", "IDS", "1", "1-0"),
		testutil.S(errInvalidStreamID, "XACKDEL", "a", "g1", "IDS", "1", "bad"),
		testutil.S(errNumIDs, "XACKDEL", "a", "g1", "IDS", "0", "1-0"),
		testutil.S(errNumIDsMatch, "XACKDEL", "a", "g1", "IDS", "2", "1-0"),
		testutil.S(errSyntax, "XACKDEL", "a", "g1", "DELREF", "DELREF", "IDS", "1", "1-0"),
		testutil.S(errSyntax, "XACKDEL", "a", "g1", "IDS", "1", "1-0", "FOO"),
		testutil.S(arityErr("xackdel"), "XACKDEL", "a", "g1", "IDS", "1"),
		testutil.S("+OK", "SET", "str", "v"),
		testutil.S(wrongType, "XACKDEL", "str", "g", "IDS", "1", "1-0"),
		testutil.S(wrongType, "XACKDEL", "str", "g", "FOO", "1", "1-0"),
	})
}

// TestStreamCommands_TrimStrategies covers KEEPREF, DELREF and ACKED on XTRIM
// and XADD, and the 8.2 option parser's errors.
func TestStreamCommands_TrimStrategies(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	testutil.RunScript(t, testutil.MustDial(t, addr), []testutil.Step{
		testutil.S(`"1-0"`, "XADD", "t", "1-0", "f", "1"),
		testutil.S(`"2-0"`, "XADD", "t", "2-0", "f", "2"),
		testutil.S(`"3-0"`, "XADD", "t", "3-0", "f", "3"),
		testutil.S(`"4-0"`, "XADD", "t", "4-0", "f", "4"),
		testutil.S(`"5-0"`, "XADD", "t", "5-0", "f", "5"),
		testutil.S("+OK", "XGROUP", "CREATE", "t", "g", "0"),
		testutil.S(`*[*["t", *[*["1-0", *["f", "1"]], *["2-0", *["f", "2"]]]]]`, "XREADGROUP", "GROUP", "g", "c", "COUNT", "2", "STREAMS", "t", ">"),
		testutil.S(":1", "XACK", "t", "g", "1-0"),
		// ACKED skips 2-0 (pending) and 3-0..5-0 (undelivered).
		testutil.S(":1", "XTRIM", "t", "MAXLEN", "0", "ACKED"),
		testutil.S(`*[*["2-0", *["f", "2"]], *["3-0", *["f", "3"]], *["4-0", *["f", "4"]], *["5-0", *["f", "5"]]]`, "XRANGE", "t", "-", "+"),
		// An approximate trim stops before a node, here the 4 entries left,
		// that would take it past its LIMIT.
		testutil.S(":0", "XTRIM", "t", "MAXLEN", "~", "0", "LIMIT", "3", "DELREF"),
		testutil.S(":0", "XTRIM", "t", "MINID", "~", "9-0", "ACKED"),
		// DELREF deletes 2-0 and drops it from the pending list.
		testutil.S(":2", "XTRIM", "t", "DELREF", "MINID", "4-0"),
		testutil.S("*[:0, (nil), (nil), (nil-array)]", "XPENDING", "t", "g"),
		testutil.S(`*[*["4-0", *["f", "4"]], *["5-0", *["f", "5"]]]`, "XRANGE", "t", "-", "+"),
		// Trimming never raises max-deleted-entry-id in Redis, whatever the
		// strategy (TestStreamCommands_TrimKeepsMaxDeletedID covers KEEPREF).
		testutil.S(`"0-0"`, "EVAL", "local r = redis.call('XINFO', 'STREAM', KEYS[1]) for i = 1, #r, 2 do if r[i] == 'max-deleted-entry-id' then return r[i+1] end end", "1", "t"),
		// The new entry is undelivered too, so ACKED keeps everything.
		testutil.S(`"6-0"`, "XADD", "t", "ACKED", "MAXLEN", "0", "6-0", "f", "6"),
		testutil.S(":3", "XLEN", "t"),
		testutil.S(`"7-0"`, "XADD", "t", "MAXLEN", "1", "KEEPREF", "7-0", "f", "7"),
		testutil.S(`*[*["7-0", *["f", "7"]]]`, "XRANGE", "t", "-", "+"),
		testutil.S(`"8-0"`, "XADD", "t", "KEEPREF", "8-0", "f", "8"),
		testutil.S(`"9-0"`, "XADD", "t", "DELREF", "NOMKSTREAM", "MINID", "=", "8-0", "9-0", "f", "9"),
		testutil.S(`*[*["8-0", *["f", "8"]], *["9-0", *["f", "9"]]]`, "XRANGE", "t", "-", "+"),
		testutil.S(":0", "XTRIM", "t", "LIMIT", "10", "MAXLEN", "~", "1"),
		// A repeated strategy is not an option, so XADD takes it for the ID.
		testutil.S(errInvalidStreamID, "XADD", "t", "KEEPREF", "KEEPREF", "10-0", "f", "x"),
		testutil.S(errInvalidStreamID, "XADD", "t", "ACKED", "DELREF", "10-0", "f", "x"),
		testutil.S(errSyntax, "XTRIM", "t", "MAXLEN", "1", "ACKED", "ACKED"),
		testutil.S(errSyntax, "XTRIM", "t", "MAXLEN", "1", "KEEPREF", "DELREF"),
		testutil.S(errSyntax, "XTRIM", "t", "KEEPREF", "MAXLEN"),
		testutil.S("-ERR syntax error, XTRIM must be called with a trimming strategy", "XTRIM", "t", "ACKED", "LIMIT", "0"),
		testutil.S(errNoTrimStrat, "XTRIM", "t", "LIMIT", "5", "ACKED"),
		testutil.S(errNoTrimStrat, "XADD", "t", "LIMIT", "5", "10-0", "f", "x"),
		testutil.S("-ERR syntax error, MAXLEN and MINID options at the same time are not compatible", "XTRIM", "t", "MAXLEN", "1", "MAXLEN", "2"),
		testutil.S("-ERR value is not an integer or out of range", "XTRIM", "t", "MAXLEN", "~"),
		testutil.S(errInvalidStreamID, "XTRIM", "t", "MINID", "~"),
		testutil.S(":2", "XLEN", "t"),
		testutil.S("+OK", "SET", "str", "v"),
		testutil.S(wrongType, "XTRIM", "str", "MAXLEN", "0", "ACKED"),
		testutil.S(errSyntax, "XTRIM", "str", "FOO", "1"),
	})
}

// TestStreamCommands_RefStrategiesInMultiLuaRESP3 runs the new commands in
// MULTI/EXEC, from Lua and over RESP3, where the replies are the same.
func TestStreamCommands_RefStrategiesInMultiLuaRESP3(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`"1-0"`, "XADD", "m", "1-0", "f", "1"),
		testutil.S(`"2-0"`, "XADD", "m", "2-0", "f", "2"),
		testutil.S(`"3-0"`, "XADD", "m", "3-0", "f", "3"),
		testutil.S("+OK", "XGROUP", "CREATE", "m", "g", "0"),
		testutil.S(`*[*["m", *[*["1-0", *["f", "1"]], *["2-0", *["f", "2"]], *["3-0", *["f", "3"]]]]]`, "XREADGROUP", "GROUP", "g", "c", "STREAMS", "m", ">"),
		testutil.S("+OK", "MULTI"),
		testutil.S("+QUEUED", "XACKDEL", "m", "g", "IDS", "1", "2-0"),
		testutil.S("+QUEUED", "XDELEX", "m", "ACKED", "IDS", "2", "1-0", "2-0"),
		testutil.S("+QUEUED", "XTRIM", "m", "MAXLEN", "0", "ACKED"),
		testutil.S("*[*[:1], *[:2, :-1], :0]", "EXEC"),
		testutil.S("*[*[:1, :-1], :1]", "EVAL", "return {redis.call('XACKDEL', KEYS[1], 'g', 'IDS', '2', '1-0', '9-0'), redis.call('XLEN', KEYS[1])}", "1", "m"),
		// 3-0 is still pending; DELREF deletes it anyway.
		testutil.S(":1", "EVAL", "return redis.call('XTRIM', KEYS[1], 'MAXLEN', '0', 'DELREF')", "1", "m"),
		testutil.S(":0", "XLEN", "m"),
	})
	if got := c.DoS("HELLO", "3"); strings.HasPrefix(got, "-") {
		t.Fatalf("HELLO 3: %s", got)
	}
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`"4-0"`, "XADD", "m", "4-0", "f", "4"),
		testutil.S("*[:1, :-1]", "XDELEX", "m", "IDS", "2", "4-0", "4-0"),
		testutil.S("*[:-1]", "XACKDEL", "m", "g", "IDS", "1", "4-0"),
	})
}

// TestStreamCommands_RefStrategiesNotify checks the keyspace events: XDELEX
// and XACKDEL fire "xdel" only when they delete something, an
// acknowledgement alone fires nothing, and a strategy trim fires "xtrim".
func TestStreamCommands_RefStrategiesNotify(t *testing.T) {
	_, mk := newSession(t)
	sub, w := mk(), mk()
	for _, cmd := range [][]string{
		{"XADD", "n", "1-0", "f", "1"}, {"XADD", "n", "2-0", "f", "2"}, {"XADD", "n", "3-0", "f", "3"},
		{"XGROUP", "CREATE", "n", "g", "0"}, {"XGROUP", "CREATE", "n", "g2", "0"},
		{"XREADGROUP", "GROUP", "g", "c", "STREAMS", "n", ">"},
	} {
		if got := sessionDo(t, w, cmd...); strings.HasPrefix(got, "-") {
			t.Fatalf("%v: %s", cmd, got)
		}
	}
	expectReply(t, w, "+OK", "CONFIG", "SET", "notify-keyspace-events", "Et")
	expectReply(t, sub, `*["psubscribe", "__keyevent@0__:*", :1]`, "PSUBSCRIBE", "__keyevent@0__:*")
	event := func(name string) string {
		return `*["pmessage", "__keyevent@0__:*", "__keyevent@0__:` + name + `", "n"]`
	}
	// g2 has read nothing, so ACKED acknowledges in g and deletes nothing.
	expectReply(t, w, "*[:2]", "XACKDEL", "n", "g", "ACKED", "IDS", "1", "1-0")
	sessionNoPush(t, sub)
	expectReply(t, w, "*[:-1]", "XACKDEL", "n", "g", "IDS", "1", "1-0")
	sessionNoPush(t, sub)
	expectReply(t, w, "*[:1]", "XACKDEL", "n", "g", "KEEPREF", "IDS", "1", "2-0")
	if got, want := sessionPush(t, sub), event("xdel"); got != want {
		t.Fatalf("XACKDEL: got %s want %s", got, want)
	}
	sessionNoPush(t, sub)
	expectReply(t, w, "*[:-1]", "XDELEX", "n", "IDS", "1", "9-0")
	sessionNoPush(t, sub)
	expectReply(t, w, "*[:1]", "XDELEX", "n", "IDS", "1", "3-0")
	if got, want := sessionPush(t, sub), event("xdel"); got != want {
		t.Fatalf("XDELEX: got %s want %s", got, want)
	}
	expectReply(t, w, ":0", "XTRIM", "n", "MAXLEN", "0", "ACKED")
	sessionNoPush(t, sub)
	expectReply(t, w, ":1", "XTRIM", "n", "MAXLEN", "0", "DELREF")
	if got, want := sessionPush(t, sub), event("xtrim"); got != want {
		t.Fatalf("XTRIM: got %s want %s", got, want)
	}
	sessionNoPush(t, sub)
	// XADD fires "xadd", then "xtrim" when its trim removed entries, on
	// every strategy path (xaddCommand).
	for _, tc := range []struct {
		cmd     []string
		trimmed bool
	}{
		{[]string{"XADD", "n", "10-0", "f", "v"}, false},
		{[]string{"XADD", "n", "MAXLEN", "0", "11-0", "f", "v"}, true},
		{[]string{"XADD", "n", "DELREF", "MAXLEN", "0", "12-0", "f", "v"}, true},
		// g2 has not read 13-0, so ACKED keeps it.
		{[]string{"XADD", "n", "ACKED", "MAXLEN", "0", "13-0", "f", "v"}, false},
		{[]string{"XADD", "n", "KEEPREF", "MINID", "14-0", "14-0", "f", "v"}, true},
		// An approximate trim of everything removes a short stream whole.
		{[]string{"XADD", "n", "MAXLEN", "~", "0", "15-0", "f", "v"}, true},
	} {
		id := tc.cmd[len(tc.cmd)-3]
		expectReply(t, w, `"`+id+`"`, tc.cmd...)
		if got, want := sessionPush(t, sub), event("xadd"); got != want {
			t.Fatalf("%v: got %s want %s", tc.cmd, got, want)
		}
		if tc.trimmed {
			if got, want := sessionPush(t, sub), event("xtrim"); got != want {
				t.Fatalf("%v: got %s want %s", tc.cmd, got, want)
			}
		}
		sessionNoPush(t, sub)
	}
}

// TestStreamCommands_TrimKeepsMaxDeletedID checks that no trim raises
// max-deleted-entry-id (Redis's streamTrim never sets it), so a KEEPREF and
// a DELREF trim of the same stream agree, and that a group's lag after a
// trim past it is the number of entries left, as Redis reports it.
func TestStreamCommands_TrimKeepsMaxDeletedID(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	const maxDeleted = "local r = redis.call('XINFO', 'STREAM', KEYS[1]) for i = 1, #r, 2 do if r[i] == 'max-deleted-entry-id' then return r[i+1] end end"
	const lag = "local g = redis.call('XINFO', 'GROUPS', KEYS[1])[1] for i = 1, #g, 2 do if g[i] == 'lag' then return g[i+1] end end"
	steps := []testutil.Step{}
	for _, k := range []string{"k", "d"} {
		steps = append(steps,
			testutil.S(`"1-0"`, "XADD", k, "1-0", "f", "1"),
			testutil.S(`"2-0"`, "XADD", k, "2-0", "f", "2"))
	}
	steps = append(steps,
		testutil.S(":2", "XTRIM", "k", "MAXLEN", "0"),
		testutil.S(":2", "XTRIM", "d", "MAXLEN", "0", "DELREF"),
		testutil.S(`"0-0"`, "EVAL", maxDeleted, "1", "k"),
		testutil.S(`"0-0"`, "EVAL", maxDeleted, "1", "d"),
		// XADD's own trim leaves it alone too.
		testutil.S(`"3-0"`, "XADD", "k", "MAXLEN", "0", "3-0", "f", "3"),
		testutil.S(`"0-0"`, "EVAL", maxDeleted, "1", "k"),
		// Lag: 5 added, 2 read, 3 trimmed away by KEEPREF. The group is now
		// behind the first entry, so its lag is the 2 entries left.
		testutil.S(`"1-0"`, "XADD", "l", "1-0", "f", "1"),
		testutil.S(`"2-0"`, "XADD", "l", "2-0", "f", "2"),
		testutil.S(`"3-0"`, "XADD", "l", "3-0", "f", "3"),
		testutil.S(`"4-0"`, "XADD", "l", "4-0", "f", "4"),
		testutil.S(`"5-0"`, "XADD", "l", "5-0", "f", "5"),
		testutil.S("+OK", "XGROUP", "CREATE", "l", "g", "0"),
		testutil.S(`*[*["l", *[*["1-0", *["f", "1"]], *["2-0", *["f", "2"]]]]]`, "XREADGROUP", "GROUP", "g", "c", "COUNT", "2", "STREAMS", "l", ">"),
		testutil.S(":3", "XTRIM", "l", "MAXLEN", "2"),
		testutil.S(":2", "EVAL", lag, "1", "l"),
		testutil.S(`"0-0"`, "EVAL", maxDeleted, "1", "l"),
	)
	testutil.RunScript(t, testutil.MustDial(t, addr), steps)
}

// streamRefWorkload runs the strategy commands whose propagation
// TestStreamCommands_RefStrategiesPropagation and
// TestStreamCommands_RefStrategiesAOFReload check.
var streamRefWorkload = []testutil.Step{
	testutil.S(`"1-0"`, "XADD", "p", "1-0", "f", "1"),
	testutil.S(`"2-0"`, "XADD", "p", "2-0", "f", "2"),
	testutil.S(`"3-0"`, "XADD", "p", "3-0", "f", "3"),
	testutil.S(`"4-0"`, "XADD", "p", "4-0", "f", "4"),
	testutil.S("+OK", "XGROUP", "CREATE", "p", "g", "0"),
	testutil.S("+OK", "XGROUP", "CREATE", "p", "idle", "$"),
	testutil.S(`*[*["p", *[*["1-0", *["f", "1"]], *["2-0", *["f", "2"]]]]]`, "XREADGROUP", "GROUP", "g", "c", "COUNT", "2", "STREAMS", "p", ">"),
	testutil.S(":0", "XTRIM", "p", "MAXLEN", "0", "ACKED"),
	testutil.S(":1", "XACK", "p", "g", "1-0"),
	// With ACKED, an approximate trim removes single entries.
	testutil.S(":1", "XTRIM", "p", "MAXLEN", "~", "0", "ACKED"),
	testutil.S(":0", "XTRIM", "p", "MAXLEN", "0", "ACKED"),
	testutil.S(`"5-0"`, "XADD", "p", "DELREF", "MINID", "3-0", "5-0", "f", "5"),
	testutil.S(`"6-0"`, "XADD", "p", "ACKED", "MAXLEN", "0", "6-0", "f", "6"),
	testutil.S("*[:-1]", "XDELEX", "p", "IDS", "1", "9-0"),
	testutil.S("*[:2]", "XDELEX", "p", "ACKED", "IDS", "1", "6-0"),
	testutil.S(`*[*["p", *[*["3-0", *["f", "3"]], *["4-0", *["f", "4"]], *["5-0", *["f", "5"]], *["6-0", *["f", "6"]]]]]`, "XREADGROUP", "GROUP", "g", "c", "STREAMS", "p", ">"),
	testutil.S("*[:1]", "XDELEX", "p", "DELREF", "IDS", "1", "3-0"),
	testutil.S("*[:-1]", "XACKDEL", "p", "g", "IDS", "1", "9-0"),
	// The "idle" group was created at 4-0, so it still references 5-0.
	testutil.S("*[:1, :2]", "XACKDEL", "p", "g", "ACKED", "IDS", "2", "4-0", "5-0"),
	testutil.S("*[:-1]", "XACKDEL", "p", "g", "IDS", "1", "4-0"),
	testutil.S(`*[:1, "6-0", "6-0", *[*["c", "1"]]]`, "XPENDING", "p", "g"),
	testutil.S(`*[*["5-0", *["f", "5"]], *["6-0", *["f", "6"]]]`, "XRANGE", "p", "-", "+"),
	// A KEEPREF trim (of 5-0) leaves max-deleted-entry-id at the 4-0
	// XACKDEL deleted.
	testutil.S(":1", "XTRIM", "p", "MAXLEN", "1"),
	testutil.S(`"4-0"`, "EVAL", "local r = redis.call('XINFO', 'STREAM', KEYS[1]) for i = 1, #r, 2 do if r[i] == 'max-deleted-entry-id' then return r[i+1] end end", "1", "p"),
}

// frameArgs decodes one recorded "*N" multibulk frame into its arguments
// joined by spaces.
func frameArgs(t *testing.T, f []byte) string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(string(f), "\r\n"), "\r\n")
	var args []string
	for i := 2; i < len(lines); i += 2 {
		args = append(args, lines[i])
	}
	if n, err := strconv.Atoi(strings.TrimPrefix(lines[0], "*")); err != nil || n != len(args) {
		t.Fatalf("frame %q: decoded %d args", f, len(args))
	}
	return strings.Join(args, " ")
}

// TestStreamCommands_RefStrategiesPropagation checks what reaches replicas
// and the AOF: DELREF/ACKED trims go out as the exact XTRIM with the
// strategy (and not at all when they removed nothing), XDELEX and XACKDEL go
// out as given when they changed something.
func TestStreamCommands_RefStrategiesPropagation(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	rec := recordStream(t, addr)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, streamRefWorkload)
	end := infoInt(t, c, "replication", "master_repl_offset")
	var got []string
	for _, f := range dropPings(splitFrames(t, rec.ReadTo(t, end))) {
		a := frameArgs(t, f)
		for _, p := range []string{"XADD ", "XTRIM ", "XDELEX ", "XACKDEL "} {
			if strings.HasPrefix(a, p) {
				got = append(got, a)
			}
		}
	}
	want := []string{
		"XADD p 1-0 f 1",
		"XADD p 2-0 f 2",
		"XADD p 3-0 f 3",
		"XADD p 4-0 f 4",
		"XTRIM p MAXLEN = 3 ACKED",
		"XADD p 5-0 f 5",
		"XTRIM p MINID = 3-0 DELREF",
		"XADD p 6-0 f 6",
		"XDELEX p DELREF IDS 1 3-0",
		"XACKDEL p g ACKED IDS 2 4-0 5-0",
		"XTRIM p MINID = 6-0",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("propagated:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestStreamCommands_RefStrategiesAOFReload replays the workload from the AOF
// and checks the stream, its groups and pending lists come back the same.
func TestStreamCommands_RefStrategiesAOFReload(t *testing.T) {
	dir := t.TempDir()
	clock := testutil.NewFakeClock(time.Unix(1_700_000_000, 0))
	start := func() *testutil.Client {
		s, addr := testutil.StartServerOpts(t, testutil.Options{
			Clock: clock.Now,
			Mutate: func(c *config.Config) {
				c.Dir = dir
				c.AppendOnly.Store(true)
				c.AppendFsync = "always"
			},
		})
		t.Cleanup(func() { _ = s.Shutdown(false) })
		return testutil.MustDial(t, addr)
	}
	c := start()
	testutil.RunScript(t, c, streamRefWorkload)
	before := c.DoS("XINFO", "STREAM", "p", "FULL")
	if strings.HasPrefix(before, "-") {
		t.Fatalf("XINFO: %s", before)
	}
	if got := c.DoS("SHUTDOWN", "NOSAVE"); got != "" && !strings.HasPrefix(got, "IOERR") && !strings.HasPrefix(got, "+") {
		t.Logf("SHUTDOWN: %s", got)
	}
	// The reload must replay the new commands, not a snapshot of their
	// result.
	var aof []byte
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(path)
			aof = append(aof, b...)
		}
		return nil
	})
	for _, w := range []string{"XACKDEL", "XDELEX", "DELREF", "ACKED"} {
		if !bytes.Contains(aof, []byte(w)) {
			t.Fatalf("the AOF in %s holds no %s", dir, w)
		}
	}
	c2 := start()
	if after := c2.DoS("XINFO", "STREAM", "p", "FULL"); after != before {
		t.Fatalf("after AOF reload:\n%s\nwant:\n%s", after, before)
	}
	// And through a snapshot: DEBUG RELOAD saves and loads one.
	if got := c2.DoS("DEBUG", "RELOAD"); got != "+OK" {
		t.Fatalf("DEBUG RELOAD: %s", got)
	}
	if after := c2.DoS("XINFO", "STREAM", "p", "FULL"); after != before {
		t.Fatalf("after snapshot reload:\n%s\nwant:\n%s", after, before)
	}
}
