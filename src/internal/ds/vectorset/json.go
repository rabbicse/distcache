// Top-level JSON field extraction for FILTER selectors, written from the
// behaviour of Redis 8.4's modules/vector-sets/fastjson.c. It seeks one key of
// the top-level object without allocating, skipping other values loosely,
// and converts only the value found: strings (escapes \" \\ \n \r \t; others
// keep the escaped character), numbers, true, false, null and arrays of
// those. Objects, and anything malformed, make the selector fail.

package vectorset

import "strings"

// maxJSONDepth bounds array nesting, as MAX_RECURSION_DEPTH_LIMIT does.
const maxJSONDepth = 1000

// isJSONNumberChar reports the characters a number may contain.
func isJSONNumberChar(c byte) bool {
	return isDigit(c) || c == '-' || c == '+' || c == '.' || c == 'e' || c == 'E'
}

// jsonScanner is a position in a JSON text.
type jsonScanner struct {
	s string
	p int
}

func (j *jsonScanner) skipSpaces() {
	for j.p < len(j.s) && isSpace(j.s[j.p]) {
		j.p++
	}
}

// skipString moves past a string starting at the quote; a backslash skips
// the next byte.
func (j *jsonScanner) skipString() bool {
	if j.p >= len(j.s) || j.s[j.p] != '"' {
		return false
	}
	j.p++
	for j.p < len(j.s) {
		switch j.s[j.p] {
		case '\\':
			j.p += 2
			continue
		case '"':
			j.p++
			return true
		}
		j.p++
	}
	return false
}

// skipBracketed moves past an array or object by counting only its own
// kind of bracket, outside strings.
func (j *jsonScanner) skipBracketed(open, close byte) bool {
	depth := 1
	j.p++
	for j.p < len(j.s) && depth > 0 {
		c := j.s[j.p]
		if c == '"' {
			if !j.skipString() {
				return false
			}
			continue
		}
		if c == open {
			depth++
		} else if c == close {
			depth--
		}
		j.p++
	}
	return depth == 0
}

// skipLiteral moves past lit if it follows.
func (j *jsonScanner) skipLiteral(lit string) bool {
	if !strings.HasPrefix(j.s[j.p:], lit) {
		return false
	}
	j.p += len(lit)
	return true
}

// skipValue moves past any value.
func (j *jsonScanner) skipValue() bool {
	j.skipSpaces()
	if j.p >= len(j.s) {
		return false
	}
	switch j.s[j.p] {
	case '"':
		return j.skipString()
	case '{':
		return j.skipBracketed('{', '}')
	case '[':
		return j.skipBracketed('[', ']')
	case 't':
		return j.skipLiteral("true")
	case 'f':
		return j.skipLiteral("false")
	case 'n':
		return j.skipLiteral("null")
	}
	start := j.p
	for j.p < len(j.s) && isJSONNumberChar(j.s[j.p]) {
		j.p++
	}
	return j.p > start
}

// stringValue converts the string at the quote.
func (j *jsonScanner) stringValue() (token, bool) {
	if j.p >= len(j.s) || j.s[j.p] != '"' {
		return token{}, false
	}
	j.p++
	start := j.p
	q, escaped := j.p, false
	for q < len(j.s) {
		c := j.s[q]
		if c == '\\' {
			escaped = true
			q += 2
			continue
		}
		if c == '"' {
			break
		}
		q++
	}
	if q >= len(j.s) {
		return token{}, false
	}
	raw := j.s[start:q]
	j.p = q + 1
	if !escaped {
		return token{kind: tokStr, str: raw}, true
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		i++
		switch raw[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		default:
			b.WriteByte(raw[i])
		}
	}
	return token{kind: tokStr, str: b.String()}, true
}

// numberValue converts a number of at most 255 characters that strtod must
// read whole.
func (j *jsonScanner) numberValue() (token, bool) {
	start := j.p
	for j.p < len(j.s) && j.p-start < 255 && isJSONNumberChar(j.s[j.p]) {
		j.p++
	}
	if j.p == start {
		return token{}, false
	}
	f, ok := parseCNumber(j.s[start:j.p])
	if !ok {
		j.p = start
		return token{}, false
	}
	return token{kind: tokNum, num: f}, true
}

// literalValue converts true, false or null, which must be followed by a
// delimiter or the end of the text.
func (j *jsonScanner) literalValue(lit string, t token) (token, bool) {
	if !strings.HasPrefix(j.s[j.p:], lit) {
		return token{}, false
	}
	if e := j.p + len(lit); e < len(j.s) {
		if c := j.s[e]; !isSpace(c) && c != ',' && c != ']' && c != '}' {
			return token{}, false
		}
	}
	j.p += len(lit)
	return t, true
}

// arrayValue converts an array into a tuple.
func (j *jsonScanner) arrayValue(depth int) (token, bool) {
	j.p++
	j.skipSpaces()
	t := token{kind: tokTuple}
	if j.p < len(j.s) && j.s[j.p] == ']' {
		j.p++
		return t, true
	}
	for {
		e, ok := j.value(depth + 1)
		if !ok {
			return token{}, false
		}
		t.tuple = append(t.tuple, e)
		j.skipSpaces()
		if j.p >= len(j.s) {
			return token{}, false
		}
		switch j.s[j.p] {
		case ',':
			j.p++
			j.skipSpaces()
		case ']':
			j.p++
			return t, true
		default:
			return token{}, false
		}
	}
}

// value converts the value at the position into an expression value.
func (j *jsonScanner) value(depth int) (token, bool) {
	if depth >= maxJSONDepth {
		return token{}, false
	}
	j.skipSpaces()
	if j.p >= len(j.s) {
		return token{}, false
	}
	switch c := j.s[j.p]; {
	case c == '"':
		return j.stringValue()
	case c == '[':
		return j.arrayValue(depth)
	case c == 't':
		return j.literalValue("true", token{kind: tokNum, num: 1})
	case c == 'f':
		return j.literalValue("false", token{kind: tokNum})
	case c == 'n':
		return j.literalValue("null", token{kind: tokNull})
	case isDigit(c) || c == '-' || c == '+':
		return j.numberValue()
	}
	return token{}, false
}

// seekField finds the value of the first top-level key whose raw bytes
// (escapes not decoded) equal field, leaving the scanner on it.
func (j *jsonScanner) seekField(field string) bool {
	j.skipSpaces()
	if j.p >= len(j.s) || j.s[j.p] != '{' {
		return false
	}
	j.p++
	for {
		j.skipSpaces()
		if j.p >= len(j.s) || j.s[j.p] != '"' {
			return false
		}
		keyStart := j.p + 1
		if !j.skipString() {
			return false
		}
		match := j.s[keyStart:j.p-1] == field
		j.skipSpaces()
		if j.p >= len(j.s) || j.s[j.p] != ':' {
			return false
		}
		j.p++
		j.skipSpaces()
		if j.p >= len(j.s) {
			return false
		}
		if match {
			return true
		}
		if !j.skipValue() {
			return false
		}
		j.skipSpaces()
		if j.p >= len(j.s) || j.s[j.p] != ',' {
			return false
		}
		j.p++
	}
}

// extractField returns the expression value of field in the JSON object
// attrs, or false when it is missing or cannot be converted.
func extractField(attrs, field string) (token, bool) {
	j := jsonScanner{s: attrs}
	if !j.seekField(field) {
		return token{}, false
	}
	return j.value(0)
}
