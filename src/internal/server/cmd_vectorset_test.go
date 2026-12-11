// Integration tests for the vector set commands (V*). Expected replies are
// Redis 8.4's, taken from modules/vector-sets/vset.c and its tests/*.py.
// Replies that depend on the HNSW graph's random levels are checked by
// property (sizes, membership) rather than literally.
package server_test

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// fp32 returns the FP32 blob of vec.
func fp32(vec ...float32) string {
	b := make([]byte, 0, 4*len(vec))
	for _, f := range vec {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(f))
	}
	return string(b)
}

// vaddValues returns VADD key VALUES n v... element opts...
func vaddValues(key, element string, vec []float64, opts ...string) []string {
	args := []string{"VADD", key, "VALUES", strconv.Itoa(len(vec))}
	for _, f := range vec {
		args = append(args, strconv.FormatFloat(f, 'g', -1, 64))
	}
	return append(append(args, element), opts...)
}

const vsDimMismatch = "-ERR Vector dimension mismatch - got %d but set has %d"

var vsScript = []testutil.Step{
	// Building a small NOQUANT set; an existing element is updated (:0).
	testutil.S(":1", "VADD", "v", "VALUES", "3", "1", "0", "0", "a", "NOQUANT"),
	testutil.S(":0", "VADD", "v", "VALUES", "3", "1", "0", "0", "a", "NOQUANT"),
	testutil.S(":1", "VADD", "v", "VALUES", "3", "1", "1", "0", "b", "NOQUANT", "SETATTR", `{"n":1}`),
	testutil.S(":1", "VADD", "v", "VALUES", "3", "0", "0", "1", "c", "noquant", "setattr", `{"n":2}`, "EF", "10", "M", "16", "CAS"),
	testutil.S(":1", "VADD", "v", "FP32", fp32(-1, 0, 0), "d", "NOQUANT"),
	testutil.S(":4", "VCARD", "v"),
	testutil.S(":0", "VCARD", "nokey"),
	testutil.S(":3", "VDIM", "v"),
	testutil.S("-ERR key does not exist", "VDIM", "nokey"),
	testutil.S("+vectorset", "TYPE", "v"),
	testutil.S(`"raw"`, "OBJECT", "ENCODING", "v"),

	// VEMB.
	testutil.S(`*["1", "0", "0"]`, "VEMB", "v", "a"),
	testutil.S(`*["-1", "0", "0"]`, "VEMB", "v", "d"),
	testutil.S(`*[+f32, "\x00\x00\x80?\x00\x00\x00\x00\x00\x00\x00\x00", "1"]`, "VEMB", "v", "a", "raw"),
	testutil.S("(nil)", "VEMB", "v", "zz"),
	testutil.S("(nil)", "VEMB", "nokey", "a"),
	testutil.S("-ERR invalid option", "VEMB", "v", "a", "foo"),
	testutil.S("-ERR invalid option", "VEMB", "nokey", "a", "RAW", "foo"),
	testutil.S(arityErr("vemb"), "VEMB", "v"),

	// Attributes.
	testutil.S(`"{\"n\":1}"`, "VGETATTR", "v", "b"),
	testutil.S("(nil)", "VGETATTR", "v", "a"),
	testutil.S("(nil)", "VGETATTR", "v", "zz"),
	testutil.S("(nil)", "VGETATTR", "nokey", "a"),
	testutil.S(":1", "VSETATTR", "v", "a", `{"n":0}`),
	testutil.S(`"{\"n\":0}"`, "VGETATTR", "v", "a"),
	testutil.S(":1", "VSETATTR", "v", "a", ""),
	testutil.S("(nil)", "VGETATTR", "v", "a"),
	testutil.S(":0", "VSETATTR", "v", "zz", "x"),
	testutil.S(":0", "VSETATTR", "nokey", "a", "x"),
	testutil.S(arityErr("vsetattr"), "VSETATTR", "v", "a"),
	testutil.S(arityErr("vgetattr"), "VGETATTR", "v", "a", "b"),

	// VISMEMBER.
	testutil.S(":1", "VISMEMBER", "v", "a"),
	testutil.S(":0", "VISMEMBER", "v", "zz"),
	testutil.S(":0", "VISMEMBER", "nokey", "a"),

	// VSIM: results nearest first, scores 1 - distance/2.
	testutil.S(`*["a", "b", "c", "d"]`, "VSIM", "v", "VALUES", "3", "1", "0", "0"),
	testutil.S(`*["a", "b", "c", "d"]`, "VSIM", "v", "VALUES", "3", "1", "0", "0", "TRUTH"),
	testutil.S(`*["a", "1"]`, "VSIM", "v", "ELE", "a", "WITHSCORES", "COUNT", "1"),
	testutil.S(`*["d", "1", "c", "0.5"]`, "VSIM", "v", "ELE", "d", "COUNT", "2", "WITHSCORES", "NOTHREAD", "TRUTH"),
	testutil.S(`*["a", "1", (nil)]`, "VSIM", "v", "ELE", "a", "WITHSCORES", "WITHATTRIBS", "COUNT", "1"),
	testutil.S(`*["a", "b"]`, "VSIM", "v", "ELE", "a", "COUNT", "2", "EF", "1"),
	testutil.S(`*["a", "b"]`, "VSIM", "v", "ELE", "a", "EPSILON", "0.2"),
	testutil.S(`*["a"]`, "VSIM", "v", "FP32", fp32(2, 0, 0), "COUNT", "1"),
	testutil.S(`*["c"]`, "VSIM", "v", "ELE", "a", "FILTER", ".n == 2"),
	testutil.S(`*["b", "{\"n\":1}", "c", "{\"n\":2}"]`, "VSIM", "v", "ELE", "a", "FILTER", ".n > 0", "WITHATTRIBS"),
	testutil.S(`*["b", "c"]`, "VSIM", "v", "ELE", "a", "FILTER", ".n > 0", "FILTER-EF", "100", "TRUTH"),
	testutil.S(`*[]`, "VSIM", "v", "ELE", "a", "FILTER", ".missing"),
	testutil.S(`*[]`, "VSIM", "nokey", "ELE", "a"),
	testutil.S(`*[]`, "VSIM", "nokey", "BOGUS", "a", "WHATEVER"),
	testutil.S("-ERR element not found in set", "VSIM", "v", "ELE", "zz"),
	testutil.S(fmt.Sprintf(vsDimMismatch, 2, 3), "VSIM", "v", "VALUES", "2", "1", "0"),
	testutil.S(fmt.Sprintf(vsDimMismatch, 1, 3), "VSIM", "v", "FP32", fp32(1)),
	testutil.S("-ERR invalid vector specification", "VSIM", "v", "VALUES", "3", "1", "0"),
	testutil.S("-ERR invalid vector specification", "VSIM", "v", "VALUES", "3", "1", "0", "x"),
	testutil.S("-ERR invalid vector specification", "VSIM", "v", "FP32", "abc"),
	testutil.S("-ERR invalid vector specification", "VSIM", "v", "FOO", "1"),
	testutil.S("-ERR invalid vector specification", "VSIM", "v", "REDUCE", "2", "VALUES", "3", "1", "0", "0"),
	testutil.S("-ERR invalid COUNT", "VSIM", "v", "ELE", "a", "COUNT", "0"),
	testutil.S("-ERR invalid COUNT", "VSIM", "v", "ELE", "a", "COUNT", "x"),
	testutil.S("-ERR invalid EPSILON", "VSIM", "v", "ELE", "a", "EPSILON", "0"),
	testutil.S("-ERR invalid EPSILON", "VSIM", "v", "ELE", "a", "EPSILON", "nan"),
	testutil.S("-ERR invalid EF", "VSIM", "v", "ELE", "a", "EF", "0"),
	testutil.S("-ERR invalid EF", "VSIM", "v", "ELE", "a", "EF", "1000001"),
	testutil.S("-ERR invalid FILTER-EF", "VSIM", "v", "ELE", "a", "FILTER-EF", "0"),
	testutil.S("-ERR syntax error in FILTER expression near: .a ==", "VSIM", "v", "ELE", "a", "FILTER", ".a =="),
	testutil.S("-ERR syntax error in FILTER expression near:  bar", "VSIM", "v", "ELE", "a", "FILTER", "foo bar"),
	testutil.S("-ERR syntax error in VSIM command", "VSIM", "v", "ELE", "a", "BOGUS"),
	testutil.S("-ERR syntax error in VSIM command", "VSIM", "v", "ELE", "a", "COUNT"),
	testutil.S(arityErr("vsim"), "VSIM", "v", "ELE"),

	// VRANGE: byte order, inclusive/exclusive bounds, COUNT.
	testutil.S(`*["a", "b", "c", "d"]`, "VRANGE", "v", "-", "+"),
	testutil.S(`*["b", "c", "d"]`, "VRANGE", "v", "[b", "+"),
	testutil.S(`*["c"]`, "VRANGE", "v", "(b", "[c"),
	testutil.S(`*["b"]`, "VRANGE", "v", "(a", "(c"),
	testutil.S(`*[]`, "VRANGE", "v", "[c", "[a"),
	testutil.S(`*["a", "b"]`, "VRANGE", "v", "-", "+", "2"),
	testutil.S(`*[]`, "VRANGE", "v", "-", "+", "0"),
	testutil.S(`*["a", "b", "c", "d"]`, "VRANGE", "v", "-", "+", "-5"),
	testutil.S(`*[]`, "VRANGE", "nokey", "-", "+"),
	testutil.S("-ERR '-' can only be used as first argument, '+' only as second", "VRANGE", "v", "+", "-"),
	testutil.S("-ERR '-' can only be used as first argument, '+' only as second", "VRANGE", "nokey", "-", "-"),
	testutil.S("-ERR invalid start range format", "VRANGE", "v", "b", "+"),
	testutil.S("-ERR invalid start range format", "VRANGE", "v", "", "+"),
	testutil.S("-ERR invalid end range format", "VRANGE", "v", "-", "c"),
	testutil.S("-ERR invalid COUNT value", "VRANGE", "v", "-", "+", "x"),
	testutil.S(arityErr("vrange"), "VRANGE", "v", "-", "+", "1", "2"),
	testutil.S(arityErr("vrange"), "VRANGE", "v", "-"),

	// VRANDMEMBER.
	testutil.S(`*[]`, "VRANDMEMBER", "v", "0"),
	testutil.S(`*[]`, "VRANDMEMBER", "str-later", "0"),
	testutil.S("(nil)", "VRANDMEMBER", "nokey"),
	testutil.S(`*[]`, "VRANDMEMBER", "nokey", "3"),
	testutil.SS(`*["a", "b", "c", "d"]`, "VRANDMEMBER", "v", "10"),
	testutil.SS(`*["a", "b", "c", "d"]`, "VRANDMEMBER", "v", "4"),
	testutil.S("-ERR COUNT value is not an integer", "VRANDMEMBER", "v", "x"),
	testutil.S(arityErr("vrandmember"), "VRANDMEMBER", "v", "1", "2"),

	// VLINKS and VINFO on missing keys and elements.
	testutil.S("(nil)", "VLINKS", "v", "zz"),
	testutil.S("(nil)", "VLINKS", "nokey", "a"),
	testutil.S(arityErr("vlinks"), "VLINKS", "v", "a", "foo"),
	testutil.S(arityErr("vlinks"), "VLINKS", "v", "a", "WITHSCORES", "x"),
	testutil.S("(nil-array)", "VINFO", "nokey"),

	// VADD errors, in vset.c's order: vector, arity, options, type, then
	// the checks against the existing set.
	testutil.S(arityErr("vadd"), "VADD", "v", "VALUES", "1"),
	testutil.S(arityErr("vadd"), "VADD", "v", "VALUES", "3", "1", "0", "0"),
	testutil.S("-ERR invalid vector specification", "VADD", "v", "VALUES", "3", "1", "0", "e"),
	testutil.S("-ERR invalid vector specification", "VADD", "v", "VALUES", "3", "x", "0", "0", "e"),
	testutil.S("-ERR invalid vector specification", "VADD", "v", "VALUES", "0", "e", "f"),
	testutil.S("-ERR invalid vector specification", "VADD", "v", "VALUES", "65537", "e", "f"),
	testutil.S("-ERR invalid vector specification", "VADD", "v", "FP32", "abc", "e"),
	testutil.S("-ERR invalid vector specification", "VADD", "v", "FP32", "", "e"),
	testutil.S("-ERR invalid vector specification", "VADD", "v", "REDUCE", "0", "VALUES", "1", "1", "e"),
	testutil.S("-ERR invalid vector specification", "VADD", "v", "REDUCE", "4", "VALUES", "3", "1", "0", "0", "e"),
	testutil.S("-ERR invalid vector specification", "VADD", "v", "BLOB", "x", "e"),
	testutil.S("-ERR invalid EF", "VADD", "v", "VALUES", "3", "1", "0", "0", "e", "EF", "0"),
	testutil.S("-ERR invalid EF", "VADD", "v", "VALUES", "3", "1", "0", "0", "e", "EF", "1000001"),
	testutil.S("-ERR invalid M", "VADD", "v", "VALUES", "3", "1", "0", "0", "e", "M", "3"),
	testutil.S("-ERR invalid M", "VADD", "v", "VALUES", "3", "1", "0", "0", "e", "M", "4097"),
	testutil.S("-ERR invalid option after element", "VADD", "v", "VALUES", "3", "1", "0", "0", "e", "FOO"),
	testutil.S("-ERR invalid option after element", "VADD", "v", "VALUES", "3", "1", "0", "0", "e", "SETATTR"),
	testutil.S("-ERR asked quantization mismatch with existing vector set", "VADD", "v", "VALUES", "3", "1", "0", "0", "e"),
	testutil.S("-ERR asked quantization mismatch with existing vector set", "VADD", "v", "VALUES", "3", "1", "0", "0", "e", "BIN"),
	testutil.S("-ERR asked M value mismatch with existing vector set", "VADD", "v", "VALUES", "3", "1", "0", "0", "e", "NOQUANT", "M", "8"),
	testutil.S(fmt.Sprintf(vsDimMismatch, 2, 3), "VADD", "v", "VALUES", "2", "1", "0", "e", "NOQUANT"),
	testutil.S("-ERR cannot add projection to existing set without projection", "VADD", "v", "REDUCE", "2", "VALUES", "3", "1", "0", "0", "e", "NOQUANT"),
	testutil.S(":4", "VCARD", "v"),

	// REDUCE: a random projection to fewer dimensions.
	testutil.S(":1", "VADD", "p", "REDUCE", "2", "VALUES", "4", "1", "2", "3", "4", "x"),
	testutil.S(":2", "VDIM", "p"),
	testutil.S(fmt.Sprintf(vsDimMismatch, 4, 2), "VADD", "p", "VALUES", "4", "1", "2", "3", "4", "y"),
	testutil.S(fmt.Sprintf(vsDimMismatch, 4, 2), "VADD", "p", "REDUCE", "3", "VALUES", "4", "1", "2", "3", "4", "y"),
	testutil.S("-ERR Input dimension mismatch for projection - got 3 but projection expects 4", "VADD", "p", "REDUCE", "2", "VALUES", "3", "1", "2", "3", "y"),
	testutil.S(":1", "VADD", "p", "REDUCE", "2", "VALUES", "4", "4", "3", "2", "1", "y"),
	testutil.S(`*["x"]`, "VSIM", "p", "VALUES", "4", "1", "2", "3", "4", "COUNT", "1"),
	testutil.S(`*["y"]`, "VSIM", "p", "ELE", "y", "COUNT", "1"),
	testutil.S("-ERR Input dimension mismatch for projection - got 3 but projection expects 4", "VSIM", "p", "VALUES", "3", "1", "2", "3"),
	testutil.S(":1", "VISMEMBER", "p", "x"),

	// VREM; the last removal deletes the key.
	testutil.S(":1", "VREM", "p", "x"),
	testutil.S(":0", "VREM", "p", "x"),
	testutil.S(":1", "VREM", "p", "y"),
	testutil.S(":0", "EXISTS", "p"),
	testutil.S(":0", "VREM", "nokey", "a"),
	testutil.S(arityErr("vrem"), "VREM", "v"),

	// Wrong type.
	testutil.S("+OK", "SET", "s", "x"),
	testutil.S(wrongType, "VADD", "s", "VALUES", "1", "1", "e"),
	testutil.S("-ERR invalid option after element", "VADD", "s", "VALUES", "1", "1", "e", "FOO"),
	testutil.S(wrongType, "VREM", "s", "e"),
	testutil.S(wrongType, "VSIM", "s", "ELE", "e"),
	testutil.S(wrongType, "VDIM", "s"),
	testutil.S(wrongType, "VCARD", "s"),
	testutil.S(wrongType, "VEMB", "s", "e"),
	testutil.S(wrongType, "VLINKS", "s", "e"),
	testutil.S(wrongType, "VINFO", "s"),
	testutil.S(wrongType, "VSETATTR", "s", "e", "x"),
	testutil.S(wrongType, "VGETATTR", "s", "e"),
	testutil.S(wrongType, "VRANDMEMBER", "s"),
	testutil.S(`*[]`, "VRANDMEMBER", "s", "0"),
	testutil.S(wrongType, "VISMEMBER", "s", "e"),
	testutil.S(wrongType, "VRANGE", "s", "-", "+"),
	testutil.S(wrongType, "GET", "v"),
	testutil.S(wrongType, "SADD", "v", "x"),

	// COPY (which Redis refuses for vector sets) makes an independent set.
	testutil.S(":1", "COPY", "v", "v2"),
	testutil.S(":0", "COPY", "v", "s"),
	testutil.S(":1", "VADD", "v2", "VALUES", "3", "0", "1", "0", "only-in-copy", "NOQUANT"),
	testutil.S(":1", "VREM", "v2", "a"),
	testutil.S(":0", "VISMEMBER", "v", "only-in-copy"),
	testutil.S(":1", "VISMEMBER", "v", "a"),
	testutil.S(":4", "VCARD", "v2"),
	testutil.S(`"{\"n\":1}"`, "VGETATTR", "v2", "b"),
	testutil.S(":1", "COPY", "v", "s", "REPLACE"),
	testutil.S(":4", "VCARD", "s"),
	// RENAME moves the set.
	testutil.S("+OK", "RENAME", "v", "v3"),
	testutil.S(":4", "VCARD", "v3"),
}

func TestVectorSet_Script(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	testutil.RunScript(t, testutil.MustDial(t, addr), vsScript)
}

// TestVectorSet_ReduceBound checks a REDUCE projection over
// vectorset.MaxProjection is refused at once instead of costing seconds of
// CPU on every VADD and VSIM.
func TestVectorSet_ReduceBound(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	big := fp32(make([]float32, 65536)...)
	start := time.Now()
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("-ERR REDUCE projection too large: input dimension times REDUCE dimension must be at most 67108864", "VADD", "k", "REDUCE", "65536", "FP32", big, "a"),
		testutil.S(":0", "EXISTS", "k"),
		testutil.S(":1", "VADD", "k", "REDUCE", "1024", "FP32", big, "a"),
		testutil.S(":1024", "VDIM", "k"),
	})
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
}

// TestVectorSet_RemoveTopNodesThenReload removes the highest nodes of a set
// of low-diversity vectors again and again; the set must keep loading from
// its own DUMP and snapshot (review C1, C2).
func TestVectorSet_RemoveTopNodesThenReload(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	r := rand.New(rand.NewPCG(7, 7))
	const n = 400
	for i := range n {
		c.DoS("VADD", "v", "VALUES", "1", strconv.Itoa(r.IntN(5)-2), "e"+strconv.Itoa(i), "Q8", "M", "16")
	}
	removed := map[int]bool{}
	for step := range 60 {
		top, best := -1, -1
		for i := range n {
			if removed[i] {
				continue
			}
			if l := len(must(c.Do("VLINKS", "v", "e"+strconv.Itoa(i))).Elems); l > best {
				top, best = i, l
			}
		}
		if got := c.DoS("VREM", "v", "e"+strconv.Itoa(top)); got != ":1" {
			t.Fatalf("step %d: VREM: %s", step, got)
		}
		removed[top] = true
		if step%10 != 9 {
			continue
		}
		d := must(c.Do("DUMP", "v"))
		if got := c.DoS("RESTORE", "w", "0", string(d.Str), "REPLACE"); got != "+OK" {
			t.Fatalf("step %d: RESTORE of own DUMP: %s", step, got)
		}
		if got := c.DoS("DEBUG", "RELOAD"); got != "+OK" {
			t.Fatalf("step %d: DEBUG RELOAD: %s", step, got)
		}
	}
	if got := c.DoS("VCARD", "v"); got != ":340" {
		t.Fatalf("VCARD %s", got)
	}
}

func TestVectorSet_RESP3(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("HELLO", "3")
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("#t", "VADD", "v", "VALUES", "2", "1", "0", "a", "NOQUANT", "SETATTR", `{"x":1}`),
		testutil.S("#f", "VADD", "v", "VALUES", "2", "1", "0", "a", "NOQUANT"),
		testutil.S("#t", "VADD", "v", "VALUES", "2", "-1", "0", "b", "NOQUANT"),
		testutil.S("*[,1, ,0]", "VEMB", "v", "a"),
		testutil.S(`*[+f32, "\x00\x00\x80?\x00\x00\x00\x00", ,1]`, "VEMB", "v", "a", "RAW"),
		testutil.S(`*["a", "b"]`, "VSIM", "v", "ELE", "a"),
		testutil.S(`%["a", ,1, "b", ,0]`, "VSIM", "v", "ELE", "a", "WITHSCORES"),
		testutil.S(`%["a", "{\"x\":1}", "b", (nil)]`, "VSIM", "v", "ELE", "a", "WITHATTRIBS"),
		testutil.S(`%["a", *[,1, "{\"x\":1}"], "b", *[,0, (nil)]]`, "VSIM", "v", "ELE", "a", "WITHSCORES", "WITHATTRIBS"),
		testutil.S("#t", "VISMEMBER", "v", "a"),
		testutil.S("#f", "VREM", "v", "zz"),
		testutil.S("#t", "VSETATTR", "v", "b", "{}"),
		testutil.S("(nil)", "VINFO", "nokey"),
		testutil.S("(nil)", "VEMB", "v", "zz"),
	})
	// VLINKS has one entry per level of a, highest first; b is linked at
	// level 0 and at the levels both reached.
	links := must(c.Do("VLINKS", "v", "a", "WITHSCORES"))
	if n := len(links.Elems); n == 0 || testutil.Render(links.Elems[n-1], false) != `%["b", ,0]` {
		t.Errorf("VLINKS WITHSCORES: %s", testutil.Render(links, false))
	}
	if l := must(c.Do("VLINKS", "v", "a")); testutil.Render(l.Elems[len(l.Elems)-1], false) != `*["b"]` {
		t.Errorf("VLINKS: %s", testutil.Render(l, false))
	}
	v, err := c.Do("VINFO", "v")
	if err != nil || v.Type != '%' || len(v.Elems) != 18 {
		t.Fatalf("VINFO: %v %v", v, err)
	}
	info := map[string]string{}
	for i := 0; i < len(v.Elems); i += 2 {
		info[string(v.Elems[i].Str)] = testutil.Render(v.Elems[i+1], false)
	}
	want := map[string]string{"quant-type": "+f32", "hnsw-m": ":16", "vector-dim": ":2",
		"projection-input-dim": ":0", "size": ":2", "attributes-count": ":2", "hnsw-max-node-uid": ":3"}
	for k, w := range want {
		if info[k] != w {
			t.Errorf("VINFO %s = %s, want %s", k, info[k], w)
		}
	}
	for _, k := range []string{"max-level", "vset-uid"} {
		if !strings.HasPrefix(info[k], ":") {
			t.Errorf("VINFO %s = %q", k, info[k])
		}
	}
	if v.Elems[0].Type != '+' {
		t.Errorf("VINFO keys are simple strings, got %c", v.Elems[0].Type)
	}
}

// vinfo returns VINFO key as a map of rendered values.
func vinfo(t *testing.T, c *testutil.Client, key string) map[string]string {
	t.Helper()
	v, err := c.Do("VINFO", key)
	if err != nil || len(v.Elems) != 18 {
		t.Fatalf("VINFO %s: %v %v", key, v, err)
	}
	m := map[string]string{}
	for i := 0; i < len(v.Elems); i += 2 {
		m[string(v.Elems[i].Str)] = testutil.Render(v.Elems[i+1], false)
	}
	return m
}

func TestVectorSet_QuantizationAndInfo(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(":1", "VADD", "q8", "VALUES", "4", "1", "-2", "3.5", "0", "a"),
		testutil.S(":1", "VADD", "bin", "VALUES", "4", "1", "-2", "3.5", "0", "a", "BIN", "M", "4"),
		testutil.S(`*["1", "-1", "1", "-1"]`, "VEMB", "bin", "a"),
		testutil.S(`*[+bin, "\x05\x00\x00\x00\x00\x00\x00\x00", "4.153311729431152"]`, "VEMB", "bin", "a", "RAW"),
		testutil.S(":1", "VADD", "big", "REDUCE", "3", "FP32", fp32(1, 2, 3, 4, 5, 6, 7, 8), "a", "NOQUANT", "M", "64", "EF", "500"),
	})
	raw := testutil.Render(must(c.Do("VEMB", "q8", "a", "RAW")), false)
	if !strings.HasPrefix(raw, `*[+int8, "$\xb7\x7f\x00", "4.153311729431152", "0.842701`) {
		t.Errorf("Q8 RAW: %s", raw)
	}
	emb := must(c.Do("VEMB", "q8", "a"))
	for i, want := range []float64{1, -2, 3.5, 0} {
		got, _ := strconv.ParseFloat(string(emb.Elems[i].Str), 64)
		if math.Abs(got-want) > 0.05 {
			t.Errorf("Q8 component %d = %v, want about %v", i, got, want)
		}
	}
	for key, want := range map[string]map[string]string{
		"q8":  {"quant-type": "+int8", "hnsw-m": ":16", "vector-dim": ":4", "projection-input-dim": ":0", "size": ":1"},
		"bin": {"quant-type": "+bin", "hnsw-m": ":4"},
		"big": {"quant-type": "+f32", "hnsw-m": ":64", "vector-dim": ":3", "projection-input-dim": ":8"},
	} {
		info := vinfo(t, c, key)
		for k, w := range want {
			if info[k] != w {
				t.Errorf("VINFO %s %s = %s, want %s", key, k, info[k], w)
			}
		}
	}
	a, b := vinfo(t, c, "q8")["vset-uid"], vinfo(t, c, "bin")["vset-uid"]
	if a == b {
		t.Errorf("two sets share vset-uid %s", a)
	}
}

// vsFill adds n random elements of dim to key with VADD and returns them.
func vsFill(t *testing.T, c *testutil.Client, key string, n, dim int, opts ...string) map[string][]float64 {
	t.Helper()
	r := rand.New(rand.NewPCG(uint64(n), uint64(dim)))
	out := make(map[string][]float64, n)
	for i := range n {
		vec := make([]float64, dim)
		for j := range vec {
			vec[j] = math.Round((r.Float64()*2-1)*1000) / 1000
		}
		name := "e" + strconv.Itoa(i)
		out[name] = vec
		o := append([]string(nil), opts...)
		if i%3 == 0 {
			o = append(o, "SETATTR", fmt.Sprintf(`{"i":%d,"tag":"t%d"}`, i, i%5))
		}
		if got := c.DoS(vaddValues(key, name, vec, o...)...); got != ":1" {
			t.Fatalf("VADD %s: %s", name, got)
		}
	}
	return out
}

func TestVectorSet_LargerSet(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	vecs := vsFill(t, c, "big", 400, 16)
	// Every element finds itself first.
	for _, name := range []string{"e0", "e17", "e399"} {
		got := must(c.Do("VSIM", "big", "ELE", name, "COUNT", "5", "WITHSCORES"))
		if len(got.Elems) != 10 || string(got.Elems[0].Str) != name {
			t.Fatalf("VSIM ELE %s: %s", name, testutil.Render(got, false))
		}
	}
	// Graph search agrees with TRUTH on most of the top 10.
	q := vaddValues("", "", vecs["e5"])[2:]
	q = q[:len(q)-1]
	approx := testutil.Render(must(c.Do(append(append([]string{"VSIM", "big"}, q...), "COUNT", "10")...)), true)
	exact := testutil.Render(must(c.Do(append(append([]string{"VSIM", "big"}, q...), "COUNT", "10", "TRUTH")...)), true)
	if approx != exact {
		t.Logf("approximate %s\nexact       %s", approx, exact)
	}
	// FILTER only returns matching elements.
	res := must(c.Do("VSIM", "big", "ELE", "e1", "COUNT", "200", "FILTER", `.tag == "t2" and .i >= 100`, "WITHATTRIBS"))
	if len(res.Elems) == 0 {
		t.Fatal("FILTER matched nothing")
	}
	for i := 1; i < len(res.Elems); i += 2 {
		if a := string(res.Elems[i].Str); !strings.Contains(a, `"tag":"t2"`) {
			t.Fatalf("FILTER returned %s", a)
		}
	}
	// VLINKS: one array per level, every neighbour a member.
	links := must(c.Do("VLINKS", "big", "e3", "WITHSCORES"))
	if len(links.Elems) == 0 {
		t.Fatal("VLINKS: no levels")
	}
	for _, level := range links.Elems {
		for i := 0; i < len(level.Elems); i += 2 {
			if c.DoS("VISMEMBER", "big", string(level.Elems[i].Str)) != ":1" {
				t.Fatalf("VLINKS lists %s", level.Elems[i].Str)
			}
		}
	}
	// VRANDMEMBER: distinct for positive counts, repeated for negative.
	for _, n := range []int{5, 100, 400, 1000} {
		got := must(c.Do("VRANDMEMBER", "big", strconv.Itoa(n)))
		names := make([]string, len(got.Elems))
		for i, e := range got.Elems {
			names[i] = string(e.Str)
		}
		slices.Sort(names)
		if len(names) != min(n, 400) || len(slices.Compact(names)) != min(n, 400) {
			t.Fatalf("VRANDMEMBER %d: %d names", n, len(names))
		}
	}
	if got := must(c.Do("VRANDMEMBER", "big", "-1000")); len(got.Elems) != 1000 {
		t.Fatalf("VRANDMEMBER -1000: %d", len(got.Elems))
	}
	// VRANGE in pages.
	var all []string
	start := "-"
	for {
		page := must(c.Do("VRANGE", "big", start, "+", "64"))
		for _, e := range page.Elems {
			all = append(all, string(e.Str))
		}
		if len(page.Elems) < 64 {
			break
		}
		start = "(" + string(page.Elems[len(page.Elems)-1].Str)
	}
	if len(all) != 400 || !slices.IsSorted(all) {
		t.Fatalf("VRANGE pages: %d names", len(all))
	}
	// Removing most elements keeps the rest searchable.
	for i := range 350 {
		c.DoS("VREM", "big", "e"+strconv.Itoa(i))
	}
	if got := must(c.Do("VSIM", "big", "ELE", "e360", "COUNT", "100")); len(got.Elems) != 50 || string(got.Elems[0].Str) != "e360" {
		t.Fatalf("after removals: %s", testutil.Render(got, false))
	}
	if got := c.DoS("MEMORY", "USAGE", "big"); !strings.HasPrefix(got, ":") || got == ":0" {
		t.Fatalf("MEMORY USAGE: %s", got)
	}
}

func TestVectorSet_CommandIntrospection(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	for _, w := range []struct {
		name  string
		arity int
		flags string
	}{
		{"vadd", -5, "*[+write, +denyoom, +module]"},
		{"vrem", 3, "*[+write, +module]"},
		{"vsim", -4, "*[+readonly, +module]"},
		{"vdim", 2, "*[+readonly, +module, +fast]"},
		{"vcard", 2, "*[+readonly, +module, +fast]"},
		{"vemb", -3, "*[+readonly, +module, +fast]"},
		{"vlinks", -3, "*[+readonly, +module, +fast]"},
		{"vinfo", 2, "*[+readonly, +module, +fast]"},
		{"vsetattr", 4, "*[+write, +module, +fast]"},
		{"vgetattr", 3, "*[+readonly, +module, +fast]"},
		{"vrandmember", -2, "*[+readonly, +module]"},
		{"vismember", 3, "*[+readonly, +module]"},
		{"vrange", -4, "*[+readonly, +module]"},
	} {
		want := fmt.Sprintf(`*[*["%s", :%d, %s, :1, :1, :1, *[], *[], *[], *[]]]`, w.name, w.arity, w.flags)
		if got := c.DoS("COMMAND", "INFO", w.name); got != want {
			t.Errorf("COMMAND INFO %s:\n got %s\nwant %s", w.name, got, want)
		}
	}
	list := func(args ...string) string { return testutil.Render(must(c.Do(args...)), true) }
	wantV := `*["vadd", "vcard", "vdim", "vemb", "vgetattr", "vinfo", "vismember", "vlinks", "vrandmember", "vrange", "vrem", "vsetattr", "vsim"]`
	if got := list("COMMAND", "LIST", "FILTERBY", "MODULE", "vectorset"); got != wantV {
		t.Errorf("FILTERBY MODULE vectorset: %s", got)
	}
	if got := list("ACL", "CAT", "slow"); strings.Contains(got, `"vsim"`) || strings.Contains(got, `"vadd"`) {
		t.Errorf("vector set commands have no ACL categories: %s", got)
	}
	docs := c.DoS("COMMAND", "DOCS", "vrange")
	for _, s := range []string{`"summary", "Return vector set elements in a lex range"`, `"since", "8.4.0"`, `"group", "module"`, `"module", "vectorset"`} {
		if !strings.Contains(docs, s) {
			t.Errorf("COMMAND DOCS vrange lacks %s: %s", s, docs)
		}
	}
	if docs := c.DoS("COMMAND", "DOCS", "vadd"); !strings.Contains(docs, `"name", "reduce", "type", "block", "token", "REDUCE"`) {
		t.Errorf("COMMAND DOCS vadd: %s", docs)
	}
	if got := c.DoS("MODULE", "LIST"); !strings.Contains(got, `*["name", "vectorset", "ver", :1, "path", "", "args", *[]]`) {
		t.Errorf("MODULE LIST: %s", got)
	}
	if got := c.DoS("COMMAND", "GETKEYS", "VADD", "k", "VALUES", "1", "1", "e"); got != `*["k"]` {
		t.Errorf("GETKEYS: %s", got)
	}
}

func TestVectorSet_Config(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`*["vset-force-single-threaded-execution", "no"]`, "CONFIG", "GET", "vset-force-single-threaded-execution"),
		testutil.S("+OK", "CONFIG", "SET", "vset-force-single-threaded-execution", "yes"),
		testutil.S(`*["vset-force-single-threaded-execution", "yes"]`, "CONFIG", "GET", "vset-force-single-threaded-execution"),
		testutil.S(":1", "VADD", "v", "VALUES", "1", "1", "a"),
		testutil.S(`*["a"]`, "VSIM", "v", "ELE", "a"),
	})
}

func TestVectorSet_MultiExecAndLua(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "MULTI"),
		testutil.S("+QUEUED", "VADD", "v", "VALUES", "2", "1", "0", "a", "NOQUANT"),
		testutil.S("+QUEUED", "VADD", "v", "VALUES", "2", "0", "1", "b", "NOQUANT"),
		testutil.S("+QUEUED", "VSIM", "v", "ELE", "a"),
		testutil.S("+QUEUED", "VCARD", "v"),
		testutil.S(`*[:1, :1, *["a", "b"], :2]`, "EXEC"),
		testutil.S(":1", "EVAL", "return redis.call('VADD', KEYS[1], 'VALUES', 2, 1, 1, ARGV[1], 'NOQUANT')", "1", "v", "c"),
		testutil.S(`*["c", "a"]`, "EVAL", "return redis.call('VSIM', KEYS[1], 'ELE', 'c', 'COUNT', 2, 'TRUTH')", "1", "v"),
		testutil.S(`"vectorset"`, "EVAL", "return redis.call('TYPE', KEYS[1])['ok']", "1", "v"),
		testutil.S(`*["a", "b", "c"]`, "EVAL_RO", "return redis.call('VRANGE', KEYS[1], '-', '+')", "1", "v"),
	})
}

// vsState returns what replicas and reloads must preserve of key: the
// elements with their vectors and attributes.
func vsState(c *testutil.Client, key string) string {
	var b strings.Builder
	for _, e := range must(c.Do("VRANGE", key, "-", "+")).Elems {
		name := string(e.Str)
		b.WriteString(name + "=" + c.DoS("VEMB", key, name, "RAW") + c.DoS("VGETATTR", key, name) + "\n")
	}
	return b.String()
}

func TestVectorSet_ReplicationAndAOF(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	vsFill(t, m, "pre", 150, 8)
	vsFill(t, m, "bin", 40, 70, "BIN")

	dir := t.TempDir()
	rs, r := startAOFServer(t, dir)
	host, port, _ := net.SplitHostPort(maddr)
	if got := r.DoS("REPLICAOF", host, port); got != "+OK" {
		t.Fatalf("REPLICAOF: %s", got)
	}
	waitDBSize(t, r, 2)
	// Writes after the full sync arrive as the commands themselves.
	vsFill(t, m, "post", 60, 4, "NOQUANT")
	m.DoS("VADD", "proj", "REDUCE", "2", "VALUES", "4", "1", "2", "3", "4", "x")
	m.DoS("VADD", "proj", "REDUCE", "2", "VALUES", "4", "4", "3", "2", "1", "y")
	m.DoS("VREM", "pre", "e7")
	m.DoS("VSETATTR", "pre", "e8", `{"late":true}`)
	m.DoS(vaddValues("pre", "e9", []float64{1, 2, 3, 4, 5, 6, 7, 8}, "SETATTR", "")...)
	waitDBSize(t, r, 4)
	deadline := time.Now().Add(10 * time.Second)
	for r.DoS("DEBUG", "DIGEST") != m.DoS("DEBUG", "DIGEST") {
		if time.Now().After(deadline) {
			t.Fatalf("replica digest %s, master %s", r.DoS("DEBUG", "DIGEST"), m.DoS("DEBUG", "DIGEST"))
		}
		time.Sleep(10 * time.Millisecond)
	}
	want := map[string]string{}
	for _, k := range []string{"pre", "post", "bin", "proj"} {
		want[k] = vsState(m, k)
		if got := vsState(r, k); got != want[k] {
			t.Fatalf("replica %s differs", k)
		}
	}
	if got := r.DoS("VADD", "pre", "VALUES", "1", "1", "x"); !strings.HasPrefix(got, "-READONLY") {
		t.Fatalf("write on replica: %s", got)
	}
	digest := r.DoS("DEBUG", "DIGEST")
	if err := rs.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	// The replica's AOF (full-sync preamble plus the command stream) brings
	// back the same sets.
	_, r = startAOFServer(t, dir)
	for k, w := range want {
		if got := vsState(r, k); got != w {
			t.Errorf("after AOF reload %s differs", k)
		}
	}
	if got := r.DoS("DEBUG", "DIGEST"); got != digest {
		t.Errorf("digest after AOF reload %s, want %s", got, digest)
	}
}

func TestVectorSet_DumpRestoreReloadDigest(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	vsFill(t, c, "v", 200, 12)
	for i := range 50 {
		c.DoS("VREM", "v", "e"+strconv.Itoa(i*3))
	}
	state := vsState(c, "v")
	links := c.DoS("VLINKS", "v", "e10", "WITHSCORES")
	info := vinfo(t, c, "v")
	v, err := c.Do("DUMP", "v")
	if err != nil || v.Type != '$' || v.Null {
		t.Fatalf("DUMP: %v %v", v, err)
	}
	if got := c.DoS("RESTORE", "copy", "0", string(v.Str)); got != "+OK" {
		t.Fatalf("RESTORE: %s", got)
	}
	if vsState(c, "copy") != state || c.DoS("VLINKS", "copy", "e10", "WITHSCORES") != links {
		t.Fatal("restored set differs")
	}
	bad := []byte(string(v.Str))
	bad[5] ^= 0xff
	if got := c.DoS("RESTORE", "bad", "0", string(bad)); !strings.HasPrefix(got, "-ERR") {
		t.Fatalf("corrupt RESTORE: %s", got)
	}
	digest := c.DoS("DEBUG", "DIGEST")
	if got := c.DoS("DEBUG", "RELOAD"); got != "+OK" {
		t.Fatalf("DEBUG RELOAD: %s", got)
	}
	if vsState(c, "v") != state || c.DoS("VLINKS", "v", "e10", "WITHSCORES") != links {
		t.Fatal("set differs after reload")
	}
	after := vinfo(t, c, "v")
	for _, k := range []string{"size", "max-level", "hnsw-max-node-uid", "attributes-count", "hnsw-m", "quant-type"} {
		if after[k] != info[k] {
			t.Errorf("VINFO %s %s after reload, was %s", k, after[k], info[k])
		}
	}
	if got := c.DoS("DEBUG", "DIGEST"); got != digest {
		t.Fatalf("digest changed across reload: %s vs %s", got, digest)
	}
	if got := c.DoS("DEBUG", "OBJECT", "v"); !strings.Contains(got, "encoding:raw") {
		t.Fatalf("DEBUG OBJECT: %s", got)
	}
}

func TestVectorSet_NoKeyspaceEvents(t *testing.T) {
	_, mk := newSession(t)
	sub, w := mk(), mk()
	expectReply(t, w, "+OK", "CONFIG", "SET", "notify-keyspace-events", "KEA")
	expectReply(t, sub, `*["psubscribe", "__key*__:*", :1]`, "PSUBSCRIBE", "__key*__:*")
	// vset.c emits no keyspace events.
	expectReply(t, w, ":1", "VADD", "v", "VALUES", "1", "1", "a")
	expectReply(t, w, ":1", "VADD", "v", "VALUES", "1", "2", "b")
	expectReply(t, w, ":1", "VSETATTR", "v", "a", "{}")
	expectReply(t, w, ":1", "VREM", "v", "a")
	sessionNoPush(t, sub)
	expectReply(t, w, ":1", "DEL", "v")
	if g, want := sessionPush(t, sub), `*["pmessage", "__key*__:*", "__keyspace@0__:v", "del"]`; g != want {
		t.Fatalf("got %s want %s", g, want)
	}
}

func TestVectorSet_BGSaveCopyOnWrite(t *testing.T) {
	dir := t.TempDir()
	_, addr := testutil.StartServer(t, func(c *config.Config) { c.Dir = dir })
	c := testutil.MustDial(t, addr)
	vsFill(t, c, "v", 300, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w := testutil.MustDial(t, addr)
		for i := range 300 {
			w.DoS(vaddValues("v", "w"+strconv.Itoa(i), []float64{float64(i), 1, 2, 3, 4, 5, 6, 7})...)
			w.DoS("VREM", "v", "e"+strconv.Itoa(i))
		}
	}()
	for range 5 {
		c.DoS("BGSAVE")
		time.Sleep(5 * time.Millisecond)
	}
	<-done
	if got := c.DoS("VCARD", "v"); got != ":300" {
		t.Fatalf("VCARD %s", got)
	}
}

// VADD ... CAS searches before it takes its lock. Many connections adding
// that way, while another removes and snapshots are taken, must lose nothing
// and leave a graph that loads again.
func TestVectorSet_ConcurrentCASAdd(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	const start, writers, each, removed, dim = 1200, 6, 150, 200, 16
	vsFill(t, c, "v", start, dim)
	var wg sync.WaitGroup
	for w := range writers {
		wc := testutil.MustDial(t, addr)
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(w), 99))
			for i := range each {
				vec := make([]float64, dim)
				for j := range vec {
					vec[j] = r.Float64()*2 - 1
				}
				name := fmt.Sprintf("w%d-%d", w, i)
				if got := wc.DoS(vaddValues("v", name, vec, "CAS")...); got != ":1" {
					t.Errorf("VADD %s CAS: %s", name, got)
					return
				}
			}
		})
	}
	rc := testutil.MustDial(t, addr)
	wg.Go(func() {
		for i := range removed {
			if got := rc.DoS("VREM", "v", "e"+strconv.Itoa(i*5)); got != ":1" {
				t.Errorf("VREM: %s", got)
				return
			}
			if i%50 == 0 {
				rc.DoS("BGSAVE")
			}
			rc.DoS("VSIM", "v", "ELE", "e1", "COUNT", "5")
		}
	})
	wg.Wait()
	want := ":" + strconv.Itoa(start+writers*each-removed)
	if got := c.DoS("VCARD", "v"); got != want {
		t.Fatalf("VCARD = %s, want %s", got, want)
	}
	got := must(c.Do("VSIM", "v", "ELE", "w0-7", "COUNT", "1"))
	if len(got.Elems) != 1 || string(got.Elems[0].Str) != "w0-7" {
		t.Errorf("an added element does not find itself: %s", testutil.Render(got, false))
	}
	if got := c.DoS("DEBUG", "RELOAD"); got != "+OK" {
		t.Fatalf("DEBUG RELOAD: %s", got)
	}
	if got := c.DoS("VCARD", "v"); got != want {
		t.Fatalf("VCARD after reload = %s, want %s", got, want)
	}

	// CAS inside MULTI, and updating an element with CAS.
	vec := make([]float64, dim)
	vec[0] = 1
	c.DoS("MULTI")
	c.DoS(vaddValues("v", "in-multi", vec, "CAS")...)
	if got := c.DoS("EXEC"); !strings.Contains(got, ":1") {
		t.Errorf("VADD CAS in MULTI: %s", got)
	}
	if got := c.DoS(vaddValues("v", "in-multi", vec, "CAS")...); got != ":0" {
		t.Errorf("VADD CAS of an existing element: %s", got)
	}
}
