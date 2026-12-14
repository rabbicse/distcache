// Internal consistency tests for the generated COMMAND DOCS tables.
package server

import (
	"slices"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
)

// TestRedisCommandDocsSorted checks the generated tables are sorted by name
// at every level, which findDoc's binary search needs.
func TestRedisCommandDocsSorted(t *testing.T) {
	byName := func(a, b commandDoc) int { return strings.Compare(a.Name, b.Name) }
	if !slices.IsSortedFunc(redisCommandDocs, byName) {
		t.Fatal("redisCommandDocs is not sorted by name")
	}
	for _, d := range redisCommandDocs {
		if !slices.IsSortedFunc(d.Subs, byName) {
			t.Errorf("%s: subcommands are not sorted by name", d.Name)
		}
		for _, s := range d.Subs {
			if !strings.HasPrefix(s.Name, d.Name+"|") {
				t.Errorf("%s: subcommand named %s", d.Name, s.Name)
			}
		}
	}
}

// TestRedisCommandDocsCoverCommands checks every built-in Redis command the
// server registers, and each of its subcommands, has Redis's docs, so none
// falls back to the summary-and-link entry of a DistCache-only command.
func TestRedisCommandDocsCoverCommands(t *testing.T) {
	s := New(config.Default(), nil)
	for _, cmd := range s.commands {
		if cmd.Module != "" || redisCommandMeta[cmd.Name] == nil {
			continue
		}
		if redisDocs(cmd, "") == nil {
			t.Errorf("%s has no Redis docs", cmd.Name)
			continue
		}
		for _, sub := range cmd.Subs {
			if redisDocs(cmd, sub) == nil {
				t.Errorf("%s|%s has no Redis docs", cmd.Name, sub)
			}
		}
	}
}

// TestRedisCommandDocsArgs checks the generated argument tables keep the
// rules writeArgs relies on: a known type, sub-arguments exactly for oneof
// and block, and a token for a pure-token.
func TestRedisCommandDocsArgs(t *testing.T) {
	var check func(cmd string, args []moduleArg)
	check = func(cmd string, args []moduleArg) {
		for _, a := range args {
			group := a.Type == argTypeOneOf || a.Type == argTypeBlock
			switch {
			case a.Name == "" || !validModuleArgTypes[a.Type]:
				t.Errorf("%s: argument %q has type %q", cmd, a.Name, a.Type)
			case group != (len(a.Args) > 0):
				t.Errorf("%s: argument %s: sub-arguments do not match type %s", cmd, a.Name, a.Type)
			case a.Type == argTypeToken && a.Token == "" && !a.EmptyToken:
				t.Errorf("%s: pure-token %s has no token", cmd, a.Name)
			}
			check(cmd, a.Args)
		}
	}
	for _, d := range redisCommandDocs {
		check(d.Name, d.Args)
		for _, s := range d.Subs {
			check(s.Name, s.Args)
		}
	}
}
