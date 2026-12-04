// Table-driven tests pinning Lua 5.1 semantics of the interpreter: lexer,
// parser, metatables, the standard libraries, cjson and cmsgpack.

package lua

import (
	"strings"
	"testing"
)

// evalJoined runs src and returns its results joined with commas.
func evalJoined(t *testing.T, src string) string {
	t.Helper()
	rets := run(t, src)
	parts := make([]string, len(rets))
	for i, r := range rets {
		parts[i] = ToString(r)
	}
	return strings.Join(parts, ",")
}

func checkCases(t *testing.T, cases []struct{ src, want string }) {
	t.Helper()
	for _, c := range cases {
		if got := evalJoined(t, c.src); got != c.want {
			t.Errorf("%s\n got: %q\nwant: %q", c.src, got, c.want)
		}
	}
}

func checkErrCases(t *testing.T, cases []struct{ src, want string }) {
	t.Helper()
	for _, c := range cases {
		err := runErr(c.src)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want containing %q", c.src, err, c.want)
		}
	}
}

func TestLexerAndOperators(t *testing.T) {
	checkCases(t, []struct{ src, want string }{
		{`return "a\tb" == "a" .. string.char(9) .. "b"`, "true"},
		{`return "\65\066\x"`, "ABx"}, // unknown escape drops the backslash
		{`return #"\0abc"`, "4"},
		{`return "a\
b"`, "a\nb"},
		{`return [==[a]]b]==]`, "a]]b"},
		{"return [[\nfirst newline skipped]]", "first newline skipped"},
		{`return 0xff, 0XA, 1e2, 1E-1, .5, 5., 3e0`, "255,10,100,0.1,0.5,5,3"},
		{`return 2 ^ 3 ^ 2`, "512"},
		{`return -2 ^ 2`, "-4"},
		{`return 2 ^ -1`, "0.5"},
		{`return "a" .. "b" .. "c" == "abc"`, "true"},
		{`return 1 .. 2`, "12"},
		{`return not nil == true`, "true"},
		{`return 1 + 2 .. 3`, "33"},
		{`return 2 * 3 % 4`, "2"},
		{`return -3 % 5, 3 % -5, 5.5 % 2`, "2,-2,1.5"},
		{`return 1 < 2 == true`, "true"},
		{`return #"abc" + 1`, "4"},
		{`return - - 3`, "3"},
		{`return not not 0`, "true"},
		{`return 1 and nil or 3`, "3"},
		{`return false or nil`, "nil"},
		{`return nil and error("never")`, "nil"},
		{`return 10 / 2, 3 / 2, 2^0.5 == math.sqrt(2)`, "5,1.5,true"},
		{`return 1e15, 1e100, 2^53, 123456789012`, "1e+15,1e+100,9.007199254741e+15,123456789012"},
		{`return 0.1 + 0.2, 100 / 3`, "0.3,33.333333333333"},
		{`return -0 == 0, 1/0 == math.huge`, "true,true"},
		{`return ("x"):rep(3), #("abc"), ("%d"):format(7)`, "xxx,3,7"},
		{"local a = 1; return a", "1"},
		{"--[==[ long\ncomment ]==] return 1", "1"},
		{"--[ not long\nreturn 2", "2"},
		{"return 1 -- trailing", "1"},
		{`return type(nil), type(1), type("s"), type({}), type(print), type(true)`, "nil,number,string,table,function,boolean"},
		{`return "10" + 5, "3" * "4", 10 .. ""`, "15,12,10"},
		{`return tostring(1e300 * 1e10), tostring(-1e300 * 1e10)`, "inf,-inf"},
		{`local t = {[1]="a", [2]="b", n=2; "c"} return t[1], t[2], t.n`, "c,b,2"},
		{`local t = {f = function() return 1 end, ["a b"] = 2} return t.f(), t["a b"]`, "1,2"},
		{`local s = "x" return s:len(), s.len == string.len`, "1,true"},
	})
}

func TestSyntaxErrors(t *testing.T) {
	checkErrCases(t, []struct{ src, want string }{
		{`return "unterminated`, "unfinished string"},
		{"return 'a\nb'", "unfinished string"},
		{`return [[never closed`, "unfinished long"},
		{`--[[ never closed`, "unfinished long"},
		{`return 0x`, "malformed number"},
		{`return 1..2`, "malformed number"},
		{`return 3x`, "malformed number"},
		{`x = = 1`, "unexpected symbol"},
		{`goto done`, "syntax error near 'done'"},
		{`local function end`, "<name> expected"},
		{`for i = 1 do end`, "',' expected"},
		{`for in x do end`, "<name> expected"},
		{`if x then`, "'end' expected"},
		{`while true do`, "'end' expected"},
		{`repeat local x = 1`, "'until' expected"},
		{`return return`, "unexpected symbol"},
		{`local t = {1, 2`, "'}' expected"},
		{`f(`, "unexpected symbol"},
		{`return 1 +`, "unexpected symbol"},
		{`x ~ y`, "unexpected symbol"},
		{`return "bad \300 escape"`, "escape sequence"},
		{`function f(a, ...) return ... end function g() return ... end`, "cannot use '...' outside a vararg function"},
		{"return @", "unexpected symbol"},
		{"local a = 1;; return a", "unexpected symbol near ';'"}, // 5.1 has no empty statement
	})
}

func TestMetatables(t *testing.T) {
	checkCases(t, []struct{ src, want string }{
		{`local t = setmetatable({}, {__index = {a = 1}}) return t.a, rawget(t, "a")`, "1,nil"},
		{`local base = {x = 1} local mid = setmetatable({y = 2}, {__index = base}) local t = setmetatable({}, {__index = mid}) return t.x, t.y`, "1,2"},
		{`local log = {} local t = setmetatable({}, {__newindex = function(t, k, v) rawset(t, k, v * 2) end}) t.a = 5 t.a = 7 return t.a`, "7"},
		{`local store = {} local t = setmetatable({}, {__newindex = store}) t.k = 1 return rawget(t, "k"), store.k`, "nil,1"},
		{`local t = setmetatable({}, {__call = function(self, a, b) return a + b end}) return t(2, 3)`, "5"},
		{`local mt = {__eq = function(a, b) return true end} local a, b = setmetatable({}, mt), setmetatable({}, mt) return a == b, a ~= b, rawequal(a, b)`, "true,false,false"},
		{`local mt = {__eq = function() return true end} local a = setmetatable({}, mt) return a == 1, a == {}`, "false,false"},
		{`local mt = {__lt = function(a, b) return a.v < b.v end} local a, b = setmetatable({v=1}, mt), setmetatable({v=2}, mt) return a < b, a > b`, "true,false"},
		{`local mt = {__le = function(a, b) return a.v <= b.v end} local a, b = setmetatable({v=1}, mt), setmetatable({v=1}, mt) return a <= b, a >= b`, "true,true"},
		{`local mt = {__concat = function(a, b) return "cat" end} local a = setmetatable({}, mt) return a .. "x", "x" .. a, 1 .. a`, "cat,cat,cat"},
		{`local t = setmetatable({1, 2, 3}, {__len = function() return 99 end}) return #t`, "3"},
		{`local mt = {__unm = function(a) return "neg" end} return -setmetatable({}, mt)`, "neg"},
		{`local mt = {__sub = function(a, b) return "sub" end, __mul = function() return "mul" end, __div = function() return "div" end, __mod = function() return "mod" end, __pow = function() return "pow" end} local a = setmetatable({}, mt) return a - 1, 2 * a, a / a, a % 2, 2 ^ a`, "sub,mul,div,mod,pow"},
		{`local mt = {__tostring = function() return "OBJ" end} return tostring(setmetatable({}, mt))`, "OBJ"},
		{`local mt = {__metatable = "locked"} local t = setmetatable({}, mt) return getmetatable(t)`, "locked"},
		{`return getmetatable({}), getmetatable(1)`, "nil,nil"},
		{`local t = setmetatable({}, {__index = function(t, k) return k * 2 end}) return t[21]`, "42"},
		{`local t = setmetatable({}, {}) setmetatable(t, nil) return getmetatable(t)`, "nil"},
		{`local t = setmetatable({}, {__add = function(a, b) return 1 end}) return pcall(function() return t < t end)`, "false,user_script:1: attempt to compare two table values"},
	})
}

func TestBaseLibrary(t *testing.T) {
	checkCases(t, []struct{ src, want string }{
		{`return tonumber("10", 2), tonumber("ff", 16), tonumber("FF", 16), tonumber("8", 8), tonumber("7", 8)`, "2,255,255,nil,7"},
		{`return tonumber(""), tonumber(" "), tonumber("1e1"), tonumber("0x"), tonumber("1 2"), tonumber(nil)`, "nil,nil,10,nil,nil,nil"},
		{`return tonumber("  0x1p4  "), tonumber("5."), tonumber(".5")`, "nil,5,0.5"},
		{`return tostring(10 / 2), tostring(3), tostring(-0.5), tostring(1e21), tostring(12345678901234)`, "5,3,-0.5,1e+21,12345678901234"},
		{`return tostring(print):sub(1, 9), tostring({}):sub(1, 6)`, "function:,table:"},
		{`return select("#"), select("#", nil), select("#", nil, nil)`, "0,1,2"},
		{`return select(-1, "a", "b", "c")`, "c"},
		{`return select(-2, "a", "b", "c")`, "b,c"},
		{`return (select(2, "a", "b", "c"))`, "b"},
		{`return (pcall(select, 0))`, "false"},
		{`return assert(1, "m")`, "1,m"},
		{`return assert("v")`, "v"},
		{`return pcall(function() assert(false) end)`, "false,user_script:1: assertion failed!"},
		{`return pcall(assert, nil, "custom")`, "false,custom"},
		{`return pcall(error)`, "false,nil"},
		{`return pcall(error, "m", 0)`, "false,m"},
		{`return pcall(error, "m", 1)`, "false,user_script:1: m"},
		{`return pcall(function() error("lvl1") end)`, "false,user_script:1: lvl1"},
		{`return pcall(function() error("lvl0", 0) end)`, "false,lvl0"},
		{`local ok, e = pcall(error, {code = 7}) return ok, e.code`, "false,7"},
		{`local ok, e = pcall(error, 42) return ok, e, type(e)`, "false,42,number"},
		{`return pcall(error, nil)`, "false,nil"},
		{`return xpcall(function() error("x", 0) end, function(m) return "handled:" .. m end)`, "false,handled:x"},
		{`return xpcall(function(a, b) return a + b end, print, 1, 2)`, "false"}, // 5.1 xpcall passes no arguments
		{`return pcall(function() return pcall(error, "in", 0) end)`, "true,false,in"},
		{`local t = {10, 20, 30, x = 1} local n = 0 for k in pairs(t) do n = n + 1 end return n`, "4"},
		{`local seen = {} for i, v in ipairs({1, 2, nil, 4}) do seen[#seen + 1] = v end return #seen`, "2"},
		{`local k, v = next({}) return k, v`, "nil,nil"},
		{`local k, v = next({5}) return k, v`, "1,5"},
		{`return next({}, nil)`, "nil"},
		{`return rawequal("a", "a"), rawequal({}, {}), rawequal(1, 1.0)`, "true,false,true"},
		{`local t = {} rawset(t, "a", 1) return rawget(t, "a"), rawlen == nil`, "1,true"},
		{`return type(_G), _G._G == _G, _VERSION`, "table,true,Lua 5.1"},
		{`return type(collectgarbage("count"))`, "number"},
		{`return unpack({1, 2, 3}, 2), unpack({1, 2, 3}, 2, 3)`, "2,2,3"},
		{`return unpack({}, 1, 3)`, "nil,nil,nil"},
		{`return select("#", unpack({}, 1, 0))`, "0"},
		{`local t = {} for i = 1, 3 do t[i] = i end t[2] = nil local c = 0 for _ in pairs(t) do c = c + 1 end return c`, "2"},
		{`local t = {a = 1, b = 2, c = 3} for k in pairs(t) do t[k] = nil end return next(t)`, "nil"},
	})
}

func TestBaseLibraryErrors(t *testing.T) {
	checkErrCases(t, []struct{ src, want string }{
		{`return setmetatable(1, {})`, "bad argument #1 to 'setmetatable' (table expected, got number)"},
		{`return ipairs()`, "bad argument #1 to 'ipairs' (table expected, got no value)"},
		{`return pairs(nil)`, "bad argument #1 to 'pairs' (table expected, got nil)"},
		{`return rawget(1, 2)`, "bad argument #1 to 'rawget' (table expected, got number)"},
		{`return table.concat({1, {}, 3})`, "invalid value (at index 2) in table for 'concat'"},
		{`return table.insert({}, 1, 2, 3)`, "wrong number of arguments to 'insert'"},
		{`return table.sort({3, 1, "x"})`, "attempt to compare"},
		{`return table.sort({1, 2}, 5)`, "attempt to call a number value"},
		{`return math.floor("x")`, "bad argument #1 to 'floor' (number expected, got string)"},
		{`return math.floor()`, "bad argument #1 to 'floor' (number expected, got no value)"},
		{`return string.rep()`, "bad argument #1 to 'rep' (string expected, got no value)"},
		{`return ("x"):bad()`, "attempt to call method 'bad' (a nil value)"},
		{`local t = {} return t.a.b`, "attempt to index field 'a' (a nil value)"},
		{`return undefinedfn()`, "Script attempted to access nonexistent global variable 'undefinedfn'"},
		{`return 1 < "2"`, "attempt to compare number with string"},
		{`return nil < 1`, "attempt to compare nil with number"},
		{`return {} .. "x"`, "attempt to concatenate a table value"},
		{`return -{}`, "attempt to perform arithmetic on a table value"},
		{`return "abc" + 1`, "attempt to perform arithmetic on a string value"},
		{`for i = 1, "x" do end`, "'for' limit must be a number"},
		{`for i = "a", 2 do end`, "'for' initial value must be a number"},
		{`for i = 1, 2, {} do end`, "'for' step must be a number"},
		{`local t = {} t[nil] = 1`, "index is nil"},
		{`local t = {} t[0/0] = 1`, "index is NaN"},
		{`error({err = "table message"})`, "table message"},
		{`error("plain", 2)`, "plain"},
		{`error()`, "nil"},
	})
}

func TestControlFlow(t *testing.T) {
	checkCases(t, []struct{ src, want string }{
		{`local n = 0 for i = 1, 0 do n = n + 1 end return n`, "0"},
		{`local n = 0 for i = 1, 1 do n = n + 1 end return n`, "1"},
		{`local n = 0 for i = 3, 1 do n = n + 1 end return n`, "0"},
		{`local n = 0 for i = 1, 3, 0.5 do n = n + 1 end return n`, "5"},
		{`local r = {} for i = 1, 2 do r[#r + 1] = i end return #r`, "2"},
		{`local s = "" for i = 5, 1, -2 do s = s .. i end return s`, "531"},
		{`local s = 0 for i = 0.1, 0.35, 0.1 do s = s + 1 end return s`, "3"},
		{`local n = 0 for i = 1, 3 do local j = i * 2 n = n + j end return n`, "12"},
		{`local last for i = 1, 3 do last = i end return last`, "3"},
		{`local n = 0 for i = 1, 10 do if i % 2 == 0 then break end n = n + 1 end return n`, "1"},
		{`local a = {} for k, v in pairs({x = 1}) do a[1] = k .. v end return a[1]`, "x1"},
		{`local function it(s, c) if c < 3 then return c + 1 end end local n = 0 for i in it, nil, 0 do n = n + i end return n`, "6"},
		{`local i = 0 repeat i = i + 1 local done = i >= 3 until done return i`, "3"},
		{`local i = 0 while i < 10 do i = i + 1 if i == 3 then break end end return i`, "3"},
		{`if false then return 1 elseif nil then return 2 elseif 0 then return 3 else return 4 end`, "3"},
		{`if nil then return 1 else return 2 end`, "2"},
		{`local function f() do return 1 end end return f()`, "1"},
		{`local function f(...) local t = {...} return #t, ... end return f(1, 2, 3)`, "3,1,2,3"},
		{`local function f(...) return (...) end return f(1, 2)`, "1"},
		{`local function f(a, b, ...) return a, b, select("#", ...) end return f(1)`, "1,nil,0"},
		{`local function f() end return f(), 1`, "nil,1"},
		{`local function f() end local a, b = f() return a, b`, "nil,nil"},
		{`local a, b, c = 1 return a, b, c`, "1,nil,nil"},
		{`local a, b = 1, 2, 3 return a, b`, "1,2"},
		{`local a, b = 1, 2 a, b = b, a return a, b`, "2,1"},
		{`local function counter() local n = 0 return function() n = n + 1 return n end, function() return n end end local inc, get = counter() inc() inc() return get()`, "2"},
		{`local fs = {} for _, v in ipairs({"a", "b"}) do fs[#fs + 1] = function() return v end end return fs[1](), fs[2]()`, "a,b"},
		{`local x = 0 local function f() x = x + 1 end f() f() return x`, "2"},
		{`local function f(n) if n == 0 then return "done" end return f(n - 1) end return f(100)`, "done"},
		{`function g(a) return a * 2 end return g(4)`, "8"},
	})
}

// TestLocalRedeclarationReadsOuter pins that the right-hand side of a local
// declaration sees the variable it shadows, not the one being declared.
func TestLocalRedeclarationReadsOuter(t *testing.T) {
	checkCases(t, []struct{ src, want string }{
		{`local x = 1 local x = x + 1 return x`, "2"},
		{`local s = "a" local s = s .. "b" return s`, "ab"},
		{`local t = {7} local t = t[1] return t`, "7"},
		{`local x = 10 local function f() local x = x + 1 return x end return f(), x`, "11,10"},
		{`local a, b = 1, 2 local a, b = b, a return a, b`, "2,1"},
		{`x = 5 local x = x return x`, "5"},
	})
}

// TestKnownDivergences records places where the interpreter differs from
// Lua 5.1 / Redis; each is skipped until the production code is fixed.
func TestKnownDivergences(t *testing.T) {
	t.Run("protected metatable", func(t *testing.T) {
		t.Skip("BUG: setmetatable ignores __metatable protection (expected 'cannot change a protected metatable')")
		if got := evalJoined(t, `return pcall(function() setmetatable(setmetatable({}, {__metatable = 1}), {}) end)`); !strings.Contains(got, "protected") {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("string metatable", func(t *testing.T) {
		t.Skip("BUG: getmetatable('abc') returns nil; Lua 5.1 returns a table whose __index is string")
		if got := evalJoined(t, `return getmetatable("abc").__index == string`); got != "true" {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("loadstring", func(t *testing.T) {
		t.Skip("BUG: loadstring/load/setfenv/getfenv are absent (Redis scripts can call loadstring)")
		if got := evalJoined(t, `return loadstring("return 1 + 1")()`); got != "2" {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("setmetatable arg check", func(t *testing.T) {
		t.Skip("BUG: setmetatable({}) with no second argument is accepted; 5.1 raises 'nil or table expected'")
	})
	t.Run("tonumber base range", func(t *testing.T) {
		t.Skip("BUG: tonumber('1', 99) returns nil; 5.1 raises \"bad argument #2 to 'tonumber' (base out of range)\"")
	})
	t.Run("unmatched close paren", func(t *testing.T) {
		t.Skip("BUG: string.find('a', ')') succeeds; 5.1 raises 'invalid pattern capture'")
	})
	t.Run("method call syntax error", func(t *testing.T) {
		t.Skip("BUG: `a.b:c = 1` reports \"'(' expected near '='\"; 5.1 reports 'function arguments expected near '='")
	})
}

func TestStringPatterns(t *testing.T) {
	checkCases(t, []struct{ src, want string }{
		// find
		{`return string.find("hello", "l")`, "3,3"},
		{`return string.find("hello", "xyz")`, "nil"},
		{`return string.find("a.b", ".", 1, true)`, "2,2"},
		{`return string.find("a.b", "%.")`, "2,2"},
		{`return string.find("hello", "")`, "1,0"},
		{`return string.find("hello", "", 10)`, "6,5"}, // 5.1 clamps init to len+1
		{`return string.find("hello", "", 6)`, "6,5"},
		{`return string.find("hello", "l", -2)`, "4,4"},
		{`return string.find("hello", "(h)(e)")`, "1,2,h,e"},
		{`return string.find("hello", "()ll()")`, "3,4,3,5"},
		{`return string.find("abc", "^b")`, "nil"},
		{`return string.find("abc", "c$")`, "3,3"},
		{`return string.find("a$c", "$c")`, "2,3"},
		// character classes
		{`return string.match("abc123", "%a+"), string.match("abc123", "%d+")`, "abc,123"},
		{`return string.match("  x ", "%s*(%S+)%s*")`, "x"},
		{`return string.match("Hello", "%u"), string.match("Hello", "%l+")`, "H,ello"},
		{`return string.match("a,b", "%p"), string.match("a\1b", "%c") == "\1"`, ",,true"},
		{`return string.match("xyz 0Fg", "%x+")`, "0F"},
		{`return string.match("ab_1", "%w+"), string.match("!!a", "%W+")`, "ab,!!"},
		{`return string.match("abc", "%A"), string.match("a1", "%D")`, "nil,a"},
		{`return string.match("hello", "[a-f]+"), string.match("hello", "[^a-f]+")`, "e,h"},
		{`return string.match("a-b", "[a%-]+"), string.match("a]b", "[]]")`, "a-,]"},
		{`return string.match("x1y2", "[%d]"), string.match("x1y2", "[%a%d]+")`, "1,x1y2"},
		{`return string.match("abc", "[^%s]+")`, "abc"},
		{`return string.match("a.b", "[.]")`, "."},
		// quantifiers
		{`return string.match("aaa", "a-"), string.match("aaa", "a-$")`, ",aaa"},
		{`return string.match("<a><b>", "<(.-)>"), string.match("<a><b>", "<(.*)>")`, "a,a><b"},
		{`return string.match("aaab", "a*b"), string.match("b", "a?b"), string.match("ab", "a?b")`, "aaab,b,ab"},
		{`return string.match("abc", "a+b?c")`, "abc"},
		{`return string.match("x", "y*")`, ""},
		// captures
		{`return string.match("2024-05-06", "(%d+)-(%d+)-(%d+)")`, "2024,05,06"},
		{`return string.match("abc", "()b()")`, "2,3"},
		{`return string.match("hello hello", "(%a+) %1")`, "hello"},
		{`return string.match("abab", "(ab)%1")`, "ab"},
		{`return string.match("ab", "(ab)%1")`, "nil"},
		{`return string.match("f(a(b)c)d", "%b()")`, "(a(b)c)"},
		{`return string.match("no parens", "%b()")`, "nil"},
		{`return string.match("THE (quick) fox", "%((%a+)%)")`, "quick"},
		{`return string.match("abc", "((a)(b))")`, "ab,a,b"},
		{`return string.match("key = value", "^(%w+)%s*=%s*(%w+)$")`, "key,value"},
		{`return string.match("abc", ".", 2), string.match("abc", ".", -1)`, "b,c"},
		{`return string.match("x", "^(x?)(y?)$")`, "x,"},
		// gmatch
		{`local r = {} for k, v in string.gmatch("a=1, b=2", "(%w+)=(%w+)") do r[#r + 1] = k .. v end return table.concat(r, ";")`, "a1;b2"},
		{`local n = 0 for _ in string.gmatch("abc", "") do n = n + 1 end return n`, "4"},
		{`local r = {} for w in ("a b  c"):gmatch("%S+") do r[#r + 1] = w end return #r`, "3"},
		{`local r = {} for d in string.gmatch("x12y345", "%d+") do r[#r + 1] = d end return table.concat(r, "|")`, "12|345"},
		// gsub
		{`return string.gsub("hello", "l", "L", 1)`, "heLlo,1"},
		{`return string.gsub("hello", "", "-")`, "-h-e-l-l-o-,6"},
		{`return string.gsub("abc", "(a)(b)", "%2%1")`, "bac,1"},
		{`return string.gsub("abc", "b", "%%")`, "a%c,1"},
		{`return string.gsub("abc", "b", "%x")`, "axc,1"},
		{`return string.gsub("hello world", "%w+", "<%0>")`, "<hello> <world>,2"},
		{`return string.gsub("abc", ".", {a = "1", c = false})`, "1bc,3"},
		{`return string.gsub("abc", ".", function(c) if c == "b" then return "B" end end)`, "aBc,3"},
		{`return string.gsub("$name is $age", "%$(%w+)", {name = "bob", age = 5})`, "bob is 5,2"},
		{`return string.gsub("abc", "x*", "-")`, "-a-b-c-,4"},
		{`return string.gsub("  trim  ", "^%s+", "")`, "trim  ,1"},
		{`return (string.gsub("a b c", " ", "_"))`, "a_b_c"},
		{`return string.gsub("abc", "(b)", "[%1]")`, "a[b]c,1"},
		{`return string.gsub("abc", "b", "%0%0")`, "abbc,1"},
		// misc string functions
		{`return string.len(""), string.len("a\0b")`, "0,3"},
		{`return string.sub("hello", 0), string.sub("hello", -3), string.sub("hello", 2, 100), string.sub("hello", 4, 2), string.sub("hello", -100, 2)`, "hello,llo,ello,,he"},
		{`return string.upper("aBc"), string.lower("aBc"), string.reverse("abc")`, "ABC,abc,cba"},
		{`return string.rep("ab", 0) == "", string.rep("ab", -1) == "", string.rep("a", 3, ",") == "a,a,a" or string.rep("a", 3, ",")`, "true,true,aaa"},
		{`return string.byte("abc", 1, -1)`, "97,98,99"},
		{`return string.byte("abc", 10)`, ""},
		{`return string.char()`, ""},
		{`return ("abc"):byte(-1)`, "99"},
		{`return string.format("%5d|%-5d|%05d|%+d", 42, 42, 42, 42)`, "   42|42   |00042|+42"},
		{`return string.format("%x %X %o %c", 255, 255, 8, 65)`, "ff FF 10 A"},
		{`return string.format("%e", 12345.678)`, "1.234568e+04"},
		{`return string.format("%.3f %10.1f|%-8.2f|", 3.14159, 2.55, 1.005)`, "3.142        2.5|1.00    |"},
		{`return string.format("%g %g %g %g", 100000, 1e6, 0.0001, 1e-5)`, "100000 1e+06 0.0001 1e-05"},
		{`return string.format("%s %s %s", nil, true, 12)`, "nil true 12"},
		{`return string.format("%q", "a\nb\0c\\")`, "\"a\\\nb\\000c\\\\\""},
		{`return string.format("%.2s", "abcdef")`, "ab"},
		{`return string.format("%%")`, "%"},
		{`return string.format("%i", 3.0)`, "3"},
		{`return string.format("%d", "12")`, "12"},
		{`return string.format("%s", setmetatable({}, {__tostring = function() return "T" end}))`, "T"},
	})
}

func TestStringErrors(t *testing.T) {
	checkErrCases(t, []struct{ src, want string }{
		{`return string.find("a", "(")`, "unfinished capture"},
		{`return string.find("a", "[a")`, "malformed pattern"},
		{`return string.find("a", "%")`, "malformed pattern"},
		{`return string.find("a", "(a)%2")`, "invalid capture index"},
		{`return string.gsub("a", "a", "%2")`, "invalid capture index"},
		{`return string.gsub("a", "a", {}, "x")`, "bad argument #4 to 'gsub'"},
		{`return string.gsub("a", "a", function() return {} end)`, "invalid replacement value (a table)"},
		{`return string.gsub("abc", "b", {b = true})`, "invalid replacement value (a boolean)"},
		{`return string.gsub("a", "a")`, "bad argument #3 to 'gsub'"},
		{`return string.format("%d", "x")`, "bad argument #2 to 'format'"},
		{`return string.format("%d")`, "bad argument #2 to 'format'"},
		{`return string.format("%z", 1)`, "invalid option '%z' to 'format'"},
		{`return string.char(256)`, "bad argument #1 to 'char' (invalid value)"},
	})
}

func TestTableLibrary(t *testing.T) {
	checkCases(t, []struct{ src, want string }{
		{`return table.concat({})`, ""},
		{`return table.concat({1, 2, 3})`, "123"},
		{`return table.concat({1, 2, 3}, ", ")`, "1, 2, 3"},
		{`return table.concat({1, 2, 3, 4}, "-", 2, 3)`, "2-3"},
		{`return table.concat({1, 2, 3}, "-", 3, 2)`, ""},
		{`return table.concat({"a", 1.5, 2}, "")`, "a1.52"},
		{`local t = {} table.insert(t, "a") table.insert(t, "b") table.insert(t, 1, "c") return table.concat(t)`, "cab"},
		{`local t = {1, 2, 3} table.insert(t, #t + 1, 4) return #t`, "4"},
		{`local t = {1, 2, 3} return table.remove(t), #t`, "3,2"},
		{`local t = {1, 2, 3} return table.remove(t, 2), t[2], #t`, "2,3,2"},
		{`local t = {} return table.remove(t)`, ""}, // 5.1 returns no value
		{`local t = {1} return table.remove(t, 1), #t`, "1,0"},
		{`local t = {5, 2, 8, 1} table.sort(t) return table.concat(t, ",")`, "1,2,5,8"},
		{`local t = {"b", "c", "a"} table.sort(t) return table.concat(t)`, "abc"},
		{`local t = {3, 1, 2} table.sort(t, function(a, b) return a > b end) return table.concat(t, ",")`, "3,2,1"},
		{`local t = {} for i = 1, 50 do t[i] = (i * 37) % 51 end table.sort(t) for i = 2, 50 do if t[i - 1] > t[i] then return false end end return true`, "true"},
		{`local t = {{n = 2}, {n = 1}} table.sort(t, function(a, b) return a.n < b.n end) return t[1].n, t[2].n`, "1,2"},
		{`local t = {} table.sort(t) return #t`, "0"},
		{`return table.getn({1, 2, 3}), table.maxn({1, 2, [10] = 3})`, "3,10"},
		{`local t = {1, 2, 3} table.setn = nil return #t`, "3"},
		{`return unpack({1, 2, 3}, -1, 1)`, "nil,nil,1"},
		{`local t = {10, 20, 30} return select("#", unpack(t)), (unpack(t))`, "3,10"},
	})
}

func TestMathLibrary(t *testing.T) {
	checkCases(t, []struct{ src, want string }{
		{`return math.floor(-3.5), math.ceil(-3.5), math.floor(3), math.ceil(3.2)`, "-4,-3,3,4"},
		{`return math.abs(-0.5), math.abs(3)`, "0.5,3"},
		{`return math.max(1), math.min(3, 1, 2), math.max(-1, -5)`, "1,1,-1"},
		{`return math.sqrt(16), math.pow(2, 10), math.exp(0), math.log(1)`, "4,1024,1,0"},
		{`return math.fmod(-7, 3), math.fmod(7, -3), math.fmod(5.5, 2)`, "-1,1,1.5"},
		{`local i, f = math.modf(3.25) return i, f`, "3,0.25"},
		{`local i, f = math.modf(-3.25) return i, f`, "-3,-0.25"},
		{`return math.sin(0), math.cos(0), math.tan(0), math.atan(0), math.asin(0), math.acos(1)`, "0,1,0,0,0,0"},
		{`return math.atan2(0, 1), math.deg(math.pi), math.rad(180) == math.pi`, "0,180,true"},
		{`return math.log10(1000), math.ldexp(1, 4)`, "3,16"},
		{`local m, e = math.frexp(8) return m, e`, "0.5,4"},
		{`return math.huge == 1/0, -math.huge == -1/0, math.pi > 3.14`, "true,true,true"},
		{`math.randomseed(42) local a = math.random() local b = math.random(10) local c = math.random(5, 6) return a >= 0 and a < 1, b >= 1 and b <= 10, c == 5 or c == 6`, "true,true,true"},
		{`return math.floor(2^31 + 0.5), math.ceil(-0.5) == 0`, "2147483648,true"},
		{`local nan = 0/0 return nan ~= nan, nan == nan`, "true,false"},
	})
	checkErrCases(t, []struct{ src, want string }{
		{`return math.random(0)`, "interval is empty"},
		{`return math.random(5, 1)`, "interval is empty"},
		{`return math.max()`, "bad argument #1 to 'max' (number expected, got no value)"},
	})
}

func TestBitLibrary(t *testing.T) {
	checkCases(t, []struct{ src, want string }{
		{`return bit.bnot(0), bit.bnot(-1)`, "-1,0"},
		{`return bit.band(0xff00, 0x0ff0, 0x00ff)`, "0"},
		{`return bit.bor(1, 2, 4), bit.bxor(7, 2, 1)`, "7,4"},
		{`return bit.lshift(1, 31), bit.rshift(-1, 28), bit.arshift(-16, 2)`, "-2147483648,15,-4"},
		{`return bit.rol(1, 1), bit.ror(1, 1), bit.bswap(0x01020304)`, "2,-2147483648,67305985"},
		{`return bit.tobit(0xffffffff), bit.tobit(2^32 + 5), bit.tohex(-1), bit.tohex(255, 4), bit.tohex(255, -4)`, "-1,5,ffffffff,00ff,00FF"},
	})
}

func TestCJSON(t *testing.T) {
	checkCases(t, []struct{ src, want string }{
		{`return cjson.encode(nil)`, "null"},
		{`return cjson.encode(true), cjson.encode(false)`, "true,false"},
		{`return cjson.encode(1), cjson.encode(1.5), cjson.encode(-0.25), cjson.encode(1e100)`, "1,1.5,-0.25,1e+100"},
		{`return cjson.encode("a\"b\\c\n\t\r/")`, `"a\"b\\c\n\t\r\/"`},
		{`return cjson.encode("\1\31")`, `"\u0001\u001f"`},
		{`return cjson.encode({})`, "{}"},
		{`return cjson.encode({1, "a", true})`, `[1,"a",true]`},
		{`return cjson.encode({{1}, {2}})`, "[[1],[2]]"},
		{`return cjson.encode({a = {b = 1}})`, `{"a":{"b":1}}`},
		{`return cjson.encode({[1] = "x", [3] = "y"})`, `["x",null,"y"]`},
		{`return cjson.encode({[1.5] = 1})`, `{"1.5":1}`},
		{`return cjson.encode({cjson.null})`, "[null]"},
		{`return cjson.encode(cjson.null)`, "null"},
		{`return cjson.decode("null") == cjson.null, cjson.decode("true"), cjson.decode("false")`, "true,true,false"},
		{`return cjson.decode("12"), cjson.decode("-1.5e2"), cjson.decode("0.5")`, "12,-150,0.5"},
		{`return cjson.decode('"a\\u0041\\n"')`, "aA\n"},
		{`return cjson.decode(' [ ] ') ~= nil, #cjson.decode("[1,2,3]")`, "true,3"},
		{`local t = cjson.decode('{"a":null,"b":[null]}') return t.a == cjson.null, t.b[1] == cjson.null`, "true,true"},
		{`local t = cjson.decode('{"x":{"y":[1,{"z":"deep"}]}}') return t.x.y[2].z`, "deep"},
		{`return cjson.encode(cjson.decode('{"k":[1,2,{"n":null}]}'))`, `{"k":[1,2,{"n":null}]}`},
		{`return cjson.encode(cjson.decode("[1,2.5,\"s\",true,null]"))`, `[1,2.5,"s",true,null]`},
		{`return type(cjson.encode_max_depth()), type(cjson.decode_max_depth())`, "number,number"},
		{`return cjson.encode_invalid_numbers(true)`, "false"},
	})
	checkErrCases(t, []struct{ src, want string }{
		{`return cjson.encode()`, "expected 1 argument"},
		{`return cjson.encode(1, 2)`, "expected 1 argument"},
		{`return cjson.encode(print)`, "Cannot serialise function"},
		{`return cjson.encode({f = print})`, "Cannot serialise function"},
		{`return cjson.encode(0/0)`, "Cannot serialise number: must not be NaN or Inf"},
		{`return cjson.encode(1/0)`, "Cannot serialise number: must not be NaN or Inf"},
		{`return cjson.encode({[1] = 1, [100] = 2})`, "excessively sparse array"},
		{`return cjson.decode("")`, "Expected value"},
		{`return cjson.decode("{")`, "Expected value"},
		{`return cjson.decode("[1,]")`, "Expected value"},
		{`return cjson.decode("1 2")`, "Expected the end"},
		{`return cjson.decode("nope")`, "Expected value"},
		{`return cjson.decode(nil)`, "bad argument #1 to 'decode'"},
	})
}

func TestCMsgpack(t *testing.T) {
	// round trip a value of each msgpack width and kind
	checkCases(t, []struct{ src, want string }{
		{`local function rt(v) return cmsgpack.unpack(cmsgpack.pack(v)) end return rt(0), rt(127), rt(128), rt(255), rt(256), rt(65535), rt(65536), rt(4294967295), rt(4294967296)`, "0,127,128,255,256,65535,65536,4294967295,4294967296"},
		{`local function rt(v) return cmsgpack.unpack(cmsgpack.pack(v)) end return rt(-1), rt(-32), rt(-33), rt(-128), rt(-129), rt(-32768), rt(-32769), rt(-2147483648), rt(-2147483649)`, "-1,-32,-33,-128,-129,-32768,-32769,-2147483648,-2147483649"},
		{`local function rt(v) return cmsgpack.unpack(cmsgpack.pack(v)) end return rt(1.5), rt(0.1), rt(-2.25), rt(true), rt(false)`, "1.5,0.1,-2.25,true,false"},
		{`local function rt(v) return cmsgpack.unpack(cmsgpack.pack(v)) end return rt(""), rt("abc"), #rt(string.rep("x", 31)), #rt(string.rep("x", 32)), #rt(string.rep("x", 300)), #rt(string.rep("x", 70000))`, ",abc,31,32,300,70000"},
		{`local function rt(v) return cmsgpack.unpack(cmsgpack.pack(v)) end return #rt({}), #rt({1, 2, 3}), #rt({1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17})`, "0,3,17"},
		{`local t = {} for i = 1, 70000 do t[i] = 1 end return #cmsgpack.unpack(cmsgpack.pack(t))`, "70000"},
		{`local m = cmsgpack.unpack(cmsgpack.pack({a = 1, b = {c = "d"}})) return m.a, m.b.c`, "1,d"},
		{`local t = {} for i = 1, 20 do t["k" .. i] = i end local m = cmsgpack.unpack(cmsgpack.pack(t)) return m.k1, m.k20`, "1,20"},
		{`return cmsgpack.unpack(cmsgpack.pack(nil)) == nil`, "true"},
		{`return #cmsgpack.pack(1), #cmsgpack.pack(-1), #cmsgpack.pack(200), #cmsgpack.pack(1.5), #cmsgpack.pack(0.1)`, "1,1,2,5,9"},
		{`return cmsgpack.pack(1, 2) == cmsgpack.pack(1) .. cmsgpack.pack(2)`, "true"},
		{`return string.byte(cmsgpack.pack("a"), 1, -1)`, "161,97"},
		{`return string.byte(cmsgpack.pack({1}), 1, -1)`, "145,1"},
		{`local a, b = cmsgpack.unpack("\1\2") return a, b`, "1,2"},
	})
}

func TestTableGoAPI(t *testing.T) {
	tb := NewTable(0, 0)
	tb.Append("a")
	tb.Append("b")
	if tb.Len() != 2 || tb.RawGet(float64(2)) != "b" {
		t.Fatalf("Append/Len: len=%d", tb.Len())
	}
	tb.RawSet("name", "v")
	if got := tb.GetStr("name"); got != "v" {
		t.Fatalf("GetStr = %v", got)
	}
	// Deleting many hash keys must trigger compaction without losing survivors.
	for i := 0; i < 200; i++ {
		tb.RawSet("k"+string(rune('A'+i%26))+string(rune('a'+i/26)), float64(i))
	}
	for i := 0; i < 200; i++ {
		tb.RawSet("k"+string(rune('A'+i%26))+string(rune('a'+i/26)), nil)
	}
	if tb.GetStr("name") != "v" {
		t.Fatal("survivor lost after compaction")
	}
	n := 0
	var k Value
	for {
		nk, _, ok := tb.Next(k)
		if !ok || nk == nil {
			break
		}
		n++
		k = nk
	}
	if n != 3 {
		t.Fatalf("iterated %d entries, want 3", n)
	}
}

func TestStateLineTracking(t *testing.T) {
	L := NewState()
	var seen int
	L.Register("where", func(L *State, args []Value) []Value {
		seen = L.Line()
		return nil
	})
	cl, err := L.Compile("local a = 1\nlocal b = 2\nwhere()\nreturn a + b", "chunk")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := L.PCall(cl); err != nil {
		t.Fatal(err)
	}
	if seen != 3 {
		t.Fatalf("Line() inside a call on line 3 = %d", seen)
	}
}

// TestStringRepOverflow checks that string.rep reports a Lua error, not an
// integer-overflow wraparound or an internal failure, for oversized repeats.
func TestStringRepOverflow(t *testing.T) {
	checkErrCases(t, []struct{ src, want string }{
		{`return string.rep('abcd', 2^62)`, "resulting string too large"},
		{`return string.rep('abcd', 2^70)`, "resulting string too large"},
		{`return string.rep('a', 1024*1024*1024)`, "resulting string too large"},
	})
	if got := run(t, `return string.rep('a', 0/0) == ""`); len(got) != 1 || got[0] != true {
		t.Errorf("string.rep('a', NaN) == \"\" gave %v, want true", got)
	}
}
