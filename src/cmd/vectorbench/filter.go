// This file gives each element the JSON attributes -filter-attrs sets and
// evaluates a VSIM FILTER expression against them on the client, so recall
// of filtered searches is measured against exact filtered neighbours.
//
// The evaluator covers the numeric part of the Redis vector-set filter
// language: .field, numbers, true/false, + - * / %, == != < <= > >=,
// and/&&, or/||, not/!, and parentheses. An expression outside that subset
// is rejected before the run, because recall computed from a misread filter
// would be wrong.

package main

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// attrs returns the attributes -filter-attrs gives element i: ten
// categories and 25 years, both spread evenly over the ids.
func attrs(i int) map[string]float64 {
	return map[string]float64{"cat": float64(i % 10), "year": float64(2000 + i%25)}
}

// attrsJSON returns element i's attributes as the JSON VADD SETATTR takes.
func attrsJSON(i int) string {
	return fmt.Sprintf(`{"cat":%d,"year":%d}`, i%10, 2000+i%25)
}

// filterExpr is a parsed filter expression.
type filterExpr interface {
	// eval returns the value of the expression for one element's
	// attributes; ok is false when a field it reads is missing.
	eval(a map[string]float64) (v float64, ok bool)
}

type (
	numLit   float64 // a number, or true (1) / false (0)
	fieldRef string  // .name
	unaryOp  struct {
		op string
		x  filterExpr
	}
	binaryOp struct {
		op   string
		l, r filterExpr
	}
)

func (n numLit) eval(map[string]float64) (float64, bool) { return float64(n), true }

func (f fieldRef) eval(a map[string]float64) (float64, bool) {
	v, ok := a[string(f)]
	return v, ok
}

func (u unaryOp) eval(a map[string]float64) (float64, bool) {
	x, ok := u.x.eval(a)
	if !ok {
		return 0, false
	}
	if u.op == "-" {
		return -x, true
	}
	return truth(x == 0), true
}

func (b binaryOp) eval(a map[string]float64) (float64, bool) {
	l, ok := b.l.eval(a)
	if !ok {
		return 0, false
	}
	// and/or short-circuit as in Redis.
	switch b.op {
	case "and":
		if l == 0 {
			return 0, true
		}
	case "or":
		if l != 0 {
			return 1, true
		}
	}
	r, ok := b.r.eval(a)
	if !ok {
		return 0, false
	}
	switch b.op {
	case "and", "or":
		return truth(r != 0), true
	case "+":
		return l + r, true
	case "-":
		return l - r, true
	case "*":
		return l * r, true
	case "/":
		return l / r, true
	case "%":
		return math.Mod(l, r), true
	case "==":
		return truth(l == r), true
	case "!=":
		return truth(l != r), true
	case "<":
		return truth(l < r), true
	case "<=":
		return truth(l <= r), true
	case ">":
		return truth(l > r), true
	case ">=":
		return truth(l >= r), true
	}
	return 0, false
}

// truth converts a comparison result to the 1/0 the filter language uses.
func truth(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// matches reports whether the element with attributes a passes e. A missing
// field fails the filter, as in Redis.
func matches(e filterExpr, a map[string]float64) bool {
	v, ok := e.eval(a)
	return ok && v != 0
}

// filterFields returns the attribute names e reads.
func filterFields(e filterExpr) []string {
	switch x := e.(type) {
	case fieldRef:
		return []string{string(x)}
	case unaryOp:
		return filterFields(x.x)
	case binaryOp:
		return append(filterFields(x.l), filterFields(x.r)...)
	}
	return nil
}

// parseFilter parses a filter expression.
func parseFilter(s string) (filterExpr, error) {
	toks, err := lexFilter(s)
	if err != nil {
		return nil, err
	}
	p := &filterParser{toks: toks}
	e, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if p.pos != len(p.toks) {
		return nil, fmt.Errorf("unexpected %q", p.toks[p.pos])
	}
	return e, nil
}

// lexFilter splits a filter expression into tokens.
func lexFilter(s string) ([]string, error) {
	var toks []string
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t':
			i++
		case strings.HasPrefix(s[i:], "&&"), strings.HasPrefix(s[i:], "||"):
			toks = append(toks, map[string]string{"&&": "and", "||": "or"}[s[i:i+2]])
			i += 2
		case strings.HasPrefix(s[i:], "=="), strings.HasPrefix(s[i:], "!="),
			strings.HasPrefix(s[i:], "<="), strings.HasPrefix(s[i:], ">="):
			toks = append(toks, s[i:i+2])
			i += 2
		case strings.ContainsRune("()+-*/%<>!", rune(c)):
			toks = append(toks, s[i:i+1])
			i++
		case c == '.' && i+1 < len(s) && isIdent(s[i+1]) && !(s[i+1] >= '0' && s[i+1] <= '9'):
			j := i + 1
			for j < len(s) && isIdent(s[j]) {
				j++
			}
			toks = append(toks, s[i:j])
			i = j
		case c >= '0' && c <= '9' || c == '.':
			j := i
			for j < len(s) && (s[j] >= '0' && s[j] <= '9' || s[j] == '.' || s[j] == 'e' || s[j] == 'E') {
				j++
			}
			toks = append(toks, s[i:j])
			i = j
		case isIdent(c):
			j := i
			for j < len(s) && isIdent(s[j]) {
				j++
			}
			toks = append(toks, s[i:j])
			i = j
		default:
			return nil, fmt.Errorf("unsupported character %q at %d (vectorbench evaluates numeric filters only)", c, i)
		}
	}
	return toks, nil
}

// isIdent reports whether c may appear in a field name or keyword.
func isIdent(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// filterParser is a recursive-descent parser over lexFilter's tokens.
type filterParser struct {
	toks []string
	pos  int
}

func (p *filterParser) peek() string {
	if p.pos < len(p.toks) {
		return p.toks[p.pos]
	}
	return ""
}

// binary parses a left-associative chain of the given operators over next.
func (p *filterParser) binary(next func() (filterExpr, error), ops ...string) (filterExpr, error) {
	l, err := next()
	if err != nil {
		return nil, err
	}
	for {
		op := p.peek()
		found := false
		for _, o := range ops {
			if op == o {
				found = true
			}
		}
		if !found {
			return l, nil
		}
		p.pos++
		r, err := next()
		if err != nil {
			return nil, err
		}
		l = binaryOp{op: op, l: l, r: r}
	}
}

func (p *filterParser) parseOr() (filterExpr, error)  { return p.binary(p.parseAnd, "or") }
func (p *filterParser) parseAnd() (filterExpr, error) { return p.binary(p.parseNot, "and") }

func (p *filterParser) parseNot() (filterExpr, error) {
	if op := p.peek(); op == "not" || op == "!" {
		p.pos++
		x, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return unaryOp{op: "not", x: x}, nil
	}
	return p.binary(p.parseSum, "==", "!=", "<", "<=", ">", ">=")
}

func (p *filterParser) parseSum() (filterExpr, error) { return p.binary(p.parseProduct, "+", "-") }
func (p *filterParser) parseProduct() (filterExpr, error) {
	return p.binary(p.parseUnary, "*", "/", "%")
}

func (p *filterParser) parseUnary() (filterExpr, error) {
	if p.peek() == "-" {
		p.pos++
		x, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return unaryOp{op: "-", x: x}, nil
	}
	return p.parsePrimary()
}

func (p *filterParser) parsePrimary() (filterExpr, error) {
	t := p.peek()
	if t == "" {
		return nil, errors.New("unexpected end of filter")
	}
	p.pos++
	switch {
	case t == "(":
		e, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.peek() != ")" {
			return nil, errors.New("missing )")
		}
		p.pos++
		return e, nil
	case t == "true":
		return numLit(1), nil
	case t == "false":
		return numLit(0), nil
	case len(t) > 1 && t[0] == '.' && isIdent(t[1]) && !(t[1] >= '0' && t[1] <= '9'):
		return fieldRef(t[1:]), nil
	}
	v, err := strconv.ParseFloat(t, 64)
	if err != nil {
		return nil, fmt.Errorf("unsupported token %q (vectorbench evaluates numeric filters only)", t)
	}
	return numLit(v), nil
}
