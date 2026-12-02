// The human-readable output mode, used when stdout is a terminal or with
// --no-raw: "(integer) 1", quoted strings, numbered and indented aggregates.

package cli

import (
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// formatTTY renders v in the human-readable form. prefix is the
// indentation that every line after the first must carry (the caller has
// already written the first line's position). The result always ends in a
// newline.
func formatTTY(v resp.Value, prefix string) string {
	switch v.Type {
	case '-', '!':
		return "(error) " + string(v.Str) + "\n"
	case '+':
		return string(v.Str) + "\n"
	case ':':
		return "(integer) " + strconv.FormatInt(v.Int, 10) + "\n"
	case ',':
		return "(double) " + string(v.Str) + "\n"
	case '(':
		// redis-cli 8.4 aborts with "Unknown reply type: 13" here; a
		// readable value is more useful than a crash.
		return "(big number) " + string(v.Str) + "\n"
	case '#':
		if v.Int == 1 {
			return "(true)\n"
		}
		return "(false)\n"
	case '_':
		return "(nil)\n"
	case '$':
		if v.Null {
			return "(nil)\n"
		}
		return Repr(v.Str) + "\n"
	case '=':
		// Verbatim strings (INFO in RESP3 and friends) are meant to be
		// read as written.
		return string(verbatimText(v.Str)) + "\n"
	case '*', '>', '~', '%':
		return formatTTYAggregate(v, prefix)
	}
	return "\n"
}

// formatTTYAggregate renders arrays, sets, maps and pushes. Every element
// gets a right-aligned 1-based index followed by ")" (arrays and pushes),
// "~" (sets) or "#" (maps); nested elements are indented by the index
// width plus two.
func formatTTYAggregate(v resp.Value, prefix string) string {
	if v.Null {
		return "(nil)\n"
	}
	count := len(v.Elems)
	marker := ")"
	switch v.Type {
	case '~':
		marker = "~"
	case '%':
		marker = "#"
		count /= 2
	}
	if count == 0 {
		switch v.Type {
		case '~':
			return "(empty set)\n"
		case '%':
			return "(empty hash)\n"
		case '>':
			return "(empty push)\n"
		}
		return "(empty array)\n"
	}
	width := len(strconv.Itoa(count))
	childPrefix := prefix + strings.Repeat(" ", width+2)
	var sb strings.Builder
	for i := range count {
		// The first line's position was written by our caller.
		if i > 0 {
			sb.WriteString(prefix)
		}
		index := strconv.Itoa(i + 1)
		sb.WriteString(strings.Repeat(" ", width-len(index)))
		sb.WriteString(index)
		sb.WriteString(marker)
		sb.WriteByte(' ')
		if v.Type != '%' {
			sb.WriteString(formatTTY(v.Elems[i], childPrefix))
			continue
		}
		key, value := v.Elems[2*i], v.Elems[2*i+1]
		sb.WriteString(strings.TrimSuffix(formatTTY(key, childPrefix), "\n"))
		sb.WriteString(" => ")
		if isAggregate(value.Type) && !value.Null && len(value.Elems) > 0 {
			// A non-empty aggregate value starts on its own line, indented
			// like the map's other children.
			sb.WriteString("\n")
			sb.WriteString(childPrefix)
		}
		sb.WriteString(formatTTY(value, childPrefix))
	}
	return sb.String()
}
