// Integration tests for the Top-K commands (TOPK.*), and the tests the two
// sketch types share. Expected replies are RedisBloom 8.4's, from its source
// (src/rm_topk.c) and its test suite (tests/flow/test_topk.py).
package server_test

import (
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// errTopKIncr is RedisBloom's text for a bad increment, with the run of
// spaces its C line continuation leaves in it.
const errTopKIncr = "-TopK: increment must be an integer greater or equal to 0                            and smaller or equal to 100,000"

var topKScript = []testutil.Step{
	testutil.S("+OK", "TOPK.RESERVE", "topk", "3", "10", "3", "1"),
	testutil.S("*[(nil), (nil), (nil)]", "TOPK.INCRBY", "topk", "bar", "3", "baz", "6", "42", "2"),
	testutil.S(`*[(nil), "bar"]`, "TOPK.INCRBY", "topk", "42", "8", "xyzzy", "4"),
	testutil.S("*[:3, :6, :10, :4, :0]", "TOPK.COUNT", "topk", "bar", "baz", "42", "xyzzy", "4"),
	testutil.S("*[:0, :1, :1, :1]", "TOPK.QUERY", "topk", "bar", "baz", "42", "xyzzy"),
	testutil.S(`*["42", "baz", "xyzzy"]`, "TOPK.LIST", "topk"),
	testutil.S(`*["42", :10, "baz", :6, "xyzzy", :4]`, "TOPK.LIST", "topk", "WITHCOUNT"),
	// Any prefix of WITHCOUNT is accepted.
	testutil.S(`*["42", :10, "baz", :6, "xyzzy", :4]`, "TOPK.LIST", "topk", "with"),
	testutil.S("-WITHCOUNT keyword expected", "TOPK.LIST", "topk", "WITHCOUNTS"),
	testutil.S("-WITHCOUNT keyword expected", "TOPK.LIST", "nokey", "_topk_"),
	testutil.S(`*[+k, :3, +width, :10, +depth, :3, +decay, "1"]`, "TOPK.INFO", "topk"),

	// Default parameters (test_list_with_count).
	testutil.S("+OK", "TOPK.RESERVE", "d", "3"),
	// Among equal counts the heap's root goes first: foo, then baz, then 42.
	testutil.S(`*[(nil), (nil), (nil), "foo", "baz", (nil), "42"]`, "TOPK.ADD", "d", "foo", "bar", "baz", "42", "foo", "bar", "baz"),
	testutil.S(`*[(nil), (nil), "bar", (nil)]`, "TOPK.ADD", "d", "foo", "baz", "42", "foo"),
	testutil.S(`*[(nil), "42", (nil), (nil)]`, "TOPK.ADD", "d", "foo", "bar", "baz", "foo"),
	testutil.S(`*["foo", :6, "baz", :4, "bar", :3]`, "TOPK.LIST", "d", "WITHCOUNT"),
	testutil.S("+OK", "TOPK.RESERVE", "empty", "5"),
	testutil.S("*[]", "TOPK.LIST", "empty"),

	// Items are replied as C strings: cut at a NUL byte, still told apart.
	testutil.S("+OK", "TOPK.RESERVE", "nul", "2"),
	testutil.S("*[(nil)]", "TOPK.ADD", "nul", "a\x00b"),
	testutil.S(`*["a"]`, "TOPK.LIST", "nul"),
	testutil.S("*[:1, :0]", "TOPK.QUERY", "nul", "a\x00b", "a"),

	// Arity.
	testutil.S(arityErr("topk.reserve"), "TOPK.RESERVE", "x"),
	testutil.S(arityErr("topk.reserve"), "TOPK.RESERVE", "x", "3", "8"),
	testutil.S(arityErr("topk.reserve"), "TOPK.RESERVE", "x", "3", "8", "7"),
	testutil.S(arityErr("topk.reserve"), "TOPK.RESERVE", "x", "3", "8", "7", "0.9", "y"),
	testutil.S(arityErr("topk.add"), "TOPK.ADD", "topk"),
	testutil.S(arityErr("topk.incrby"), "TOPK.INCRBY", "topk", "a"),
	testutil.S(arityErr("topk.incrby"), "TOPK.INCRBY", "topk", "a", "1", "b"),
	testutil.S(arityErr("topk.query"), "TOPK.QUERY", "topk"),
	testutil.S(arityErr("topk.count"), "TOPK.COUNT", "topk"),
	testutil.S(arityErr("topk.list"), "TOPK.LIST"),
	testutil.S(arityErr("topk.list"), "TOPK.LIST", "topk", "WITHCOUNT", "x"),
	testutil.S(arityErr("topk.info"), "TOPK.INFO", "topk", "x"),

	// RESERVE errors.
	testutil.S("-TopK: key already exists", "TOPK.RESERVE", "topk", "bad"),
	testutil.S("-TopK: invalid k", "TOPK.RESERVE", "x", "bar"),
	testutil.S("-TopK: invalid k", "TOPK.RESERVE", "x", "0"),
	testutil.S("-TopK: invalid k", "TOPK.RESERVE", "x", "4294967296", "1", "1", "0.1"),
	testutil.S("-TopK: invalid width", "TOPK.RESERVE", "x", "20", "bar", "5", "0.9"),
	testutil.S("-TopK: invalid width", "TOPK.RESERVE", "x", "1", "4294967296", "1", "0.1"),
	testutil.S("-TopK: invalid depth", "TOPK.RESERVE", "x", "20", "50", "0.9", "0.9"),
	testutil.S("-TopK: invalid depth", "TOPK.RESERVE", "x", "1", "1", "4294967296", "0.1"),
	testutil.S("-TopK: invalid decay value. must be '<= 1' & '> 0'", "TOPK.RESERVE", "x", "20", "50", "5", "bar"),
	testutil.S("-TopK: invalid decay value. must be '<= 1' & '> 0'", "TOPK.RESERVE", "x", "20", "50", "5", "42"),
	testutil.S("-TopK: invalid decay value. must be '<= 1' & '> 0'", "TOPK.RESERVE", "x", "20", "50", "5", "0"),
	testutil.S("-ERR Insufficient memory to create topk data structure", "TOPK.RESERVE", "x", "3", "2000000000", "200000000", "1"),
	testutil.S("-ERR Insufficient memory to create topk data structure", "TOPK.RESERVE", "x", "4294967295"),
	testutil.S(":0", "EXISTS", "x"),

	// A bad increment stops the command; earlier items stay applied.
	testutil.S("+OK", "TOPK.RESERVE", "inc", "5"),
	testutil.S("*["+errTopKIncr+"]", "TOPK.INCRBY", "inc", "foo", "-5"),
	testutil.S("*["+errTopKIncr+"]", "TOPK.INCRBY", "inc", "foo", "100001"),
	testutil.S("*[(nil), "+errTopKIncr+", "+errTopKIncr+"]", "TOPK.INCRBY", "inc", "a", "100000", "b", "x", "c", "1"),
	testutil.S("*[:100000, :0, :0]", "TOPK.COUNT", "inc", "a", "b", "c"),

	// Missing keys and wrong types.
	testutil.S("-TopK: key does not exist", "TOPK.ADD", "nokey", "a"),
	testutil.S("-TopK: key does not exist", "TOPK.INCRBY", "nokey", "a", "1"),
	testutil.S("-TopK: key does not exist", "TOPK.QUERY", "nokey", "a"),
	testutil.S("-TopK: key does not exist", "TOPK.COUNT", "nokey", "a"),
	testutil.S("-TopK: key does not exist", "TOPK.LIST", "nokey"),
	testutil.S("-TopK: key does not exist", "TOPK.INFO", "nokey"),
	testutil.S("+OK", "SET", "str", "v"),
	testutil.S("-TopK: key already exists", "TOPK.RESERVE", "str", "3"),
	testutil.S(wrongType, "TOPK.ADD", "str", "a"),
	testutil.S(wrongType, "TOPK.INCRBY", "str", "a", "1"),
	testutil.S(wrongType, "TOPK.QUERY", "str", "a"),
	testutil.S(wrongType, "TOPK.COUNT", "str", "a"),
	testutil.S(wrongType, "TOPK.LIST", "str"),
	testutil.S(wrongType, "TOPK.INFO", "str"),
	testutil.S(wrongType, "GET", "topk"),
	testutil.S(wrongType, "CMS.QUERY", "topk", "a"),

	// Generic commands see the module type.
	testutil.S("+TopK-TYPE", "TYPE", "topk"),
	testutil.S(`"raw"`, "OBJECT", "ENCODING", "topk"),
	testutil.S(`*["0", *["topk"]]`, "SCAN", "0", "MATCH", "topk", "TYPE", "topk-type", "COUNT", "1000"),
	testutil.S(":1", "COPY", "topk", "tkcopy"),
	testutil.S("*[:0]", "TOPK.QUERY", "tkcopy", "new"),
	testutil.S(`*["xyzzy"]`, "TOPK.INCRBY", "tkcopy", "new", "100"),
	testutil.S("*[:0]", "TOPK.QUERY", "topk", "new"),
	testutil.S(":1", "DEL", "tkcopy"),
}

// TestTopK_Script runs every TOPK command, with its errors, in RESP2.
func TestTopK_Script(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	testutil.RunScript(t, testutil.MustDial(t, addr), topKScript)
}

// TestTopK_RESP3 checks the reply shapes of the TOPK commands in RESP3.
func TestTopK_RESP3(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("HELLO", "3")
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "TOPK.RESERVE", "t", "2"),
		testutil.S("*[(nil)]", "TOPK.ADD", "t", "a"),
		testutil.S("*[#t, #f]", "TOPK.QUERY", "t", "a", "b"),
		testutil.S("*[:1, :0]", "TOPK.COUNT", "t", "a", "b"),
		testutil.S(`*["a", :1]`, "TOPK.LIST", "t", "WITHCOUNT"),
	})
	got := c.DoS("TOPK.INFO", "t")
	if !strings.HasPrefix(got, "%") || !strings.Contains(got, ",0.9") {
		t.Fatalf("TOPK.INFO: %s", got)
	}
}

// TestSketches_CommandMetadata checks flags, key positions and ACL categories
// against RedisBloom 8.4's registration (rm_cms.c, rm_topk.c).
func TestSketches_CommandMetadata(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	const write, read = "*[+write, +denyoom, +module]", "*[+readonly, +module]"
	for _, w := range []struct {
		name       string
		arity      int
		flags, acl string
	}{
		{"cms.initbydim", 4, write, "*[+@write, +@fast, +@cms]"},
		{"cms.initbyprob", 4, write, "*[+@write, +@fast, +@cms]"},
		{"cms.incrby", -4, write, "*[+@write, +@cms]"},
		{"cms.query", -3, read, "*[+@read, +@cms]"},
		{"cms.merge", -4, "*[+write, +denyoom, +module, +movablekeys]", "*[+@write, +@cms]"},
		{"cms.info", 2, read, "*[+@read, +@fast, +@cms]"},
		{"topk.reserve", -3, write, "*[+@write, +@fast, +@topk]"},
		{"topk.add", -3, write, "*[+@write, +@topk]"},
		{"topk.incrby", -4, write, "*[+@write, +@topk]"},
		{"topk.query", -3, read, "*[+@read, +@topk]"},
		{"topk.count", -3, read, "*[+@read, +@topk]"},
		{"topk.list", -2, read, "*[+@read, +@topk]"},
		{"topk.info", 2, read, "*[+@read, +@fast, +@topk]"},
	} {
		v, err := c.Do("COMMAND", "INFO", w.name)
		if err != nil || len(v.Elems) != 1 || len(v.Elems[0].Elems) < 7 {
			t.Fatalf("COMMAND INFO %s: %v %v", w.name, v, err)
		}
		info := v.Elems[0].Elems
		if got := int(info[1].Int); got != w.arity {
			t.Errorf("%s arity %d, want %d", w.name, got, w.arity)
		}
		if got := testutil.Render(info[2], false); got != w.flags {
			t.Errorf("%s flags = %s, want %s", w.name, got, w.flags)
		}
		if info[3].Int != 1 || info[4].Int != 1 || info[5].Int != 1 {
			t.Errorf("%s keys %d %d %d, want 1 1 1", w.name, info[3].Int, info[4].Int, info[5].Int)
		}
		if got := testutil.Render(info[6], false); got != w.acl {
			t.Errorf("%s ACL categories = %s, want %s", w.name, got, w.acl)
		}
	}
	list := func(args ...string) string { return testutil.Render(must(c.Do(args...)), true) }
	wantCMS := `*["cms.incrby", "cms.info", "cms.initbydim", "cms.initbyprob", "cms.merge", "cms.query"]`
	wantTopK := `*["topk.add", "topk.count", "topk.incrby", "topk.info", "topk.list", "topk.query", "topk.reserve"]`
	for cat, want := range map[string]string{"cms": wantCMS, "topk": wantTopK} {
		if got := list("COMMAND", "LIST", "FILTERBY", "ACLCAT", cat); got != want {
			t.Errorf("FILTERBY ACLCAT %s: %s", cat, got)
		}
		if got := list("ACL", "CAT", cat); got != want {
			t.Errorf("ACL CAT %s: %s", cat, got)
		}
	}
	all := list("COMMAND", "LIST", "FILTERBY", "MODULE", "bf")
	for _, name := range []string{"cms.merge", "topk.reserve", "bf.add"} {
		if !strings.Contains(all, `"`+name+`"`) {
			t.Errorf("FILTERBY MODULE bf lacks %s: %s", name, all)
		}
	}
}

// TestSketches_CommandDocs checks COMMAND DOCS against RedisBloom's command
// info (src/cmd_info/cms_info.c, topk_info.c).
func TestSketches_CommandDocs(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	key := `*["name", "key", "type", "key", "display_text", "key", "key_spec_index", :0]`
	plain := func(name, typ string) string {
		return `*["name", "` + name + `", "type", "` + typ + `", "display_text", "` + name + `"]`
	}
	many := func(name string) string {
		return `*["name", "` + name + `", "type", "string", "display_text", "` + name + `", "flags", *[+multiple]]`
	}
	docs := func(cmd, summary, complexity, args string) testutil.Step {
		return testutil.S(`*["`+cmd+`", *["summary", "`+summary+`", "since", "2.0.0", "group", "module", "complexity", "`+complexity+`", "module", "bf", "arguments", *[`+args+`]]]`,
			"COMMAND", "DOCS", cmd)
	}
	testutil.RunScript(t, c, []testutil.Step{
		docs("cms.initbydim", "Initializes a Count-Min Sketch to dimensions specified by user", "O(1)",
			key+", "+plain("width", "integer")+", "+plain("depth", "integer")),
		docs("cms.query", "Returns the count for one or more items in a sketch", "O(n) where n is the number of items",
			key+", "+many("item")),
		docs("cms.incrby", "Increases the count of one or more items by increment", "O(n) where n is the number of items",
			key+`, *["name", "items", "type", "block", "flags", *[+multiple], "arguments", *[`+plain("item", "string")+", "+plain("increment", "integer")+`]]`),
		docs("cms.merge", "Merges several sketches into one sketch", "O(n) where n is the number of sketches",
			key+", "+plain("numKeys", "integer")+`, *["name", "source", "type", "key", "display_text", "source", "key_spec_index", :0, "flags", *[+multiple]], *["name", "weights", "type", "block", "flags", *[+optional], "arguments", *[*["name", "weights", "type", "pure-token", "display_text", "weights", "token", "WEIGHTS"], *["name", "weight", "type", "double", "display_text", "weight", "flags", *[+multiple]]]]`),
		docs("topk.reserve", "Initializes a Top-K sketch with specified parameters", "O(1)",
			key+", "+plain("topk", "integer")+`, *["name", "params", "type", "block", "flags", *[+optional], "arguments", *[`+plain("width", "integer")+", "+plain("depth", "integer")+", "+plain("decay", "double")+`]]`),
		docs("topk.list", "Return the full list of items in Top-K sketch.", "O(k*log(k)) where k is the value of top-k",
			key+`, *["name", "withcount", "type", "pure-token", "display_text", "withcount", "token", "WITHCOUNT", "flags", *[+optional]]`),
	})
	for _, name := range []string{"cms.initbyprob", "cms.info", "topk.add", "topk.incrby", "topk.query", "topk.count", "topk.info"} {
		if got := c.DoS("COMMAND", "DOCS", name); !strings.Contains(got, `"summary"`) || !strings.Contains(got, `"arguments"`) {
			t.Errorf("COMMAND DOCS %s: %s", name, got)
		}
	}
}

// TestSketches_MultiExecAndLua runs both families inside MULTI and scripts.
func TestSketches_MultiExecAndLua(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "MULTI"),
		testutil.S("+QUEUED", "CMS.INITBYDIM", "a", "100", "3"),
		testutil.S("+QUEUED", "CMS.INITBYDIM", "b", "100", "3"),
		testutil.S("+QUEUED", "CMS.INCRBY", "a", "x", "2"),
		testutil.S("+QUEUED", "CMS.MERGE", "b", "1", "a"),
		testutil.S("+QUEUED", "TOPK.RESERVE", "t", "2"),
		testutil.S("+QUEUED", "TOPK.ADD", "t", "x"),
		testutil.S(`*[+OK, +OK, *[:2], +OK, +OK, *[(nil)]]`, "EXEC"),
		testutil.S("*[:2]", "EVAL", "return redis.call('CMS.QUERY', KEYS[1], 'x')", "1", "b"),
		testutil.S("+OK", "EVAL", "return redis.call('CMS.MERGE', KEYS[1], 2, KEYS[2], KEYS[2])", "2", "b", "a"),
		testutil.S("*[:4]", "CMS.QUERY", "b", "x"),
		testutil.S("*[:1]", "EVAL", "return redis.call('TOPK.QUERY', KEYS[1], 'x')", "1", "t"),
	})
}

// TestSketches_ReplicationAndAOF writes on a master and reads the same state
// on a replica and after the replica reloads its AOF. The Top-K is small
// enough that nearly every add collides, so this also checks the random decay
// replays identically.
func TestSketches_ReplicationAndAOF(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	churn := func(from, to int) {
		for i := from; i < to; i++ {
			m.DoS("TOPK.INCRBY", "tk", "item"+strconv.Itoa(i*i%31), strconv.Itoa(1+i%4))
			m.DoS("TOPK.ADD", "tk", "item"+strconv.Itoa(i%7))
		}
	}
	m.DoS("TOPK.RESERVE", "tk", "4", "4", "2", "0.9")
	churn(0, 100)
	m.DoS("CMS.INITBYDIM", "pre", "50", "3")
	m.DoS("CMS.INCRBY", "pre", "a", "5")

	dir := t.TempDir()
	rs, r := startAOFServer(t, dir)
	host, port, _ := net.SplitHostPort(maddr)
	if got := r.DoS("REPLICAOF", host, port); got != "+OK" {
		t.Fatalf("REPLICAOF: %s", got)
	}
	waitDBSize(t, r, 2)
	churn(100, 250)
	m.DoS("CMS.INITBYPROB", "post", "0.01", "0.01")
	m.DoS("CMS.INCRBY", "post", "b", "3")
	m.DoS("CMS.INITBYDIM", "merged", "50", "3")
	m.DoS("CMS.MERGE", "merged", "2", "pre", "pre", "WEIGHTS", "2", "3")
	m.DoS("TOPK.INCRBY", "tk", "last", "bad")
	m.DoS("SET", "end", "1")
	waitDBSize(t, r, 5)

	state := func(c *testutil.Client) string {
		items := []string{"TOPK.COUNT", "tk"}
		for i := range 31 {
			items = append(items, "item"+strconv.Itoa(i))
		}
		return c.DoS("TOPK.LIST", "tk", "WITHCOUNT") + c.DoS(items...) +
			c.DoS("CMS.INFO", "pre") + c.DoS("CMS.QUERY", "post", "b") +
			c.DoS("CMS.QUERY", "merged", "a") + c.DoS("DUMP", "tk")
	}
	want := state(m)
	deadline := time.Now().Add(10 * time.Second)
	for state(r) != want {
		if time.Now().After(deadline) {
			t.Fatalf("replica: %q\nmaster: %q", state(r), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := rs.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	rs, r = startAOFServer(t, dir)
	if got := state(r); got != want {
		t.Errorf("after AOF reload: %q, want %q", got, want)
	}
	// An AOF rewrite stores the sketches in its preamble.
	if got := r.DoS("BGREWRITEAOF"); !strings.HasPrefix(got, "+") {
		t.Fatalf("BGREWRITEAOF: %s", got)
	}
	for deadline := time.Now().Add(10 * time.Second); strings.Contains(r.DoS("INFO", "persistence"), "aof_rewrite_in_progress:1"); {
		if time.Now().After(deadline) {
			t.Fatal("rewrite did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := rs.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, r = startAOFServer(t, dir)
	if got := state(r); got != want {
		t.Errorf("after AOF rewrite: %q, want %q", got, want)
	}
}

// TestSketches_NoKeyspaceEvents checks sketch writes notify nothing, as in
// RedisBloom.
func TestSketches_NoKeyspaceEvents(t *testing.T) {
	_, mk := newSession(t)
	sub, w := mk(), mk()
	expectReply(t, w, "+OK", "CONFIG", "SET", "notify-keyspace-events", "KEA")
	expectReply(t, sub, `*["psubscribe", "__key*__:*", :1]`, "PSUBSCRIBE", "__key*__:*")
	expectReply(t, w, "+OK", "CMS.INITBYDIM", "c", "10", "2")
	expectReply(t, w, "*[:1]", "CMS.INCRBY", "c", "a", "1")
	expectReply(t, w, "+OK", "CMS.MERGE", "c", "1", "c")
	expectReply(t, w, "+OK", "TOPK.RESERVE", "t", "2")
	expectReply(t, w, "*[(nil)]", "TOPK.ADD", "t", "a")
	sessionNoPush(t, sub)
}

// TestSketches_BGSaveCopyOnWrite writes while snapshots run.
func TestSketches_BGSaveCopyOnWrite(t *testing.T) {
	dir := t.TempDir()
	_, addr := testutil.StartServer(t, func(c *config.Config) { c.Dir = dir })
	c := testutil.MustDial(t, addr)
	c.DoS("CMS.INITBYDIM", "c", "10000", "5")
	c.DoS("TOPK.RESERVE", "t", "50", "1000", "5", "0.9")
	done := make(chan struct{})
	go func() {
		defer close(done)
		w := testutil.MustDial(t, addr)
		for i := range 300 {
			w.DoS("CMS.INCRBY", "c", "x", "1")
			w.DoS("TOPK.ADD", "t", "item"+strconv.Itoa(i%60))
		}
	}()
	for range 5 {
		c.DoS("BGSAVE")
		time.Sleep(5 * time.Millisecond)
	}
	<-done
	if got := c.DoS("CMS.QUERY", "c", "x"); got != "*[:300]" {
		t.Fatalf("CMS.QUERY: %s", got)
	}
}
