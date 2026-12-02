// The CSV output mode (--csv): one line per reply, elements of aggregates
// (maps flattened to key,value) separated by commas, strings quoted with
// redis-cli's escaping.

package cli

import (
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// formatCSV renders v as a CSV fragment without the trailing newline.
func formatCSV(v resp.Value) string {
	switch v.Type {
	case '-', '!':
		return "ERROR," + Repr(v.Str)
	case '+':
		return Repr(v.Str)
	case '$':
		if v.Null {
			return "NULL"
		}
		return Repr(v.Str)
	case '=':
		return Repr(verbatimText(v.Str))
	case ':':
		return strconv.FormatInt(v.Int, 10)
	case ',', '(':
		return string(v.Str)
	case '#':
		if v.Int == 1 {
			return "true"
		}
		return "false"
	case '_':
		return "NULL"
	case '*', '>', '~', '%':
		if v.Null {
			return "NULL"
		}
		parts := make([]string, len(v.Elems))
		for i, e := range v.Elems {
			parts[i] = formatCSV(e)
		}
		return strings.Join(parts, ",")
	}
	return ""
}
