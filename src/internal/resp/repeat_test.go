// Tests for taking the next pipelined request only when it repeats one.
package resp

import (
	"bytes"
	"testing"
)

func TestNextRepeat(t *testing.T) {
	first := AppendCommandStrings(nil, "SADD", "k", "a")
	cases := []struct {
		name  string
		next  []byte
		arity int
		want  bool
	}{
		{"same command and key", AppendCommandStrings(nil, "SADD", "k", "b"), -3, true},
		{"more arguments", AppendCommandStrings(nil, "SADD", "k", "b", "c"), -3, true},
		{"exact arity", AppendCommandStrings(nil, "SADD", "k", "b"), 3, true},
		{"too few arguments", AppendCommandStrings(nil, "SADD", "k"), -3, false},
		{"wrong exact arity", AppendCommandStrings(nil, "SADD", "k", "b", "c"), 3, false},
		{"other key", AppendCommandStrings(nil, "SADD", "j", "b"), -3, false},
		{"longer key", AppendCommandStrings(nil, "SADD", "kk", "b"), -3, false},
		{"other command", AppendCommandStrings(nil, "SREM", "k", "b"), -3, false},
		{"other case", AppendCommandStrings(nil, "sadd", "k", "b"), -3, false},
		{"incomplete", AppendCommandStrings(nil, "SADD", "k", "b")[:20], -3, false},
		{"inline", []byte("SADD k b\r\n"), -3, false},
		{"nothing", nil, -3, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := append(append([]byte(nil), first...), tc.next...)
			r := NewReader(bytes.NewReader(in), 4096)
			args, err := r.ReadCommand()
			if err != nil {
				t.Fatal(err)
			}
			before, consumed := r.Buffered(), r.Consumed()
			next, ok := r.NextRepeat(args[0], args[1], tc.arity)
			if ok != tc.want {
				t.Fatalf("NextRepeat = %q, %v; want ok %v", next, ok, tc.want)
			}
			if !ok {
				if r.Buffered() != before || r.Consumed() != consumed {
					t.Fatalf("a refused request was consumed")
				}
				return
			}
			if r.Buffered() != 0 || r.Consumed() != int64(len(in)) {
				t.Fatalf("buffered %d, consumed %d of %d", r.Buffered(), r.Consumed(), len(in))
			}
			if string(next[0]) != "SADD" || string(next[2]) != "b" {
				t.Fatalf("args = %q", next)
			}
		})
	}
}
