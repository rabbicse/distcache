// Integration tests for value compression: the SET options, the four
// layers and their precedence, every read and modify command on compressed
// values, memory accounting, INFO, persistence (snapshots, AOF), replication,
// DUMP/RESTORE, scripts, transactions and cluster mode.
package server_test

import (
	"fmt"
	"math/rand/v2"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// jsonValue returns n bytes of JSON-like text that compresses well, as API
// payloads and cached documents do.
func jsonValue(n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, `{"id":%d,"name":"user-%d","email":"user%d@example.com","active":%t,"roles":["reader","writer"]},`,
			i, i, i*7, i%3 == 0)
	}
	return b.String()[:n]
}

// randomValue returns n bytes that do not compress.
func randomValue(n int, seed uint64) string {
	r := rand.New(rand.NewPCG(seed, 1))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return string(b)
}

// compressionOf returns OBJECT COMPRESSION key.
func compressionOf(c *testutil.Client, key string) string {
	return c.DoS("OBJECT", "COMPRESSION", key)
}

// expectCompression fails unless key is stored with the algorithm want
// ("lz4", "deflate" or "none").
func expectCompression(t *testing.T, c *testutil.Client, key, want string) {
	t.Helper()
	if got := compressionOf(c, key); got != strconv.Quote(want) {
		t.Errorf("OBJECT COMPRESSION %s: got %s, want %q", key, got, want)
	}
}

// expectValue fails unless GET key returns want.
func expectValue(t *testing.T, c *testutil.Client, key, want string) {
	t.Helper()
	if got := c.DoS("GET", key); got != strconv.Quote(want) {
		t.Errorf("GET %s: got %.80s..., want %.80s...", key, got, strconv.Quote(want))
	}
}

// okCmd runs a command that must reply +OK.
func okCmd(t *testing.T, c *testutil.Client, args ...string) {
	t.Helper()
	if got := c.DoS(args...); got != "+OK" {
		t.Fatalf("%.60q: got %s, want +OK", args, got)
	}
}

// compressionInfo returns the INFO memory compression counters.
func compressionInfo(t *testing.T, c *testutil.Client) (values, original, stored int64) {
	t.Helper()
	v, err := c.Do("INFO", "memory")
	if err != nil {
		t.Fatal(err)
	}
	get := func(name string) int64 {
		for _, line := range strings.Split(string(v.Str), "\r\n") {
			if val, ok := strings.CutPrefix(line, name+":"); ok {
				n, err := strconv.ParseInt(val, 10, 64)
				if err != nil {
					t.Fatalf("INFO %s: %q", name, val)
				}
				return n
			}
		}
		t.Fatalf("INFO memory has no %s", name)
		return 0
	}
	return get("compressed_values"), get("compressed_bytes_original"), get("compressed_bytes_stored")
}

func TestCompression_SetOptions(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	v := jsonValue(8192)

	okCmd(t, c, "SET", "a", v, "COMPRESS")
	expectCompression(t, c, "a", "lz4")
	expectValue(t, c, "a", v)
	if got := c.DoS("STRLEN", "a"); got != ":8192" {
		t.Errorf("STRLEN: got %s", got)
	}
	if got := c.DoS("TYPE", "a"); got != "+string" {
		t.Errorf("TYPE: got %s", got)
	}
	if got := c.DoS("OBJECT", "ENCODING", "a"); got != `"raw"` {
		t.Errorf("OBJECT ENCODING: got %s, want raw", got)
	}

	// Off by default: without a token nothing is compressed.
	okCmd(t, c, "SET", "b", v)
	expectCompression(t, c, "b", "none")
	okCmd(t, c, "SET", "c", v, "nocompress")
	expectCompression(t, c, "c", "none")

	// The two tokens exclude each other, in either order; a repeat is fine.
	for _, args := range [][]string{
		{"SET", "d", v, "COMPRESS", "NOCOMPRESS"},
		{"SET", "d", v, "NOCOMPRESS", "COMPRESS"},
		{"SET", "d", v, "NX", "COMPRESS", "EX", "10", "NOCOMPRESS"},
	} {
		if got := c.DoS(args...); got != "-ERR syntax error" {
			t.Errorf("%q: got %s, want -ERR syntax error", args[3:], got)
		}
	}
	if got := c.DoS("EXISTS", "d"); got != ":0" {
		t.Errorf("a refused SET wrote the key: EXISTS %s", got)
	}
	okCmd(t, c, "SET", "d", v, "compress", "COMPRESS")
	expectCompression(t, c, "d", "lz4")

	// Combined with the other options, in any order.
	okCmd(t, c, "SET", "e", v, "EX", "100", "COMPRESS", "NX")
	expectCompression(t, c, "e", "lz4")
	if ttl := c.DoS("TTL", "e"); ttl == ":-1" || ttl == ":-2" {
		t.Errorf("TTL e: %s", ttl)
	}
	v2 := jsonValue(9000)
	if got := c.DoS("SET", "e", v2, "COMPRESS", "GET", "XX", "KEEPTTL"); got != strconv.Quote(v) {
		t.Errorf("SET ... GET: got %.40s", got)
	}
	expectValue(t, c, "e", v2)
	if ttl := c.DoS("TTL", "e"); ttl == ":-1" || ttl == ":-2" {
		t.Errorf("TTL e after KEEPTTL: %s", ttl)
	}
	okCmd(t, c, "SET", "e", v, "NOCOMPRESS", "IFEQ", v2)
	expectCompression(t, c, "e", "none")
	if got := c.DoS("SET", "e", v, "COMPRESS", "NX"); got != "(nil)" {
		t.Errorf("SET NX on an existing key: got %s", got)
	}
	expectCompression(t, c, "e", "none")
	okCmd(t, c, "SET", "f", v, "PXAT", strconv.FormatInt(time.Now().Add(time.Hour).UnixMilli(), 10), "COMPRESS")
	expectCompression(t, c, "f", "lz4")

	// COMPRESS ignores the minimum size, but the 1/8 rule still applies.
	okCmd(t, c, "SET", "num", "1000000000000000000", "COMPRESS")
	expectCompression(t, c, "num", "lz4")
	if got := c.DoS("OBJECT", "ENCODING", "num"); got != `"int"` {
		t.Errorf("OBJECT ENCODING of a compressed integer: got %s, want int", got)
	}
	okCmd(t, c, "SET", "tiny", "hello", "COMPRESS")
	expectCompression(t, c, "tiny", "none")
	okCmd(t, c, "SET", "rnd", randomValue(8192, 1), "COMPRESS")
	expectCompression(t, c, "rnd", "none")

	// OBJECT COMPRESSION on other keys.
	if got := compressionOf(c, "missing"); got != "(nil)" {
		t.Errorf("OBJECT COMPRESSION missing: %s", got)
	}
	c.DoS("RPUSH", "list", "x")
	expectCompression(t, c, "list", "none")
	if got := c.DoS("OBJECT", "COMPRESSION"); got != "-ERR wrong number of arguments for 'object|compression' command" {
		t.Errorf("OBJECT COMPRESSION without a key: %s", got)
	}
	if got := c.DoS("OBJECT", "HELP"); !strings.Contains(got, "COMPRESSION <key>") {
		t.Errorf("OBJECT HELP does not list COMPRESSION: %s", got)
	}
}

// TestCompression_SetErrorsMatchRedis checks that invalid SET syntax with
// the new tokens fails like any invalid SET option does in Redis.
func TestCompression_SetErrorsMatchRedis(t *testing.T) {
	raddr, ok := testutil.StartRedis(t)
	if !ok {
		t.Skip("no Redis available")
	}
	r := testutil.MustDial(t, raddr)
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	redisErr := r.DoS("SET", "k", "v", "NOCOMPRESS")
	for _, args := range [][]string{
		{"SET", "k", "v", "COMPRESS", "NOCOMPRESS"},
		{"SET", "k", "v", "NOCOMPRESS", "EX", "1", "COMPRESS"},
		{"SET", "k", "v", "COMPRESS", "BOGUS"},
	} {
		if got := c.DoS(args...); got != redisErr {
			t.Errorf("%q: got %s, Redis gives %s for an unknown option", args[3:], got, redisErr)
		}
	}
	// Errors Redis gives for the other options are unchanged by the tokens.
	for _, args := range [][]string{
		{"SET", "k", "v", "COMPRESS", "NX", "XX"},
		{"SET", "k", "v", "EX", "0", "COMPRESS"},
		{"SET", "k", "v", "EX", "x", "NOCOMPRESS"},
		{"SET", "k", "v", "KEEPTTL", "EX", "10", "COMPRESS"},
	} {
		plain := make([]string, 0, len(args))
		for _, a := range args {
			if a != "COMPRESS" && a != "NOCOMPRESS" {
				plain = append(plain, a)
			}
		}
		if got, want := c.DoS(args...), r.DoS(plain...); got != want {
			t.Errorf("%q: got %s, Redis gives %s without the token", args[3:], got, want)
		}
	}
}

func TestCompression_ServerDefaultAndMinSize(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	if got := c.DoS("CONFIG", "GET", "value-compression*"); got != `*["value-compression", "no", "value-compression-algorithm", "lz4", "value-compression-keys", "", "value-compression-min-size", "4096"]` {
		t.Errorf("CONFIG GET defaults: %s", got)
	}
	okCmd(t, c, "CONFIG", "SET", "value-compression", "yes")
	okCmd(t, c, "SET", "below", jsonValue(4095))
	expectCompression(t, c, "below", "none")
	okCmd(t, c, "SET", "at", jsonValue(4096))
	expectCompression(t, c, "at", "lz4")
	okCmd(t, c, "SET", "opt-out", jsonValue(8192), "NOCOMPRESS")
	expectCompression(t, c, "opt-out", "none")
	okCmd(t, c, "CONFIG", "SET", "value-compression-min-size", "100")
	okCmd(t, c, "SET", "small", jsonValue(400))
	expectCompression(t, c, "small", "lz4")

	// Whole-value writes of every kind.
	v := jsonValue(5000)
	if got := c.DoS("SETNX", "setnx", v); got != ":1" {
		t.Fatalf("SETNX: %s", got)
	}
	okCmd(t, c, "SETEX", "setex", "100", v)
	okCmd(t, c, "PSETEX", "psetex", "100000", v)
	if got := c.DoS("GETSET", "getset", v); got != "(nil)" {
		t.Fatalf("GETSET: %s", got)
	}
	okCmd(t, c, "MSET", "mset1", v, "mset2", v)
	if got := c.DoS("MSETNX", "msetnx1", v, "msetnx2", v); got != ":1" {
		t.Fatalf("MSETNX: %s", got)
	}
	if got := c.DoS("MSETEX", "2", "msetex1", v, "msetex2", v, "EX", "100"); got != ":1" {
		t.Fatalf("MSETEX: %s", got)
	}
	for _, k := range []string{"setnx", "setex", "psetex", "getset", "mset1", "mset2", "msetnx1", "msetnx2", "msetex1", "msetex2"} {
		expectCompression(t, c, k, "lz4")
		expectValue(t, c, k, v)
	}

	// A runtime change affects new writes only.
	okCmd(t, c, "CONFIG", "SET", "value-compression", "no")
	expectCompression(t, c, "at", "lz4")
	expectValue(t, c, "at", jsonValue(4096))
	okCmd(t, c, "SET", "after", jsonValue(8192))
	expectCompression(t, c, "after", "none")
}

func TestCompression_KeyPatterns(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	okCmd(t, c, "CONFIG", "SET", "value-compression-keys", "doc:* blob:?")
	if got := c.DoS("CONFIG", "GET", "value-compression-keys"); got != `*["value-compression-keys", "doc:* blob:?"]` {
		t.Errorf("CONFIG GET: %s", got)
	}
	v := jsonValue(8192)
	okCmd(t, c, "SET", "doc:1", v)
	expectCompression(t, c, "doc:1", "lz4")
	okCmd(t, c, "SET", "blob:x", v)
	expectCompression(t, c, "blob:x", "lz4")
	okCmd(t, c, "SET", "blob:xy", v)
	expectCompression(t, c, "blob:xy", "none")
	okCmd(t, c, "SET", "other", v)
	expectCompression(t, c, "other", "none")
	// The minimum size still applies to a matching key.
	okCmd(t, c, "SET", "doc:small", jsonValue(1000))
	expectCompression(t, c, "doc:small", "none")
	okCmd(t, c, "SET", "doc:2", v, "NOCOMPRESS")
	expectCompression(t, c, "doc:2", "none")
	okCmd(t, c, "CONFIG", "SET", "value-compression-keys", "")
	okCmd(t, c, "SET", "doc:3", v)
	expectCompression(t, c, "doc:3", "none")
}

func TestCompression_ClientLayer(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	on := testutil.MustDial(t, addr)
	plain := testutil.MustDial(t, addr)
	v := jsonValue(8192)

	okCmd(t, on, "CLIENT", "COMPRESSION", "ON")
	okCmd(t, on, "SET", "x", v)
	expectCompression(t, on, "x", "lz4")
	okCmd(t, on, "SET", "small", jsonValue(1000))
	expectCompression(t, on, "small", "none") // below value-compression-min-size
	okCmd(t, on, "SET", "opt-out", v, "NOCOMPRESS")
	expectCompression(t, on, "opt-out", "none")
	okCmd(t, plain, "SET", "y", v)
	expectCompression(t, plain, "y", "none")

	// OFF beats the server default and key patterns; COMPRESS beats OFF.
	okCmd(t, plain, "CONFIG", "SET", "value-compression", "yes")
	okCmd(t, plain, "CONFIG", "SET", "value-compression-keys", "z*")
	off := testutil.MustDial(t, addr)
	okCmd(t, off, "CLIENT", "COMPRESSION", "OFF")
	okCmd(t, off, "SET", "z1", v)
	expectCompression(t, off, "z1", "none")
	okCmd(t, off, "SET", "z2", v, "COMPRESS")
	expectCompression(t, off, "z2", "lz4")
	okCmd(t, off, "CLIENT", "COMPRESSION", "DEFAULT")
	okCmd(t, off, "SET", "z3", v)
	expectCompression(t, off, "z3", "lz4")

	// ON keeps working when the server settings are off again.
	okCmd(t, plain, "CONFIG", "SET", "value-compression", "no")
	okCmd(t, plain, "CONFIG", "SET", "value-compression-keys", "")
	okCmd(t, on, "SET", "x2", v)
	expectCompression(t, on, "x2", "lz4")
	okCmd(t, plain, "SET", "y2", v)
	expectCompression(t, plain, "y2", "none")

	// RESET and closing the connection drop ON.
	if got := on.DoS("RESET"); got != "+RESET" {
		t.Fatalf("RESET: %s", got)
	}
	okCmd(t, on, "SET", "x3", v)
	expectCompression(t, on, "x3", "none")
	okCmd(t, on, "CLIENT", "COMPRESSION", "ON")
	_ = on.Close()
	okCmd(t, plain, "SET", "y3", v)
	expectCompression(t, plain, "y3", "none")

	for args, want := range map[string]string{
		"CLIENT COMPRESSION maybe":   "-ERR syntax error",
		"CLIENT COMPRESSION":         "-ERR wrong number of arguments for 'client|compression' command",
		"CLIENT COMPRESSION ON OFF":  "-ERR wrong number of arguments for 'client|compression' command",
		"CLIENT COMPRESSION default": "+OK",
	} {
		if got := plain.DoS(strings.Fields(args)...); got != want {
			t.Errorf("%s: got %s, want %s", args, got, want)
		}
	}
	if got := plain.DoS("CLIENT", "HELP"); !strings.Contains(got, "COMPRESSION (ON|OFF|DEFAULT)") {
		t.Errorf("CLIENT HELP does not list COMPRESSION: %s", got)
	}
}

func TestCompression_Algorithms(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	v := jsonValue(16384)
	okCmd(t, c, "CONFIG", "SET", "value-compression-algorithm", "deflate")
	okCmd(t, c, "SET", "d", v, "COMPRESS")
	expectCompression(t, c, "d", "deflate")
	okCmd(t, c, "CONFIG", "SET", "value-compression-algorithm", "LZ4")
	okCmd(t, c, "SET", "l", v, "COMPRESS")
	expectCompression(t, c, "l", "lz4")
	// A value keeps the algorithm it was written with.
	expectCompression(t, c, "d", "deflate")
	expectValue(t, c, "d", v)
	expectValue(t, c, "l", v)
	if got := c.DoS("CONFIG", "SET", "value-compression-algorithm", "zstd"); !strings.HasPrefix(got, "-ERR CONFIG SET failed") {
		t.Errorf("CONFIG SET to an unknown algorithm: %s", got)
	}
	if got := c.DoS("CONFIG", "SET", "value-compression", "maybe"); !strings.HasPrefix(got, "-ERR CONFIG SET failed") {
		t.Errorf("CONFIG SET value-compression maybe: %s", got)
	}
	if got := c.DoS("CONFIG", "SET", "value-compression-min-size", "-1"); !strings.HasPrefix(got, "-ERR CONFIG SET failed") {
		t.Errorf("CONFIG SET a negative min size: %s", got)
	}
}

func TestCompression_ReadCommands(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	v := jsonValue(8192)
	okCmd(t, c, "SET", "k", v, "COMPRESS")
	okCmd(t, c, "SET", "raw", v)
	expectCompression(t, c, "k", "lz4")

	same := func(args ...string) {
		t.Helper()
		got := c.DoS(args...)
		rawArgs := append([]string(nil), args...)
		for i, a := range rawArgs {
			if a == "k" {
				rawArgs[i] = "raw"
			}
		}
		if want := c.DoS(rawArgs...); got != want {
			t.Errorf("%q: compressed %.80s, plain %.80s", args, got, want)
		}
	}
	same("GET", "k")
	same("MGET", "k", "missing", "k")
	same("STRLEN", "k")
	same("GETRANGE", "k", "0", "9")
	same("GETRANGE", "k", "-10", "-1")
	same("GETRANGE", "k", "4000", "4100")
	same("GETRANGE", "k", "9000", "9100")
	same("SUBSTR", "k", "10", "20")
	same("GETEX", "k", "PERSIST")
	same("DIGEST", "k")
	same("BITCOUNT", "k")
	same("BITCOUNT", "k", "10", "100", "BIT")
	same("GETBIT", "k", "1001")
	same("BITPOS", "k", "0")
	same("BITFIELD", "k", "GET", "u8", "800", "GET", "i16", "123")
	same("BITFIELD_RO", "k", "GET", "u32", "64")
	same("DUMP", "k") // DUMP emits the original bytes, so the payloads match
	same("OBJECT", "ENCODING", "k")
	same("EVAL", "return redis.call('GET', KEYS[1])", "1", "k")
	same("EVAL", "return redis.call('STRLEN', KEYS[1])", "1", "k")
	expectCompression(t, c, "k", "lz4")

	// LCS on two compressed values (small enough for its O(n*m) table).
	a, b := jsonValue(600), jsonValue(700)[50:]
	okCmd(t, c, "SET", "lcs1", a, "COMPRESS")
	okCmd(t, c, "SET", "lcs2", b, "COMPRESS")
	okCmd(t, c, "SET", "lcs1r", a)
	okCmd(t, c, "SET", "lcs2r", b)
	expectCompression(t, c, "lcs1", "lz4")
	if got, want := c.DoS("LCS", "lcs1", "lcs2", "IDX", "MINMATCHLEN", "5"), c.DoS("LCS", "lcs1r", "lcs2r", "IDX", "MINMATCHLEN", "5"); got != want {
		t.Errorf("LCS IDX: compressed %.80s, plain %.80s", got, want)
	}

	// Value conditions compare the original bytes.
	okCmd(t, c, "SET", "k", v, "IFEQ", v, "COMPRESS")
	digest := strings.Trim(c.DoS("DIGEST", "k"), `"`)
	okCmd(t, c, "SET", "k", v, "IFDEQ", digest, "COMPRESS")
	if got := c.DoS("SET", "k", v, "IFNE", v, "COMPRESS"); got != "(nil)" {
		t.Errorf("SET IFNE equal value: %s", got)
	}

	// GETSET and GETDEL return the original bytes.
	if got := c.DoS("GETSET", "k", "short"); got != strconv.Quote(v) {
		t.Errorf("GETSET: %.40s", got)
	}
	okCmd(t, c, "SET", "k", v, "COMPRESS")
	if got := c.DoS("GETDEL", "k"); got != strconv.Quote(v) {
		t.Errorf("GETDEL: %.40s", got)
	}
	okCmd(t, c, "SET", "k", v, "COMPRESS")
	if got := c.DoS("DELEX", "k", "IFEQ", v); got != ":1" {
		t.Errorf("DELEX IFEQ: %s", got)
	}

	// SORT BY and GET read compressed strings.
	c.DoS("RPUSH", "ids", "1", "2", "3")
	for i, w := range []string{"3000000000000000000", "1000000000000000000", "2000000000000000000"} {
		id := strconv.Itoa(i + 1)
		okCmd(t, c, "SET", "w_"+id, w, "COMPRESS")
		okCmd(t, c, "SET", "d_"+id, jsonValue(500+i), "COMPRESS")
	}
	expectCompression(t, c, "w_1", "lz4")
	if got, want := c.DoS("SORT", "ids", "BY", "w_*", "GET", "#"), `*["2", "3", "1"]`; got != want {
		t.Errorf("SORT BY: got %s, want %s", got, want)
	}
	if got, want := c.DoS("SORT", "ids", "BY", "w_*", "GET", "d_*"), fmt.Sprintf("*[%q, %q, %q]", jsonValue(501), jsonValue(502), jsonValue(500)); got != want {
		t.Errorf("SORT GET: got %.80s", got)
	}

	// MULTI/EXEC.
	okCmd(t, c, "MULTI")
	c.DoS("SET", "m", v, "COMPRESS")
	c.DoS("GET", "m")
	c.DoS("STRLEN", "m")
	if got, want := c.DoS("EXEC"), fmt.Sprintf("*[+OK, %q, :8192]", v); got != want {
		t.Errorf("EXEC: got %.80s", got)
	}
	expectCompression(t, c, "m", "lz4")

	// Lua writes take the token too.
	if got := c.DoS("EVAL", "return redis.call('SET', KEYS[1], ARGV[1], 'COMPRESS')", "1", "lua", v); got != "+OK" {
		t.Errorf("EVAL SET COMPRESS: %s", got)
	}
	expectCompression(t, c, "lua", "lz4")

	// DEBUG DIGEST does not depend on the stored form.
	okCmd(t, c, "FLUSHALL")
	okCmd(t, c, "SET", "dd", v)
	before := c.DoS("DEBUG", "DIGEST")
	okCmd(t, c, "SET", "dd", v, "COMPRESS")
	if got := c.DoS("DEBUG", "DIGEST"); got != before {
		t.Errorf("DEBUG DIGEST changed with compression: %s vs %s", got, before)
	}
}

func TestCompression_DumpRestore(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	v := jsonValue(8192)
	okCmd(t, c, "SET", "k", v, "COMPRESS")
	dump, err := c.Do("DUMP", "k")
	if err != nil {
		t.Fatal(err)
	}
	// The payload is the uncompressed type 0 record, so any server, also one
	// without compression, restores it.
	if dump.Str[0] != 0 {
		t.Fatalf("DUMP type byte %d, want 0 (plain string)", dump.Str[0])
	}
	okCmd(t, c, "RESTORE", "r1", "0", string(dump.Str))
	expectValue(t, c, "r1", v)
	expectCompression(t, c, "r1", "none")
	// RESTORE applies the server and key pattern settings.
	okCmd(t, c, "CONFIG", "SET", "value-compression", "yes")
	okCmd(t, c, "RESTORE", "r2", "0", string(dump.Str))
	expectValue(t, c, "r2", v)
	expectCompression(t, c, "r2", "lz4")

	// MIGRATE carries a compressed value to a server without compression.
	_, addr2 := testutil.StartServer(t, nil)
	c2 := testutil.MustDial(t, addr2)
	host, port, _ := net.SplitHostPort(addr2)
	okCmd(t, c, "MIGRATE", host, port, "k", "0", "5000")
	expectValue(t, c2, "k", v)
	expectCompression(t, c2, "k", "none")
}

func TestCompression_Modifications(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	v := jsonValue(8192)
	reset := func(key string) {
		t.Helper()
		okCmd(t, c, "SET", key, v, "COMPRESS")
		okCmd(t, c, "SET", key+"-raw", v)
	}
	check := func(key, wantAlgo string) {
		t.Helper()
		if got, want := c.DoS("GET", key), c.DoS("GET", key+"-raw"); got != want {
			t.Errorf("%s differs from its plain twin after the same change", key)
		}
		expectCompression(t, c, key, wantAlgo)
	}
	run := func(wantAlgo string) {
		t.Helper()
		reset("app")
		if got, want := c.DoS("APPEND", "app", "tail"), c.DoS("APPEND", "app-raw", "tail"); got != want {
			t.Errorf("APPEND: %s vs %s", got, want)
		}
		check("app", wantAlgo)
		reset("rng")
		c.DoS("SETRANGE", "rng", "100", "patched")
		c.DoS("SETRANGE", "rng-raw", "100", "patched")
		c.DoS("SETRANGE", "rng", "9000", "grown")
		c.DoS("SETRANGE", "rng-raw", "9000", "grown")
		check("rng", wantAlgo)
		reset("bit")
		if got, want := c.DoS("SETBIT", "bit", "77", "1"), c.DoS("SETBIT", "bit-raw", "77", "1"); got != want {
			t.Errorf("SETBIT: %s vs %s", got, want)
		}
		check("bit", wantAlgo)
		reset("bf")
		if got, want := c.DoS("BITFIELD", "bf", "INCRBY", "u8", "16", "3", "SET", "i8", "0", "-1"),
			c.DoS("BITFIELD", "bf-raw", "INCRBY", "u8", "16", "3", "SET", "i8", "0", "-1"); got != want {
			t.Errorf("BITFIELD: %s vs %s", got, want)
		}
		check("bf", wantAlgo)
		reset("op")
		c.DoS("BITOP", "AND", "dest", "op", "op")
		c.DoS("BITOP", "AND", "dest-raw", "op-raw", "op-raw")
		check("dest", wantAlgo)
	}
	// With the server settings off, a modified value is stored plain.
	run("none")
	// With them on, it is compressed again.
	okCmd(t, c, "CONFIG", "SET", "value-compression", "yes")
	run("lz4")

	// Counters on a compressed number.
	okCmd(t, c, "CONFIG", "SET", "value-compression", "no")
	okCmd(t, c, "SET", "n", "1000000000000000000", "COMPRESS")
	expectCompression(t, c, "n", "lz4")
	if got := c.DoS("INCR", "n"); got != ":1000000000000000001" {
		t.Errorf("INCR: %s", got)
	}
	expectCompression(t, c, "n", "none")
	okCmd(t, c, "SET", "n", "1000000000000000000", "COMPRESS")
	if got := c.DoS("DECRBY", "n", "10"); got != ":999999999999999990" {
		t.Errorf("DECRBY: %s", got)
	}
	okCmd(t, c, "SET", "f", "1000000000000000000", "COMPRESS")
	okCmd(t, c, "SET", "f-raw", "1000000000000000000")
	if got, want := c.DoS("INCRBYFLOAT", "f", "2.5"), c.DoS("INCRBYFLOAT", "f-raw", "2.5"); got != want {
		t.Errorf("INCRBYFLOAT: %s, plain %s", got, want)
	}
	okCmd(t, c, "SET", "f", "1000000000000000000", "COMPRESS", "EX", "100")
	c.DoS("INCR", "f")
	if ttl := c.DoS("TTL", "f"); ttl == ":-1" || ttl == ":-2" {
		t.Errorf("INCR lost the TTL of a compressed value: %s", ttl)
	}
	// PFADD on a non-HLL compressed value reports the usual error.
	okCmd(t, c, "SET", "hll", v, "COMPRESS")
	if got := c.DoS("PFADD", "hll", "a"); got != "-WRONGTYPE Key is not a valid HyperLogLog string value." {
		t.Errorf("PFADD: %s", got)
	}
}

func TestCompression_InfoAndMemory(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	if n, o, s := compressionInfo(t, c); n != 0 || o != 0 || s != 0 {
		t.Fatalf("counters on an empty server: %d %d %d", n, o, s)
	}
	v := jsonValue(8192)
	for i := range 10 {
		okCmd(t, c, "SET", "k"+strconv.Itoa(i), v, "COMPRESS")
	}
	n, orig, stored := compressionInfo(t, c)
	if n != 10 || orig != 10*8192 || stored <= 0 || stored >= orig/2 {
		t.Fatalf("after 10 writes: values %d original %d stored %d", n, orig, stored)
	}
	okCmd(t, c, "SET", "plain", v)
	z, _ := c.Do("MEMORY", "USAGE", "k0")
	p, _ := c.Do("MEMORY", "USAGE", "plain")
	if z.Int <= 0 || z.Int >= p.Int/2 {
		t.Errorf("MEMORY USAGE compressed %d, plain %d", z.Int, p.Int)
	}

	// Every way a value leaves keeps the counters exact.
	c.DoS("DEL", "k0")
	okCmd(t, c, "SET", "k1", "x")                     // overwritten plain
	c.DoS("APPEND", "k2", "x")                        // rewritten plain
	c.DoS("EXPIRE", "k3", "0")                        // expired
	c.DoS("RENAME", "k4", "k4b")                      // moved: still counted
	c.DoS("COPY", "k5", "k5b")                        // copied: counted twice
	if got := c.DoS("MOVE", "k6", "1"); got != ":1" { // other db: still counted
		t.Fatalf("MOVE: %s", got)
	}
	if n, o, _ := compressionInfo(t, c); n != 7 || o != 7*8192 {
		t.Errorf("after DEL/SET/APPEND/EXPIRE/RENAME/COPY/MOVE: values %d original %d, want 7 and %d", n, o, 7*8192)
	}
	okCmd(t, c, "SELECT", "1")
	okCmd(t, c, "FLUSHDB")
	okCmd(t, c, "SELECT", "0")
	if n, _, _ := compressionInfo(t, c); n != 6 {
		t.Errorf("after FLUSHDB of db 1: values %d, want 6", n)
	}
	okCmd(t, c, "FLUSHALL")
	if n, o, s := compressionInfo(t, c); n != 0 || o != 0 || s != 0 {
		t.Errorf("after FLUSHALL: %d %d %d", n, o, s)
	}
}

// TestCompression_MaxMemory checks that maxmemory counts the compressed
// size: values that would not fit stored plain fit compressed.
func TestCompression_MaxMemory(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	okCmd(t, c, "CONFIG", "SET", "maxmemory", "1mb")
	v := jsonValue(8192)
	for i := range 200 { // 1.6 MB of original bytes
		okCmd(t, c, "SET", "z"+strconv.Itoa(i), v, "COMPRESS")
	}
	refused := false
	for i := range 200 {
		if got := c.DoS("SET", "p"+strconv.Itoa(i), v); strings.HasPrefix(got, "-OOM") {
			refused = true
			break
		}
	}
	if !refused {
		t.Errorf("plain writes of the same size were never refused under maxmemory")
	}
}

func TestCompression_SnapshotReload(t *testing.T) {
	dir := t.TempDir()
	s, addr := testutil.StartServer(t, func(c *config.Config) { c.Dir = dir })
	c := testutil.MustDial(t, addr)
	v := jsonValue(8192)
	okCmd(t, c, "SET", "lz4", v, "COMPRESS")
	okCmd(t, c, "CONFIG", "SET", "value-compression-algorithm", "deflate")
	okCmd(t, c, "SET", "deflate", v, "COMPRESS", "EX", "1000")
	okCmd(t, c, "SET", "plain", v)
	c.DoS("RPUSH", "list", "a", "b")
	c.DoS("HSET", "hash", "f", v)
	digest := c.DoS("DEBUG", "DIGEST")

	okCmd(t, c, "DEBUG", "RELOAD")
	check := func(c *testutil.Client) {
		t.Helper()
		expectCompression(t, c, "lz4", "lz4")
		expectCompression(t, c, "deflate", "deflate")
		expectCompression(t, c, "plain", "none")
		for _, k := range []string{"lz4", "deflate", "plain"} {
			expectValue(t, c, k, v)
		}
		if got := c.DoS("DEBUG", "DIGEST"); got != digest {
			t.Errorf("DEBUG DIGEST: %s, want %s", got, digest)
		}
		if n, _, _ := compressionInfo(t, c); n != 2 {
			t.Errorf("compressed_values: %d, want 2", n)
		}
	}
	check(c)

	// The same through a file and a restart.
	okCmd(t, c, "SAVE")
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, addr = testutil.StartServer(t, func(c *config.Config) { c.Dir = dir })
	check(testutil.MustDial(t, addr))

	// And with rdbcompression (a compressed snapshot of compressed values).
	_, addr = testutil.StartServer(t, func(c *config.Config) { c.Dir = dir; c.RDBCompression.Store(true) })
	c = testutil.MustDial(t, addr)
	okCmd(t, c, "DEBUG", "RELOAD")
	check(c)
}

func TestCompression_AOFReplay(t *testing.T) {
	dir := t.TempDir()
	s, c := startAOFServer(t, dir)
	on := testutil.MustDial(t, s.Addr())
	v := jsonValue(8192)
	okCmd(t, on, "CLIENT", "COMPRESSION", "ON")
	okCmd(t, on, "SET", "client-on", v)
	okCmd(t, on, "SETEX", "client-on-ex", "1000", v)
	on.DoS("GETSET", "client-on-getset", v)
	okCmd(t, c, "SET", "token", v, "COMPRESS")
	okCmd(t, c, "SET", "token-ex", v, "EX", "1000", "COMPRESS")
	okCmd(t, c, "SET", "plain", v)
	okCmd(t, c, "SET", "nocompress", v, "NOCOMPRESS")
	okCmd(t, c, "SET", "modified", v, "COMPRESS")
	c.DoS("APPEND", "modified", "x")
	want := map[string]string{
		"client-on": "lz4", "client-on-ex": "lz4", "client-on-getset": "lz4", "token": "lz4", "token-ex": "lz4",
		"plain": "none", "nocompress": "none", "modified": "none",
	}
	for k, algo := range want {
		expectCompression(t, c, k, algo)
	}
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	s, c = startAOFServer(t, dir)
	for k, algo := range want {
		expectCompression(t, c, k, algo)
	}
	expectValue(t, c, "token", v)
	expectValue(t, c, "modified", v+"x")

	// After a rewrite the values come back from the snapshot preamble.
	// Redis 8.4 answers BGREWRITEAOF with this status, not +OK.
	if got := c.DoS("BGREWRITEAOF"); got != "+Background append only file rewriting started" {
		t.Fatalf("BGREWRITEAOF: got %s", got)
	}
	waitFor(t, "AOF rewrite", func() bool {
		v, err := c.Do("INFO", "persistence")
		if err != nil {
			return false
		}
		info := string(v.Str)
		return strings.Contains(info, "aof_rewrite_in_progress:0\r\n") &&
			strings.Contains(info, "aof_rewrite_scheduled:0\r\n")
	})
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, c = startAOFServer(t, dir)
	for k, algo := range want {
		expectCompression(t, c, k, algo)
	}
	expectValue(t, c, "client-on", v)
}

func TestCompression_Replication(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	v := jsonValue(8192)
	okCmd(t, m, "SET", "lz4", v, "COMPRESS")
	okCmd(t, m, "CONFIG", "SET", "value-compression-algorithm", "deflate")
	okCmd(t, m, "SET", "deflate", v, "COMPRESS")
	okCmd(t, m, "SET", "plain", v)

	// The replica has value compression off: the full sync still gives it
	// the compressed values, which it serves.
	_, raddr := testutil.StartServer(t, nil)
	r := testutil.MustDial(t, raddr)
	host, port, _ := net.SplitHostPort(maddr)
	okCmd(t, r, "REPLICAOF", host, port)
	waitDBSize(t, r, 3)
	expectCompression(t, r, "lz4", "lz4")
	expectCompression(t, r, "deflate", "deflate")
	expectCompression(t, r, "plain", "none")
	expectValue(t, r, "lz4", v)
	expectValue(t, r, "deflate", v)

	// Streamed writes with an explicit choice store the same form.
	on := testutil.MustDial(t, maddr)
	okCmd(t, on, "CLIENT", "COMPRESSION", "ON")
	okCmd(t, on, "SET", "stream-on", v)
	okCmd(t, m, "SET", "stream-token", v, "COMPRESS")
	okCmd(t, m, "CONFIG", "SET", "value-compression", "yes")
	off := testutil.MustDial(t, maddr)
	okCmd(t, off, "CLIENT", "COMPRESSION", "OFF")
	okCmd(t, off, "SET", "stream-off", v)
	okCmd(t, m, "SET", "stream-nocompress", v, "NOCOMPRESS")
	waitDBSize(t, r, 7)
	// COMPRESS reaches the replica, which compresses with its own
	// value-compression-algorithm (lz4 here, deflate on the master).
	expectCompression(t, r, "stream-on", "lz4")
	expectCompression(t, r, "stream-token", "lz4")
	expectCompression(t, r, "stream-off", "none")
	expectCompression(t, r, "stream-nocompress", "none")
	waitFor(t, "replica digest", func() bool { return r.DoS("DEBUG", "DIGEST") == m.DoS("DEBUG", "DIGEST") })
}

func TestCompression_ClusterMode(t *testing.T) {
	n := clStart(t, 1)[0]
	c := n.c
	if got := c.DoS("CLUSTER", "ADDSLOTSRANGE", "0", "16383"); got != "+OK" {
		t.Fatalf("ADDSLOTSRANGE: %s", got)
	}
	clWaitOK(t, n)
	v := jsonValue(8192)
	okCmd(t, c, "SET", "{tag}a", v, "COMPRESS")
	okCmd(t, c, "CLIENT", "COMPRESSION", "ON")
	okCmd(t, c, "MSET", "{tag}b", v, "{tag}c", v)
	expectCompression(t, c, "{tag}a", "lz4")
	expectCompression(t, c, "{tag}b", "lz4")
	if got := c.DoS("MGET", "{tag}a", "{tag}c"); got != fmt.Sprintf("*[%q, %q]", v, v) {
		t.Errorf("MGET: %.60s", got)
	}
	if got := c.DoS("CLUSTER", "COUNTKEYSINSLOT", c.DoS("CLUSTER", "KEYSLOT", "{tag}")[1:]); got != ":3" {
		t.Errorf("COUNTKEYSINSLOT: %s", got)
	}
}
