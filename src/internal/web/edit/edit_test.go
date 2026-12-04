// Tests for Build: commands and guards per kind, refusals, verbatim
// arguments and the RemovesElement flag.

package edit

import (
	"errors"
	"reflect"
	"testing"
)

// TestBuild_Commands pins the commands and guard of every kind.
func TestBuild_Commands(t *testing.T) {
	old := Sum([]byte("old"))
	tests := []struct {
		name string
		c    Change
		cmds [][]string
		g    Guard
	}{
		{"string", Change{Kind: KindStringSet, Key: "k", Args: map[string]string{"value": "v"}, Old: old},
			[][]string{{"SET", "k", "v", "KEEPTTL"}}, Guard{GuardSum, []string{"GET", "k"}, old}},
		{"hash set", Change{Kind: KindHashSet, Key: "h", Args: map[string]string{"field": "f", "value": "v"}, Old: old},
			[][]string{{"HSET", "h", "f", "v"}}, Guard{GuardSum, []string{"HGET", "h", "f"}, old}},
		{"hash add", Change{Kind: KindHashAdd, Key: "h", Args: map[string]string{"field": "f", "value": "v"}},
			[][]string{{"HSET", "h", "f", "v"}}, Guard{GuardAbsent, []string{"HEXISTS", "h", "f"}, ""}},
		{"hash rename field", Change{Kind: KindHashRenameField, Key: "h", Args: map[string]string{"field": "f", "newfield": "g"}, Old: old},
			[][]string{{"HSET", "h", "g", "<value>"}, {"HDEL", "h", "f"}}, Guard{GuardSum, []string{"HGET", "h", "f"}, old}},
		{"hash field ttl", Change{Kind: KindHashFieldTTL, Key: "h", Args: map[string]string{"field": "f", "seconds": "60"}},
			[][]string{{"HEXPIRE", "h", "60", "FIELDS", "1", "f"}}, Guard{GuardExists, []string{"HEXISTS", "h", "f"}, ""}},
		{"hash field persist", Change{Kind: KindHashFieldTTL, Key: "h", Args: map[string]string{"field": "f", "seconds": "0"}},
			[][]string{{"HPERSIST", "h", "FIELDS", "1", "f"}}, Guard{GuardExists, []string{"HEXISTS", "h", "f"}, ""}},
		{"hash field persist empty", Change{Kind: KindHashFieldTTL, Key: "h", Args: map[string]string{"field": "f", "seconds": ""}},
			[][]string{{"HPERSIST", "h", "FIELDS", "1", "f"}}, Guard{GuardExists, []string{"HEXISTS", "h", "f"}, ""}},
		{"hash del", Change{Kind: KindHashDel, Key: "h", Args: map[string]string{"field": "f"}},
			[][]string{{"HDEL", "h", "f"}}, Guard{GuardExists, []string{"HEXISTS", "h", "f"}, ""}},
		{"list set", Change{Kind: KindListSet, Key: "l", Args: map[string]string{"index": "3", "value": "v"}, Old: old},
			[][]string{{"LSET", "l", "3", "v"}}, Guard{GuardSum, []string{"LINDEX", "l", "3"}, old}},
		{"list set normalizes index", Change{Kind: KindListSet, Key: "l", Args: map[string]string{"index": "03", "value": "v"}, Old: old},
			[][]string{{"LSET", "l", "3", "v"}}, Guard{GuardSum, []string{"LINDEX", "l", "3"}, old}},
		{"list push tail", Change{Kind: KindListPush, Key: "l", Args: map[string]string{"end": "tail", "value": "v"}},
			[][]string{{"RPUSH", "l", "v"}}, Guard{GuardType, []string{"TYPE", "l"}, "list"}},
		{"list push head", Change{Kind: KindListPush, Key: "l", Args: map[string]string{"end": "head", "value": "v"}},
			[][]string{{"LPUSH", "l", "v"}}, Guard{GuardType, []string{"TYPE", "l"}, "list"}},
		{"list del", Change{Kind: KindListDel, Key: "l", Args: map[string]string{"index": "3"}, Old: old, Nonce: "n1"},
			[][]string{{"LSET", "l", "3", "\x00distcache-web-deleted:n1"}, {"LREM", "l", "1", "\x00distcache-web-deleted:n1"}}, Guard{GuardSum, []string{"LINDEX", "l", "3"}, old}},
		{"set add", Change{Kind: KindSetAdd, Key: "s", Args: map[string]string{"member": "m"}},
			[][]string{{"SADD", "s", "m"}}, Guard{GuardAbsent, []string{"SISMEMBER", "s", "m"}, ""}},
		{"set rename", Change{Kind: KindSetRename, Key: "s", Args: map[string]string{"member": "m", "newmember": "n"}},
			[][]string{{"SREM", "s", "m"}, {"SADD", "s", "n"}}, Guard{GuardExists, []string{"SISMEMBER", "s", "m"}, ""}},
		{"set del", Change{Kind: KindSetDel, Key: "s", Args: map[string]string{"member": "m"}},
			[][]string{{"SREM", "s", "m"}}, Guard{GuardExists, []string{"SISMEMBER", "s", "m"}, ""}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := Build(tc.c)
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if !reflect.DeepEqual(p.Commands, tc.cmds) {
				t.Errorf("Commands = %q, want %q", p.Commands, tc.cmds)
			}
			if !reflect.DeepEqual(p.Guard, tc.g) {
				t.Errorf("Guard = %+v, want %+v", p.Guard, tc.g)
			}
			if p.Kind != tc.c.Kind || p.Key != tc.c.Key {
				t.Errorf("Kind/Key = %q/%q, want %q/%q", p.Kind, p.Key, tc.c.Kind, tc.c.Key)
			}
		})
	}
}

// TestBuild_Refuses checks that bad input fails with ErrInvalid.
func TestBuild_Refuses(t *testing.T) {
	old := Sum([]byte("old"))
	args := func(kv ...string) map[string]string {
		m := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	tests := []struct {
		name string
		c    Change
	}{
		{"empty key", Change{Kind: KindStringSet, Key: "", Args: args("value", "v"), Old: old}},
		{"missing value", Change{Kind: KindStringSet, Key: "k", Old: old}},
		{"missing old sum", Change{Kind: KindStringSet, Key: "k", Args: args("value", "v")}},
		{"missing field", Change{Kind: KindHashAdd, Key: "h", Args: args("value", "v")}},
		{"empty member", Change{Kind: KindSetAdd, Key: "s", Args: args("member", "")}},
		{"index x", Change{Kind: KindListSet, Key: "l", Args: args("index", "x", "value", "v"), Old: old}},
		{"index 1.5", Change{Kind: KindListDel, Key: "l", Args: args("index", "1.5"), Old: old, Nonce: "n"}},
		{"seconds -1", Change{Kind: KindHashFieldTTL, Key: "h", Args: args("field", "f", "seconds", "-1")}},
		{"seconds abc", Change{Kind: KindHashFieldTTL, Key: "h", Args: args("field", "f", "seconds", "abc")}},
		{"end middle", Change{Kind: KindListPush, Key: "l", Args: args("end", "middle", "value", "v")}},
		{"newfield equals field", Change{Kind: KindHashRenameField, Key: "h", Args: args("field", "f", "newfield", "f"), Old: old}},
		{"newmember equals member", Change{Kind: KindSetRename, Key: "s", Args: args("member", "m", "newmember", "m")}},
		{"list del without nonce", Change{Kind: KindListDel, Key: "l", Args: args("index", "1"), Old: old}},
		{"unknown kind", Change{Kind: "bogus", Key: "k"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Build(tc.c); !errors.Is(err, ErrInvalid) {
				t.Errorf("Build err = %v, want ErrInvalid", err)
			}
		})
	}
}

// TestBuild_ArgsAreVerbatim checks that odd names and values reach the
// commands unchanged.
func TestBuild_ArgsAreVerbatim(t *testing.T) {
	old := Sum([]byte("old"))
	odd := []string{"a b", "\"q\"", "line\nbreak", "\x00\xff", "--"}
	for _, s := range append([]string{""}, odd...) {
		p, err := Build(Change{Kind: KindHashSet, Key: "h", Args: map[string]string{"field": "f", "value": s}, Old: old})
		if err != nil {
			t.Fatalf("value %q: %v", s, err)
		}
		if got := p.Commands[0][3]; got != s {
			t.Errorf("value %q became %q", s, got)
		}
	}
	for _, s := range odd {
		p, err := Build(Change{Kind: KindHashSet, Key: s, Args: map[string]string{"field": s, "value": "v"}, Old: old})
		if err != nil {
			t.Fatalf("name %q: %v", s, err)
		}
		if cmd := p.Commands[0]; cmd[1] != s || cmd[2] != s {
			t.Errorf("name %q became %q", s, cmd)
		}
		if g := p.Guard.Read; g[1] != s || g[2] != s {
			t.Errorf("guard for %q became %q", s, g)
		}
		p, err = Build(Change{Kind: KindSetRename, Key: "s", Args: map[string]string{"member": s, "newmember": s + "2"}})
		if err != nil {
			t.Fatalf("member %q: %v", s, err)
		}
		if p.Commands[0][2] != s || p.Commands[1][2] != s+"2" {
			t.Errorf("member %q became %q", s, p.Commands)
		}
	}
}

// TestBuild_RemovesElement checks which kinds may empty the key.
func TestBuild_RemovesElement(t *testing.T) {
	old := Sum([]byte("old"))
	all := map[Kind]map[string]string{
		KindStringSet:       {"value": "v"},
		KindHashSet:         {"field": "f", "value": "v"},
		KindHashAdd:         {"field": "f", "value": "v"},
		KindHashRenameField: {"field": "f", "newfield": "g"},
		KindHashFieldTTL:    {"field": "f", "seconds": "5"},
		KindHashDel:         {"field": "f"},
		KindListSet:         {"index": "0", "value": "v"},
		KindListPush:        {"end": "head", "value": "v"},
		KindListDel:         {"index": "0"},
		KindSetAdd:          {"member": "m"},
		KindSetRename:       {"member": "m", "newmember": "n"},
		KindSetDel:          {"member": "m"},
	}
	removes := map[Kind]bool{KindHashDel: true, KindListDel: true, KindSetDel: true, KindSetRename: true}
	for k, a := range all {
		p, err := Build(Change{Kind: k, Key: "k", Args: a, Old: old, Nonce: "n"})
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		if p.RemovesElement != removes[k] {
			t.Errorf("%s RemovesElement = %v, want %v", k, p.RemovesElement, removes[k])
		}
	}
}

// TestSum pins the digest format.
func TestSum(t *testing.T) {
	const want = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if got := Sum(nil); got != want {
		t.Errorf("Sum(nil) = %s, want %s", got, want)
	}
}
