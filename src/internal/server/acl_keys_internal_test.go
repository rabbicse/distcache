// Internal tests that keep the ACL view of the command table in step with the
// keys the commands lock and touch: every command with keys has ACL key
// specs, and for sample invocations the ACL check covers every key the
// dispatcher locks.
package server

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/acl"
	"github.com/rabbicse/distcache/src/internal/config"
)

// aclKeyPositions returns the argument indexes the ACL check looks at for
// args, sorted.
func aclKeyPositions(cmd *Command, args [][]byte) []int {
	var pos []int
	for _, k := range aclCommandOf(cmd, args).Keys(args, nil) {
		pos = append(pos, k.Pos)
	}
	slices.Sort(pos)
	return pos
}

// lockedKeyPositions returns the argument indexes the dispatcher locks for
// args: the declared keys and the LockKeys ones.
func lockedKeyPositions(cmd *Command, args [][]byte) []int {
	pos, _ := cmd.KeyPositions(args)
	pos = slices.Clone(pos)
	if cmd.LockKeys != nil {
		more, _ := cmd.LockKeys(args)
		pos = append(pos, more...)
	}
	slices.Sort(pos)
	return slices.Compact(pos)
}

// splitArgs turns a space-separated command line into arguments; a pair
// of single quotes is an empty argument.
func splitArgs(line string) [][]byte {
	var args [][]byte
	for _, f := range strings.Fields(line) {
		if f == "''" {
			f = ""
		}
		args = append(args, []byte(f))
	}
	return args
}

// TestACLEveryKeyedCommandHasKeySpecs fails when a registered command that
// locks keys has no ACL key spec, so a user's key patterns would not apply
// to it.
func TestACLEveryKeyedCommandHasKeySpecs(t *testing.T) {
	s := New(config.Default(), nil)
	for name, cmd := range s.commands {
		if cmd.acl == nil {
			t.Errorf("%s: no ACL view", name)
			continue
		}
		hasKeys := cmd.acl.HasKeys()
		for _, sub := range cmd.acl.Subs {
			hasKeys = hasKeys || sub.HasKeys()
		}
		if (cmd.First > 0 || cmd.Keys != nil) && !hasKeys {
			t.Errorf("%s locks keys but has no ACL key spec", name)
		}
	}
}

// TestACLFixedKeyRangesCovered checks, for every command with a fixed key
// range and no subcommands, at several argument counts, that the ACL check
// covers every key the dispatcher locks.
func TestACLFixedKeyRangesCovered(t *testing.T) {
	s := New(config.Default(), nil)
	for name, cmd := range s.commands {
		if cmd.Keys != nil || cmd.First == 0 || len(cmd.Subs) > 0 {
			continue
		}
		minArgs, maxArgs := cmd.Arity, cmd.Arity
		if cmd.Arity < 0 {
			minArgs, maxArgs = -cmd.Arity, -cmd.Arity+5
		}
		for n := minArgs; n <= maxArgs; n++ {
			args := [][]byte{[]byte(name)}
			for i := 1; i < n; i++ {
				args = append(args, fmt.Appendf(nil, "a%d", i))
			}
			locked, checked := lockedKeyPositions(cmd, args), aclKeyPositions(cmd, args)
			for _, p := range locked {
				if !slices.Contains(checked, p) {
					t.Errorf("%q: key at %d is locked but not ACL-checked (locked %v, checked %v)", args, p, locked, checked)
				}
			}
		}
	}
}

// TestACLMovableKeysCovered checks the commands whose keys move (numkeys,
// keywords, subcommands) on sample invocations, valid ones and some the
// handler rejects: the ACL check must cover every key the dispatcher locks.
func TestACLMovableKeysCovered(t *testing.T) {
	s := New(config.Default(), nil)
	lines := []string{
		"msetex 1 k1 v", "msetex 2 k1 v k2 v", "msetex 3 k1 v k2 v k3 v EX 10", "msetex 2 k1 v k2 v NX PX 5",
		"msetex 02 k1 v k2 v", "msetex +2 k1 v k2 v", "msetex 3 k1 v k2 v",
		"migrate h 1 k 0 5", "migrate h 1 '' 0 5 KEYS k1 k2", "migrate h 1 '' 0 5 COPY REPLACE AUTH pw KEYS k1",
		"migrate h 1 '' 0 5 AUTH2 u keys KEYS k1 k2", "migrate h 1 k 0 5 KEYS k1",
		"set k v IFEQ x", "set k v IFDNE abc GET", "delex k", "delex k IFEQ v", "digest k",
		"xackdel s g IDS 1 1-0", "xackdel s g KEEPREF IDS 2 1-0 2-0", "xdelex s IDS 1 1-0", "xdelex s ACKED IDS 1 1-0",
		"xadd s KEEPREF MAXLEN 10 * f v", "xadd s ACKED MINID 0 * f v", "xtrim s MAXLEN 1 ACKED",
		"restore-asking k 0 payload", "bf.add k i", "bf.madd k a b", "bf.insert k ITEMS a",
		"bf.exists k i", "bf.mexists k a b", "bf.info k", "bf.card k", "bf.reserve k 0.1 10",
		"bf.scandump k 0", "bf.loadchunk k 1 data", "bf.debug k",
		"tdigest.merge d 2 a b", "tdigest.merge d 02 a b", "tdigest.merge d 1 a COMPRESSION 100 OVERRIDE",
		"zunionstore d 2 a b", "zunionstore d 02 a b", "sintercard 2 a b", "eval s 2 a b", "eval s 02 a b",
		"fcall f 2 a b", "lmpop 2 a b LEFT", "zmpop 2 a b MIN", "blmpop 0 2 a b LEFT", "bzmpop 0 2 a b MIN",
		"xread STREAMS a b 0 0", "xreadgroup GROUP g c STREAMS a b 0 0", "georadius a 0 0 1 m STORE d",
		// The handler stores into the last STORE or STOREDIST; the key spec
		// finds the first.
		"georadius a 0 0 1 m STORE ok STORE d", "georadius a 0 0 1 m STOREDIST ok STORE d",
		"georadiusbymember a m 1 m STORE ok STOREDIST d", "georadiusbymember a m 1 m STOREDIST ok STOREDIST d",
		"sort a STORE ok STORE d",
		"sort a BY w GET x STORE d", "memory usage k", "object encoding k", "pfmerge d",
	}
	// DEBUG OBJECT key is checked as DEBUG alone, as in Redis: DEBUG has
	// no key specs and needs @admin anyway.
	for _, line := range lines {
		args := splitArgs(line)
		cmd := s.commands[string(args[0])]
		if cmd == nil {
			t.Errorf("%s: unknown command", args[0])
			continue
		}
		locked, checked := lockedKeyPositions(cmd, args), aclKeyPositions(cmd, args)
		for _, p := range locked {
			if !slices.Contains(checked, p) {
				t.Errorf("%q: key at %d is locked but not ACL-checked (locked %v, checked %v)", line, p, locked, checked)
			}
		}
	}
}

// TestACLModuleCommandKeys checks the access BF.* commands ask of their key:
// writes read and write access, the others read access.
func TestACLModuleCommandKeys(t *testing.T) {
	s := New(config.Default(), nil)
	for _, reg := range moduleRegs {
		for _, mc := range reg.commands {
			// Movable keys are covered by TestACLMovableKeysCovered.
			if mc.Keys != nil {
				continue
			}
			cmd := s.commands[mc.Name]
			args := [][]byte{[]byte(mc.Name), []byte("k"), []byte("a"), []byte("b"), []byte("c")}
			keys := cmd.acl.Keys(args, nil)
			if len(keys) != 1 || keys[0].Pos != 1 {
				t.Errorf("%s: keys %v", mc.Name, keys)
				continue
			}
			want := uint16(acl.KeyRO | acl.KeyAccess)
			if strings.Contains(mc.Flags, "write") {
				want = acl.KeyRW | acl.KeyAccess | acl.KeyUpdate
			}
			if keys[0].Flags != want {
				t.Errorf("%s: key flags %b, want %b", mc.Name, keys[0].Flags, want)
			}
		}
	}
}

// TestACLSpecErrorFlags checks that when the arguments do not fit a
// command's key specs, the keys found through its getkeys procedure or the
// dispatcher's positions need the command's access (write commands read and
// write, others read), also for Redis's generic procedures, which give no
// flags in Redis.
func TestACLSpecErrorFlags(t *testing.T) {
	s := New(config.Default(), nil)
	for line, want := range map[string]uint16{
		"zunionstore d 3 a b": acl.KeyRW | acl.KeyAccess | acl.KeyUpdate,
		"sintercard 3 a b":    acl.KeyRO | acl.KeyAccess,
		"pfmerge d":           acl.KeyRW | acl.KeyAccess | acl.KeyUpdate,
	} {
		args := splitArgs(line)
		cmd := s.commands[string(args[0])]
		keys := aclCommandOf(cmd, args).Keys(args, nil)
		if len(keys) == 0 {
			t.Errorf("%q: no keys", line)
		}
		for _, k := range keys {
			if k.Flags != want {
				t.Errorf("%q: key at %d has flags %b, want %b", line, k.Pos, k.Flags, want)
			}
		}
	}
}

// TestGeoRadiusKeysScanFromOptions checks georadiusKeys starts looking for
// STORE/STOREDIST at argument 5 like Redis's georadiusGetKeys, so a member
// named "store" is not an option, and that the last store key wins.
func TestGeoRadiusKeysScanFromOptions(t *testing.T) {
	b := func(s ...string) [][]byte {
		var out [][]byte
		for _, x := range s {
			out = append(out, []byte(x))
		}
		return out
	}
	cases := []struct {
		args [][]byte
		want []int
	}{
		{b("GEORADIUSBYMEMBER", "a", "store", "10", "km"), []int{1}},
		{b("GEORADIUSBYMEMBER", "a", "storedist", "10", "km"), []int{1}},
		{b("GEORADIUS", "a", "1", "1", "10", "km", "STORE", "d"), []int{1, 7}},
		{b("GEORADIUSBYMEMBER", "a", "m", "10", "km", "storedist", "d"), []int{1, 6}},
		{b("GEORADIUS", "a", "1", "1", "10", "km", "STORE", "d", "STOREDIST", "e"), []int{1, 9}},
		{b("GEORADIUS", "a", "1", "1", "10", "km", "STORE"), []int{1}},
	}
	for _, tc := range cases {
		got, _ := georadiusKeys(tc.args)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q: keys %v, want %v", tc.args, got, tc.want)
		}
	}
}
