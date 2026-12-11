// Integration tests for the Count-min sketch commands (CMS.*). Expected
// replies are RedisBloom 8.4's, from its source (src/rm_cms.c) and its test
// suite (tests/flow/test_cms.py).
package server_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// cmsInfo renders the RESP2 reply of CMS.INFO.
func cmsInfo(width, depth, count int) string {
	return "*[+width, :" + strconv.Itoa(width) + ", +depth, :" + strconv.Itoa(depth) + ", +count, :" + strconv.Itoa(count) + "]"
}

var cmsScript = []testutil.Step{
	testutil.S("+OK", "CMS.INITBYDIM", "cms1", "20", "5"),
	testutil.S("*[:5]", "CMS.INCRBY", "cms1", "a", "5"),
	testutil.S("*[:5]", "CMS.QUERY", "cms1", "a"),
	testutil.S(cmsInfo(20, 5, 5), "CMS.INFO", "cms1"),
	testutil.S("+OK", "CMS.INITBYPROB", "cms2", "0.001", "0.01"),
	testutil.S(cmsInfo(2000, 7, 0), "CMS.INFO", "cms2"),
	testutil.S("*[:5, :42]", "CMS.INCRBY", "cms2", "bar", "5", "baz", "42"),
	testutil.S("*[:0, :5, :42]", "CMS.QUERY", "cms2", "foo", "bar", "baz"),
	testutil.S("*[:5, :42]", "CMS.INCRBY", "cms2", "bar", "0", "baz", "0"),

	// Arity.
	testutil.S(arityErr("cms.initbydim"), "CMS.INITBYDIM", "x", "10"),
	testutil.S(arityErr("cms.initbydim"), "CMS.INITBYDIM", "x", "10", "5", "6"),
	testutil.S(arityErr("cms.initbyprob"), "CMS.INITBYPROB", "x", "0.1"),
	testutil.S(arityErr("cms.incrby"), "CMS.INCRBY", "cms1", "a"),
	testutil.S(arityErr("cms.incrby"), "CMS.INCRBY", "cms1", "a", "1", "b"),
	testutil.S(arityErr("cms.query"), "CMS.QUERY", "cms1"),
	testutil.S(arityErr("cms.merge"), "CMS.MERGE", "cms1", "1"),
	testutil.S(arityErr("cms.info"), "CMS.INFO"),
	testutil.S(arityErr("cms.info"), "CMS.INFO", "cms1", "x"),

	// Creation errors. An existing key is reported before bad arguments.
	testutil.S("-CMS: key already exists", "CMS.INITBYDIM", "cms1", "20", "5"),
	testutil.S("-CMS: key already exists", "CMS.INITBYPROB", "cms1", "bad", "bad"),
	testutil.S("-CMS: invalid width", "CMS.INITBYDIM", "x", "blah", "5"),
	testutil.S("-CMS: invalid width", "CMS.INITBYDIM", "x", "0", "5"),
	testutil.S("-CMS: invalid width", "CMS.INITBYDIM", "x", "0.1", "0.1"),
	testutil.S("-CMS: invalid depth", "CMS.INITBYDIM", "x", "5", "0"),
	testutil.S("-CMS: invalid depth", "CMS.INITBYDIM", "x", "5", "-1"),
	testutil.S("-CMS: invalid init arguments", "CMS.INITBYDIM", "x", "100000000000000", "100000000000000"),
	testutil.S("-CMS: Insufficient memory to create the key", "CMS.INITBYDIM", "x", "1000000000", "1000000000"),
	testutil.S("-CMS: Insufficient memory to create the key", "CMS.INITBYDIM", "x", "2294967296", "2294967296"),
	testutil.S("-CMS: Insufficient memory to create the key", "CMS.INITBYPROB", "x", "0.0000000000000001", "0.0000000000000001"),
	testutil.S("-CMS: invalid overestimation value", "CMS.INITBYPROB", "x", "0", "0.1"),
	testutil.S("-CMS: invalid overestimation value", "CMS.INITBYPROB", "x", "1", "0.1"),
	testutil.S("-CMS: invalid overestimation value", "CMS.INITBYPROB", "x", "blah", "0.1"),
	testutil.S("-CMS: invalid prob value", "CMS.INITBYPROB", "x", "0.1", "0"),
	testutil.S("-CMS: invalid prob value", "CMS.INITBYPROB", "x", "0.1", "10"),
	testutil.S("-CMS: invalid prob value", "CMS.INITBYPROB", "x", "0.1", "nan"),
	testutil.S("-CMS: invalid init arguments", "CMS.INITBYPROB", "x", "0.9", "0.9999999999999999"),
	testutil.S("-CMS: invalid init arguments", "CMS.INITBYPROB", "x", "0.0000000000000000001", "0.9"),
	testutil.S(":0", "EXISTS", "x"),

	// Missing keys and wrong types.
	testutil.S("-CMS: key does not exist", "CMS.INCRBY", "nokey", "a", "1"),
	testutil.S("-CMS: key does not exist", "CMS.QUERY", "nokey", "a"),
	testutil.S("-CMS: key does not exist", "CMS.INFO", "nokey"),
	testutil.S("-CMS: key does not exist", "CMS.MERGE", "nokey", "1", "cms1"),
	testutil.S("-CMS: key does not exist", "CMS.MERGE", "nokey", "bad", "cms1"),
	testutil.S("+OK", "SET", "str", "v"),
	testutil.S("-CMS: key already exists", "CMS.INITBYDIM", "str", "20", "5"),
	testutil.S(wrongType, "CMS.INCRBY", "str", "a", "1"),
	testutil.S(wrongType, "CMS.QUERY", "str", "a"),
	testutil.S(wrongType, "CMS.INFO", "str"),
	testutil.S(wrongType, "CMS.MERGE", "str", "1", "cms1"),
	testutil.S(wrongType, "CMS.MERGE", "cms1", "1", "str"),
	testutil.S(wrongType, "GET", "cms1"),
	testutil.S(wrongType, "BF.ADD", "cms1", "x"),
	testutil.S(wrongType, "TOPK.ADD", "cms1", "x"),

	// INCRBY parses every pair before it changes anything.
	testutil.S("-CMS: Cannot parse number", "CMS.INCRBY", "cms1", "a", "1", "b", "foo"),
	testutil.S("-CMS: Cannot parse number", "CMS.INCRBY", "cms1", "a", "1.5"),
	testutil.S("-CMS: Number cannot be negative", "CMS.INCRBY", "cms1", "a", "1", "b", "-1"),
	testutil.S(cmsInfo(20, 5, 5), "CMS.INFO", "cms1"),

	// Overflow (test_overflow).
	testutil.S("+OK", "CMS.INITBYDIM", "ov", "5", "2"),
	testutil.S("*[:2147483647, :10, :17, :5]", "CMS.INCRBY", "ov", "a", "2147483647", "b", "10", "c", "7", "d", "5"),
	testutil.S("*[:4294967294, :27, :34, :10]", "CMS.INCRBY", "ov", "a", "2147483647", "b", "10", "c", "7", "d", "5"),
	testutil.S("*[-CMS: INCRBY overflow, :44, :51, :15]", "CMS.INCRBY", "ov", "a", "2147483647", "b", "10", "c", "7", "d", "5"),
	testutil.S("*[:4294967295, :51, :51, :15]", "CMS.QUERY", "ov", "a", "b", "c", "d"),

	// MERGE.
	testutil.S("+OK", "CMS.INITBYDIM", "m1", "1000", "5"),
	testutil.S("+OK", "CMS.INITBYDIM", "m2", "1000", "5"),
	testutil.S("+OK", "CMS.INITBYDIM", "m3", "1000", "5"),
	testutil.S("*[:21, :1]", "CMS.INCRBY", "m1", "a", "21", "b", "1"),
	testutil.S("*[:21]", "CMS.INCRBY", "m2", "a", "21"),
	testutil.S("+OK", "CMS.MERGE", "m3", "2", "m1", "m2"),
	testutil.S("*[:42, :1]", "CMS.QUERY", "m3", "a", "b"),
	testutil.S(cmsInfo(1000, 5, 43), "CMS.INFO", "m3"),
	testutil.S("+OK", "CMS.MERGE", "m3", "2", "m1", "m2", "WEIGHTS", "3", "2"),
	testutil.S("*[:105, :3]", "CMS.QUERY", "m3", "a", "b"),
	testutil.S("+OK", "CMS.MERGE", "m3", "2", "m3", "m2", "weights", "1", "-1"),
	testutil.S("*[:84, :3]", "CMS.QUERY", "m3", "a", "b"),
	testutil.S("-CMS: MERGE overflow", "CMS.MERGE", "m3", "1", "m3", "WEIGHTS", "-1"),
	testutil.S("-CMS: MERGE overflow", "CMS.MERGE", "m3", "1", "m3", "WEIGHTS", "9223372036854775807"),
	testutil.S("*[:84, :3]", "CMS.QUERY", "m3", "a", "b"),
	testutil.S("-CMS: invalid numkeys", "CMS.MERGE", "m3", "x", "m1"),
	testutil.S("-CMS: Number of keys must be positive", "CMS.MERGE", "m3", "0", "m1"),
	testutil.S("-CMS: Number of keys must be positive", "CMS.MERGE", "m3", "-1", "m1", "m2"),
	testutil.S("-CMS: wrong number of keys", "CMS.MERGE", "m3", "2", "m1"),
	testutil.S("-CMS: wrong number of keys", "CMS.MERGE", "m3", "1", "m1", "m2"),
	testutil.S("-CMS: wrong number of keys", "CMS.MERGE", "m3", "9223372036854775807", "m1"),
	testutil.S("-CMS: wrong number of keys/weights", "CMS.MERGE", "m3", "2", "m1", "WEIGHTS", "1"),
	testutil.S("-CMS: wrong number of keys/weights", "CMS.MERGE", "m3", "2", "m1", "m2", "WEIGHTS", "1"),
	testutil.S("-CMS: wrong number of keys/weights", "CMS.MERGE", "m3", "1", "m1", "WEIGHTS", "1", "1"),
	testutil.S("-CMS: invalid weight value", "CMS.MERGE", "m3", "1", "m1", "WEIGHTS", "x"),
	testutil.S("-CMS: invalid weight value", "CMS.MERGE", "m3", "1", "m1", "WEIGHTS", "1.5"),
	testutil.S("-CMS: key does not exist", "CMS.MERGE", "m3", "2", "m1", "nokey"),
	testutil.S("-CMS: width/depth is not equal", "CMS.MERGE", "m3", "2", "m1", "cms1"),

	// Generic commands see the module type.
	testutil.S("+CMSk-TYPE", "TYPE", "cms1"),
	testutil.S(`"raw"`, "OBJECT", "ENCODING", "cms1"),
	testutil.S(`*["0", *["cms1"]]`, "SCAN", "0", "MATCH", "cms1", "TYPE", "cmsk-type", "COUNT", "1000"),
	testutil.S(":1", "COPY", "cms1", "cmscopy"),
	testutil.S("*[:6]", "CMS.INCRBY", "cmscopy", "a", "1"),
	testutil.S("*[:5]", "CMS.QUERY", "cms1", "a"),
	testutil.S(":1", "DEL", "cmscopy"),
}

// TestCMS_Script runs every CMS command, with its errors, in RESP2.
func TestCMS_Script(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	testutil.RunScript(t, testutil.MustDial(t, addr), cmsScript)
}

// TestCMS_RESP3 checks the reply shapes of the CMS commands in RESP3.
func TestCMS_RESP3(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("HELLO", "3")
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "CMS.INITBYDIM", "c", "20", "5"),
		testutil.S("*[:3]", "CMS.INCRBY", "c", "a", "3"),
		testutil.S("*[:3, :0]", "CMS.QUERY", "c", "a", "b"),
	})
	got := c.DoS("CMS.INFO", "c")
	if !strings.HasPrefix(got, "%") || !strings.Contains(got, "+width") || !strings.Contains(got, ":20") {
		t.Fatalf("CMS.INFO is not a map: %s", got)
	}
}

// TestCMS_MergeKeys checks every key of CMS.MERGE is declared (locked and
// checked against ACLs) and that only the destination counts as modified.
func TestCMS_MergeKeys(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`*["d", "a", "b"]`, "COMMAND", "GETKEYS", "CMS.MERGE", "d", "2", "a", "b", "WEIGHTS", "1", "2"),
		testutil.S(`*["d"]`, "COMMAND", "GETKEYS", "CMS.MERGE", "d", "7", "a"),
		testutil.S("+OK", "CMS.INITBYDIM", "d", "10", "2"),
		testutil.S("+OK", "CMS.INITBYDIM", "a", "10", "2"),
		testutil.S("+OK", "ACL", "SETUSER", "u", "on", ">p", "~d", "+@all"),
	})
	u := testutil.MustDial(t, addr)
	u.DoS("AUTH", "u", "p")
	if got := u.DoS("CMS.MERGE", "d", "1", "a"); !strings.HasPrefix(got, "-NOPERM") {
		t.Fatalf("merge from an unreadable source: %s", got)
	}
	// A watched source stays clean; a watched destination does not.
	for _, w := range []struct{ key, want string }{{"a", "*[+PONG]"}, {"d", "*-1"}} {
		testutil.RunScript(t, c, []testutil.Step{testutil.S("+OK", "WATCH", w.key)})
		other := testutil.MustDial(t, addr)
		other.DoS("CMS.MERGE", "d", "1", "a")
		c.DoS("MULTI")
		c.DoS("PING")
		got := c.DoS("EXEC")
		if w.key == "a" && got != w.want {
			t.Errorf("watching a source: %s", got)
		}
		if w.key == "d" && strings.Contains(got, "PONG") {
			t.Errorf("watching the destination: %s", got)
		}
	}
}

// TestSketches_DumpRestoreReload round-trips both sketch types through
// DUMP/RESTORE and a snapshot reload.
func TestSketches_DumpRestoreReload(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("CMS.INITBYDIM", "cms", "100", "4")
	c.DoS("CMS.INCRBY", "cms", "a", "7", "b", "9")
	c.DoS("TOPK.RESERVE", "tk", "3", "8", "3", "0.9")
	for i := range 200 {
		c.DoS("TOPK.INCRBY", "tk", "i"+strconv.Itoa(i%17), strconv.Itoa(i%5))
	}
	state := func(cms, tk string) string {
		return c.DoS("CMS.INFO", cms) + c.DoS("CMS.QUERY", cms, "a", "b") +
			c.DoS("TOPK.INFO", tk) + c.DoS("TOPK.LIST", tk, "WITHCOUNT")
	}
	want := state("cms", "tk")
	for _, k := range []string{"cms", "tk"} {
		v, err := c.Do("DUMP", k)
		if err != nil || v.Type != '$' || v.Null {
			t.Fatalf("DUMP %s: %v %v", k, v, err)
		}
		if got := c.DoS("RESTORE", k+"2", "0", string(v.Str)); got != "+OK" {
			t.Fatalf("RESTORE %s: %s", k, got)
		}
		bad := append([]byte(nil), v.Str...)
		bad[3] ^= 0xff
		if got := c.DoS("RESTORE", "bad", "0", string(bad)); !strings.HasPrefix(got, "-ERR") {
			t.Fatalf("corrupt RESTORE %s: %s", k, got)
		}
		if got := c.DoS("MEMORY", "USAGE", k); !strings.HasPrefix(got, ":") || got == ":0" {
			t.Fatalf("MEMORY USAGE %s: %s", k, got)
		}
	}
	if got := state("cms2", "tk2"); got != want {
		t.Fatalf("restored: %s, want %s", got, want)
	}
	digest := c.DoS("DEBUG", "DIGEST")
	if got := c.DoS("DEBUG", "RELOAD"); got != "+OK" {
		t.Fatalf("DEBUG RELOAD: %s", got)
	}
	if got := state("cms", "tk"); got != want {
		t.Fatalf("after reload: %s, want %s", got, want)
	}
	if got := c.DoS("DEBUG", "DIGEST"); got != digest {
		t.Fatalf("digest changed across reload: %s vs %s", got, digest)
	}
}
