// Tests of the FILTER expression language. Expected results follow Redis
// 8.4's modules/vector-sets/expr.c and fastjson.c, and its test suite
// (tests/filter_expr.py).

package vectorset

import "testing"

// filterAttrs are the attributes of tests/filter_expr.py, by item.
var filterAttrs = map[string]string{
	"1": `{"age": 25, "name": "Alice", "active": true, "scores": [85, 90, 95], "city": "New York"}`,
	"2": `{"age": 30, "name": "Bob", "active": false, "scores": [70, 75, 80], "city": "Boston"}`,
	"3": `{"age": 35, "name": "Charlie", "scores": [60, 65, 70], "city": "Seattle"}`,
	"5": `invalid json`,
}

// matching returns the items of filterAttrs whose attribute passes expr.
func matching(t *testing.T, expr string) int {
	t.Helper()
	f, err := CompileFilter(expr)
	if err != nil {
		t.Fatalf("compile %q: %v", expr, err)
	}
	n := 0
	for _, a := range filterAttrs {
		if f.Match(a) {
			n++
		}
	}
	return n
}

func TestFilterRedisSuite(t *testing.T) {
	for _, c := range []struct {
		expr string
		want int
	}{
		{".age == 25", 1},
		{".age > 25", 2},
		{".age <= 30", 2},
		{`.name == "Alice"`, 1},
		{`.name != "Alice"`, 2},
		{".active", 1},
		{".age > 20 and .age < 30", 1},
		{".age < 30 or .age > 35", 1},
		{"!(.age == 25)", 2},
		{".age in [25, 35]", 2},
		{`.name in ["Alice", "David"]`, 1},
		{`"lic" in .name`, 1},
		{`"ork" in .city`, 1},
		{`"xyz" in .name`, 0},
		{`"Ali" in .name`, 1},
		{`"ice" in .name`, 1},
		{`"Alice" in .name`, 1},
		{`"A" in .name`, 1},
		{`"" in .name`, 3},
		{`.name in ""`, 0},
		{`"" in .name && "" in ""`, 3},
		{".age + 10 > 40", 1},
		{".age * 2 > 60", 1},
		{".age / 5 == 5", 1},
		{".age % 2 == 0", 1},
		{".age ** 2 > 900", 1},
		{`.missing_field == "value"`, 0},
		{`(.age > 20 and .age < 40) and (.city == "Boston" or .city == "New York")`, 2},
		{".age > (20 + 10)", 1},
		{".scores", 3},
		{"not .active", 1},
		{".active == 1", 1},
		{"2 ** 3 ** 2 == 512", 4},
		{"1 2 +", 4}, // RPN order compiles: one value remains
		{".", 0},     // a trailing dot is an empty selector, always false
		{"-1 < 0", 4},
		{"(1) -1 == 0", 4},
		{`'single' == "single"`, 4},
		{".age >= 30 || .age == null", 2},
		{"5 == '5'", 4},
		{"[1, 2] == [3]", 4}, // tuples compare as numbers: 0 == 0
	} {
		if got := matching(t, c.expr); got != c.want {
			t.Errorf("%q matched %d, want %d", c.expr, got, c.want)
		}
	}
}

func TestFilterSyntaxErrors(t *testing.T) {
	for _, c := range []struct{ expr, near string }{
		{`.category === "books"`, ` "books"`},
		{"foo bar", " bar"},
		{"foo", "foo"},       // the position is past the end: whole expression
		{`"open`, `"open`},   // unterminated string
		{".a == ", ".a == "}, // arity, reported at offset 0
		{"(.a", "(.a"},
		{".a)", ".a)"},
		{".a == #", "#"},
		{".x == null)", ".x == null)"}, // "null)" is one word, not an operator
		{"[1, x]", "x]"},
		{"1e-5 > 0", "-5 > 0"},
		{"", ""},
		{".active == true", ".active == true"}, // "true" is not an expression literal
	} {
		_, err := CompileFilter(c.expr)
		se, ok := err.(*SyntaxError)
		if !ok {
			t.Errorf("%q: err %v, want a syntax error", c.expr, err)
			continue
		}
		if got := c.expr[se.Pos:]; got != c.near {
			t.Errorf("%q: near %q, want %q", c.expr, got, c.near)
		}
	}
}

func TestFilterNumbersAndStrings(t *testing.T) {
	for _, c := range []struct {
		expr, attr string
		want       bool
	}{
		{`.a == 1`, `{"a": 1.0}`, true},
		{`.a == "x\"y"`, `{"a": "x\"y"}`, false}, // expression strings keep the backslash
		{`.a == 'x"y'`, `{"a": "x\"y"}`, true},
		{`.a == "1"`, `{"a": 1}`, true},
		{`.a + 1 == 3`, `{"a": " 2"}`, true}, // strtod skips leading spaces
		{`.a + 1 == 1`, `{"a": "2 "}`, true}, // but not trailing ones
		{`.a + 0 == 16`, `{"a": "0x10"}`, true},
		{`.a`, `{"a": ""}`, false},
		{`.a`, `{"a": "0"}`, true},
		{`.a`, `{"a": null}`, false},
		{`.a == null`, `{"a": null}`, true},
		{`.a == null`, `{"a": 0}`, false},
		{`.a`, `{"a": {"b": 1}}`, false}, // nested objects are not supported
		{`.b`, `{"a": {"x": [1, "}"]}, "b": true}`, true},
		{`.a`, `{"a": truex}`, false},
		{`.a == 3`, `{"a": [1, 2], "a": 3}`, false}, // first key wins
		{`2 in .a`, `{"a": [1, [2], 2]}`, true},
		{`.a == "\n"`, `{"a": "\n"}`, false},
		{`.a in ["b"]`, `{"a": "b"}`, true},
		{`.a / 0 > 1000`, `{"a": 1}`, true},
		{`.a`, `  { "a" : 1 }  `, true},
		{`.a`, `[{"a": 1}]`, false},
		{`.a-b`, `{"a-b": 1}`, true},
		{`.a_b`, `{"a_b": 1}`, true},
	} {
		f, err := CompileFilter(c.expr)
		if err != nil {
			t.Fatalf("%q: %v", c.expr, err)
		}
		if got := f.Match(c.attr); got != c.want {
			t.Errorf("%q on %s = %v, want %v", c.expr, c.attr, got, c.want)
		}
	}
}

// TestFilterDeepJSON checks deeply nested arrays stop at the recursion limit
// instead of overflowing the stack.
func TestFilterDeepJSON(t *testing.T) {
	deep := `{"a": `
	for range 5000 {
		deep += "["
	}
	f, err := CompileFilter(".a")
	if err != nil {
		t.Fatal(err)
	}
	if f.Match(deep) {
		t.Fatal("unterminated deep array matched")
	}
}

// TestFilterNULTruncates checks an expression is cut at its first NUL byte,
// as the C string Redis compiles is.
func TestFilterNULTruncates(t *testing.T) {
	f, err := CompileFilter(".a == 1\x00 garbage ((")
	if err != nil {
		t.Fatal(err)
	}
	if !f.Match(`{"a": 1}`) {
		t.Fatal("no match")
	}
}

func BenchmarkFilterMatch(b *testing.B) {
	f, err := CompileFilter(`.year > 1980 and .genre == "action"`)
	if err != nil {
		b.Fatal(err)
	}
	attr := `{"title": "The Matrix", "year": 1999, "genre": "action", "rating": 8.7}`
	b.ReportAllocs()
	for b.Loop() {
		if !f.Match(attr) {
			b.Fatal("no match")
		}
	}
}
