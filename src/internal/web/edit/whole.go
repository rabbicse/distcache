// This file holds the whole-value editor: parsing the text a user edited
// into a Whole, rendering a key's current value as canonical text, diffing
// two values, and the builder that replaces a small key in one transaction.

package edit

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The size limits of a key the whole-value editor accepts, checked when the
// editor opens and again on Confirm.
const (
	// MaxWholeElements is the most fields, items or members.
	MaxWholeElements = 1000
	// MaxWholeBytes is the most bytes of editor text.
	MaxWholeBytes = 64 << 10
)

// KindReplace rewrites a whole small key. Args: type, text, expireat (the
// key's absolute PEXPIRETIME in ms when the editor opened, -1 for none).
const KindReplace Kind = "replace"

// GuardWhole is a GuardMode: the key's type, size and canonical text must
// still match what the editor showed. Sum is Sum([]byte(RenderWhole(current)))
// + "@" + the key's PEXPIRETIME (-1 for none).
// The web layer does the read; Guard.Read is only TYPE for display.
const GuardWhole GuardMode = GuardType + 1

// Whole is the content of a string, hash, list, set or sorted set key.
type Whole struct {
	Type string
	// Str is a string's bytes.
	Str string
	// Pairs are a hash's field and value, or a sorted set's member and score
	// (the score as written).
	Pairs [][2]string
	// Items are a list's elements in order, or a set's members.
	Items []string
}

// DiffLine is one change between two values: Op is '+' (added), '-'
// (removed) or '~' (changed).
type DiffLine struct {
	Op   byte
	Text string
}

// wholeTypes are the key types the editor handles.
var wholeTypes = map[string]bool{"string": true, "hash": true, "list": true, "set": true, "zset": true}

// ParseWhole reads the editor text of a key of type typ: raw text for a
// string, a JSON object for a hash (field to value) or sorted set (member to
// score, a number or a string), a JSON array of strings for a list or set.
func ParseWhole(typ, text string) (Whole, error) {
	if !wholeTypes[typ] {
		return Whole{}, invalid("type %q cannot be edited as text", typ)
	}
	if len(text) > MaxWholeBytes {
		return Whole{}, invalid("too large: the limit is %d bytes", MaxWholeBytes)
	}
	w := Whole{Type: typ}
	var err error
	switch typ {
	case "string":
		w.Str = text
	case "hash", "zset":
		w.Pairs, err = parseObject(text, typ == "zset")
	default:
		w.Items, err = parseArray(text, typ == "set")
	}
	if err != nil {
		return Whole{}, err
	}
	if typ != "string" && len(w.Pairs)+len(w.Items) == 0 {
		return Whole{}, invalid("a %s needs at least one element; delete the key instead", typ)
	}
	if len(w.Pairs)+len(w.Items) > MaxWholeElements {
		return Whole{}, invalid("too many elements: the limit is %d", MaxWholeElements)
	}
	return w, nil
}

// parseObject reads a JSON object of string keys. A value is a string, or
// with scores true also a number, kept as written. A repeated key is refused.
func parseObject(text string, scores bool) ([][2]string, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, invalid("expected a JSON object like {\"name\": \"value\"}")
	}
	var pairs [][2]string
	seen := map[string]bool{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, invalid("bad JSON: %v", err)
		}
		k, _ := kt.(string)
		if seen[k] {
			return nil, invalid("duplicate name %q", k)
		}
		seen[k] = true
		vt, err := dec.Token()
		if err != nil {
			return nil, invalid("bad JSON: %v", err)
		}
		var v string
		switch x := vt.(type) {
		case string:
			v = x
		case json.Number:
			if !scores {
				return nil, invalid("the value of %q must be a string", k)
			}
			v = x.String()
		default:
			return nil, invalid("the value of %q must be a string", k)
		}
		if scores {
			if f, err := strconv.ParseFloat(v, 64); err != nil || math.IsNaN(f) {
				return nil, invalid("the score of %q is not a number", k)
			}
		}
		pairs = append(pairs, [2]string{k, v})
	}
	return pairs, endOfJSON(dec, '}')
}

// parseArray reads a JSON array of strings; unique true refuses a repeat.
func parseArray(text string, unique bool) ([]string, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		return nil, invalid("expected a JSON array like [\"a\", \"b\"]")
	}
	var items []string
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, invalid("bad JSON: %v", err)
		}
		s, ok := t.(string)
		if !ok {
			return nil, invalid("every element must be a string")
		}
		if unique && seen[s] {
			return nil, invalid("duplicate member %q", s)
		}
		seen[s] = true
		items = append(items, s)
	}
	return items, endOfJSON(dec, ']')
}

// endOfJSON reads the closing delimiter and checks nothing follows it.
func endOfJSON(dec *json.Decoder, closer json.Delim) error {
	if t, err := dec.Token(); err != nil || t != closer {
		return invalid("bad JSON: missing %c", closer)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return invalid("bad JSON: text after the end")
	}
	return nil
}

// RenderWhole returns the canonical editor text of w: a string as is;
// otherwise JSON with 2-space indent, hash fields and set items sorted, a
// sorted set by score then member, and a list in order.
func RenderWhole(w Whole) string {
	switch w.Type {
	case "string":
		return w.Str
	case "hash":
		pairs := append([][2]string(nil), w.Pairs...)
		sort.Slice(pairs, func(i, j int) bool { return pairs[i][0] < pairs[j][0] })
		return renderObject(pairs, false)
	case "zset":
		pairs := append([][2]string(nil), w.Pairs...)
		sort.Slice(pairs, func(i, j int) bool {
			a, _ := strconv.ParseFloat(pairs[i][1], 64)
			b, _ := strconv.ParseFloat(pairs[j][1], 64)
			if a != b {
				return a < b
			}
			return pairs[i][0] < pairs[j][0]
		})
		return renderObject(pairs, true)
	case "set":
		items := append([]string(nil), w.Items...)
		sort.Strings(items)
		return renderArray(items)
	}
	return renderArray(w.Items)
}

// quoteJSON returns s as a JSON string without escaping <, > and &.
func quoteJSON(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

// renderObject writes pairs as a JSON object; scores true writes the values
// as bare numbers where JSON allows.
func renderObject(pairs [][2]string, scores bool) string {
	if len(pairs) == 0 {
		return "{}"
	}
	var b strings.Builder
	b.WriteString("{\n")
	for i, p := range pairs {
		b.WriteString("  " + quoteJSON(p[0]) + ": ")
		if scores && isJSONNumber(p[1]) {
			b.WriteString(p[1])
		} else {
			b.WriteString(quoteJSON(p[1]))
		}
		if i < len(pairs)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("}")
	return b.String()
}

// isJSONNumber reports whether s is written as a JSON number.
func isJSONNumber(s string) bool {
	var n json.Number
	return json.Unmarshal([]byte(s), &n) == nil && s != "" && s[0] != '"'
}

// renderArray writes items as a JSON array of strings.
func renderArray(items []string) string {
	if len(items) == 0 {
		return "[]"
	}
	var b strings.Builder
	b.WriteString("[\n")
	for i, s := range items {
		b.WriteString("  " + quoteJSON(s))
		if i < len(items)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("]")
	return b.String()
}

// diffClip shortens s for a diff line, on a rune boundary.
func diffClip(s string) string {
	q := quoteJSON(s)
	if utf8.RuneCountInString(q) <= 80 {
		return q
	}
	r := []rune(q)
	return string(r[:79]) + "…"
}

// DiffWhole lists what changes going from old to new. A string is one line;
// hash fields and sorted set members are matched by name; set items by
// value; list elements by position.
func DiffWhole(old, new Whole) []DiffLine {
	var out []DiffLine
	switch new.Type {
	case "string":
		if old.Str != new.Str {
			out = append(out, DiffLine{'~', "value: " + diffClip(old.Str) + " → " + diffClip(new.Str)})
		}
	case "hash", "zset":
		out = diffPairs(old.Pairs, new.Pairs)
	case "set":
		out = diffSet(old.Items, new.Items)
	default:
		out = diffList(old.Items, new.Items)
	}
	return out
}

// diffPairs compares name/value pairs by name, in name order.
func diffPairs(old, new [][2]string) []DiffLine {
	o, n := map[string]string{}, map[string]string{}
	names := map[string]bool{}
	for _, p := range old {
		o[p[0]], names[p[0]] = p[1], true
	}
	for _, p := range new {
		n[p[0]], names[p[0]] = p[1], true
	}
	sorted := make([]string, 0, len(names))
	for k := range names {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	var out []DiffLine
	for _, k := range sorted {
		ov, inOld := o[k]
		nv, inNew := n[k]
		switch {
		case inOld && !inNew:
			out = append(out, DiffLine{'-', diffClip(k) + ": " + diffClip(ov)})
		case !inOld && inNew:
			out = append(out, DiffLine{'+', diffClip(k) + ": " + diffClip(nv)})
		case ov != nv:
			out = append(out, DiffLine{'~', diffClip(k) + ": " + diffClip(ov) + " → " + diffClip(nv)})
		}
	}
	return out
}

// diffSet compares two sets of items.
func diffSet(old, new []string) []DiffLine {
	o, n := map[string]bool{}, map[string]bool{}
	for _, s := range old {
		o[s] = true
	}
	for _, s := range new {
		n[s] = true
	}
	var rm, add []string
	for s := range o {
		if !n[s] {
			rm = append(rm, s)
		}
	}
	for s := range n {
		if !o[s] {
			add = append(add, s)
		}
	}
	sort.Strings(rm)
	sort.Strings(add)
	var out []DiffLine
	for _, s := range rm {
		out = append(out, DiffLine{'-', diffClip(s)})
	}
	for _, s := range add {
		out = append(out, DiffLine{'+', diffClip(s)})
	}
	return out
}

// diffList compares two lists element by element at the same index.
func diffList(old, new []string) []DiffLine {
	var out []DiffLine
	for i := 0; i < len(old) || i < len(new); i++ {
		idx := "[" + strconv.Itoa(i) + "]: "
		switch {
		case i >= len(new):
			out = append(out, DiffLine{'-', idx + diffClip(old[i])})
		case i >= len(old):
			out = append(out, DiffLine{'+', idx + diffClip(new[i])})
		case old[i] != new[i]:
			out = append(out, DiffLine{'~', idx + diffClip(old[i]) + " → " + diffClip(new[i])})
		}
	}
	return out
}

// buildReplace plans DEL, the rebuild of the key from the edited text, and
// PEXPIREAT when the key had an expiry.
func buildReplace(c Change) (Plan, error) {
	typ := c.Args["type"]
	text, err := value(c, "text")
	if err != nil {
		return Plan{}, err
	}
	at, err := integer(c, "expireat")
	if err != nil {
		return Plan{}, err
	}
	if n, _ := strconv.ParseInt(at, 10, 64); n < -1 {
		return Plan{}, invalid("expireat must be -1 or more")
	}
	sum, err := oldSum(c)
	if err != nil {
		return Plan{}, err
	}
	w, err := ParseWhole(typ, text)
	if err != nil {
		return Plan{}, err
	}
	cmds := [][]string{{"DEL", c.Key}, rebuildCommand(c.Key, w)}
	if at != "-1" {
		cmds = append(cmds, []string{"PEXPIREAT", c.Key, at})
	}
	return Plan{
		Commands:  cmds,
		Guard:     Guard{GuardWhole, []string{"TYPE", c.Key}, sum + "@" + at},
		WholeType: typ,
	}, nil
}

// rebuildCommand returns the one command that creates the key from w.
func rebuildCommand(key string, w Whole) []string {
	switch w.Type {
	case "string":
		return []string{"SET", key, w.Str}
	case "hash":
		cmd := []string{"HSET", key}
		for _, p := range w.Pairs {
			cmd = append(cmd, p[0], p[1])
		}
		return cmd
	case "zset":
		cmd := []string{"ZADD", key}
		for _, p := range w.Pairs {
			cmd = append(cmd, p[1], p[0])
		}
		return cmd
	case "set":
		return append([]string{"SADD", key}, w.Items...)
	}
	return append([]string{"RPUSH", key}, w.Items...)
}
