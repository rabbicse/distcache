// Interactive help, argument hints and Tab completion, all built from the
// server's COMMAND DOCS reply the way redis-cli 7+ does: "help SET" prints
// the syntax, summary, version and group; typing "set " shows the argument
// syntax in grey; Tab completes command names and help topics.

package cli

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// Help-text colours used by redis-cli.
const (
	colorBold   = "\x1b[1m"
	colorGrey   = "\x1b[90m"
	colorYellow = "\x1b[33m"
	colorReset  = "\x1b[0m"
)

// commandArg is one argument from COMMAND DOCS.
type commandArg struct {
	name     string
	kind     string // "key", "string", "oneof", "block", "pure-token", ...
	token    string
	optional bool
	multiple bool
	// multipleToken repeats the token with every value (SORT ... GET p GET p).
	multipleToken bool
	children      []commandArg
}

// helpEntry documents one command or subcommand ("CONFIG GET").
type helpEntry struct {
	name    string // upper case, words separated by a space
	words   []string
	summary string
	since   string
	group   string
	args    []commandArg
}

// HelpIndex is the parsed COMMAND DOCS reply.
type HelpIndex struct {
	entries []*helpEntry
	byName  map[string]*helpEntry
	groups  []string
}

// ParseCommandDocs builds the index from a COMMAND DOCS reply, which is a
// map (RESP3) or a flat name/docs array (RESP2).
func ParseCommandDocs(v resp.Value) *HelpIndex {
	h := &HelpIndex{byName: map[string]*helpEntry{}}
	h.addDocs(v, nil)
	sort.Slice(h.entries, func(i, j int) bool { return h.entries[i].name < h.entries[j].name })
	seen := map[string]bool{}
	for _, e := range h.entries {
		if e.group != "" && !seen[e.group] {
			seen[e.group] = true
			h.groups = append(h.groups, e.group)
		}
	}
	sort.Strings(h.groups)
	return h
}

// Len returns the number of documented commands.
func (h *HelpIndex) Len() int { return len(h.entries) }

// addDocs adds every name/docs pair of v; parent is set for subcommands.
func (h *HelpIndex) addDocs(v resp.Value, parent []string) {
	for i := 0; i+1 < len(v.Elems); i += 2 {
		name := string(v.Elems[i].Str)
		// Subcommands are reported as "config|get".
		if _, sub, ok := strings.Cut(name, "|"); ok {
			name = sub
		}
		words := append(append([]string(nil), parent...), strings.ToUpper(name))
		e := &helpEntry{name: strings.Join(words, " "), words: words}
		fields := v.Elems[i+1]
		var subcommands *resp.Value
		for j := 0; j+1 < len(fields.Elems); j += 2 {
			val := fields.Elems[j+1]
			switch string(fields.Elems[j].Str) {
			case "summary":
				e.summary = string(val.Str)
			case "since":
				e.since = string(val.Str)
			case "group":
				e.group = string(val.Str)
			case "arguments":
				e.args = parseArgs(val)
			case "subcommands":
				subcommands = &fields.Elems[j+1]
			}
		}
		h.entries = append(h.entries, e)
		h.byName[e.name] = e
		if subcommands != nil {
			h.addDocs(*subcommands, words)
		}
	}
}

// parseArgs converts an "arguments" array of COMMAND DOCS.
func parseArgs(v resp.Value) []commandArg {
	var out []commandArg
	for _, a := range v.Elems {
		var arg commandArg
		display := ""
		for j := 0; j+1 < len(a.Elems); j += 2 {
			val := a.Elems[j+1]
			switch string(a.Elems[j].Str) {
			case "name":
				arg.name = string(val.Str)
			case "display_text":
				display = string(val.Str)
			case "type":
				arg.kind = string(val.Str)
			case "token":
				arg.token = string(val.Str)
			case "flags":
				for _, f := range val.Elems {
					switch string(f.Str) {
					case "optional":
						arg.optional = true
					case "multiple":
						arg.multiple = true
					case "multiple_token":
						arg.multipleToken = true
					}
				}
			case "arguments":
				arg.children = parseArgs(val)
			}
		}
		if display != "" {
			arg.name = display
		}
		out = append(out, arg)
	}
	return out
}

// syntax renders the argument as redis.io writes it: optional parts in
// brackets, alternatives joined by "|", repetition as "x [x ...]".
func (a commandArg) syntax() string {
	return a.wrapOptional(a.repeated(a.body()))
}

// body renders the argument once, without optional brackets or repetition.
func (a commandArg) body() string {
	var s string
	switch a.kind {
	case "pure-token":
		return a.token
	case "oneof", "block":
		sep := " "
		if a.kind == "oneof" {
			sep = "|"
		}
		parts := make([]string, len(a.children))
		for i, c := range a.children {
			parts[i] = c.syntax()
		}
		s = strings.Join(parts, sep)
	default:
		s = a.name
	}
	if a.token != "" {
		s = a.token + " " + s
	}
	return s
}

// repeated appends the "[x ...]" tail of a multiple argument.
func (a commandArg) repeated(s string) string {
	if !a.multiple {
		return s
	}
	return s + " " + a.tail()
}

// tail is how a multiple argument reads once its first value is typed.
func (a commandArg) tail() string {
	if a.multipleToken || a.token == "" {
		return "[" + a.body() + " ...]"
	}
	// The token appears once: STREAMS key [key ...].
	inner := a
	inner.token = ""
	return "[" + inner.body() + " ...]"
}

// wrapOptional brackets optional arguments.
func (a commandArg) wrapOptional(s string) string {
	if a.optional {
		return "[" + s + "]"
	}
	return s
}

// syntax renders all arguments of the entry.
func (e *helpEntry) syntax() string {
	parts := make([]string, len(e.args))
	for i, a := range e.args {
		parts[i] = a.syntax()
	}
	return strings.Join(parts, " ")
}

// writeEntry prints one command's help block.
func writeEntry(w io.Writer, e *helpEntry, withGroup bool) {
	_, _ = fmt.Fprintf(w, "\r\n  %s%s%s", colorBold, e.name, colorReset)
	if args := e.syntax(); args != "" {
		_, _ = fmt.Fprintf(w, " %s%s%s", colorGrey, args, colorReset)
	}
	_, _ = fmt.Fprintf(w, "\r\n  %ssummary:%s %s\r\n", colorYellow, colorReset, e.summary)
	_, _ = fmt.Fprintf(w, "  %ssince:%s %s\r\n", colorYellow, colorReset, e.since)
	if withGroup {
		_, _ = fmt.Fprintf(w, "  %sgroup:%s %s\r\n", colorYellow, colorReset, e.group)
	}
}

// WriteHelp answers the interactive help command. args are the words after
// "help": none prints the overview, "@group" lists a group, anything else
// documents the commands whose name starts with those words.
func (h *HelpIndex) WriteHelp(w io.Writer, args []string) {
	if len(args) == 0 {
		_, _ = fmt.Fprintf(w, "distcache-cli %s\n", Version)
		_, _ = fmt.Fprint(w, "To get help about DistCache commands type:\n"+
			"      \"help @<group>\" to get a list of commands in <group>\n"+
			"      \"help <command>\" for help on <command>\n"+
			"      \"help <tab>\" to get a list of possible help topics\n"+
			"      \"quit\" to exit\n"+
			"\n"+
			"To set distcache-cli preferences:\n"+
			"      \":set hints\" enable online hints\n"+
			"      \":set nohints\" disable online hints\n")
		return
	}
	if group, ok := strings.CutPrefix(args[0], "@"); ok {
		for _, e := range h.entries {
			if strings.EqualFold(e.group, group) {
				writeEntry(w, e, false)
			}
		}
		_, _ = fmt.Fprint(w, "\r\n")
		return
	}
	for _, e := range h.entries {
		if len(e.words) < len(args) {
			continue
		}
		match := true
		for i, a := range args {
			if !strings.EqualFold(e.words[i], a) {
				match = false
				break
			}
		}
		if match {
			writeEntry(w, e, true)
		}
	}
	_, _ = fmt.Fprint(w, "\r\n")
}

// Hint returns the grey argument hint for the line being typed, as
// redis-cli shows it: nothing until a space follows the command name, then
// the arguments not typed yet. A partly typed argument still counts as not
// typed, and the hint then starts with a space.
func (h *HelpIndex) Hint(line string) string {
	tokens, ok := resp.SplitArgs(line)
	if !ok || len(tokens) == 0 {
		return ""
	}
	trailingSpace := strings.HasSuffix(line, " ")
	if len(tokens) == 1 && !trailingSpace {
		return ""
	}
	entry := h.byName[strings.ToUpper(tokens[0])]
	consumed := 1
	if len(tokens) >= 2 && (trailingSpace || len(tokens) > 2) {
		if sub := h.byName[strings.ToUpper(tokens[0]+" "+tokens[1])]; sub != nil {
			entry, consumed = sub, 2
		}
	}
	if entry == nil || len(entry.args) == 0 {
		return ""
	}
	typed := len(tokens) - consumed
	prefix := ""
	if !trailingSpace {
		typed--
		prefix = " "
	}
	var parts []string
	for i, a := range entry.args {
		switch {
		case typed <= 0:
			parts = append(parts, a.syntax())
		case a.multiple && i == len(entry.args)-1:
			// The last repeating argument absorbs every further value.
			parts = append(parts, a.wrapOptional(a.tail()))
			typed = 0
		case a.multiple && typed == 1:
			parts = append(parts, a.wrapOptional(a.tail()))
			typed--
		default:
			typed--
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return prefix + strings.Join(parts, " ")
}

// Complete returns Tab completions for line: help topics after "help ",
// otherwise command names, in upper case like redis-cli.
func (h *HelpIndex) Complete(line string) []string {
	var out []string
	lower := strings.ToLower(line)
	if strings.HasPrefix(lower, "help ") {
		prefix, rest := line[:5], strings.ToUpper(line[5:])
		for _, g := range h.groups {
			if strings.HasPrefix(strings.ToUpper("@"+g), rest) {
				out = append(out, prefix+"@"+g)
			}
		}
		for _, e := range h.entries {
			if strings.HasPrefix(e.name, rest) {
				out = append(out, prefix+e.name)
			}
		}
		return out
	}
	upper := strings.ToUpper(line)
	for _, e := range h.entries {
		if strings.HasPrefix(e.name, upper) {
			out = append(out, e.name)
		}
	}
	return out
}
