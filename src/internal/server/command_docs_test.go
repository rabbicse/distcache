// Tests that COMMAND DOCS answers as redis-server 8.4.8 does, argument
// tables included, in RESP2 and RESP3.
package server_test

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// docsGoldenCommands are the commands of testdata/command_docs_redis.resp, in
// its order (src/cmd/gencommandmeta -golden writes it from the capture).
var docsGoldenCommands = []string{"set", "get", "zadd", "xadd", "client|kill", "vadd"}

// loadDocsGolden reads Redis's RESP2 reply to COMMAND DOCS with
// docsGoldenCommands as arguments.
func loadDocsGolden(t *testing.T) resp.Value {
	t.Helper()
	raw, err := os.ReadFile("testdata/command_docs_redis.resp")
	if err != nil {
		t.Fatal(err)
	}
	v, err := resp.NewReader(bytes.NewReader(raw), 64*1024).ReadValue()
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Elems) != 2*len(docsGoldenCommands) {
		t.Fatalf("golden has %d elements, want %d", len(v.Elems), 2*len(docsGoldenCommands))
	}
	return v
}

// flattenRESP3 returns v with RESP3 maps and sets turned into the flat
// arrays RESP2 shows them as.
func flattenRESP3(v resp.Value) resp.Value {
	if v.Type == '%' || v.Type == '~' {
		v.Type = '*'
	}
	if len(v.Elems) > 0 {
		elems := make([]resp.Value, len(v.Elems))
		for i, e := range v.Elems {
			elems[i] = flattenRESP3(e)
		}
		v.Elems = elems
	}
	return v
}

// compareDocs checks got, a COMMAND DOCS reply flattened to RESP2 form,
// against want, Redis's, entry by entry. Command names compare without
// case: Redis's vector set module registers VADD in upper case, and the
// server names every command in lower case.
func compareDocs(t *testing.T, got, want resp.Value) {
	t.Helper()
	if len(got.Elems) != len(want.Elems) {
		t.Fatalf("%d elements, want %d: %s", len(got.Elems), len(want.Elems), testutil.Render(got, false))
	}
	for i := 0; i+1 < len(want.Elems); i += 2 {
		name := string(want.Elems[i].Str)
		if g := string(got.Elems[i].Str); !strings.EqualFold(g, name) {
			t.Errorf("entry %d is %q, want %q", i/2, g, name)
		}
		if g, w := testutil.Render(got.Elems[i+1], false), testutil.Render(want.Elems[i+1], false); g != w {
			t.Errorf("%s:\n got %s\nwant %s", name, g, w)
		}
	}
}

// TestCommandDocsMatchRedis checks COMMAND DOCS for SET, GET, ZADD, XADD,
// CLIENT KILL and VADD against the reply of redis-server 8.4.8: every field,
// the argument tables and their order, in RESP2 and in RESP3, where the
// maps and sets must also carry their RESP3 types.
func TestCommandDocsMatchRedis(t *testing.T) {
	want := loadDocsGolden(t)
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	args := append([]string{"COMMAND", "DOCS"}, docsGoldenCommands...)

	got, err := c.Do(args...)
	if err != nil {
		t.Fatal(err)
	}
	compareDocs(t, got, want)

	if v := c.DoS("HELLO", "3"); v[0] != '%' {
		t.Fatalf("HELLO 3: %s", v)
	}
	got3, err := c.Do(args...)
	if err != nil {
		t.Fatal(err)
	}
	if got3.Type != '%' {
		t.Fatalf("RESP3 reply type %q, want a map", got3.Type)
	}
	checkDocsTypes(t, got3)
	compareDocs(t, flattenRESP3(got3), want)
}

// checkDocsTypes checks the RESP3 types of a COMMAND DOCS reply: each entry
// is a map, doc_flags, history and argument flags are sets, arguments is an
// array of maps, subcommands a map of entries.
func checkDocsTypes(t *testing.T, docs resp.Value) {
	t.Helper()
	for i := 0; i+1 < len(docs.Elems); i += 2 {
		name, doc := string(docs.Elems[i].Str), docs.Elems[i+1]
		if doc.Type != '%' {
			t.Errorf("%s: entry type %q, want a map", name, doc.Type)
			continue
		}
		for j := 0; j+1 < len(doc.Elems); j += 2 {
			val := doc.Elems[j+1]
			switch key := string(doc.Elems[j].Str); key {
			case "doc_flags", "history":
				if val.Type != '~' {
					t.Errorf("%s %s: type %q, want a set", name, key, val.Type)
				}
			case "arguments":
				checkArgTypes(t, name, val)
			case "subcommands":
				if val.Type != '%' {
					t.Errorf("%s subcommands: type %q, want a map", name, val.Type)
				}
				checkDocsTypes(t, val)
			}
		}
	}
}

// checkArgTypes checks the RESP3 types of an "arguments" array.
func checkArgTypes(t *testing.T, name string, args resp.Value) {
	t.Helper()
	if args.Type != '*' {
		t.Errorf("%s arguments: type %q, want an array", name, args.Type)
	}
	for _, a := range args.Elems {
		if a.Type != '%' {
			t.Errorf("%s argument: type %q, want a map", name, a.Type)
			continue
		}
		for j := 0; j+1 < len(a.Elems); j += 2 {
			switch string(a.Elems[j].Str) {
			case "flags":
				if a.Elems[j+1].Type != '~' {
					t.Errorf("%s argument flags: type %q, want a set", name, a.Elems[j+1].Type)
				}
			case "arguments":
				checkArgTypes(t, name, a.Elems[j+1])
			}
		}
	}
}

// TestCommandDocsCachedPerProtocol checks the full COMMAND DOCS reply, which
// the server encodes once per protocol, stays the same across calls and is
// not mixed up between a RESP2 and a RESP3 connection.
func TestCommandDocsCachedPerProtocol(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c2 := testutil.MustDial(t, addr)
	c3 := testutil.MustDial(t, addr)
	if v := c3.DoS("HELLO", "3"); v[0] != '%' {
		t.Fatalf("HELLO 3: %s", v)
	}
	first := c2.DoS("COMMAND", "DOCS")
	v3, err := c3.Do("COMMAND", "DOCS")
	if err != nil {
		t.Fatal(err)
	}
	if v3.Type != '%' || v3.Elems[1].Type != '%' {
		t.Fatalf("RESP3 COMMAND DOCS: reply type %q, entry type %q, want maps", v3.Type, v3.Elems[1].Type)
	}
	if second := c2.DoS("COMMAND", "DOCS"); second != first {
		t.Error("RESP2 COMMAND DOCS changed after a RESP3 call")
	}
	if flat := testutil.Render(flattenRESP3(v3), false); flat != first {
		t.Error("RESP3 COMMAND DOCS differs from RESP2 apart from the types")
	}
	// A named command answers with the same entry as the full reply.
	if got := c2.DoS("COMMAND", "DOCS", "set"); !strings.Contains(first, strings.TrimSuffix(strings.TrimPrefix(got, "*["), "]")) {
		t.Errorf("COMMAND DOCS set is not the entry of the full reply: %s", got)
	}
}

// TestCommandDocsDifferentialRedis compares COMMAND DOCS for the golden
// commands with a live Redis 8.4 when one is available (StartRedis). A
// command the Redis lacks (VADD without the vector set module) is skipped.
// Not parallel: it may use the shared REDIS_SERVER_ADDR server.
func TestCommandDocsDifferentialRedis(t *testing.T) {
	redisAddr, ok := testutil.StartRedis(t)
	if !ok {
		t.Skip("redis-server not available (install it or set REDIS_SERVER_ADDR)")
	}
	_, addr := testutil.StartServer(t, nil)
	dc := testutil.MustDial(t, addr)
	rc := testutil.MustDial(t, redisAddr)
	ver := testutil.RedisVersion(rc)
	for _, c := range []*testutil.Client{dc, rc} {
		if v := c.DoS("HELLO", "3"); v[0] != '%' {
			t.Fatalf("HELLO 3: %s", v)
		}
	}
	for _, name := range docsGoldenCommands {
		want, err := rc.Do("COMMAND", "DOCS", name)
		if err != nil {
			t.Fatal(err)
		}
		if len(want.Elems) == 0 {
			t.Logf("redis %s has no %s; skipped", ver, name)
			continue
		}
		got, err := dc.Do("COMMAND", "DOCS", name)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Elems) != 2 {
			t.Errorf("%s: no docs: %s", name, testutil.Render(got, false))
			continue
		}
		if g, w := testutil.Render(got.Elems[1], false), testutil.Render(want.Elems[1], false); g != w {
			t.Errorf("%s differs from redis %s (regenerate with src/cmd/gencommandmeta -docs):\n got %s\nwant %s", name, ver, g, w)
		}
	}
}
