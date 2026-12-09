// Tests of the COMMAND DOCS argument tables of module commands.
package server_test

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestModuleDocsArguments checks the "arguments" array of BF.* in COMMAND
// DOCS against what RedisBloom 8.4.0 (src/cmd_info/bf_info.c) passes to
// RedisModule_SetCommandInfo and Redis 8.4 (addReplyCommandArgList) renders:
// key arguments carry key_spec_index, oneof and block no display_text,
// optional/multiple go in a flags set, and BF.DEBUG has no table.
func TestModuleDocsArguments(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	key := `*["name", "key", "type", "key", "display_text", "key", "key_spec_index", :0]`
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`*["bf.card", *["summary", "Returns the cardinality of a Bloom filter", "since", "2.4.4", "group", "module", "complexity", "O(1)", "module", "bf", "arguments", *[`+key+`]]]`,
			"COMMAND", "DOCS", "bf.card"),
		testutil.S(`*["bf.madd", *["summary", "Adds one or more items to a Bloom Filter. A filter will be created if it does not exist", "since", "1.0.0", "group", "module", "complexity", "O(k * n), where k is the number of hash functions and n is the number of items", "module", "bf", "arguments", *[`+key+`, *["name", "item", "type", "string", "display_text", "item", "flags", *[+multiple]]]]]`,
			"COMMAND", "DOCS", "bf.madd"),
		testutil.S(`*["bf.reserve", *["summary", "Creates a new Bloom Filter", "since", "1.0.0", "group", "module", "complexity", "O(1)", "module", "bf", "arguments", *[`+key+`, *["name", "error_rate", "type", "double", "display_text", "error_rate"], *["name", "capacity", "type", "integer", "display_text", "capacity"], *["name", "expansion", "type", "block", "token", "EXPANSION", "flags", *[+optional], "arguments", *[*["name", "expansion", "type", "integer", "display_text", "expansion"]]], *["name", "nonscaling", "type", "pure-token", "display_text", "nonscaling", "token", "NONSCALING", "flags", *[+optional]]]]]`,
			"COMMAND", "DOCS", "bf.reserve"),
		testutil.S(`*["bf.info", *["summary", "Returns information about a Bloom Filter", "since", "1.0.0", "group", "module", "complexity", "O(1)", "module", "bf", "arguments", *[`+key+`, *["name", "single_value", "type", "oneof", "flags", *[+optional], "arguments", *[*["name", "capcaity", "type", "pure-token", "display_text", "capcaity", "token", "CAPACITY"], *["name", "SIZE", "type", "pure-token", "display_text", "SIZE", "token", "SIZE"], *["name", "FILTERS", "type", "pure-token", "display_text", "FILTERS", "token", "FILTERS"], *["name", "ITEMS", "type", "pure-token", "display_text", "ITEMS", "token", "ITEMS"], *["name", "EXPANSION", "type", "pure-token", "display_text", "EXPANSION", "token", "EXPANSION"]]]]]]`,
			"COMMAND", "DOCS", "bf.info"),
		// RedisBloom 8.4.0 gives BF.DEBUG no command info: no arguments.
		testutil.S(`*["bf.debug", *["group", "module", "module", "bf"]]`, "COMMAND", "DOCS", "bf.debug"),
	})
}
