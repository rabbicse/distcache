// Internal consistency tests for the COMMAND INFO metadata.
package server

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/acl"
	"github.com/rabbicse/distcache/src/internal/config"
)

// TestCommandMetaCoversSubcommands checks every subcommand the server
// implements for a Redis container command has metadata, so its COMMAND INFO
// flags are Redis's (TestRedisCommandDocsCoverCommands does COMMAND DOCS).
func TestCommandMetaCoversSubcommands(t *testing.T) {
	s := New(config.Default(), nil)
	for name, cmd := range s.commands {
		meta := redisCommandMeta[cmd.Name]
		if cmd.Module != "" || meta == nil || len(meta.Subs) == 0 {
			continue
		}
		for _, sub := range cmd.Subs {
			if meta.Subs[sub] == nil {
				t.Errorf("%s|%s has no Redis metadata", name, sub)
			}
		}
	}
}

// TestLegacyKeyRange checks the first, last, step and movable keys derived
// from key specs against what Redis 8.4 reports for sample commands
// (populateCommandLegacyRangeSpec).
func TestLegacyKeyRange(t *testing.T) {
	rng := func(flags uint16, begin, last, step int) acl.KeySpec {
		return acl.KeySpec{Flags: flags, BeginIndex: begin, Find: acl.FindRange, LastKey: last, KeyStep: step}
	}
	keynum := acl.KeySpec{Flags: acl.KeyRO, BeginIndex: 1, Find: acl.FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1}
	cases := []struct {
		name              string
		specs             []acl.KeySpec
		first, last, step int
		movable           bool
	}{
		{"no keys", nil, 0, 0, 0, false},
		{"GET", []acl.KeySpec{rng(acl.KeyRO, 1, 0, 1)}, 1, 1, 1, false},
		{"MGET", []acl.KeySpec{rng(acl.KeyRO, 1, -1, 1)}, 1, -1, 1, false},
		{"MSET", []acl.KeySpec{rng(acl.KeyOW, 1, -1, 2)}, 1, -1, 2, false},
		{"incomplete single range", []acl.KeySpec{rng(acl.KeyRO|acl.KeyIncomplete, 1, 0, 1)}, 1, 1, 1, true},
		{"ZUNIONSTORE", []acl.KeySpec{rng(acl.KeyOW, 1, 0, 1), keynum}, 1, 1, 1, true},
		{"EVAL", []acl.KeySpec{keynum}, 0, 0, 0, true},
		{"overlapping ranges", []acl.KeySpec{rng(acl.KeyRO, 1, 0, 1), rng(acl.KeyOW, 1, 0, 1)}, 1, 1, 1, true},
	}
	for _, tc := range cases {
		first, last, step, movable := legacyKeyRange(tc.specs)
		if first != tc.first || last != tc.last || step != tc.step || movable != tc.movable {
			t.Errorf("%s: got %d %d %d %v, want %d %d %d %v", tc.name, first, last, step, movable, tc.first, tc.last, tc.step, tc.movable)
		}
	}
}
