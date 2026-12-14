// Integration tests for the cuckoo filter commands (CF.*). Expected replies
// are RedisBloom 8.4's, taken from its source (src/rebloom.c, src/cuckoo.c,
// src/config.c) and its test suite (tests/flow/test_cuckoo.py).
package server_test

import (
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/ds/cuckoo"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// cfInfo is the CF.INFO reply body for the given figures.
func cfInfo(size, buckets, filters, items, deletes, bucketSize, expansion, iterations int) string {
	f := func(label string, v int) string { return "+" + label + ", :" + strconv.Itoa(v) }
	return "[" + strings.Join([]string{
		f("Size", size), f("Number of buckets", buckets), f("Number of filters", filters),
		f("Number of items inserted", items), f("Number of items deleted", deletes),
		f("Bucket size", bucketSize), f("Expansion rate", expansion), f("Max iterations", iterations),
	}, ", ") + "]"
}

const (
	cfNotFound     = "-ERR not found"
	cfCapacityBS   = "-Capacity must be in the range [2 * BUCKETSIZE, 1073741824]"
	cfCapacityConf = "-Capacity must be in the range [cf-bucket-size * 2, 1073741824]"
	cfBadChunk     = "-Couldn't load chunk!"
)

var cfScript = []testutil.Step{
	testutil.S("+OK", "CF.RESERVE", "a", "1000"),
	testutil.S("*"+cfInfo(1080, 512, 1, 0, 0, 2, 1, 20), "CF.INFO", "a"),
	testutil.S("-ERR item exists", "CF.RESERVE", "a", "1000"),
	testutil.S(`*[:0, (nil)]`, "CF.SCANDUMP", "a", "0"),

	// CF.ADD creates a default filter; duplicates are stored again.
	testutil.S(":0", "CF.EXISTS", "cf", "k1"),
	testutil.S(":1", "CF.ADD", "cf", "k1"),
	testutil.S(":1", "CF.ADD", "cf", "k1"),
	testutil.S(`"bktsize:2 buckets:512 items:2 deletes:0 filters:1 max_iterations:20 expansion:1"`, "CF.DEBUG", "cf"),
	testutil.S(":1", "CF.EXISTS", "cf", "k1"),
	testutil.S(":2", "CF.COUNT", "cf", "k1"),
	testutil.S(":1", "CF.DEL", "cf", "k1"),
	testutil.S(":1", "CF.COUNT", "cf", "k1"),
	testutil.S(":1", "CF.DEL", "cf", "k1"),
	testutil.S(":0", "CF.COUNT", "cf", "k1"),
	testutil.S(":0", "CF.DEL", "cf", "k1"),
	testutil.S("-Not found", "CF.DEL", "missing", "k1"),

	// NX variants.
	testutil.S(":1", "CF.ADDNX", "nx", "k1"),
	testutil.S(":0", "CF.ADDNX", "nx", "k1"),
	testutil.S(":1", "CF.COUNT", "nx", "k1"),
	testutil.S("*[:1]", "CF.INSERT", "f2", "ITEMS", "foo"),
	testutil.S("*[:0]", "CF.INSERTNX", "f2", "items", "foo"),
	testutil.S("*[:0, :1, :1]", "CF.INSERTNX", "f2", "ITEMS", "foo", "bar", "baz"),
	testutil.S("*[:1, :1, :1]", "CF.MEXISTS", "f2", "foo", "bar", "baz"),
	testutil.S("*[:1]", "CF.INSERT", "f3", "CAPACITY", "10000", "ITEMS", "foo"),
	testutil.S(`"bktsize:2 buckets:8192 items:1 deletes:0 filters:1 max_iterations:20 expansion:1"`, "CF.DEBUG", "f3"),

	// A missing key answers 0 to the lookups.
	testutil.S(":0", "CF.EXISTS", "missing", "x"),
	testutil.S("*[:0, :0]", "CF.MEXISTS", "missing", "x", "y"),
	testutil.S(":0", "CF.COUNT", "missing", "x"),
	testutil.S(cfNotFound, "CF.INFO", "missing"),
	testutil.S(cfNotFound, "CF.DEBUG", "missing"),
	testutil.S(cfNotFound, "CF.SCANDUMP", "missing", "0"),
	testutil.S("-Cuckoo filter was not found", "CF.COMPACT", "missing"),
	testutil.S(":0", "EXISTS", "missing"),

	// CF.INSERT options.
	testutil.S(cfNotFound, "CF.INSERT", "missing", "NOCREATE", "ITEMS", "foo"),
	testutil.S(cfNotFound, "CF.INSERTNX", "missing", "nocreate", "ITEMS", "foo"),
	testutil.S("*[:1]", "CF.INSERT", "f3", "NOCREATE", "ITEMS", "q"),
	testutil.S(arityErr("cf.insert"), "CF.INSERT", "f3"),
	testutil.S(arityErr("cf.insert"), "CF.INSERT", "f3", "element"),
	testutil.S("-Unknown argument received", "CF.INSERT", "f3", "element", "x"),
	testutil.S(arityErr("cf.insert"), "CF.INSERT", "f3", "NOCREATE", "CAPACITY"),
	testutil.S(arityErr("cf.insertnx"), "CF.INSERTNX", "f3", "NOCREATE", "ITEMS"),
	testutil.S("-Bad capacity", "CF.INSERT", "f3", "NOCREATE", "CAPACITY", "str"),
	testutil.S("-Unknown argument received", "CF.INSERT", "f3", "NOCREATE", "DONTEXIST"),
	testutil.S("-Unknown argument received", "CF.INSERT", "f3", "", "ITEMS", "x"),
	testutil.S(cfCapacityConf, "CF.INSERT", "f3", "CAPACITY", "-1", "ITEMS", "k0"),
	testutil.S(cfCapacityConf, "CF.INSERT", "f3", "CAPACITY", "3", "ITEMS", "k0"),
	testutil.S(cfCapacityConf, "CF.INSERTNX", "f3", "CAPACITY", "1073741825", "ITEMS", "k0"),

	// CF.RESERVE validation, in RedisBloom's check order.
	testutil.S(arityErr("cf.reserve"), "CF.RESERVE", "x"),
	testutil.S(arityErr("cf.reserve"), "CF.RESERVE", "x", "10", "BUCKETSIZE"),
	testutil.S("-Bad capacity", "CF.RESERVE", "x", "str"),
	testutil.S("-Couldn't parse MAXITERATIONS", "CF.RESERVE", "x", "10", "MAXITERATIONS", "string"),
	testutil.S("-MAXITERATIONS: value must be in the range [1, 65535]", "CF.RESERVE", "x", "10", "MAXITERATIONS", "0"),
	testutil.S("-MAXITERATIONS: value must be in the range [1, 65535]", "CF.RESERVE", "x", "100", "MAXITERATIONS", "165536"),
	testutil.S("-Couldn't parse BUCKETSIZE", "CF.RESERVE", "x", "10", "BUCKETSIZE", "string"),
	testutil.S("-BUCKETSIZE: value must be in the range [1, 255]", "CF.RESERVE", "x", "10", "BUCKETSIZE", "0"),
	testutil.S("-BUCKETSIZE: value must be in the range [1, 255]", "CF.RESERVE", "x", "100", "BUCKETSIZE", "33554432"),
	testutil.S("-Couldn't parse EXPANSION", "CF.RESERVE", "x", "10", "EXPANSION", "string"),
	testutil.S("-EXPANSION: value must be in the range [0, 32768]", "CF.RESERVE", "x", "10", "EXPANSION", "-1"),
	testutil.S("-EXPANSION: value must be in the range [0, 32768]", "CF.RESERVE", "x", "10", "EXPANSION", "327695"),
	testutil.S(cfCapacityBS, "CF.RESERVE", "x", "1"),
	testutil.S(cfCapacityBS, "CF.RESERVE", "x", "10", "BUCKETSIZE", "6"),
	testutil.S(cfCapacityBS, "CF.RESERVE", "x", "1073741825"),
	// A keyword in the last position has no value.
	testutil.S("-Couldn't parse MAXITERATIONS", "CF.RESERVE", "x", "10", "BUCKETSIZE", "MAXITERATIONS"),
	testutil.S(":0", "EXISTS", "x"),
	testutil.S("+OK", "CF.RESERVE", "mi", "10", "maxiterations", "10"),
	testutil.S(`"bktsize:2 buckets:8 items:0 deletes:0 filters:1 max_iterations:10 expansion:1"`, "CF.DEBUG", "mi"),
	testutil.S("+OK", "CF.RESERVE", "round", "100", "BUCKETSIZE", "4", "EXPANSION", "3"),
	testutil.S(`"bktsize:4 buckets:32 items:0 deletes:0 filters:1 max_iterations:20 expansion:4"`, "CF.DEBUG", "round"),

	// A non-scaling filter fills up (test_expansion_0).
	testutil.S("+OK", "CF.RESERVE", "ns", "4", "EXPANSION", "0"),
	testutil.S(":1", "CF.ADD", "ns", "1"),
	testutil.S(":1", "CF.ADD", "ns", "2"),
	testutil.S(":1", "CF.ADD", "ns", "3"),
	testutil.S(":1", "CF.ADD", "ns", "4"),
	testutil.S("*[:-1, :-1]", "CF.INSERT", "ns", "ITEMS", "5", "6"),
	testutil.S("-Filter is full", "CF.ADD", "ns", "5"),
	testutil.S("-Filter is full", "CF.ADDNX", "ns", "5"),
	testutil.S("*[:0, :-1]", "CF.INSERTNX", "ns", "ITEMS", "1", "5"),

	// Arity.
	testutil.S(arityErr("cf.add"), "CF.ADD", "cf"),
	testutil.S(arityErr("cf.add"), "CF.ADD", "cf", "a", "b"),
	testutil.S(arityErr("cf.addnx"), "CF.ADDNX", "cf"),
	testutil.S(arityErr("cf.exists"), "CF.EXISTS", "cf"),
	testutil.S(arityErr("cf.mexists"), "CF.MEXISTS", "cf"),
	testutil.S(arityErr("cf.count"), "CF.COUNT", "cf", "a", "b"),
	testutil.S(arityErr("cf.del"), "CF.DEL", "cf"),
	testutil.S(arityErr("cf.info"), "CF.INFO"),
	testutil.S(arityErr("cf.compact"), "CF.COMPACT"),
	testutil.S(arityErr("cf.compact"), "CF.COMPACT", "cf", "b"),
	testutil.S(arityErr("cf.debug"), "CF.DEBUG"),
	testutil.S(arityErr("cf.debug"), "CF.DEBUG", "cf", "b"),
	testutil.S(arityErr("cf.scandump"), "CF.SCANDUMP", "cf"),
	testutil.S(arityErr("cf.loadchunk"), "CF.LOADCHUNK", "cf", "1"),
	testutil.S("+OK", "CF.COMPACT", "cf"),

	// SCANDUMP / LOADCHUNK argument errors.
	testutil.S("-Invalid position", "CF.SCANDUMP", "cf", "str"),
	testutil.S("-Invalid position", "CF.SCANDUMP", "cf", "-1"),
	testutil.S("-Invalid position", "CF.LOADCHUNK", "cf", "str", "data"),
	testutil.S("-Invalid position", "CF.LOADCHUNK", "cf", "0", "data"),
	testutil.S("-ERR item exists", "CF.LOADCHUNK", "f2", "1", "data"),
	testutil.S("-Invalid header", "CF.LOADCHUNK", "nochunk", "1", "short"),
	testutil.S("-Couldn't create filter!", "CF.LOADCHUNK", "nochunk", "1", strings.Repeat("\x00", 38)),
	testutil.S(cfNotFound, "CF.LOADCHUNK", "nochunk", "2", "data"),
	testutil.S("+OK", "CF.RESERVE", "small", "4"),
	testutil.S(cfBadChunk, "CF.LOADCHUNK", "small", "-9223372036854775808", "1"),
	testutil.S(cfBadChunk, "CF.LOADCHUNK", "small", "922337203685477588", "1"),
	testutil.S(cfBadChunk, "CF.LOADCHUNK", "small", "4", "kdoasdksaodsadsadsadsadsadadsadadsdad"),
	testutil.S(cfBadChunk, "CF.LOADCHUNK", "small", "4", "abcd"),
	testutil.S(":0", "EXISTS", "nochunk"),

	// Wrong type: the lookups answer 0, the others refuse, each its own way.
	testutil.S("+OK", "SET", "str", "v"),
	testutil.S(":0", "CF.EXISTS", "str", "v"),
	testutil.S("*[:0]", "CF.MEXISTS", "str", "v"),
	testutil.S(":0", "CF.COUNT", "str", "v"),
	testutil.S(wrongType, "CF.ADD", "str", "x"),
	testutil.S(wrongType, "CF.ADDNX", "str", "x"),
	testutil.S(wrongType, "CF.INSERT", "str", "ITEMS", "x"),
	testutil.S(wrongType, "CF.INSERTNX", "str", "NOCREATE", "ITEMS", "x"),
	testutil.S(wrongType, "CF.RESERVE", "str", "100"),
	testutil.S(wrongType, "CF.INFO", "str"),
	testutil.S(wrongType, "CF.DEBUG", "str"),
	testutil.S(wrongType, "CF.SCANDUMP", "str", "0"),
	testutil.S(wrongType, "CF.LOADCHUNK", "str", "1", "x"),
	testutil.S(wrongType, "CF.LOADCHUNK", "str", "2", "x"),
	testutil.S("-Not found", "CF.DEL", "str", "v"),
	testutil.S("-Cuckoo filter was not found", "CF.COMPACT", "str"),
	testutil.S(wrongType, "GET", "cf"),
	testutil.S(":1", "BF.ADD", "bloom", "x"),
	testutil.S(wrongType, "CF.ADD", "bloom", "x"),
	testutil.S(wrongType, "BF.ADD", "cf", "x"),

	// Generic commands see the module type.
	testutil.S("+MBbloomCF", "TYPE", "cf"),
	testutil.S(`"raw"`, "OBJECT", "ENCODING", "cf"),
	testutil.S(`*["0", *["nx"]]`, "SCAN", "0", "MATCH", "nx", "TYPE", "mbbloomcf", "COUNT", "1000"),
	testutil.S(":1", "COPY", "f2", "copy"),
	testutil.S(":1", "CF.ADD", "copy", "only-in-copy"),
	testutil.S(":0", "CF.EXISTS", "f2", "only-in-copy"),
	testutil.S("+OK", "RENAME", "copy", "renamed"),
	testutil.S(":1", "CF.EXISTS", "renamed", "only-in-copy"),
	testutil.S(":1", "EXPIRE", "renamed", "100"),
	testutil.S(":1", "DEL", "renamed"),
}

func TestCuckoo_Script(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	testutil.RunScript(t, testutil.MustDial(t, addr), cfScript)
}

func TestCuckoo_RESP3(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("HELLO", "3")
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("#t", "CF.ADD", "cf", "a"),
		testutil.S("#t", "CF.ADDNX", "cf", "b"),
		testutil.S("#f", "CF.ADDNX", "cf", "b"),
		testutil.S("*[#t, #t]", "CF.INSERT", "cf", "ITEMS", "c", "c"),
		// CF.INSERTNX replies with integers in RESP3 too.
		testutil.S("*[:0, :1]", "CF.INSERTNX", "cf", "ITEMS", "c", "d"),
		testutil.S("#t", "CF.EXISTS", "cf", "a"),
		testutil.S("#f", "CF.EXISTS", "missing", "a"),
		testutil.S("*[#t, #f]", "CF.MEXISTS", "cf", "a", "zzz"),
		testutil.S("*[#f]", "CF.MEXISTS", "missing", "a"),
		testutil.S(":2", "CF.COUNT", "cf", "c"),
		testutil.S(":0", "CF.COUNT", "missing", "c"),
		testutil.S("#t", "CF.DEL", "cf", "a"),
		testutil.S("#f", "CF.DEL", "cf", "a"),
		testutil.S("%"+cfInfo(1080, 512, 1, 4, 1, 2, 1, 20), "CF.INFO", "cf"),
		testutil.S("+OK", "CF.RESERVE", "ns", "4", "EXPANSION", "0"),
		testutil.S("*[#t, #t, #t, #t, #f]", "CF.INSERT", "ns", "ITEMS", "1", "2", "3", "4", "5"),
		testutil.S("*[:-1]", "CF.INSERTNX", "ns", "ITEMS", "5"),
		testutil.S("-Filter is full", "CF.ADD", "ns", "5"),
		testutil.S("*[:0, (nil)]", "CF.SCANDUMP", "ns", "100"),
	})
}

// TestCuckoo_Goldens replays figures from RedisBloom's flow tests through the
// server.
func TestCuckoo_Goldens(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	// test_max_expansions: 32 sub-filters of 4 slots, then no more.
	c.DoS("CF.RESERVE", "me", "4")
	for i := range 124 {
		if got := c.DoS("CF.ADD", "me", strconv.Itoa(i)); got != ":1" {
			t.Fatalf("CF.ADD %d: %s", i, got)
		}
	}
	if got := c.DoS("CF.ADD", "me", "2048"); got != "-Maximum expansions reached" {
		t.Fatalf("past the expansion limit: %s", got)
	}
	// test_bucket_size and test_expansion.
	c.DoS("CF.RESERVE", "bs1", "64", "BUCKETSIZE", "1")
	c.DoS("CF.RESERVE", "bs4", "256", "BUCKETSIZE", "4", "MAXITERATIONS", "500")
	c.DoS("CF.RESERVE", "ex2", "64", "EXPANSION", "2")
	for i := range 1000 {
		for _, k := range []string{"bs1", "bs4", "ex2"} {
			c.DoS("CF.ADD", k, strconv.Itoa(i))
		}
	}
	for k, want := range map[string]string{
		"bs1": `"bktsize:1 buckets:64 items:1000 deletes:0 filters:18 max_iterations:20 expansion:1"`,
		"bs4": `"bktsize:4 buckets:64 items:1000 deletes:0 filters:4 max_iterations:500 expansion:1"`,
		"ex2": `"bktsize:2 buckets:32 items:1000 deletes:0 filters:5 max_iterations:20 expansion:2"`,
	} {
		if got := c.DoS("CF.DEBUG", k); got != want {
			t.Errorf("%s: %s, want %s", k, got, want)
		}
	}
	// test_reserve_limits.
	if got := c.DoS("CF.RESERVE", "lim", "67108864", "BUCKETSIZE", "255", "MAXITERATIONS", "65535", "EXPANSION", "32768"); got != "+OK" {
		t.Fatalf("widest parameters: %s", got)
	}
}

// scanDump reads key through CF.SCANDUMP into iterator/data pairs.
func scanDump(t *testing.T, c *testutil.Client, key string) (chunks [][2]string) {
	t.Helper()
	for it := "0"; ; {
		v, err := c.Do("CF.SCANDUMP", key, it)
		if err != nil || len(v.Elems) != 2 {
			t.Fatalf("CF.SCANDUMP %s %s: %v %v", key, it, v, err)
		}
		if v.Elems[0].Int == 0 {
			if !v.Elems[1].Null {
				t.Fatal("final CF.SCANDUMP chunk not null")
			}
			return chunks
		}
		it = strconv.FormatInt(v.Elems[0].Int, 10)
		chunks = append(chunks, [2]string{it, string(v.Elems[1].Str)})
	}
}

// cfFill adds the numbers below n to key.
func cfFill(c *testutil.Client, key string, n int) {
	args := []string{"CF.INSERT", key, "ITEMS"}
	for i := range n {
		args = append(args, strconv.Itoa(i))
	}
	c.DoS(args...)
}

func TestCuckoo_ScanDumpLoadChunk(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	for _, expansion := range []string{"1", "2"} {
		c.DoS("DEL", "cf", "cf2")
		c.DoS("CF.RESERVE", "cf", "62", "EXPANSION", expansion)
		cfFill(c, "cf", 500)
		c.DoS("CF.DEL", "cf", "7")
		before, payload := c.DoS("CF.DEBUG", "cf"), c.DoS("DUMP", "cf")
		chunks := scanDump(t, c, "cf")
		if len(chunks) < 2 || chunks[0][0] != "1" || len(chunks[0][1]) != 38 {
			t.Fatalf("chunks: %d, first %q", len(chunks), chunks[0])
		}
		for _, ch := range chunks {
			if got := c.DoS("CF.LOADCHUNK", "cf2", ch[0], ch[1]); got != "+OK" {
				t.Fatalf("CF.LOADCHUNK %s: %s", ch[0], got)
			}
		}
		if got := c.DoS("CF.DEBUG", "cf2"); got != before {
			t.Fatalf("restored filter differs:\n%s\n%s", got, before)
		}
		if c.DoS("DUMP", "cf2") != payload {
			t.Fatal("restored filter has other contents")
		}
	}
	// Any iterator is safe to ask for.
	for i := range 700 {
		if got := c.DoS("CF.SCANDUMP", "cf", strconv.Itoa(i)); !strings.HasPrefix(got, "*[:") {
			t.Fatalf("CF.SCANDUMP %d: %s", i, got)
		}
	}
}

func TestCuckoo_DumpRestoreReloadDigest(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("CF.RESERVE", "cf", "64", "EXPANSION", "2")
	cfFill(c, "cf", 300)
	c.DoS("CF.DEL", "cf", "3")
	debug := c.DoS("CF.DEBUG", "cf")
	v, err := c.Do("DUMP", "cf")
	if err != nil || v.Type != '$' || v.Null {
		t.Fatalf("DUMP: %v %v", v, err)
	}
	if got := c.DoS("RESTORE", "copy", "0", string(v.Str)); got != "+OK" {
		t.Fatalf("RESTORE: %s", got)
	}
	if got := c.DoS("CF.DEBUG", "copy"); got != debug {
		t.Fatalf("restored: %s", got)
	}
	bad := append([]byte(nil), v.Str...)
	bad[3] ^= 0xff
	if got := c.DoS("RESTORE", "bad", "0", string(bad)); !strings.HasPrefix(got, "-ERR") {
		t.Fatalf("corrupt RESTORE: %s", got)
	}
	digest := c.DoS("DEBUG", "DIGEST")
	if got := c.DoS("DEBUG", "RELOAD"); got != "+OK" {
		t.Fatalf("DEBUG RELOAD: %s", got)
	}
	if got := c.DoS("CF.DEBUG", "cf"); got != debug {
		t.Fatalf("after reload: %s", got)
	}
	if got := c.DoS("DEBUG", "DIGEST"); got != digest {
		t.Fatalf("digest changed across reload: %s vs %s", got, digest)
	}
	if got := c.DoS("MEMORY", "USAGE", "cf"); !strings.HasPrefix(got, ":") || got == ":0" {
		t.Fatalf("MEMORY USAGE: %s", got)
	}
}

// TestCuckoo_FilterAtMaxBytes lowers cuckoo.MaxBytes and grows a filter until
// it cannot add a sub-filter, then checks the replies and that the filter
// still reloads.
func TestCuckoo_FilterAtMaxBytes(t *testing.T) {
	old := cuckoo.MaxBytes
	cuckoo.MaxBytes = 16
	t.Cleanup(func() { cuckoo.MaxBytes = old })
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("-ERR Insufficient memory to create filter", "CF.RESERVE", "big", "1000"),
		testutil.S("-ERR Insufficient memory to create filter", "CF.ADD", "big", "x"),
		testutil.S(":0", "EXISTS", "big"),
		testutil.S("+OK", "CF.RESERVE", "cf", "8"),
	})
	got := ""
	for i := 0; i < 100 && got != "-ERR Insufficient memory"; i++ {
		got = c.DoS("CF.ADD", "cf", strconv.Itoa(i))
	}
	if got != "-ERR Insufficient memory" {
		t.Fatalf("the filter never reached MaxBytes: %s", got)
	}
	debug := c.DoS("CF.DEBUG", "cf")
	if got := c.DoS("DEBUG", "RELOAD"); got != "+OK" {
		t.Fatalf("DEBUG RELOAD: %s", got)
	}
	if got := c.DoS("CF.DEBUG", "cf"); got != debug {
		t.Fatalf("after reload: %s", got)
	}
}

// TestCuckoo_ScanDumpBeyondMaxExpansions copies a filter with more
// sub-filters than cf-max-expansions through SCANDUMP and LOADCHUNK.
func TestCuckoo_ScanDumpBeyondMaxExpansions(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("CF.RESERVE", "src", "2", "BUCKETSIZE", "1", "EXPANSION", "1")
	cfFill(c, "src", 200)
	if got := c.DoS("CF.DEBUG", "src"); !strings.Contains(got, "filters:100 ") {
		t.Fatalf("CF.DEBUG: %s", got)
	}
	for _, ch := range scanDump(t, c, "src") {
		if got := c.DoS("CF.LOADCHUNK", "dst", ch[0], ch[1]); got != "+OK" {
			t.Fatalf("CF.LOADCHUNK %s: %s", ch[0], got)
		}
	}
	if c.DoS("DUMP", "dst") != c.DoS("DUMP", "src") {
		t.Fatal("copy differs")
	}
}

// TestCuckoo_PauseWriteHoldsCompact checks that CLIENT PAUSE WRITE holds
// CF.COMPACT, which changes data, and lets reads through.
func TestCuckoo_PauseWriteHoldsCompact(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c, admin := testutil.MustDial(t, addr), testutil.MustDial(t, addr)
	c.DoS("CF.ADD", "cf", "a")
	const pause = 600 * time.Millisecond
	start := time.Now()
	admin.DoS("CLIENT", "PAUSE", strconv.Itoa(int(pause.Milliseconds())), "WRITE")
	c.DoS("CF.EXISTS", "cf", "a")
	if d := time.Since(start); d >= pause {
		t.Fatalf("a read waited %v", d)
	}
	if got := c.DoS("CF.COMPACT", "cf"); got != "+OK" {
		t.Fatalf("CF.COMPACT: %s", got)
	}
	if d := time.Since(start); d < pause-50*time.Millisecond {
		t.Fatalf("CF.COMPACT ran after %v, during the pause", d)
	}
}

// TestCuckoo_FilterBeyondMaxExpansionsReloads checks that a filter commands
// grew past cf-max-expansions (one CF.INSERT can) still loads: the limit is
// checked per command, not by the loader.
func TestCuckoo_FilterBeyondMaxExpansionsReloads(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("CF.RESERVE", "cf", "4")
	cfFill(c, "cf", 400)
	c.DoS("CONFIG", "SET", "cf-max-expansions", "1", "cf-bucket-size", "1")
	debug := c.DoS("CF.DEBUG", "cf")
	if got := c.DoS("CF.ADD", "cf", "x"); got != "-Maximum expansions reached" {
		t.Fatalf("CF.ADD: %s", got)
	}
	if got := c.DoS("DEBUG", "RELOAD"); got != "+OK" {
		t.Fatalf("DEBUG RELOAD: %s", got)
	}
	if got := c.DoS("CF.DEBUG", "cf"); got != debug {
		t.Fatalf("after reload: %s", got)
	}
}

func TestCuckoo_Config(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	fail := func(name, reason string) string {
		return "-ERR CONFIG SET failed (possibly related to argument '" + name + "') - " + reason
	}
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`*["cf-bucket-size", "2"]`, "CONFIG", "GET", "cf-bucket-size"),
		testutil.S(`*["cf-initial-size", "1024"]`, "CONFIG", "GET", "cf-initial-size"),
		testutil.S(`*["cf-max-iterations", "20"]`, "CONFIG", "GET", "cf-max-iterations"),
		testutil.S(`*["cf-expansion-factor", "1"]`, "CONFIG", "GET", "cf-expansion-factor"),
		testutil.S(`*["cf-max-expansions", "32"]`, "CONFIG", "GET", "cf-max-expansions"),
		testutil.S(fail("cf-bucket-size", "Value for `cf-bucket-size` must be in the range [1, 255]"), "CONFIG", "SET", "cf-bucket-size", "256"),
		testutil.S(fail("cf-bucket-size", "Value for `cf-bucket-size` must be in the range [1, 255]"), "CONFIG", "SET", "cf-bucket-size", "0"),
		testutil.S(fail("cf-initial-size", "Value for `cf-initial-size` must be in the range [4, 1073741824]"), "CONFIG", "SET", "cf-initial-size", "3"),
		testutil.S(fail("cf-initial-size", "Value for `cf-initial-size` must be in the range [4, 1073741824]"), "CONFIG", "SET", "cf-initial-size", "1073741825"),
		testutil.S(fail("cf-initial-size", "Invalid value for `cf-initial-size`"), "CONFIG", "SET", "cf-initial-size", "x"),
		testutil.S(fail("cf-max-iterations", "Value for `cf-max-iterations` must be in the range [1, 65535]"), "CONFIG", "SET", "cf-max-iterations", "0"),
		testutil.S(fail("cf-expansion-factor", "Value for `cf-expansion-factor` must be in the range [0, 32768]"), "CONFIG", "SET", "cf-expansion-factor", "32769"),
		testutil.S(fail("cf-max-expansions", "Value for `cf-max-expansions` must be in the range [1, 65536]"), "CONFIG", "SET", "cf-max-expansions", "65537"),
		// The bounds of the two sizes follow each other.
		testutil.S("+OK", "CONFIG", "SET", "cf-initial-size", "10"),
		testutil.S(fail("cf-bucket-size", "Value for `cf-bucket-size` must be in the range [1, 5]"), "CONFIG", "SET", "cf-bucket-size", "6"),
		testutil.S("-BUCKETSIZE: value must be in the range [1, 5]", "CF.RESERVE", "x", "100", "BUCKETSIZE", "6"),
		testutil.S("+OK", "CONFIG", "SET", "cf-bucket-size", "5"),
		testutil.S(fail("cf-initial-size", "Value for `cf-initial-size` must be in the range [10, 1073741824]"), "CONFIG", "SET", "cf-initial-size", "9"),
		testutil.S(cfCapacityConf, "CF.INSERT", "x", "CAPACITY", "9", "ITEMS", "a"),
		// The settings shape new filters.
		testutil.S("+OK", "CONFIG", "SET", "cf-max-iterations", "7", "cf-expansion-factor", "3"),
		testutil.S(":1", "CF.ADD", "d", "a"),
		testutil.S(`"bktsize:5 buckets:2 items:1 deletes:0 filters:1 max_iterations:7 expansion:4"`, "CF.DEBUG", "d"),
		testutil.S("+OK", "CF.RESERVE", "r", "100"),
		testutil.S(`"bktsize:5 buckets:32 items:0 deletes:0 filters:1 max_iterations:7 expansion:4"`, "CF.DEBUG", "r"),
		// With a limit of one sub-filter even a new filter takes nothing.
		testutil.S("+OK", "CONFIG", "SET", "cf-max-expansions", "1"),
		testutil.S("-Maximum expansions reached", "CF.ADD", "one", "a"),
		testutil.S(":1", "EXISTS", "one"),
		// A header's bucket size must fit the configured range. Its filter
		// count is checked against cf-max-expansions' range, not its value.
		testutil.S("-Couldn't create filter!", "CF.LOADCHUNK", "h", "1", cfHeader(1, 2, 6)),
		testutil.S("-Couldn't create filter!", "CF.LOADCHUNK", "h", "1", cfHeader(0, 2, 2)),
		testutil.S("+OK", "CF.LOADCHUNK", "h", "1", cfHeader(2, 2, 2)),
	})
}

// cfHeader builds a SCANDUMP header for an empty filter with expansion 1.
func cfHeader(filters, buckets, bucketSize byte) string {
	h := make([]byte, 38)
	h[8], h[24], h[32], h[34], h[36] = buckets, filters, bucketSize, 20, 1
	return string(h)
}

// TestCuckoo_CommandFlags checks the COMMAND INFO arity, flags and ACL
// categories of every CF command against RedisBloom 8.4's registration.
// CF.COMPACT is "readonly" there although it changes the filter.
func TestCuckoo_CommandFlags(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	const (
		write = "*[+write, +denyoom, +module]"
		read  = "*[+readonly, +module, +fast]"
		wACL  = "*[+@write, +@cuckoo]"
		rACL  = "*[+@read, +@cuckoo]"
	)
	for _, w := range []struct{ name, arity, flags, acl string }{
		{"cf.reserve", ":-3", write, "*[+@write, +@fast, +@cuckoo]"},
		{"cf.add", ":3", write, wACL},
		{"cf.addnx", ":3", write, wACL},
		{"cf.insert", ":-4", write, wACL},
		{"cf.insertnx", ":-4", write, wACL},
		{"cf.exists", ":3", read, rACL},
		{"cf.mexists", ":-3", read, rACL},
		{"cf.count", ":3", read, rACL},
		{"cf.del", ":3", "*[+write, +module, +fast]", wACL},
		{"cf.compact", ":-1", read, rACL},
		{"cf.scandump", ":3", read, rACL},
		{"cf.loadchunk", ":4", write, wACL},
		{"cf.info", ":2", read, "*[+@read, +@fast, +@cuckoo]"},
		{"cf.debug", ":-1", read, rACL},
	} {
		v, err := c.Do("COMMAND", "INFO", w.name)
		if err != nil || len(v.Elems) != 1 || len(v.Elems[0].Elems) < 7 {
			t.Fatalf("COMMAND INFO %s: %v %v", w.name, v, err)
		}
		info := v.Elems[0].Elems
		for i, want := range map[int]string{1: w.arity, 2: w.flags, 3: ":1", 4: ":1", 5: ":1", 6: w.acl} {
			if got := testutil.Render(info[i], false); got != want {
				t.Errorf("%s field %d = %s, want %s", w.name, i, got, want)
			}
		}
	}
	list := func(args ...string) string { return testutil.Render(must(c.Do(args...)), true) }
	wantCF := `*["cf.add", "cf.addnx", "cf.compact", "cf.count", "cf.debug", "cf.del", "cf.exists", "cf.info", "cf.insert", "cf.insertnx", "cf.loadchunk", "cf.mexists", "cf.reserve", "cf.scandump"]`
	if got := list("COMMAND", "LIST", "FILTERBY", "ACLCAT", "cuckoo"); got != wantCF {
		t.Errorf("FILTERBY ACLCAT cuckoo: %s", got)
	}
	if got := list("ACL", "CAT", "cuckoo"); got != wantCF {
		t.Errorf("ACL CAT cuckoo: %s", got)
	}
	if got := list("COMMAND", "LIST", "FILTERBY", "MODULE", "bf"); !strings.Contains(got, `"cf.add"`) {
		t.Errorf("FILTERBY MODULE bf: %s", got)
	}
	if got := c.DoS("COMMAND", "GETKEYS", "CF.INSERT", "k", "ITEMS", "a"); got != `*["k"]` {
		t.Errorf("GETKEYS: %s", got)
	}
}

func TestCuckoo_CommandDocs(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	key := `*["name", "key", "type", "key", "display_text", "key", "key_spec_index", :0]`
	item := `*["name", "item", "type", "string", "display_text", "item"]`
	items := `*["name", "items", "type", "pure-token", "display_text", "items", "token", "ITEMS"], *["name", "item", "type", "string", "display_text", "item", "flags", *[+multiple]]`
	integer := func(name string) string {
		return `*["name", "` + name + `", "type", "integer", "display_text", "` + name + `"]`
	}
	block := func(name, token string) string {
		return `*["name", "` + name + `", "type", "block", "token", "` + token + `", "flags", *[+optional], "arguments", *[` + integer(name) + `]]`
	}
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`*["cf.add", *["summary", "Adds an item to a Cuckoo Filter", "since", "1.0.0", "group", "module", "complexity", "O(k + i), where k is the number of sub-filters and i is maxIterations", "module", "bf", "arguments", *[`+key+`, `+item+`]]]`,
			"COMMAND", "DOCS", "cf.add"),
		testutil.S(`*["cf.reserve", *["summary", "Creates a new Cuckoo Filter", "since", "1.0.0", "group", "module", "complexity", "O(1)", "module", "bf", "arguments", *[`+key+`, `+integer("capacity")+`, `+block("bucketsize", "BUCKETSIZE")+`, `+block("maxiterations", "MAXITERATIONS")+`, `+block("expansion", "EXPANSION")+`]]]`,
			"COMMAND", "DOCS", "cf.reserve"),
		testutil.S(`*["cf.insert", *["summary", "Adds one or more items to a Cuckoo Filter. A filter will be created if it does not exist", "since", "1.0.0", "group", "module", "complexity", "O(n * (k + i)), where n is the number of items, k is the number of sub-filters and i is maxIterations", "module", "bf", "arguments", *[`+key+
			`, *["name", "capacity", "type", "block", "flags", *[+optional], "arguments", *[*["name", "capacity", "type", "pure-token", "display_text", "capacity", "token", "CAPACITY"], `+integer("capacity")+`]], *["name", "nocreate", "type", "pure-token", "display_text", "nocreate", "token", "NOCREATE", "flags", *[+optional]], `+items+`]]]`,
			"COMMAND", "DOCS", "cf.insert"),
		// redis-server 8.4.8 gives CF.INSERTNX the same table as CF.INSERT.
		testutil.S(`*["cf.insertnx", *["summary", "Adds one or more items to a Cuckoo Filter if the items did not exist previously. A filter will be created if it does not exist", "since", "1.0.0", "group", "module", "complexity", "O(n * (k + i)), where n is the number of items, k is the number of sub-filters and i is maxIterations", "module", "bf", "arguments", *[`+key+
			`, *["name", "capacity", "type", "block", "flags", *[+optional], "arguments", *[*["name", "capacity", "type", "pure-token", "display_text", "capacity", "token", "CAPACITY"], `+integer("capacity")+`]], *["name", "nocreate", "type", "pure-token", "display_text", "nocreate", "token", "NOCREATE", "flags", *[+optional]], `+items+`]]]`,
			"COMMAND", "DOCS", "cf.insertnx"),
		testutil.S(`*["cf.compact", *["group", "module", "module", "bf"]]`, "COMMAND", "DOCS", "cf.compact"),
		testutil.S(`*["cf.debug", *["group", "module", "module", "bf"]]`, "COMMAND", "DOCS", "cf.debug"),
	})
}

func TestCuckoo_MultiExecAndLua(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	const compact = "return redis.call('CF.COMPACT', KEYS[1])"
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "MULTI"),
		testutil.S("+QUEUED", "CF.RESERVE", "cf", "8"),
		testutil.S("+QUEUED", "CF.INSERT", "cf", "ITEMS", "a", "b"),
		testutil.S("+QUEUED", "CF.COMPACT", "cf"),
		testutil.S("+QUEUED", "CF.EXISTS", "cf", "a"),
		testutil.S(`*[+OK, *[:1, :1], +OK, :1]`, "EXEC"),
		// CF.COMPACT alone in a transaction still gets write locks.
		testutil.S("+OK", "MULTI"),
		testutil.S("+QUEUED", "CF.COMPACT", "cf"),
		testutil.S(`*[+OK]`, "EXEC"),
		testutil.S(":1", "EVAL", "return redis.call('CF.ADD', KEYS[1], ARGV[1])", "1", "lua", "x"),
		testutil.S(":0", "EVAL", "return redis.call('CF.ADDNX', KEYS[1], ARGV[1])", "1", "lua", "x"),
		testutil.S(":1", "EVAL_RO", "return redis.call('CF.EXISTS', KEYS[1], 'x')", "1", "lua"),
		testutil.S("+OK", "EVAL", compact, "1", "lua"),
		testutil.S("+OK", "MULTI"),
		testutil.S("+QUEUED", "EVAL", compact, "1", "lua"),
		testutil.S(`*[+OK]`, "EXEC"),
	})
	// A function flagged no-writes may not change anything either, though
	// FCALL takes write locks.
	const lib = "#!lua name=cf\nredis.register_function{function_name='compact', flags={'no-writes'}, " +
		"callback=function(keys) return redis.call('CF.COMPACT', keys[1]) end}"
	testutil.RunScript(t, c, []testutil.Step{testutil.S(`"cf"`, "FUNCTION", "LOAD", lib)})
	if got := c.DoS("FCALL", "compact", "1", "lua"); !strings.Contains(got, "CF.COMPACT is not allowed from read-only scripts") {
		t.Errorf("no-writes FCALL CF.COMPACT: %s", got)
	}
	// A read-only script holds read locks, under which nothing may change.
	if got := c.DoS("EVAL_RO", compact, "1", "lua"); !strings.Contains(got, "CF.COMPACT is not allowed from read-only scripts") {
		t.Errorf("EVAL_RO CF.COMPACT: %s", got)
	}
}

func TestCuckoo_ReplicationAndAOF(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	m.DoS("CF.RESERVE", "pre", "8", "MAXITERATIONS", "50")
	cfFill(m, "pre", 100)

	dir := t.TempDir()
	rs, r := startAOFServer(t, dir)
	host, port, _ := net.SplitHostPort(maddr)
	if got := r.DoS("REPLICAOF", host, port); got != "+OK" {
		t.Fatalf("REPLICAOF: %s", got)
	}
	waitDBSize(t, r, 1)
	// Writes after the full sync arrive as the commands themselves.
	m.DoS("CF.ADD", "post", "x")
	m.DoS("CF.ADDNX", "post", "y")
	m.DoS("CF.INSERT", "post", "ITEMS", "z", "w")
	m.DoS("CF.INSERTNX", "post", "ITEMS", "z", "v")
	m.DoS("CF.DEL", "post", "x")
	for i := range 60 {
		m.DoS("CF.DEL", "pre", strconv.Itoa(i))
	}
	m.DoS("CF.COMPACT", "pre")
	for _, ch := range scanDump(t, m, "pre") {
		m.DoS("CF.LOADCHUNK", "loaded", ch[0], ch[1])
	}
	want := map[string]string{}
	for _, k := range []string{"pre", "post", "loaded"} {
		want[k] = m.DoS("DUMP", k)
	}
	deadline := time.Now().Add(10 * time.Second)
	for k, w := range want {
		for r.DoS("DUMP", k) != w {
			if time.Now().After(deadline) {
				t.Fatalf("replica %s: %s, want %s", k, r.DoS("CF.DEBUG", k), m.DoS("CF.DEBUG", k))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if got := r.DoS("CF.ADD", "post", "w"); !strings.HasPrefix(got, "-READONLY") {
		t.Fatalf("write on replica: %s", got)
	}
	// CF.COMPACT is read-only to the server, so a replica runs it, without
	// adding to its replication stream.
	offset := replOffset(r)
	if got := r.DoS("CF.COMPACT", "pre"); got != "+OK" {
		t.Fatalf("CF.COMPACT on replica: %s", got)
	}
	if got := replOffset(r); got != offset {
		t.Errorf("replica offset moved from %s to %s", offset, got)
	}
	want["pre"] = r.DoS("DUMP", "pre")
	if err := rs.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, r = startAOFServer(t, dir)
	for _, k := range []string{"post", "loaded"} {
		if got := r.DoS("DUMP", k); got != want[k] {
			t.Errorf("after AOF reload %s: %s", k, r.DoS("CF.DEBUG", k))
		}
	}
}

// replOffset returns the master_repl_offset line of INFO replication.
func replOffset(c *testutil.Client) string {
	info := c.DoS("INFO", "replication")
	_, rest, _ := strings.Cut(info, "master_repl_offset:")
	n, _, _ := strings.Cut(rest, `\r`)
	return n
}

func TestCuckoo_NoKeyspaceEvents(t *testing.T) {
	_, mk := newSession(t)
	sub, w := mk(), mk()
	expectReply(t, w, "+OK", "CONFIG", "SET", "notify-keyspace-events", "KEA")
	expectReply(t, sub, `*["psubscribe", "__key*__:*", :1]`, "PSUBSCRIBE", "__key*__:*")
	// RedisBloom 8.4 emits no keyspace events of its own.
	expectReply(t, w, ":1", "CF.ADD", "cf", "x")
	expectReply(t, w, "+OK", "CF.RESERVE", "cf2", "10")
	expectReply(t, w, ":1", "CF.DEL", "cf", "x")
	expectReply(t, w, "+OK", "CF.COMPACT", "cf")
	sessionNoPush(t, sub)
}

// TestCuckoo_WatchAndBGSave checks that the writes, CF.COMPACT included,
// invalidate WATCH, and that they can run while snapshots are taken.
func TestCuckoo_WatchAndBGSave(t *testing.T) {
	dir := t.TempDir()
	_, addr := testutil.StartServer(t, func(c *config.Config) { c.Dir = dir })
	c, other := testutil.MustDial(t, addr), testutil.MustDial(t, addr)
	c.DoS("CF.RESERVE", "cf", "64", "MAXITERATIONS", "50")
	cfFill(c, "cf", 200)
	for _, write := range [][]string{{"CF.ADD", "cf", "a"}, {"CF.DEL", "cf", "a"}, {"CF.COMPACT", "cf"}} {
		c.DoS("WATCH", "cf")
		other.DoS(write...)
		c.DoS("MULTI")
		c.DoS("PING")
		if got := c.DoS("EXEC"); got != "(nil-array)" {
			t.Errorf("EXEC after %s: %s", write[0], got)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 300 {
			other.DoS("CF.ADD", "cf", "w"+strconv.Itoa(i))
			if i < 200 {
				other.DoS("CF.DEL", "cf", strconv.Itoa(i))
			}
			if i%20 == 0 {
				other.DoS("CF.COMPACT", "cf")
			}
		}
	}()
	for range 5 {
		c.DoS("BGSAVE")
		time.Sleep(5 * time.Millisecond)
	}
	<-done
	if got := c.DoS("CF.EXISTS", "cf", "w299"); got != ":1" {
		t.Fatalf("item lost: %s", got)
	}
}
