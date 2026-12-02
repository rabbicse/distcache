// The raw output mode (--raw, or stdout is not a terminal): payloads are
// written as-is with aggregate elements separated by the -d delimiter.

package cli

import (
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// formatRaw renders v without quoting or type annotations. Nils become
// empty strings, errors carry their own newline, and a map's key and value
// are joined by a space.
func (f *Formatter) formatRaw(v resp.Value) string {
	switch v.Type {
	case '-', '!':
		return string(v.Str) + "\n"
	case '+', ',', '(':
		return string(v.Str)
	case '$':
		return string(v.Str)
	case '=':
		return string(verbatimText(v.Str))
	case ':':
		return strconv.FormatInt(v.Int, 10)
	case '#':
		if v.Int == 1 {
			return "(true)"
		}
		return "(false)"
	case '_':
		return ""
	case '*', '>', '~':
		parts := make([]string, len(v.Elems))
		for i, e := range v.Elems {
			parts[i] = f.formatRaw(e)
		}
		return strings.Join(parts, f.BulkDelimiter)
	case '%':
		parts := make([]string, 0, len(v.Elems)/2)
		for i := 0; i+1 < len(v.Elems); i += 2 {
			parts = append(parts, f.formatRaw(v.Elems[i])+" "+f.formatRaw(v.Elems[i+1]))
		}
		return strings.Join(parts, f.BulkDelimiter)
	}
	return ""
}
