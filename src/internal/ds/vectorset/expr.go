// FILTER expressions of VSIM: a small language over the JSON attributes of
// vector set elements, written from the behaviour of Redis 8.4's
// modules/vector-sets/expr.c. An expression is split into tokens, compiled
// by a shunting-yard pass into a postfix program, and run once per candidate
// element against its attribute string; a selector such as .year reads a
// top-level field of that JSON object (json.go).
//
// Redis's quirks are kept because they decide which expressions compile and
// what they match: "null" is the only word literal (true and false are not),
// strings in an expression keep their backslashes, a run of operator
// characters is matched by its longest operator prefix, and syntax errors
// found after tokenizing are reported at offset 0.

package vectorset

import (
	"math"
	"strconv"
	"strings"
)

// tokKind is the type of an expression token or value.
type tokKind uint8

const (
	tokEOF tokKind = iota
	tokNum
	tokStr
	tokTuple
	tokSelector
	tokOp
	tokNull
)

// opcode identifies an operator.
type opcode uint8

const (
	opOParen opcode = iota
	opCParen
	opNot
	opPow
	opMult
	opDiv
	opMod
	opSum
	opDiff
	opGT
	opGTE
	opLT
	opLTE
	opEQ
	opNEQ
	opIn
	opAnd
	opOr
)

// operator is one row of the operator table: its spelling, opcode,
// precedence and arity.
type operator struct {
	name  string
	code  opcode
	prec  int
	arity int
}

// operators is Redis's ExprOptable, in its order.
var operators = [...]operator{
	{"(", opOParen, 7, 0},
	{")", opCParen, 7, 0},
	{"!", opNot, 6, 1},
	{"not", opNot, 6, 1},
	{"**", opPow, 5, 2},
	{"*", opMult, 4, 2},
	{"/", opDiv, 4, 2},
	{"%", opMod, 4, 2},
	{"+", opSum, 3, 2},
	{"-", opDiff, 3, 2},
	{">", opGT, 2, 2},
	{">=", opGTE, 2, 2},
	{"<", opLT, 2, 2},
	{"<=", opLTE, 2, 2},
	{"==", opEQ, 2, 2},
	{"!=", opNEQ, 2, 2},
	{"in", opIn, 2, 2},
	{"and", opAnd, 1, 2},
	{"&&", opAnd, 1, 2},
	{"or", opOr, 0, 2},
	{"||", opOr, 0, 2},
}

// opInfo holds the precedence and arity of each opcode.
var opInfo = func() (t [opOr + 1]struct{ prec, arity int }) {
	for _, o := range operators {
		t[o.code].prec, t[o.code].arity = o.prec, o.arity
	}
	return t
}()

// opSpecialChars are the characters operators are made of.
const opSpecialChars = "+-*%/!()<>=|&"

// token is a lexical token, a program instruction, or a runtime value.
type token struct {
	kind  tokKind
	op    opcode
	num   float64
	str   string // a string's bytes, or a selector's field name
	tuple []token
}

// Filter is a compiled FILTER expression. It is not safe for concurrent
// use: Match reuses one value stack.
type Filter struct {
	program []token
	stack   []token
}

// SyntaxError is a FILTER expression that does not compile. Pos is the byte
// offset Redis reports the error at: where tokenizing stopped, or 0 for
// errors found later and for positions at or past the end.
type SyntaxError struct{ Pos int }

func (e *SyntaxError) Error() string { return "syntax error in FILTER expression" }

// isAlpha, isDigit and isSpace are the C locale's ctype tests; bytes of 0x80
// and above are none of them.
func isAlpha(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isSpace(c byte) bool { return c == ' ' || (c >= '\t' && c <= '\r') }

// isSelectorChar reports whether c may appear in a selector name.
func isSelectorChar(c byte) bool { return isAlpha(c) || isDigit(c) || c == '_' || c == '-' }

// lexer walks an expression.
type lexer struct {
	s string
	p int
}

func (l *lexer) at(i int) byte {
	if i < len(l.s) {
		return l.s[i]
	}
	return 0
}

func (l *lexer) skipSpaces() {
	for l.p < len(l.s) && isSpace(l.s[l.p]) {
		l.p++
	}
}

// operatorOrLiteral reads the longest operator prefix of the following run
// of letters and operator characters, or the literal null. On failure the
// position stays after the run, as in Redis.
// Only the first maxOpName+1 bytes of the run decide the token, so the scan
// stops there: rescanning a long run of "(" for every operator it holds
// would make compiling quadratic. The rest of the run is skipped only on
// failure, which ends the compilation.
func (l *lexer) operatorOrLiteral() (token, bool) {
	start := l.p
	limit := min(len(l.s), start+maxOpName+1)
	for l.p < limit && isOpRunChar(l.s[l.p]) {
		l.p++
	}
	word := l.s[start:l.p]
	if word == "null" {
		return token{kind: tokNull}, true
	}
	best := 0
	var code opcode
	for _, o := range operators {
		if len(o.name) > len(word) || word[:len(o.name)] != o.name {
			continue
		}
		if len(o.name) > best {
			best, code = len(o.name), o.code
		}
	}
	if best == 0 {
		for l.p < len(l.s) && isOpRunChar(l.s[l.p]) {
			l.p++
		}
		return token{}, false
	}
	l.p = start + best
	return token{kind: tokOp, op: code}, true
}

// isOpRunChar reports whether c belongs to a run of letters and operator
// characters.
func isOpRunChar(c byte) bool { return isAlpha(c) || strings.IndexByte(opSpecialChars, c) >= 0 }

// maxOpName is the length of the longest operator name, at least that of
// the literal null.
var maxOpName = func() int {
	n := len("null")
	for _, o := range operators {
		n = max(n, len(o.name))
	}
	return n
}()

// selector reads a selector after its dot.
func (l *lexer) selector() token {
	l.p++
	start := l.p
	for l.p < len(l.s) && isSelectorChar(l.s[l.p]) {
		l.p++
	}
	return token{kind: tokSelector, str: l.s[start:l.p]}
}

// number reads a number: digits, dots, exponent letters and a leading
// minus, at most 255 characters, all of which strtod must consume.
func (l *lexer) number() (token, bool) {
	start := l.p
	for {
		c := l.at(l.p)
		if !(isDigit(c) || c == '.' || c == 'e' || c == 'E' || (l.p == start && c == '-')) {
			break
		}
		if l.p-start >= 255 {
			return token{}, false
		}
		l.p++
	}
	f, ok := parseCNumber(l.s[start:l.p])
	if !ok {
		return token{}, false
	}
	return token{kind: tokNum, num: f}, true
}

// quoted reads a string in single or double quotes. A backslash skips the
// next character, and both are kept in the string.
func (l *lexer) quoted() (token, bool) {
	quote := l.s[l.p]
	l.p++
	start := l.p
	for l.p < len(l.s) {
		if l.s[l.p] == '\\' && l.p+1 < len(l.s) {
			l.p += 2
			continue
		}
		if l.s[l.p] == quote {
			t := token{kind: tokStr, str: l.s[start:l.p]}
			l.p++
			return t, true
		}
		l.p++
	}
	return token{}, false
}

// tuple reads [elem, ...] of numbers and strings.
func (l *lexer) tuple() (token, bool) {
	l.p++
	t := token{kind: tokTuple}
	for {
		l.skipSpaces()
		if l.at(l.p) == ']' {
			l.p++
			return t, true
		}
		var ele token
		var ok bool
		switch c := l.at(l.p); {
		case isDigit(c) || c == '-':
			ele, ok = l.number()
		case c == '"' || c == '\'':
			ele, ok = l.quoted()
		}
		if !ok {
			return token{}, false
		}
		t.tuple = append(t.tuple, ele)
		l.skipSpaces()
		switch l.at(l.p) {
		case ']':
			l.p++
			return t, true
		case ',':
			l.p++
		default:
			return token{}, false
		}
	}
}

// tokenize splits the expression into tokens ending with tokEOF.
func (l *lexer) tokenize() ([]token, error) {
	var toks []token
	for {
		l.skipSpaces()
		minusIsNumber := len(toks) == 0 ||
			(toks[len(toks)-1].kind == tokOp && toks[len(toks)-1].op != opCParen)
		var t token
		ok := true
		switch c := l.at(l.p); {
		case l.p >= len(l.s):
			t = token{kind: tokEOF}
		case isDigit(c) || (minusIsNumber && c == '-' && isDigit(l.at(l.p+1))):
			t, ok = l.number()
		case c == '"' || c == '\'':
			t, ok = l.quoted()
		case c == '.' && (l.p+1 >= len(l.s) || isSelectorChar(l.s[l.p+1])):
			// Redis's strchr finds the terminating NUL among the
			// selector characters, so a trailing dot is an empty
			// selector.
			t = l.selector()
		case c == '[':
			t, ok = l.tuple()
		case isAlpha(c) || strings.IndexByte(opSpecialChars, c) >= 0:
			t, ok = l.operatorOrLiteral()
		default:
			ok = false
		}
		if !ok {
			return nil, &SyntaxError{Pos: l.p}
		}
		toks = append(toks, t)
		if t.kind == tokEOF {
			return toks, nil
		}
	}
}

// CompileFilter compiles a FILTER expression. Like Redis, which compiles a
// C string, it ignores everything from the first NUL byte.
func CompileFilter(expr string) (*Filter, error) {
	full := len(expr)
	if i := strings.IndexByte(expr, 0); i >= 0 {
		expr = expr[:i]
	}
	l := &lexer{s: expr}
	toks, err := l.tokenize()
	if err != nil {
		if se := err.(*SyntaxError); se.Pos >= full {
			se.Pos = 0
		}
		return nil, err
	}
	f := &Filter{}
	var ops []token
	items := 0
	// emit moves an operator to the program if enough values precede it.
	emit := func(o token) bool {
		a := opInfo[o.op].arity
		if items < a {
			return false
		}
		f.program = append(f.program, o)
		items = items - a + 1
		return true
	}
	for _, t := range toks {
		switch t.kind {
		case tokEOF:
		case tokOp:
			if !f.processOperator(t, &ops, emit) {
				return nil, &SyntaxError{}
			}
		default:
			f.program = append(f.program, t)
			items++
		}
	}
	for len(ops) > 0 {
		o := ops[len(ops)-1]
		ops = ops[:len(ops)-1]
		if o.op == opOParen || !emit(o) {
			return nil, &SyntaxError{}
		}
	}
	if items != 1 {
		return nil, &SyntaxError{}
	}
	return f, nil
}

// processOperator handles one operator of the shunting-yard pass.
func (f *Filter) processOperator(o token, ops *[]token, emit func(token) bool) bool {
	switch o.op {
	case opOParen:
		*ops = append(*ops, o)
		return true
	case opCParen:
		for {
			if len(*ops) == 0 {
				return false
			}
			top := (*ops)[len(*ops)-1]
			*ops = (*ops)[:len(*ops)-1]
			if top.op == opOParen {
				return true
			}
			if !emit(top) {
				return false
			}
		}
	}
	prec := opInfo[o.op].prec
	for len(*ops) > 0 {
		top := (*ops)[len(*ops)-1]
		if top.op == opOParen {
			break
		}
		tp := opInfo[top.op].prec
		// ** is right associative: 2 ** 3 ** 2 is 2 ** 9.
		if tp < prec || (o.op == opPow && tp <= prec) {
			break
		}
		*ops = (*ops)[:len(*ops)-1]
		if !emit(top) {
			return false
		}
	}
	*ops = append(*ops, o)
	return true
}

// Match runs the expression against an element's JSON attributes. A
// selector whose field is missing, or whose value is an object or malformed,
// makes the whole expression false.
func (f *Filter) Match(attrs string) bool {
	st, ok := f.run(f.stack[:0], attrs)
	f.stack = st[:0]
	return ok
}

// run executes the program on the value stack st and returns the stack for
// reuse with the result.
func (f *Filter) run(st []token, attrs string) ([]token, bool) {
	for i := range f.program {
		t := &f.program[i]
		switch t.kind {
		case tokSelector:
			if t.str == "" {
				return st, false
			}
			v, ok := extractField(attrs, t.str)
			if !ok {
				return st, false
			}
			st = append(st, v)
			continue
		case tokOp:
		default:
			st = append(st, *t)
			continue
		}
		arity := opInfo[t.op].arity
		if len(st) < arity {
			return st, false
		}
		b := st[len(st)-1]
		var a token
		if arity == 2 {
			a = st[len(st)-2]
		}
		st = st[:len(st)-arity]
		st = append(st, token{kind: tokNum, num: evalOp(t.op, a, b)})
	}
	if len(st) == 0 {
		return st, false
	}
	return st, truth(st[len(st)-1])
}

// evalOp applies a binary operator to a and b, or a unary one to b.
func evalOp(op opcode, a, b token) float64 {
	switch op {
	case opNot:
		return boolNum(!truth(b))
	case opPow:
		return math.Pow(toNum(a), toNum(b))
	case opMult:
		return toNum(a) * toNum(b)
	case opDiv:
		return toNum(a) / toNum(b)
	case opMod:
		return math.Mod(toNum(a), toNum(b))
	case opSum:
		return toNum(a) + toNum(b)
	case opDiff:
		return toNum(a) - toNum(b)
	case opGT:
		return boolNum(toNum(a) > toNum(b))
	case opGTE:
		return boolNum(toNum(a) >= toNum(b))
	case opLT:
		return boolNum(toNum(a) < toNum(b))
	case opLTE:
		return boolNum(toNum(a) <= toNum(b))
	case opEQ:
		return boolNum(tokensEqual(a, b))
	case opNEQ:
		return boolNum(!tokensEqual(a, b))
	case opIn:
		if b.kind == tokTuple {
			for _, e := range b.tuple {
				if tokensEqual(a, e) {
					return 1
				}
			}
			return 0
		}
		if a.kind == tokStr && b.kind == tokStr {
			return boolNum(strings.Contains(b.str, a.str))
		}
		return 0
	case opAnd:
		return boolNum(truth(a) && truth(b))
	case opOr:
		return boolNum(truth(a) || truth(b))
	}
	return 0
}

func boolNum(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// toNum converts a value to a number: strings shorter than 256 bytes that
// strtod reads whole, numbers as they are, everything else 0.
func toNum(t token) float64 {
	switch {
	case t.kind == tokNum:
		return t.num
	case t.kind == tokStr && len(t.str) < 256:
		f, _ := parseCNumber(t.str)
		return f
	}
	return 0
}

// truth is a value's truthiness: numbers when non-zero, strings when
// non-empty, null never, tuples always.
func truth(t token) bool {
	switch t.kind {
	case tokNum:
		return t.num != 0
	case tokStr:
		return t.str != ""
	case tokNull:
		return false
	}
	return true
}

// tokensEqual compares two values: strings bytewise, numbers numerically,
// null only to null, and other mixes as numbers.
func tokensEqual(a, b token) bool {
	switch {
	case a.kind == tokStr && b.kind == tokStr:
		return a.str == b.str
	case a.kind == tokNum && b.kind == tokNum:
		return a.num == b.num
	case a.kind == tokNull || b.kind == tokNull:
		return a.kind == b.kind
	}
	return toNum(a) == toNum(b)
}

// parseCNumber parses s as C's strtod does with the C locale and reports
// whether strtod would consume all of s: leading white space, a sign, a
// decimal or hexadecimal number, inf, infinity or nan. When it would not,
// the value is 0.
func parseCNumber(s string) (float64, bool) {
	i := 0
	for i < len(s) && isSpace(s[i]) {
		i++
	}
	body := s[i:]
	j := 0
	if j < len(body) && (body[j] == '+' || body[j] == '-') {
		j++
	}
	rest := strings.ToLower(body[j:])
	switch {
	case rest == "inf" || rest == "infinity":
		return math.Inf(signOf(body)), true
	case rest == "nan" || (strings.HasPrefix(rest, "nan(") && strings.HasSuffix(rest, ")") && isNanChars(rest[4:len(rest)-1])):
		return math.NaN(), true
	case strings.HasPrefix(rest, "0x"):
		return parseHex(body, j+2)
	}
	digits := 0
	for j < len(body) && isDigit(body[j]) {
		j, digits = j+1, digits+1
	}
	if j < len(body) && body[j] == '.' {
		j++
		for j < len(body) && isDigit(body[j]) {
			j, digits = j+1, digits+1
		}
	}
	if digits == 0 {
		return 0, false
	}
	if j < len(body) && (body[j] == 'e' || body[j] == 'E') {
		k := j + 1
		if k < len(body) && (body[k] == '+' || body[k] == '-') {
			k++
		}
		if k < len(body) && isDigit(body[k]) {
			for k < len(body) && isDigit(body[k]) {
				k++
			}
			j = k
		}
	}
	if j != len(body) {
		return 0, false
	}
	f, err := strconv.ParseFloat(body, 64)
	if err != nil && !isRangeErr(err) {
		return 0, false
	}
	return f, true
}

// parseHex parses a hexadecimal float whose digits start at body[j].
func parseHex(body string, j int) (float64, bool) {
	digits := 0
	for j < len(body) && isHexDigit(body[j]) {
		j, digits = j+1, digits+1
	}
	if j < len(body) && body[j] == '.' {
		j++
		for j < len(body) && isHexDigit(body[j]) {
			j, digits = j+1, digits+1
		}
	}
	if digits == 0 {
		// strtod reads just the 0 before the x.
		return 0, false
	}
	exp := false
	if j < len(body) && (body[j] == 'p' || body[j] == 'P') {
		k := j + 1
		if k < len(body) && (body[k] == '+' || body[k] == '-') {
			k++
		}
		if k < len(body) && isDigit(body[k]) {
			for k < len(body) && isDigit(body[k]) {
				k++
			}
			j, exp = k, true
		}
	}
	if j != len(body) {
		return 0, false
	}
	in := body
	if !exp {
		in += "p0"
	}
	f, err := strconv.ParseFloat(in, 64)
	if err != nil && !isRangeErr(err) {
		return 0, false
	}
	return f, true
}

func isHexDigit(c byte) bool { return isDigit(c) || (c|0x20 >= 'a' && c|0x20 <= 'f') }

// isNanChars reports whether s is a valid n-char-sequence of nan(...).
func isNanChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isAlpha(s[i]) && !isDigit(s[i]) && s[i] != '_' {
			return false
		}
	}
	return true
}

func signOf(s string) int {
	if s != "" && s[0] == '-' {
		return -1
	}
	return 1
}

// isRangeErr reports a strconv overflow or underflow, which strtod accepts.
func isRangeErr(err error) bool {
	ne, ok := err.(*strconv.NumError)
	return ok && ne.Err == strconv.ErrRange
}
