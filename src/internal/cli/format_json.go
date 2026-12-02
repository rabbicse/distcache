// The JSON output modes: --json passes UTF-8 through and escapes only what
// JSON requires; --quoted-json writes redis-cli's quoted form of every
// string (non-printable bytes as \xHH) with its backslashes escaped.
//
// Both reproduce redis-cli 8.4 byte for byte, including its quirks: errors
// are written as error:"...", doubles such as inf are written bare, and
// --quoted-json leaves a quote that was already escaped once as \\".

package cli

import (
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// formatJSON renders v as JSON without the trailing newline. quoted
// selects --quoted-json string encoding.
func formatJSON(v resp.Value, quoted bool) string {
	str := jsonString
	if quoted {
		str = quotedJSONString
	}
	switch v.Type {
	case '-', '!':
		return "error:" + str(v.Str)
	case '+':
		return str(v.Str)
	case '$':
		if v.Null {
			return "null"
		}
		return str(v.Str)
	case '=':
		return str(verbatimText(v.Str))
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
		return "null"
	case '*', '>', '~':
		if v.Null {
			return "null"
		}
		parts := make([]string, len(v.Elems))
		for i, e := range v.Elems {
			parts[i] = formatJSON(e, quoted)
		}
		return "[" + strings.Join(parts, ",") + "]"
	case '%':
		parts := make([]string, 0, len(v.Elems)/2)
		for i := 0; i+1 < len(v.Elems); i += 2 {
			key := formatJSON(v.Elems[i], quoted)
			if !strings.HasPrefix(key, `"`) {
				// JSON object keys must be strings.
				key = `"` + key + `"`
			}
			parts = append(parts, key+":"+formatJSON(v.Elems[i+1], quoted))
		}
		return "{" + strings.Join(parts, ",") + "}"
	}
	return "null"
}

// jsonString quotes b as a JSON string: quote, backslash and the usual
// control characters get short escapes, other control bytes \u00XX, and
// everything else (DEL and UTF-8 included) is written as-is.
func jsonString(b []byte) string {
	const hex = "0123456789abcdef"
	var sb strings.Builder
	sb.Grow(len(b) + 2)
	sb.WriteByte('"')
	for _, c := range b {
		switch c {
		case '"':
			sb.WriteString(`\"`)
		case '\\':
			sb.WriteString(`\\`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		case '\b':
			sb.WriteString(`\b`)
		case '\f':
			sb.WriteString(`\f`)
		default:
			if c < 0x20 {
				sb.WriteString(`\u00`)
				sb.WriteByte(hex[c>>4])
				sb.WriteByte(hex[c&0xf])
			} else {
				sb.WriteByte(c)
			}
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

// quotedJSONString writes the body of Repr(b) inside quotes with each
// backslash doubled, which keeps the output ASCII-only.
func quotedJSONString(b []byte) string {
	var body strings.Builder
	appendReprBody(&body, b)
	return `"` + strings.ReplaceAll(body.String(), `\`, `\\`) + `"`
}
