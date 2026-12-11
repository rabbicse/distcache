// The tests --protobuf can run against a server's protobuf port.

package main

import (
	"math/rand/v2"

	"github.com/rabbicse/distcache/src/internal/pbwire"
)

// protobufTests are the tests --protobuf runs when -t does not choose.
var protobufTests = []string{"ping", "set", "get", "incr"}

// protobufGenerators are protobufTests as protobuf requests. Each does the
// work of its RESP counterpart in generators, with the same allocations
// (AppendRequestStrings mirrors resp.AppendCommandStrings), so a comparison
// of the two measures the formats and not the way they are built.
var protobufGenerators = map[string]cmdGen{
	"ping": func(dst []byte, _, _ string, _ *rand.Rand, _ bool) []byte {
		return pbwire.AppendRequestStrings(dst, "PING")
	},
	"set": func(dst []byte, k, v string, _ *rand.Rand, _ bool) []byte {
		return pbwire.AppendRequestStrings(dst, "SET", k, v)
	},
	"get": func(dst []byte, k, _ string, _ *rand.Rand, _ bool) []byte {
		return pbwire.AppendRequestStrings(dst, "GET", k)
	},
	"incr": func(dst []byte, k, _ string, _ *rand.Rand, _ bool) []byte {
		return pbwire.AppendRequestStrings(dst, "INCR", "counter:"+k)
	},
}
