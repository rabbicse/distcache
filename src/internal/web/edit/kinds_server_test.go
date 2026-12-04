// Tests for the server action builders: slow log reset, client kill and
// config set and rewrite.

package edit

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// TestBuild_ServerKinds checks the commands, key and guard of each server action.
func TestBuild_ServerKinds(t *testing.T) {
	tests := []struct {
		name string
		c    Change
		want [][]string
	}{
		{"slowlog reset", Change{Kind: KindSlowlogReset}, [][]string{{"SLOWLOG", "RESET"}}},
		{"client kill", Change{Kind: KindClientKill, Args: map[string]string{"id": "42"}}, [][]string{{"CLIENT", "KILL", "ID", "42"}}},
		{"config set", Change{Kind: KindConfigSet, Args: map[string]string{"name": "maxmemory-policy", "value": "allkeys-lru"}},
			[][]string{{"CONFIG", "SET", "maxmemory-policy", "allkeys-lru"}}},
		{"config set empty value", Change{Kind: KindConfigSet, Args: map[string]string{"name": "save", "value": ""}},
			[][]string{{"CONFIG", "SET", "save", ""}}},
		{"config rewrite", Change{Kind: KindConfigRewrite}, [][]string{{"CONFIG", "REWRITE"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := Build(tc.c)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(p.Commands, tc.want) {
				t.Errorf("Commands = %q, want %q", p.Commands, tc.want)
			}
			if p.Key != "" || p.Guard.Mode != GuardNone {
				t.Errorf("Key = %q, guard mode = %d; want no key and GuardNone", p.Key, p.Guard.Mode)
			}
		})
	}
}

// TestBuild_ServerKindsRefuse checks that malformed ids and names are refused.
func TestBuild_ServerKindsRefuse(t *testing.T) {
	var bad []Change
	for _, id := range []string{"", "0", "-3", "07", "1 2", "x"} {
		bad = append(bad, Change{Kind: KindClientKill, Args: map[string]string{"id": id}})
	}
	for _, n := range []string{"", "Max Memory", "maxmemory\n", strings.Repeat("a", 65)} {
		bad = append(bad, Change{Kind: KindConfigSet, Args: map[string]string{"name": n, "value": "1"}})
	}
	bad = append(bad, Change{Kind: KindConfigSet, Args: map[string]string{"name": "maxmemory"}})
	for _, c := range bad {
		if _, err := Build(c); !errors.Is(err, ErrInvalid) {
			t.Errorf("Build(%v) error = %v, want ErrInvalid", c, err)
		}
	}
}
