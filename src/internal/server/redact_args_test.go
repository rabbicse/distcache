// Unit tests for redactArgs, the masking SLOWLOG and MONITOR share.
package server

import (
	"reflect"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
)

// argv builds an argument slice from strings.
func argv(a ...string) [][]byte {
	out := make([][]byte, len(a))
	for i, s := range a {
		out[i] = []byte(s)
	}
	return out
}

// TestRedactArgs checks each secret-bearing form is masked, other commands
// come back as the same slice, and the input is never modified.
func TestRedactArgs(t *testing.T) {
	s := New(config.Default(), nil)
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"auth password", []string{"AUTH", "p"}, []string{"AUTH", "(redacted)"}},
		{"auth user password", []string{"AUTH", "u", "p"}, []string{"AUTH", "(redacted)", "(redacted)"}},
		{"hello auth", []string{"HELLO", "3", "AUTH", "u", "p"}, []string{"HELLO", "3", "AUTH", "(redacted)", "(redacted)"}},
		{"hello auth no version", []string{"HELLO", "AUTH", "u", "p"}, []string{"HELLO", "AUTH", "(redacted)", "(redacted)"}},
		{"hello setname auth", []string{"HELLO", "3", "SETNAME", "n", "AUTH", "u", "p"},
			[]string{"HELLO", "3", "SETNAME", "n", "AUTH", "(redacted)", "(redacted)"}},
		{"hello setname named auth", []string{"HELLO", "3", "SETNAME", "auth", "AUTH", "u", "p"},
			[]string{"HELLO", "3", "SETNAME", "auth", "AUTH", "(redacted)", "(redacted)"}},
		{"hello unknown option stops", []string{"HELLO", "3", "FOO", "AUTH", "u", "p"}, []string{"HELLO", "3", "FOO", "AUTH", "u", "p"}},
		{"hello without auth", []string{"HELLO", "3"}, []string{"HELLO", "3"}},
		{"config set mixed case pairs", []string{"config", "SET", "RequirePass", "x", "maxmemory", "1gb", "MasterAuth", "y"},
			[]string{"config", "SET", "RequirePass", "(redacted)", "maxmemory", "1gb", "MasterAuth", "(redacted)"}},
		{"config set tls pass", []string{"CONFIG", "SET", "tls-key-file-pass", "k", "tls-client-key-file-pass", "c"},
			[]string{"CONFIG", "SET", "tls-key-file-pass", "(redacted)", "tls-client-key-file-pass", "(redacted)"}},
		{"config set plain", []string{"CONFIG", "SET", "maxmemory", "1gb"}, []string{"CONFIG", "SET", "maxmemory", "1gb"}},
		{"config get", []string{"CONFIG", "GET", "requirepass"}, []string{"CONFIG", "GET", "requirepass"}},
		{"get", []string{"GET", "k"}, []string{"GET", "k"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := argv(tc.in...)
			orig := argv(tc.in...)
			got := redactArgs(s.lookupCommand(in[0]), in)
			if !reflect.DeepEqual(got, argv(tc.want...)) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			if !reflect.DeepEqual(in, orig) {
				t.Errorf("input was modified: %q", in)
			}
			if reflect.DeepEqual(tc.in, tc.want) && &got[0] != &in[0] {
				t.Error("unmasked command did not return the original slice")
			}
		})
	}
	if got := redactArgs(nil, argv("NOPE", "x")); len(got) != 2 {
		t.Errorf("unknown command: got %q", got)
	}
}
