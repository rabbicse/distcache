// Package cli implements distcache-cli, a command-line client that behaves
// like redis-cli 8.4: one-shot commands, an interactive prompt, reply
// formatting in redis-cli's human, raw, CSV and JSON styles, and the bulk
// tools (--pipe, --scan, --bigkeys, --latency, --stat and friends).
//
// This file holds the output-mode type and the dispatch from a reply to the
// formatter of the selected mode; each mode lives in its own format_*.go.
package cli

import (
	"strings"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// OutputMode selects how replies are printed.
type OutputMode int

// The output modes, named after redis-cli's options.
const (
	// OutputStandard is the human-readable form used when stdout is a
	// terminal (or with --no-raw): (integer) 1, quoted strings, numbered
	// arrays.
	OutputStandard OutputMode = iota
	// OutputRaw prints payloads as-is (--raw, or stdout is not a terminal).
	OutputRaw
	// OutputCSV prints one comma-separated line per reply (--csv).
	OutputCSV
	// OutputJSON prints JSON with UTF-8 strings passed through (--json).
	OutputJSON
	// OutputQuotedJSON prints JSON with ASCII-safe escaped strings
	// (--quoted-json).
	OutputQuotedJSON
)

// Formatter turns replies into the text redis-cli would print for them.
type Formatter struct {
	// Mode is the output mode.
	Mode OutputMode
	// BulkDelimiter separates the elements of an aggregate reply in raw
	// mode (-d, default "\n").
	BulkDelimiter string
	// ReplyDelimiter follows every reply in raw mode (-D, default "\n").
	ReplyDelimiter string
}

// NewFormatter returns a formatter for mode with redis-cli's default
// delimiters.
func NewFormatter(mode OutputMode) *Formatter {
	return &Formatter{Mode: mode, BulkDelimiter: "\n", ReplyDelimiter: "\n"}
}

// Format renders one reply, including the trailing newline or reply
// delimiter, exactly as redis-cli writes it to stdout.
func (f *Formatter) Format(v resp.Value) string {
	switch f.Mode {
	case OutputRaw:
		return f.formatRaw(v) + f.ReplyDelimiter
	case OutputCSV:
		return formatCSV(v) + "\n"
	case OutputJSON:
		return formatJSON(v, false) + "\n"
	case OutputQuotedJSON:
		return formatJSON(v, true) + "\n"
	default:
		return formatTTY(v, "")
	}
}

// FormatForCommand is Format with redis-cli's per-command exceptions:
// replies of commands that return preformatted text (INFO, CLIENT LIST,
// LOLWUT and a few more) are printed raw in every mode and with nothing
// appended, so that they read exactly as the server wrote them.
func (f *Formatter) FormatForCommand(args []string, v resp.Value) string {
	if v.Type != '-' && printsRaw(args) {
		return f.formatRaw(v)
	}
	return f.Format(v)
}

// printsRaw reports whether args is one of the commands whose reply
// redis-cli always prints raw.
func printsRaw(args []string) bool {
	if len(args) == 0 {
		return false
	}
	name := strings.ToLower(args[0])
	sub := ""
	if len(args) > 1 {
		sub = strings.ToLower(args[1])
	}
	switch name {
	case "info", "lolwut":
		return true
	case "debug":
		return sub == "htstats" || sub == "htstats-key" || sub == "client-eviction"
	case "memory":
		return sub == "malloc-stats" || sub == "doctor"
	case "cluster":
		return len(args) == 2 && (sub == "nodes" || sub == "info")
	case "client":
		return sub == "list" || sub == "info"
	case "latency":
		return len(args) == 3 && (sub == "graph" || sub == "doctor")
	}
	return false
}

// Repr quotes b the way redis-cli shows strings: inside double quotes,
// with \\, \", \n, \r, \t, \a and \b escaped, printable ASCII kept and
// every other byte written as \xHH.
func Repr(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b) + 2)
	sb.WriteByte('"')
	appendReprBody(&sb, b)
	sb.WriteByte('"')
	return sb.String()
}

// appendReprBody writes the escaped bytes of Repr without the quotes.
func appendReprBody(sb *strings.Builder, b []byte) {
	const hex = "0123456789abcdef"
	for _, c := range b {
		switch c {
		case '\\':
			sb.WriteString(`\\`)
		case '"':
			sb.WriteString(`\"`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		case '\a':
			sb.WriteString(`\a`)
		case '\b':
			sb.WriteString(`\b`)
		default:
			if c >= 0x20 && c < 0x7f {
				sb.WriteByte(c)
			} else {
				sb.WriteString(`\x`)
				sb.WriteByte(hex[c>>4])
				sb.WriteByte(hex[c&0xf])
			}
		}
	}
}

// verbatimText strips the three-letter format and colon ("txt:") that
// prefix a RESP3 verbatim string.
func verbatimText(b []byte) []byte {
	if len(b) >= 4 && b[3] == ':' {
		return b[4:]
	}
	return b
}

// isAggregate reports whether t is an aggregate RESP type.
func isAggregate(t byte) bool {
	return t == '*' || t == '%' || t == '~' || t == '>'
}
