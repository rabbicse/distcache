// Tests that COMMAND INFO and COMMAND DOCS report what Redis 8.4 does for key
// specs, tips, container commands and their subcommand entries.
package server_test

import (
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestCommandInfoKeySpecs checks COMMAND INFO lists key specs (with notes
// where Redis has them) and subcommand entries with flags, legacy key range,
// tips and key specs.
func TestCommandInfoKeySpecs(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		// A plain command: one range spec.
		testutil.S(`*[*["get", :2, *[+readonly, +fast], :1, :1, :1, *[+@read, +@string, +@fast], *[], `+
			`*[*["flags", *[+RO, +access], "begin_search", *["type", "index", "spec", *["index", :1]], `+
			`"find_keys", *["type", "range", "spec", *["lastkey", :0, "keystep", :1, "limit", :0]]]], *[]]]`,
			"COMMAND", "INFO", "get"),
		// A spec with notes.
		testutil.S(`*[*["set", :-3, *[+write, +denyoom], :1, :1, :1, *[+@write, +@string, +@slow], *[], `+
			`*[*["notes", "RW and ACCESS due to the optional `+"`GET`"+` argument", "flags", `+
			`*[+RW, +access, +update, +variable_flags], "begin_search", *["type", "index", "spec", *["index", :1]], `+
			`"find_keys", *["type", "range", "spec", *["lastkey", :0, "keystep", :1, "limit", :0]]]], *[]]]`,
			"COMMAND", "INFO", "set"),
		// A subcommand looked up by its full name: its own flags, tips and keys.
		testutil.S(`*[*["object|encoding", :3, *[+readonly], :2, :2, :1, *[+@keyspace, +@read, +@slow], *["nondeterministic_output"], `+
			`*[*["flags", *[+RO], "begin_search", *["type", "index", "spec", *["index", :2]], `+
			`"find_keys", *["type", "range", "spec", *["lastkey", :0, "keystep", :1, "limit", :0]]]], *[]]]`,
			"COMMAND", "INFO", "object|encoding"),
		testutil.S(`*[*["client|kill", :-3, *[+admin, +noscript, +loading, +stale], :0, :0, :0, `+
			`*[+@admin, +@slow, +@dangerous, +@connection], *[], *[], *[]]]`,
			"COMMAND", "INFO", "client|kill"),
		testutil.S(`*[*["config|set", :-4, *[+admin, +noscript, +loading, +stale], :0, :0, :0, `+
			`*[+@admin, +@slow, +@dangerous], *["request_policy:all_nodes", "response_policy:all_succeeded"], *[], *[]]]`,
			"COMMAND", "INFO", "config|set"),
		testutil.S("*[(nil)]", "COMMAND", "INFO", "client|nosuch"),
	})
	// The container itself has no flags (Redis hides the sentinel flag) and
	// lists each subcommand with its flags.
	v, err := c.Do("COMMAND", "INFO", "client")
	if err != nil {
		t.Fatal(err)
	}
	info := v.Elems[0].Elems
	if got := testutil.Render(info[2], false); got != "*[]" {
		t.Errorf("client flags = %s, want *[]", got)
	}
	var kill string
	for _, sub := range info[9].Elems {
		if string(sub.Elems[0].Str) == "client|kill" {
			kill = testutil.Render(sub.Elems[2], false)
		}
	}
	if want := `*[+admin, +noscript, +loading, +stale]`; kill != want {
		t.Errorf("client|kill flags in COMMAND INFO client = %q, want %q", kill, want)
	}
}

// TestCommandDocsSubcommands checks COMMAND DOCS answers with Redis's
// summary, since, group and complexity, history, arguments, and a
// subcommands map for container commands, and accepts a subcommand's full
// name.
func TestCommandDocsSubcommands(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`*["get", *["summary", "Returns the string value of a key.", "since", "1.0.0", "group", "string", "complexity", "O(1)", `+
			`"arguments", *[*["name", "key", "type", "key", "display_text", "key", "key_spec_index", :0]]]]`,
			"COMMAND", "DOCS", "get"),
		testutil.S(`*["client|getname", *["summary", "Returns the name of the connection.", "since", "2.6.9", "group", "connection", "complexity", "O(1)"]]`,
			"COMMAND", "DOCS", "client|getname"),
		testutil.S("*[]", "COMMAND", "DOCS", "client|nosuch"),
	})
	v, err := c.Do("COMMAND", "DOCS", "client")
	if err != nil {
		t.Fatal(err)
	}
	doc := v.Elems[1].Elems
	var subs []string
	for i := 0; i+1 < len(doc); i += 2 {
		if string(doc[i].Str) != "subcommands" {
			continue
		}
		for j := 0; j+1 < len(doc[i+1].Elems); j += 2 {
			subs = append(subs, string(doc[i+1].Elems[j].Str))
		}
		kill := testutil.Render(doc[i+1].Elems[indexOf(subs, "client|kill")*2+1], false)
		want := `*["summary", "Terminates open connections.", "since", "2.4.0", "group", "connection", ` +
			`"complexity", "O(N) where N is the number of client connections", "history", ` +
			`*[*["2.8.12", "Added new filter format."], *["2.8.12", "` + "`ID`" + ` option."], ` +
			`*["3.2.0", "Added ` + "`master`" + ` type in for ` + "`TYPE`" + ` option."], ` +
			`*["5.0.0", "Replaced ` + "`slave` `TYPE`" + ` with ` + "`replica`. `slave`" + ` still supported for backward compatibility."], ` +
			`*["6.2.0", "` + "`LADDR`" + ` option."], *["7.4.0", "` + "`MAXAGE`" + ` option."]], "arguments", *[`
		// The argument table itself is checked against Redis in
		// command_docs_test.go.
		if !strings.HasPrefix(kill, want) {
			t.Errorf("client|kill docs = %s\nwant %s", kill, want)
		}
	}
	if indexOf(subs, "client|kill") < 0 || indexOf(subs, "client|id") < 0 {
		t.Errorf("COMMAND DOCS client subcommands = %v", subs)
	}
}

// indexOf returns the index of s in l, or -1.
func indexOf(l []string, s string) int {
	for i, e := range l {
		if e == s {
			return i
		}
	}
	return -1
}
