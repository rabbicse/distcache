// Tests for taking the next pipelined request only when it repeats one.
package resp

import (
	"bytes"
	"strings"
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

// What NextRepeat returns must be what ReadCommand would have.
func TestNextRepeatArguments(t *testing.T) {
	for _, extra := range [][]string{
		nil,
		{""},
		{"a", "bb", "123456789", "1234567890"},
		{strings.Repeat("x", 5000), "y"},
		{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"},
	} {
		want := append([]string{"RPUSH", "key"}, extra...)
		in := AppendCommandStrings(AppendCommandStrings(nil, "RPUSH", "key"), want...)
		r := NewReader(bytes.NewReader(in), 16<<10)
		first, err := r.ReadCommand()
		if err != nil {
			t.Fatal(err)
		}
		got, ok := r.NextRepeat(first[0], first[1], -2)
		if !ok || len(got) != len(want) {
			t.Fatalf("NextRepeat = %d arguments, %v; want %d", len(got), ok, len(want))
		}
		for i := range want {
			if string(got[i]) != want[i] {
				t.Errorf("argument %d = %q, want %q", i, got[i], want[i])
			}
		}
		if r.Buffered() != 0 || r.Consumed() != int64(len(in)) {
			t.Errorf("buffered %d, consumed %d of %d", r.Buffered(), r.Consumed(), len(in))
		}
	}
}

func TestLineInt(t *testing.T) {
	for in, want := range map[string]struct {
		n    int64
		next int
		ok   bool
	}{
		"0\r\n": {0, 3, true}, "9\r\nx": {9, 3, true}, "10\r\n": {10, 4, true},
		"7\n": {7, 2, true}, "-1\r\n": {-1, 4, true},
		"a\r\n": {0, 3, false}, ":\r\n": {0, 3, false}, "/\r\n": {0, 3, false},
		"\r\n": {0, 2, false}, "5\r": {0, 0, false}, "5": {0, 0, false}, "": {0, 0, false},
	} {
		n, next, ok := lineInt([]byte(in), 0)
		if ok != want.ok || next != want.next || (ok && n != want.n) {
			t.Errorf("lineInt(%q) = %d, %d, %v; want %+v", in, n, next, ok, want)
		}
	}
}
