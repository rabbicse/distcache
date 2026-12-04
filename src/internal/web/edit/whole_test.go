// Tests for the whole-value editor's parsing, rendering, diff and builder.

package edit

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// TestWhole_RoundTrip checks that parsing and rendering the editor text of
// every type gives the same text back.
func TestWhole_RoundTrip(t *testing.T) {
	cases := map[string]string{
		"string": "line one\nline <two> & \"three\"",
		"hash":   "{\n  \"a\": \"1\",\n  \"b\": \"x\\ny\\u0000\\r\"\n}",
		"list":   "[\n  \"z\",\n  \"a\",\n  \"z\"\n]",
		"set":    "[\n  \"a\",\n  \"b\"\n]",
		"zset":   "{\n  \"low\": -1.5,\n  \"mid\": 2,\n  \"top\": \"inf\"\n}",
	}
	for typ, text := range cases {
		w, err := ParseWhole(typ, text)
		if err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		if got := RenderWhole(w); got != text {
			t.Errorf("%s: render = %q, want %q", typ, got, text)
		}
	}
}

// TestWhole_RenderSortsAndOrders checks the canonical order: hash fields and
// set members by name, sorted set members by score then name.
func TestWhole_RenderSortsAndOrders(t *testing.T) {
	h := Whole{Type: "hash", Pairs: [][2]string{{"b", "2"}, {"a", "1"}}}
	if got := RenderWhole(h); !strings.HasPrefix(got, "{\n  \"a\"") {
		t.Errorf("hash not sorted: %s", got)
	}
	z := Whole{Type: "zset", Pairs: [][2]string{{"b", "2"}, {"c", "10"}, {"a", "2"}}}
	if got := RenderWhole(z); !(strings.Index(got, `"a"`) < strings.Index(got, `"b"`) && strings.Index(got, `"b"`) < strings.Index(got, `"c"`)) {
		t.Errorf("zset order (score numeric, then member): %s", got)
	}
	if got := RenderWhole(Whole{Type: "set", Items: []string{"b", "a"}}); !strings.HasPrefix(got, "[\n  \"a\"") {
		t.Errorf("set not sorted: %s", got)
	}
}

// TestWhole_Limits checks the 1,000-element and 64 KB limits at and just past
// the edge.
func TestWhole_Limits(t *testing.T) {
	var items []string
	for i := 0; i < MaxWholeElements+1; i++ {
		items = append(items, fmt.Sprintf("%q", fmt.Sprint(i)))
	}
	if _, err := ParseWhole("list", "["+strings.Join(items, ",")+"]"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("1001 items: %v", err)
	}
	if _, err := ParseWhole("list", "["+strings.Join(items[:MaxWholeElements], ",")+"]"); err != nil {
		t.Fatalf("1000 items: %v", err)
	}
	if _, err := ParseWhole("string", strings.Repeat("x", MaxWholeBytes+1)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("65537 bytes: %v", err)
	}
	if _, err := ParseWhole("string", strings.Repeat("x", MaxWholeBytes)); err != nil {
		t.Fatalf("65536 bytes: %v", err)
	}
}

// TestWhole_Refusals checks that malformed or ambiguous editor text is
// refused with a reason.
func TestWhole_Refusals(t *testing.T) {
	cases := []struct{ typ, text, want string }{
		{"set", `["a","a"]`, "duplicate"},
		{"hash", `{"a":"1","a":"2"}`, "duplicate"},
		{"zset", `{"a":1,"a":2}`, "duplicate"},
		{"zset", `{"a":"high"}`, "score"},
		{"zset", `{"a":true}`, "string"},
		{"zset", `{"m":"0x1p4"}`, "score"},
		{"zset", `{"m":"1_0"}`, "score"},
		{"zset", `{"m":"nan"}`, "score"},
		{"zset", `{"m":" 1"}`, "score"},
		{"zset", `{"m":"` + strings.Repeat("1", 5001) + `"}`, "score"},
		{"hash", `{"a":1}`, "string"},
		{"list", `[1]`, "string"},
		{"list", `[]`, "at least one"},
		{"hash", `[]`, "object"},
		{"list", `["a"] x`, "after"},
		{"stream", `x`, "cannot be edited"},
	}
	for _, c := range cases {
		_, err := ParseWhole(c.typ, c.text)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %s: err = %v, want %q", c.typ, c.text, err, c.want)
		}
	}
}

// TestWhole_DiffHash checks the added, changed and removed lines of a hash
// diff, and that an unchanged hash has none.
func TestWhole_DiffHash(t *testing.T) {
	old := Whole{Type: "hash", Pairs: [][2]string{{"keep", "1"}, {"chg", "old"}, {"gone", "x"}}}
	nw := Whole{Type: "hash", Pairs: [][2]string{{"keep", "1"}, {"chg", "new"}, {"added", "y"}}}
	got := DiffWhole(old, nw)
	want := []DiffLine{{'+', `"added": "y"`}, {'~', `"chg": "old" → "new"`}, {'-', `"gone": "x"`}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("diff = %v, want %v", got, want)
	}
	if d := DiffWhole(old, old); len(d) != 0 {
		t.Fatalf("no-op diff = %v", d)
	}
}

// TestWhole_DiffOthers checks the diff lines of strings, sets and lists, and
// that long values are clipped.
func TestWhole_DiffOthers(t *testing.T) {
	if d := DiffWhole(Whole{Type: "string", Str: "a"}, Whole{Type: "string", Str: "b"}); len(d) != 1 || d[0].Op != '~' {
		t.Errorf("string diff = %v", d)
	}
	d := DiffWhole(Whole{Type: "set", Items: []string{"a", "b"}}, Whole{Type: "set", Items: []string{"b", "c"}})
	if !reflect.DeepEqual(d, []DiffLine{{'-', `"a"`}, {'+', `"c"`}}) {
		t.Errorf("set diff = %v", d)
	}
	d = DiffWhole(Whole{Type: "list", Items: []string{"a", "b"}}, Whole{Type: "list", Items: []string{"a", "x", "y"}})
	if !reflect.DeepEqual(d, []DiffLine{{'~', `[1]: "b" → "x"`}, {'+', `[2]: "y"`}}) {
		t.Errorf("list diff = %v", d)
	}
	long := strings.Repeat("é", 200)
	if d := DiffWhole(Whole{Type: "string", Str: long}, Whole{Type: "string"}); !strings.Contains(d[0].Text, "…") {
		t.Errorf("long value not clipped: %s", d[0].Text)
	}
}

// TestBuild_Replace checks the DEL, rebuild and PEXPIREAT commands and the
// whole-value guard of a replace plan.
func TestBuild_Replace(t *testing.T) {
	c := Change{Kind: KindReplace, Key: "h", Old: "abc", Args: map[string]string{"type": "hash", "text": `{"f":"v"}`, "expireat": "1900000000000"}}
	p, err := Build(c)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"DEL", "h"}, {"HSET", "h", "f", "v"}, {"PEXPIREAT", "h", "1900000000000"}}
	if !reflect.DeepEqual(p.Commands, want) || p.Guard.Mode != GuardWhole || p.Guard.Sum != "abc@1900000000000" || p.WholeType != "hash" {
		t.Fatalf("plan = %+v", p)
	}
	c.Args["expireat"] = "-1"
	if p, _ = Build(c); len(p.Commands) != 2 {
		t.Fatalf("persistent key got %v", p.Commands)
	}
	c.Args["type"], c.Args["text"] = "zset", `{"m":1.5}`
	if p, _ = Build(c); !reflect.DeepEqual(p.Commands[1], []string{"ZADD", "h", "1.5", "m"}) {
		t.Fatalf("zset = %v", p.Commands)
	}
	c.Args["expireat"] = "-2"
	if _, err = Build(c); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expireat -2: %v", err)
	}
	c.Args["expireat"], c.Old = "-1", ""
	if _, err = Build(c); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no old sum: %v", err)
	}
}

// TestWhole_AcceptsInfScores checks that infinite and exponent scores parse.
func TestWhole_AcceptsInfScores(t *testing.T) {
	for _, s := range []string{`{"m":"inf"}`, `{"m":"-Infinity"}`, `{"m":"+inf"}`, `{"m":1e3}`} {
		if _, err := ParseWhole("zset", s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
}
