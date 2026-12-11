// Integration tests for the Bloom filter commands (BF.*) and the module type
// foundation they use. Expected replies are RedisBloom 8.4's, taken from its
// source (src/rebloom.c) and its test suite (tests/flow/test_overall.py,
// test_resp3.py, test_configs.py).
package server_test

import (
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/ds/bloom"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// bfArgs returns cmd followed by the items "0".."n-1".
func bfArgs(n int, cmd ...string) []string {
	for i := range n {
		cmd = append(cmd, strconv.Itoa(i))
	}
	return cmd
}

var bfScript = []testutil.Step{
	// BF.ADD creates a default filter (capacity 100, error 0.01, expansion 2).
	testutil.S(":1", "BF.ADD", "bf", "item1"),
	testutil.S(":0", "BF.ADD", "bf", "item1"),
	testutil.S(`*[+Capacity, :100, +Size, :240, +Number of filters, :1, +Number of items inserted, :1, +Expansion rate, :2]`, "BF.INFO", "bf"),
	testutil.S("*[:100]", "BF.INFO", "bf", "CAPACITY"),
	testutil.S("*[:240]", "BF.INFO", "bf", "size"),
	testutil.S("*[:1]", "BF.INFO", "bf", "Filters"),
	testutil.S("*[:1]", "BF.INFO", "bf", "items"),
	testutil.S("*[:2]", "BF.INFO", "bf", "expansion"),
	testutil.S("-Invalid information value", "BF.INFO", "bf", "wrong_value"),
	testutil.S(arityErr("bf.info"), "BF.INFO", "bf", "capacity", "size"),
	testutil.S(arityErr("bf.info"), "BF.INFO"),
	testutil.S("-ERR not found", "BF.INFO", "missing"),
	testutil.S(":1", "BF.CARD", "bf"),
	testutil.S(":0", "BF.CARD", "missing"),
	testutil.S(":1", "BF.EXISTS", "bf", "item1"),
	testutil.S(":0", "BF.EXISTS", "bf", "nonexist"),
	testutil.S(":0", "BF.EXISTS", "missing", "x"),
	testutil.S("*[:1, :1, :1]", "BF.MADD", "test", "foo", "bar", "baz"),
	testutil.S("*[:0, :1, :0]", "BF.MADD", "test", "foo", "new1", "bar"),
	testutil.S("*[:0, :1]", "BF.MEXISTS", "test", "nonexist", "foo"),
	testutil.S("*[:0, :0, :0]", "BF.MEXISTS", "missing", "foo", "bar", "baz"),
	testutil.S(arityErr("bf.add"), "BF.ADD", "test"),
	testutil.S(arityErr("bf.add"), "BF.ADD", "test", "1", "2"),
	testutil.S(arityErr("bf.madd"), "BF.MADD", "test"),
	testutil.S(arityErr("bf.exists"), "BF.EXISTS", "test", "1", "2"),
	testutil.S(arityErr("bf.mexists"), "BF.MEXISTS", "test"),
	testutil.S(arityErr("bf.card"), "BF.CARD"),

	// Wrong type: every command but BF.EXISTS / BF.MEXISTS refuses.
	testutil.S("+OK", "SET", "str", "v"),
	testutil.S(wrongType, "BF.ADD", "str", "x"),
	testutil.S(wrongType, "BF.MADD", "str", "x"),
	testutil.S(wrongType, "BF.INSERT", "str", "ITEMS", "x"),
	testutil.S(wrongType, "BF.RESERVE", "str", "0.01", "100"),
	testutil.S(wrongType, "BF.INFO", "str"),
	testutil.S(wrongType, "BF.CARD", "str"),
	testutil.S(wrongType, "BF.DEBUG", "str"),
	testutil.S(wrongType, "BF.SCANDUMP", "str", "0"),
	testutil.S(wrongType, "BF.LOADCHUNK", "str", "2", "x"),
	testutil.S(":0", "BF.EXISTS", "str", "v"),
	testutil.S("*[:0]", "BF.MEXISTS", "str", "v"),
	testutil.S(wrongType, "GET", "bf"),
	testutil.S(wrongType, "LPUSH", "bf", "x"),

	// BF.RESERVE validation, in RedisBloom's check order.
	testutil.S("+OK", "BF.RESERVE", "r", "0.001", "100"),
	testutil.S(`*[+Capacity, :100, +Size, :296, +Number of filters, :1, +Number of items inserted, :0, +Expansion rate, :2]`, "BF.INFO", "r"),
	testutil.S("-ERR item exists", "BF.RESERVE", "r", "0.01", "100"),
	testutil.S(arityErr("bf.reserve"), "BF.RESERVE", "x", "0.01"),
	testutil.S(arityErr("bf.reserve"), "BF.RESERVE", "x", "0.01", "100", "a", "b", "c", "d"),
	testutil.S("-ERR bad error rate", "BF.RESERVE", "x", "blah", "1000"),
	testutil.S("-ERR error rate must be in the range (0.000000, 1.000000)", "BF.RESERVE", "x", "0", "100"),
	testutil.S("-ERR error rate must be in the range (0.000000, 1.000000)", "BF.RESERVE", "x", "1", "1000"),
	testutil.S("-ERR error rate must be in the range (0.000000, 1.000000)", "BF.RESERVE", "x", "7.7", "1000"),
	testutil.S("-ERR bad capacity", "BF.RESERVE", "x", "0.01", "blah"),
	testutil.S("-ERR capacity must be in the range [1, 1073741824]", "BF.RESERVE", "x", "0.01", "0"),
	testutil.S("-ERR capacity must be in the range [1, 1073741824]", "BF.RESERVE", "x", "0.01", "1073741825"),
	testutil.S("-ERR no expansion", "BF.RESERVE", "x", "0.01", "4", "expansion"),
	testutil.S("-ERR bad expansion", "BF.RESERVE", "x", "0.01", "4", "expansion", "str"),
	testutil.S("-ERR expansion must be in the range [0, 32768]", "BF.RESERVE", "x", "0.1", "1", "EXPANSION", "-1"),
	testutil.S("-ERR expansion must be in the range [0, 32768]", "BF.RESERVE", "x", "0.1", "1", "EXPANSION", "32769"),
	testutil.S("-Nonscaling filters cannot expand", "BF.RESERVE", "x", "0.01", "1000", "nonscaling", "expansion", "2"),
	testutil.S(":0", "EXISTS", "x"),
	// EXPANSION 0 means non-scaling; unknown extra words are ignored.
	testutil.S("+OK", "BF.RESERVE", "e0", "0.01", "100", "EXPANSION", "0", "whatever"),
	testutil.S("*[(nil)]", "BF.INFO", "e0", "expansion"),
	// An error rate above 0.25 is capped.
	testutil.S("+OK", "BF.RESERVE", "cap", "0.9", "100"),
	testutil.S(`*["size:0", "bytes:56 bits:448 hashes:4 hashwidth:64 capacity:100 size:0 ratio:0.125"]`, "BF.DEBUG", "cap"),

	// Non-scaling filters fill up.
	testutil.S("+OK", "BF.RESERVE", "ns", "0.01", "3", "NONSCALING"),
	testutil.S("*[:1, :1, :1]", "BF.MADD", "ns", "0", "1", "2"),
	testutil.S("-ERR non scaling filter is full", "BF.ADD", "ns", "extra"),
	testutil.S(":0", "BF.ADD", "ns", "0"),
	testutil.S(`*[+Capacity, :3, +Size, :104, +Number of filters, :1, +Number of items inserted, :3, +Expansion rate, (nil)]`, "BF.INFO", "ns"),
	testutil.S("*[:1, :1, :1]", "BF.INSERT", "nse", "CAPACITY", "3", "NONSCALING", "ITEMS", "a", "b", "c"),
	testutil.S(`*[:0, :0, :0, -ERR non scaling filter is full]`, "BF.INSERT", "nse", "ITEMS", "a", "b", "c", "d", "d"),

	// BF.INSERT options and errors.
	testutil.S("-ERR not found", "BF.INSERT", "missing", "NOCREATE", "ITEMS", "foo", "bar"),
	testutil.S("-Unknown argument received", "BF.INSERT", "missing", "DONTEXIST", "NOCREATE"),
	testutil.S(arityErr("bf.insert"), "BF.INSERT", "missing"),
	testutil.S(arityErr("bf.insert"), "BF.INSERT", "missing", "NOCREATE", "ITEMS"),
	testutil.S(arityErr("bf.insert"), "BF.INSERT", "missing", "NOCREATE", "CAPACITY"),
	testutil.S("-Bad capacity", "BF.INSERT", "missing", "CAPACITY", "0.3", "ITEMS", "x"),
	testutil.S(arityErr("bf.insert"), "BF.INSERT", "missing", "CAPACITY", "10", "ERROR"),
	testutil.S("-Bad error rate", "BF.INSERT", "missing", "ERROR", "big", "ITEMS", "x"),
	testutil.S("-Bad error rate", "BF.INSERT", "missing", "ERROR", "1", "ITEMS", "x"),
	testutil.S("-Bad expansion", "BF.INSERT", "missing", "EXPANSION", "-1", "ITEMS", "foo"),
	testutil.S("-Bad expansion", "BF.INSERT", "missing", "EXPANSION", "big", "ITEMS", "foo"),
	testutil.S(":0", "EXISTS", "missing"),
	testutil.S("*[:1]", "BF.INSERT", "ins", "ERROR", "0.001", "CAPACITY", "50000", "EXPANSION", "2", "ITEMS", "foo"),
	testutil.S(`*["size:1", "bytes:98880 bits:791040 hashes:11 hashwidth:64 capacity:50000 size:1 ratio:0.0005"]`, "BF.DEBUG", "ins"),
	testutil.S("*[:0, :1, :1]", "BF.INSERT", "ins", "ERROR", "0.1", "ITEMS", "foo", "bar", "baz"),
	testutil.S(`*["size:3", "bytes:98880 bits:791040 hashes:11 hashwidth:64 capacity:50000 size:3 ratio:0.0005"]`, "BF.DEBUG", "ins"),
	testutil.S("*[:1]", "BF.INSERT", "ins", "NOCREATE", "ITEMS", "qux"),

	// BF.DEBUG arity is checked by the command (no command info).
	testutil.S(arityErr("bf.debug"), "BF.DEBUG", "bf", "noexist"),
	testutil.S(arityErr("bf.debug"), "BF.DEBUG"),
	testutil.S("-ERR not found", "BF.DEBUG", "cf"),

	// SCANDUMP / LOADCHUNK argument errors.
	testutil.S(arityErr("bf.scandump"), "BF.SCANDUMP", "bf"),
	testutil.S("-Second argument must be numeric", "BF.SCANDUMP", "bf", "str"),
	testutil.S("-ERR not found", "BF.SCANDUMP", "noexist", "0"),
	testutil.S(`*[:0, ""]`, "BF.SCANDUMP", "bf", "100000"),
	testutil.S(`*[:0, ""]`, "BF.SCANDUMP", "bf", "-1"),
	testutil.S(arityErr("bf.loadchunk"), "BF.LOADCHUNK", "bf"),
	testutil.S("-ERR Second argument must be numeric", "BF.LOADCHUNK", "bf", "str", "data"),
	testutil.S("-ERR not found", "BF.LOADCHUNK", "nochunk", "2", "data"),
	testutil.S("-ERR received bad data", "BF.LOADCHUNK", "nochunk", "1", "short"),
	testutil.S("-ERR received bad data", "BF.LOADCHUNK", "bf", "-9223372036854775808", "1"),
	testutil.S("-ERR invalid offset - no link found", "BF.LOADCHUNK", "bf", "922337203685477588", "1"),
	testutil.S("-ERR received bad data", "BF.LOADCHUNK", "bf", "4", "kdoasdksaodsadsadsadsadsadadsadadsdad"),
	testutil.S("-ERR invalid chunk - Too big for current filter", "BF.LOADCHUNK", "bf", "147", "abcd"),

	// Generic commands see the module type.
	testutil.S("+MBbloom--", "TYPE", "bf"),
	testutil.S(`"raw"`, "OBJECT", "ENCODING", "bf"),
	testutil.S(`*["0", *["bf"]]`, "SCAN", "0", "MATCH", "b*", "TYPE", "mbbloom--", "COUNT", "1000"),
	testutil.S(`*["0", *[]]`, "SCAN", "0", "MATCH", "b*", "TYPE", "string", "COUNT", "1000"),
	// As in Redis, a Bloom filter cannot be copied.
	testutil.S("-ERR not supported for this module key", "COPY", "bf", "bfcopy"),
	testutil.S(":0", "EXISTS", "bfcopy"),
	testutil.S("+OK", "RENAME", "bf", "bfrenamed"),
	testutil.S(":1", "BF.ADD", "bfrenamed", "after-rename"),
	testutil.S(":1", "BF.EXISTS", "bfrenamed", "after-rename"),
	testutil.S(":1", "EXPIRE", "bfrenamed", "100"),
	testutil.S(":1", "DEL", "bfrenamed"),
}

func TestBloom_Script(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	testutil.RunScript(t, testutil.MustDial(t, addr), bfScript)
}

func TestBloom_DebugGoldens(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("BF.RESERVE", "bf", "0.01", "10")
	c.DoS(bfArgs(100, "BF.MADD", "bf")...)
	want := `*["size:99", ` +
		`"bytes:16 bits:128 hashes:8 hashwidth:64 capacity:10 size:10 ratio:0.005", ` +
		`"bytes:32 bits:256 hashes:9 hashwidth:64 capacity:20 size:20 ratio:0.0025", ` +
		`"bytes:72 bits:576 hashes:10 hashwidth:64 capacity:40 size:40 ratio:0.00125", ` +
		`"bytes:160 bits:1280 hashes:11 hashwidth:64 capacity:80 size:29 ratio:0.000625"]`
	if got := c.DoS("BF.DEBUG", "bf"); got != want {
		t.Fatalf("BF.DEBUG\n got %s\nwant %s", got, want)
	}
	for exp, filters := range map[string]string{"1": ":23", "2": ":5", "4": ":4"} {
		key := "exp" + exp
		c.DoS("BF.RESERVE", key, "0.01", "4", "expansion", exp)
		for i := range 100 {
			c.DoS("BF.ADD", key, strconv.Itoa(i))
		}
		if got := c.DoS("BF.INFO", key, "FILTERS"); got != "*["+filters+"]" {
			t.Errorf("expansion %s: filters %s, want %s", exp, got, filters)
		}
	}
}

func TestBloom_RESP3(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("HELLO", "3")
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("#t", "BF.ADD", "test", "item"),
		testutil.S("#f", "BF.ADD", "test", "item"),
		testutil.S(":1", "BF.CARD", "test"),
		testutil.S("#t", "BF.EXISTS", "test", "item"),
		testutil.S("#f", "BF.EXISTS", "missing", "item"),
		testutil.S(`%[+Capacity, :100, +Size, :240, +Number of filters, :1, +Number of items inserted, :1, +Expansion rate, :2]`, "BF.INFO", "test"),
		testutil.S(`%[+Capacity, :100]`, "BF.INFO", "test", "capacity"),
		testutil.S("*[#t, #t, #f]", "BF.INSERT", "test", "ITEMS", "item2", "item3", "item2"),
		testutil.S("*[#t, #t, #f]", "BF.MADD", "test", "item4", "item5", "item2"),
		testutil.S("*[#t, #t, #f]", "BF.MEXISTS", "test", "item4", "item5", "item6"),
		testutil.S("+OK", "BF.RESERVE", "ns", "0.01", "2", "NONSCALING"),
		testutil.S(`%[+Expansion rate, (nil)]`, "BF.INFO", "ns", "EXPANSION"),
		testutil.S("*[#t, #t, -ERR non scaling filter is full]", "BF.MADD", "ns", "a", "b", "c", "d"),
	})
}

func TestBloom_ScanDumpLoadChunk(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("BF.RESERVE", "bf", "0.01", "62", "EXPANSION", "2")
	c.DoS(bfArgs(500, "BF.MADD", "bf")...)
	before := c.DoS("BF.DEBUG", "bf")
	type chunk struct{ iter, data string }
	var chunks []chunk
	for it := "0"; ; {
		v, err := c.Do("BF.SCANDUMP", "bf", it)
		if err != nil || len(v.Elems) != 2 {
			t.Fatalf("SCANDUMP %s: %v %v", it, v, err)
		}
		if v.Elems[0].Int == 0 {
			if len(v.Elems[1].Str) != 0 {
				t.Fatal("final SCANDUMP chunk not empty")
			}
			break
		}
		it = strconv.FormatInt(v.Elems[0].Int, 10)
		chunks = append(chunks, chunk{it, string(v.Elems[1].Str)})
	}
	if len(chunks) < 2 || chunks[0].iter != "1" {
		t.Fatalf("chunks: %d, first iterator %s", len(chunks), chunks[0].iter)
	}
	c.DoS("DEL", "bf")
	for _, ch := range chunks {
		if got := c.DoS("BF.LOADCHUNK", "bf2", ch.iter, ch.data); got != "+OK" {
			t.Fatalf("LOADCHUNK %s: %s", ch.iter, got)
		}
	}
	if got := c.DoS("BF.DEBUG", "bf2"); got != before {
		t.Fatalf("restored filter differs:\n%s\n%s", got, before)
	}
	for i := range 500 {
		if got := c.DoS("BF.EXISTS", "bf2", strconv.Itoa(i)); got != ":1" {
			t.Fatalf("item %d lost after LOADCHUNK", i)
		}
	}
	// A header loaded onto an existing filter is bad data (iterator 1 is
	// smaller than the header).
	if got := c.DoS("BF.LOADCHUNK", "bf2", "1", chunks[0].data); got != "-ERR received bad data" {
		t.Fatalf("header onto existing key: %s", got)
	}
	// RedisBloom's corrupted headers.
	hdr := []byte(chunks[0].data)
	for name, edit := range map[string]func(b []byte){
		"zeroed link":     func(b []byte) { clear(b[72:80]) },
		"filters":         func(b []byte) { copy(b[12:16], "\xff\xff\xff\xff") },
		"item count":      func(b []byte) { copy(b[0:4], "\xff\xff\xff\xff") },
		"huge allocation": func(b []byte) { b[27], b[35] = 0x03, 0x18 },
	} {
		b := append([]byte(nil), hdr...)
		edit(b)
		if got := c.DoS("BF.LOADCHUNK", "bad", "1", string(b)); got != "-ERR received bad data" {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestBloom_DumpRestoreReloadDigest(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS(bfArgs(300, "BF.MADD", "bf")...)
	debug := c.DoS("BF.DEBUG", "bf")
	v, err := c.Do("DUMP", "bf")
	if err != nil || v.Type != '$' || v.Null {
		t.Fatalf("DUMP: %v %v", v, err)
	}
	if got := c.DoS("RESTORE", "copy", "0", string(v.Str)); got != "+OK" {
		t.Fatalf("RESTORE: %s", got)
	}
	if got := c.DoS("BF.DEBUG", "copy"); got != debug {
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
	if got := c.DoS("BF.DEBUG", "bf"); got != debug {
		t.Fatalf("after reload: %s", got)
	}
	if got := c.DoS("DEBUG", "DIGEST"); got != digest {
		t.Fatalf("digest changed across reload: %s vs %s", got, digest)
	}
	if got := c.DoS("MEMORY", "USAGE", "bf"); !strings.HasPrefix(got, ":") || got == ":0" {
		t.Fatalf("MEMORY USAGE: %s", got)
	}
	if got := c.DoS("DEBUG", "OBJECT", "bf"); !strings.Contains(got, "encoding:raw") {
		t.Fatalf("DEBUG OBJECT: %s", got)
	}
}

// TestBloom_FilterAtMaxBytesReloads lowers bloom.MaxBytes and grows a filter
// until BF.ADD fails to add a link, then checks the filter still survives
// every load path: DEBUG RELOAD (snapshot), DUMP/RESTORE and
// SCANDUMP/LOADCHUNK. The cap is a total on both sides, so whatever Add
// builds loads again.
func TestBloom_FilterAtMaxBytesReloads(t *testing.T) {
	old := bloom.MaxBytes
	// 100 items at 1% with growth 2: links of 144, 312 and 696 bytes fit,
	// a fourth of 1536 does not (it would under a per-link cap).
	bloom.MaxBytes = 144 + 312 + 696 + 1000
	t.Cleanup(func() { bloom.MaxBytes = old })
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "BF.RESERVE", "bf", "0.01", "100"),
	})
	full := false
	for i := 0; i < 100000 && !full; i++ {
		switch got := c.DoS("BF.ADD", "bf", strconv.Itoa(i)); got {
		case ":0", ":1":
		case "-ERR problem inserting into filter":
			full = true
		default:
			t.Fatalf("BF.ADD %d: %s", i, got)
		}
	}
	if !full {
		t.Fatal("the filter never reached MaxBytes")
	}
	debug := c.DoS("BF.DEBUG", "bf")
	if !strings.Contains(debug, "bytes:696") || strings.Contains(debug, "bytes:1536") {
		t.Fatalf("BF.DEBUG: %s", debug)
	}
	digest := c.DoS("DEBUG", "DIGEST")
	if got := c.DoS("DEBUG", "DIGEST"); got != digest {
		t.Fatalf("DEBUG DIGEST is not stable: %s vs %s", got, digest)
	}
	if got := c.DoS("DEBUG", "RELOAD"); got != "+OK" {
		t.Fatalf("DEBUG RELOAD: %s", got)
	}
	if got := c.DoS("BF.DEBUG", "bf"); got != debug {
		t.Fatalf("after reload: %s", got)
	}
	if got := c.DoS("DEBUG", "DIGEST"); got != digest {
		t.Fatalf("digest changed across reload: %s vs %s", got, digest)
	}
	v, err := c.Do("DUMP", "bf")
	if err != nil || v.Type != '$' || v.Null {
		t.Fatalf("DUMP: %v %v", v, err)
	}
	if got := c.DoS("RESTORE", "restored", "0", string(v.Str)); got != "+OK" {
		t.Fatalf("RESTORE: %s", got)
	}
	iter := "0"
	for {
		r, err := c.Do("BF.SCANDUMP", "bf", iter)
		if err != nil || len(r.Elems) != 2 {
			t.Fatalf("BF.SCANDUMP: %v %v", r, err)
		}
		if r.Elems[0].Int == 0 {
			break
		}
		iter = strconv.FormatInt(r.Elems[0].Int, 10)
		if got := c.DoS("BF.LOADCHUNK", "chunked", iter, string(r.Elems[1].Str)); got != "+OK" {
			t.Fatalf("BF.LOADCHUNK %s: %s", iter, got)
		}
	}
	for _, k := range []string{"restored", "chunked"} {
		if got := c.DoS("BF.DEBUG", k); got != debug {
			t.Fatalf("%s: %s", k, got)
		}
	}
}

func TestBloom_Config(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`*["bf-error-rate", "0.01"]`, "CONFIG", "GET", "bf-error-rate"),
		testutil.S(`*["bf-initial-size", "100"]`, "CONFIG", "GET", "bf-initial-size"),
		testutil.S(`*["bf-expansion-factor", "2"]`, "CONFIG", "GET", "bf-expansion-factor"),
	})
	// RedisBloom's test_config_bf_debug_stats: defaults and explicit
	// parameters build identical filters.
	c.DoS("BF.ADD", "d1", "foo")
	c.DoS("BF.RESERVE", "c1", "0.02", "200", "expansion", "3")
	c.DoS("BF.ADD", "c1", "foo")
	c.DoS("CONFIG", "SET", "bf-error-rate", "0.02", "bf-initial-size", "200", "bf-expansion-factor", "3")
	c.DoS("BF.ADD", "d2", "foo")
	c.DoS("BF.RESERVE", "c2", "0.01", "100", "expansion", "2")
	c.DoS("BF.ADD", "c2", "foo")
	if c.DoS("BF.DEBUG", "d1") != c.DoS("BF.DEBUG", "c2") || c.DoS("BF.DEBUG", "d2") != c.DoS("BF.DEBUG", "c1") {
		t.Fatal("config defaults do not match explicit parameters")
	}
	if c.DoS("BF.DEBUG", "d1") == c.DoS("BF.DEBUG", "d2") {
		t.Fatal("config change had no effect")
	}
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("-ERR CONFIG SET failed (possibly related to argument 'bf-error-rate') - Value for `bf-error-rate` must be in the range (0.000000, 1.000000)", "CONFIG", "SET", "bf-error-rate", "1"),
		testutil.S("-ERR CONFIG SET failed (possibly related to argument 'bf-initial-size') - Value for `bf-initial-size` must be in the range [1, 1073741824]", "CONFIG", "SET", "bf-initial-size", "4294967296"),
		testutil.S("-ERR CONFIG SET failed (possibly related to argument 'bf-expansion-factor') - Value for `bf-expansion-factor` must be in the range [0, 32768]", "CONFIG", "SET", "bf-expansion-factor", "-1"),
		testutil.S("+OK", "CONFIG", "SET", "bf-error-rate", "0.5"),
		testutil.S(`*["bf-error-rate", "0.25"]`, "CONFIG", "GET", "bf-error-rate"),
		testutil.S("+OK", "CONFIG", "SET", "bf-expansion-factor", "0"),
		testutil.S(":1", "BF.ADD", "d3", "x"),
		testutil.S("*[(nil)]", "BF.INFO", "d3", "EXPANSION"),
		testutil.S("-Nonscaling filters cannot expand", "BF.RESERVE", "d4", "0.01", "10", "EXPANSION", "2"),
	})
}

// TestBloom_CommandFlags checks the COMMAND INFO flags and ACL categories of
// every BF command against RedisBloom 8.4's registration (rebloom.c,
// RegisterCommand(ctx, name, cmd, mode, acl) with " bloom" appended to acl).
// The mode string sets the command flags; the acl string only sets ACL
// categories, so "fast" there (BF.RESERVE, BF.INFO, BF.CARD) is @fast, not
// the fast flag.
func TestBloom_CommandFlags(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	for _, w := range []struct{ name, flags, acl string }{
		{"bf.reserve", "*[+write, +denyoom, +module]", "*[+@write, +@fast, +@bloom]"},
		{"bf.add", "*[+write, +denyoom, +module]", "*[+@write, +@bloom]"},
		{"bf.madd", "*[+write, +denyoom, +module]", "*[+@write, +@bloom]"},
		{"bf.insert", "*[+write, +denyoom, +module]", "*[+@write, +@bloom]"},
		{"bf.exists", "*[+readonly, +module, +fast]", "*[+@read, +@bloom]"},
		{"bf.mexists", "*[+readonly, +module, +fast]", "*[+@read, +@bloom]"},
		{"bf.info", "*[+readonly, +module, +fast]", "*[+@read, +@fast, +@bloom]"},
		{"bf.card", "*[+readonly, +module, +fast]", "*[+@read, +@fast, +@bloom]"},
		{"bf.debug", "*[+readonly, +module, +fast]", "*[+@read, +@bloom]"},
		{"bf.scandump", "*[+readonly, +module, +fast]", "*[+@read, +@bloom]"},
		{"bf.loadchunk", "*[+write, +denyoom, +module]", "*[+@write, +@bloom]"},
	} {
		v, err := c.Do("COMMAND", "INFO", w.name)
		if err != nil || len(v.Elems) != 1 || len(v.Elems[0].Elems) < 7 {
			t.Fatalf("COMMAND INFO %s: %v %v", w.name, v, err)
		}
		info := v.Elems[0].Elems
		if got := testutil.Render(info[2], false); got != w.flags {
			t.Errorf("%s flags = %s, want %s", w.name, got, w.flags)
		}
		if got := testutil.Render(info[6], false); got != w.acl {
			t.Errorf("%s ACL categories = %s, want %s", w.name, got, w.acl)
		}
	}
}

// TestBloom_CommandIntrospection checks how COMMAND, ACL CAT, MODULE LIST,
// HELLO and INFO report the Bloom filter commands.
func TestBloom_CommandIntrospection(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`*[*["bf.add", :3, *[+write, +denyoom, +module], :1, :1, :1, *[+@write, +@bloom], *[], *[], *[]]]`, "COMMAND", "INFO", "bf.add"),
		testutil.S(`*[*["bf.reserve", :-4, *[+write, +denyoom, +module], :1, :1, :1, *[+@write, +@fast, +@bloom], *[], *[], *[]]]`, "COMMAND", "INFO", "BF.RESERVE"),
		testutil.S(`*[*["bf.exists", :3, *[+readonly, +module, +fast], :1, :1, :1, *[+@read, +@bloom], *[], *[], *[]]]`, "COMMAND", "INFO", "bf.exists"),
		testutil.S(`*[*["bf.debug", :-1, *[+readonly, +module, +fast], :1, :1, :1, *[+@read, +@bloom], *[], *[], *[]]]`, "COMMAND", "INFO", "bf.debug"),
		testutil.S(`*["bf.debug", *["group", "module", "module", "bf"]]`, "COMMAND", "DOCS", "bf.debug"),
	})
	list := func(args ...string) string { return testutil.Render(must(c.Do(args...)), true) }
	wantBF := `*["bf.add", "bf.card", "bf.debug", "bf.exists", "bf.info", "bf.insert", "bf.loadchunk", "bf.madd", "bf.mexists", "bf.reserve", "bf.scandump"]`
	// Module bf also holds the other RedisBloom types' commands, which sort
	// after the bf.* ones.
	if got := list("COMMAND", "LIST", "FILTERBY", "MODULE", "bf"); !strings.HasPrefix(got, strings.TrimSuffix(wantBF, "]")) {
		t.Errorf("FILTERBY MODULE bf: %s", got)
	}
	if got := list("COMMAND", "LIST", "FILTERBY", "ACLCAT", "bloom"); got != wantBF {
		t.Errorf("FILTERBY ACLCAT bloom: %s", got)
	}
	if got := list("ACL", "CAT", "bloom"); got != wantBF {
		t.Errorf("ACL CAT bloom: %s", got)
	}
	if got := c.DoS("ACL", "CAT"); !strings.Contains(got, `"scripting", "bloom"`) {
		t.Errorf("ACL CAT: %s", got)
	}
	if got := list("ACL", "CAT", "write"); strings.Contains(got, "bf.") && !strings.Contains(got, "bf.add") {
		t.Errorf("ACL CAT write: %s", got)
	}
	if got := list("ACL", "CAT", "slow"); strings.Contains(got, "bf.") {
		t.Errorf("module commands must not be implicitly @slow: %s", got)
	}
	// Other implemented modules (vectorset) are listed too.
	mod := `*["name", "bf", "ver", :80400, "path", "/usr/local/lib/redis/modules/redisbloom.so", "args", *[]]`
	if got := c.DoS("MODULE", "LIST"); !strings.HasPrefix(got, "*["+mod) {
		t.Errorf("MODULE LIST: %s", got)
	}
	if got := c.DoS("HELLO"); !strings.Contains(got, `"modules", *[`+mod) {
		t.Errorf("HELLO: %s", got)
	}
	if got := c.DoS("INFO", "modules"); !strings.Contains(got, "module:name=bf,ver=80400,api=1,filters=0,usedby=[],using=[],options=[handle-io-errors]") {
		t.Errorf("INFO modules: %s", got)
	}
	if got := c.DoS("COMMAND", "GETKEYS", "BF.MADD", "k", "a", "b"); got != `*["k"]` {
		t.Errorf("GETKEYS: %s", got)
	}
}

// must returns v, failing the program on err; for test helpers only.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestBloom_MultiExecAndLua(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "MULTI"),
		testutil.S("+QUEUED", "BF.RESERVE", "bf", "0.01", "10"),
		testutil.S("+QUEUED", "BF.MADD", "bf", "a", "b"),
		testutil.S("+QUEUED", "BF.EXISTS", "bf", "a"),
		testutil.S("+QUEUED", "BF.ADD", "str", "x"),
		testutil.S(`*[+OK, *[:1, :1], :1, :1]`, "EXEC"),
		testutil.S(":1", "EVAL", "return redis.call('BF.ADD', KEYS[1], ARGV[1])", "1", "lua", "x"),
		testutil.S(":0", "EVAL", "return redis.call('BF.ADD', KEYS[1], ARGV[1])", "1", "lua", "x"),
		testutil.S(`*[:1, :0]`, "EVAL", "return redis.call('BF.MEXISTS', KEYS[1], 'x', 'y')", "1", "lua"),
		testutil.S(`"MBbloom--"`, "EVAL", "return redis.call('TYPE', KEYS[1])['ok']", "1", "lua"),
	})
}

func TestBloom_ReplicationAndAOF(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	m.DoS("BF.RESERVE", "pre", "0.001", "50")
	m.DoS(bfArgs(200, "BF.MADD", "pre")...)

	dir := t.TempDir()
	rs, r := startAOFServer(t, dir)
	host, port, _ := net.SplitHostPort(maddr)
	if got := r.DoS("REPLICAOF", host, port); got != "+OK" {
		t.Fatalf("REPLICAOF: %s", got)
	}
	waitDBSize(t, r, 1)
	// Writes after the full sync arrive as the commands themselves.
	m.DoS("BF.ADD", "post", "x")
	m.DoS("BF.INSERT", "post", "CAPACITY", "5", "ITEMS", "y", "z")
	m.DoS("BF.MADD", "pre", "extra1", "extra2")
	waitDBSize(t, r, 2)
	want := map[string]string{"pre": m.DoS("BF.DEBUG", "pre"), "post": m.DoS("BF.DEBUG", "post")}
	deadline := time.Now().Add(10 * time.Second)
	for k, w := range want {
		for r.DoS("BF.DEBUG", k) != w {
			if time.Now().After(deadline) {
				t.Fatalf("replica %s: %s, want %s", k, r.DoS("BF.DEBUG", k), w)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if got := r.DoS("BF.ADD", "post", "w"); !strings.HasPrefix(got, "-READONLY") {
		t.Fatalf("write on replica: %s", got)
	}
	if err := rs.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	// The replica's AOF (full-sync preamble plus the command stream) brings
	// back the same filters.
	_, r = startAOFServer(t, dir)
	for k, w := range want {
		if got := r.DoS("BF.DEBUG", k); got != w {
			t.Errorf("after AOF reload %s: %s, want %s", k, got, w)
		}
	}
}

func TestBloom_NoKeyspaceEvents(t *testing.T) {
	_, mk := newSession(t)
	sub, w := mk(), mk()
	expectReply(t, w, "+OK", "CONFIG", "SET", "notify-keyspace-events", "KEA")
	expectReply(t, sub, `*["psubscribe", "__key*__:*", :1]`, "PSUBSCRIBE", "__key*__:*")
	// RedisBloom 8.4 emits no keyspace events of its own.
	expectReply(t, w, ":1", "BF.ADD", "bf", "x")
	expectReply(t, w, "+OK", "BF.RESERVE", "bf2", "0.01", "10")
	sessionNoPush(t, sub)
	// Generic commands still notify.
	expectReply(t, w, ":1", "DEL", "bf")
	if g, want := sessionPush(t, sub), `*["pmessage", "__key*__:*", "__keyspace@0__:bf", "del"]`; g != want {
		t.Fatalf("got %s want %s", g, want)
	}
}

func TestBloom_BGSaveCopyOnWrite(t *testing.T) {
	dir := t.TempDir()
	_, addr := testutil.StartServer(t, func(c *config.Config) { c.Dir = dir })
	c := testutil.MustDial(t, addr)
	c.DoS(bfArgs(1000, "BF.MADD", "bf")...)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w := testutil.MustDial(t, addr)
		for i := range 300 {
			w.DoS("BF.ADD", "bf", "w"+strconv.Itoa(i))
		}
	}()
	for range 5 {
		c.DoS("BGSAVE")
		time.Sleep(5 * time.Millisecond)
	}
	<-done
	if got := c.DoS("BF.CARD", "bf"); got == ":0" {
		t.Fatal("filter lost")
	}
}
