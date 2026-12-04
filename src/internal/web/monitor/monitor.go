// Package monitor holds the pure parts of the console's Monitor page: parsing
// the lines the server's MONITOR command emits, masking their values, the
// command and key filter, and the per-second rate limiter. It does no I/O, so
// the web package can drive it from a stream and tests can drive it directly.
package monitor

import (
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rabbicse/distcache/src/internal/ds"
)

// Masked is what Mask puts in place of every argument that is not the command
// or a key.
const Masked = "…"

// Line is one parsed MONITOR line.
type Line struct {
	// Time is the Unix timestamp as the server wrote it ("seconds.micros").
	Time string
	// DB is the database the command ran in.
	DB int
	// Addr is the client address, or "lua" for a command run by a script.
	Addr string
	// Args is the command and its arguments.
	Args []string
}

// errMalformed is the cause wrapped by every ParseLine failure.
var errMalformed = errors.New("monitor: malformed line")

// ParseLine parses one MONITOR line, the exact inverse of the server's
// quoting: arguments are double-quoted and use the escapes \\ \" \n \r \t \a
// \b and \xHH.
func ParseLine(s string) (Line, error) {
	var l Line
	sp := strings.IndexByte(s, ' ')
	if sp <= 0 || sp+1 >= len(s) || s[sp+1] != '[' {
		return Line{}, errMalformed
	}
	l.Time = s[:sp]
	rest := s[sp+2:]
	sp = strings.IndexByte(rest, ' ')
	if sp <= 0 {
		return Line{}, errMalformed
	}
	db, err := strconv.Atoi(rest[:sp])
	if err != nil {
		return Line{}, errMalformed
	}
	l.DB = db
	rest = rest[sp+1:]
	// The address ends at the first ']' that closes the header: one followed
	// by a space or the end of the line. An IPv6 address holds ']' before ':'.
	end := -1
	for i := 0; i < len(rest); i++ {
		if rest[i] == ']' && (i+1 == len(rest) || rest[i+1] == ' ') {
			end = i
			break
		}
	}
	if end < 0 {
		return Line{}, errMalformed
	}
	l.Addr = rest[:end]
	rest = rest[end+1:]
	for rest != "" {
		if len(rest) < 2 || rest[0] != ' ' || rest[1] != '"' {
			return Line{}, errMalformed
		}
		arg, n, ok := unquote(rest[2:])
		if !ok {
			return Line{}, errMalformed
		}
		l.Args = append(l.Args, arg)
		rest = rest[2+n:]
	}
	return l, nil
}

// unquote decodes a quoted argument body from the start of s (after the
// opening quote). It returns the argument, the bytes consumed including the
// closing quote, and false when the quote is unterminated or an escape is
// invalid.
func unquote(s string) (string, int, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '"':
			return b.String(), i + 1, true
		case '\\':
			i++
			if i >= len(s) {
				return "", 0, false
			}
			switch e := s[i]; e {
			case '\\', '"':
				b.WriteByte(e)
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case 'a':
				b.WriteByte('\a')
			case 'b':
				b.WriteByte('\b')
			case 'x':
				if i+2 >= len(s) {
					return "", 0, false
				}
				v, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
				if err != nil {
					return "", 0, false
				}
				b.WriteByte(byte(v))
				i += 2
			default:
				return "", 0, false
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", 0, false
}

// Mask returns args with everything but the command (args[0]) and the key
// arguments at keyPos replaced by Masked. args is not modified.
func Mask(args []string, keyPos []int) []string {
	out := make([]string, len(args))
	for i := range args {
		out[i] = Masked
	}
	if len(args) > 0 {
		out[0] = args[0]
	}
	for _, p := range keyPos {
		if p > 0 && p < len(args) {
			out[p] = args[p]
		}
	}
	return out
}

// Filter selects which commands a Monitor run shows. Empty fields match
// everything.
type Filter struct {
	// Cmd is a command name, compared case-insensitively and exactly.
	Cmd string
	// KeyPattern is a glob; it matches when any key argument matches.
	KeyPattern string
}

// Match reports whether a command with arguments args, whose keys are at
// keyPos, passes the filter.
func (f Filter) Match(args []string, keyPos []int) bool {
	if f.Cmd != "" && (len(args) == 0 || !strings.EqualFold(args[0], f.Cmd)) {
		return false
	}
	if f.KeyPattern == "" {
		return true
	}
	for _, p := range keyPos {
		if p > 0 && p < len(args) && ds.Match(f.KeyPattern, args[p], false) {
			return true
		}
	}
	return false
}

// Limiter admits at most a fixed number of events per one-second window and
// counts the ones it refuses. It is safe for concurrent use.
type Limiter struct {
	perSecond int

	mu      sync.Mutex // guards the fields below
	start   time.Time  // the current window's first event
	n       int        // events admitted in the current window
	skipped int64
}

// NewLimiter returns a Limiter admitting perSecond events per window.
func NewLimiter(perSecond int) *Limiter { return &Limiter{perSecond: perSecond} }

// Allow reports whether an event at time now is admitted. A window opens at
// the first event after the previous one ended and lasts one second.
func (l *Limiter) Allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.start.IsZero() || now.Sub(l.start) >= time.Second {
		l.start, l.n = now, 0
	}
	if l.n >= l.perSecond {
		l.skipped++
		return false
	}
	l.n++
	return true
}

// Skipped returns how many events Allow has refused so far, over all windows.
func (l *Limiter) Skipped() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.skipped
}
