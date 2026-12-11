// Package srvview turns replies from the server-inspection commands (SLOWLOG
// GET and, in later files, CLIENT LIST, INFO, CONFIG GET and CLUSTER INFO,
// NODES and SHARDS) into plain Go values for the web console's Server pages.
// It holds no HTML and runs no commands: callers pass in a decoded RESP reply.
//
// This file holds the slow log and the client list.
package srvview

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// slowFields is the number of elements in a SLOWLOG GET entry.
const slowFields = 6

// SlowEntry is one slow-log entry.
type SlowEntry struct {
	// ID is the entry's sequence number.
	ID int64
	// Unix is when the command ran, in seconds since the epoch.
	Unix int64
	// Micros is how long the command took, in microseconds.
	Micros int64
	// Args is the command and its arguments, as raw (possibly non-UTF-8) text.
	Args []string
	// Addr is the client's address; Name is its CLIENT SETNAME, often empty.
	Addr, Name string
}

// ParseSlowlog decodes a SLOWLOG GET reply, keeping the server's order
// (newest first). Entries that do not have the six expected fields are
// skipped, as is every entry when v is not an array.
func ParseSlowlog(v resp.Value) []SlowEntry {
	var out []SlowEntry
	for _, e := range v.Elems {
		if len(e.Elems) != slowFields || e.Elems[3].Type != '*' {
			continue
		}
		f := e.Elems
		args := make([]string, len(f[3].Elems))
		for i, a := range f[3].Elems {
			args[i] = string(a.Str)
		}
		out = append(out, SlowEntry{
			ID: f[0].Int, Unix: f[1].Int, Micros: f[2].Int,
			Args: args, Addr: string(f[4].Str), Name: string(f[5].Str),
		})
	}
	return out
}

// Client is one line of CLIENT LIST.
type Client struct {
	// ID is the client's id; Addr its peer address; Name its CLIENT SETNAME.
	ID         int64
	Addr, Name string
	// DB is the selected database.
	DB int
	// Age and Idle are the connection's age and idle time in seconds.
	Age, Idle int64
	// Cmd is the last command and Flags the client's flag letters.
	Cmd, Flags string
	// Mem is the client's total memory in bytes (tot-mem).
	Mem int64
}

// VerbatimText returns the text of a RESP3 verbatim string without its
// three-letter format and colon ("txt:"), or b unchanged when it has none.
func VerbatimText(b []byte) []byte {
	if len(b) >= 4 && b[3] == ':' {
		return b[4:]
	}
	return b
}

// ParseClientList decodes the text of CLIENT LIST: one client per line, each
// a run of space-separated key=value fields. Unknown fields are ignored and a
// missing or malformed number is 0. A RESP3 verbatim format prefix ("txt:")
// is dropped, so the first line keeps its id.
func ParseClientList(s string) []Client {
	if len(s) >= 4 && s[3] == ':' {
		s = s[4:]
	}
	var out []Client
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var c Client
		for f := range strings.FieldsSeq(line) {
			k, v, ok := strings.Cut(f, "=")
			if !ok {
				continue
			}
			n, _ := strconv.ParseInt(v, 10, 64)
			switch k {
			case "id":
				c.ID = n
			case "addr":
				c.Addr = v
			case "name":
				c.Name = v
			case "db":
				c.DB = int(n)
			case "age":
				c.Age = n
			case "idle":
				c.Idle = n
			case "cmd":
				c.Cmd = v
			case "flags":
				c.Flags = v
			case "tot-mem":
				c.Mem = n
			}
		}
		out = append(out, c)
	}
	return out
}

// FilterClients returns the clients whose id, addr, name, cmd or flags
// contain q, ignoring case. An empty q keeps every client.
func FilterClients(cs []Client, q string) []Client {
	if q == "" {
		return cs
	}
	q = strings.ToLower(q)
	var out []Client
	for _, c := range cs {
		for _, f := range []string{strconv.FormatInt(c.ID, 10), c.Addr, c.Name, c.Cmd, c.Flags} {
			if strings.Contains(strings.ToLower(f), q) {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

// SortClients sorts cs in place, stably, by the column named by: id, addr,
// name, db, age, idle, cmd, flags or mem. Any other name sorts by id.
func SortClients(cs []Client, by string, desc bool) {
	var cmpFn func(a, b Client) int
	switch by {
	case "addr":
		cmpFn = func(a, b Client) int { return cmp.Compare(a.Addr, b.Addr) }
	case "name":
		cmpFn = func(a, b Client) int { return cmp.Compare(a.Name, b.Name) }
	case "db":
		cmpFn = func(a, b Client) int { return cmp.Compare(a.DB, b.DB) }
	case "age":
		cmpFn = func(a, b Client) int { return cmp.Compare(a.Age, b.Age) }
	case "idle":
		cmpFn = func(a, b Client) int { return cmp.Compare(a.Idle, b.Idle) }
	case "cmd":
		cmpFn = func(a, b Client) int { return cmp.Compare(a.Cmd, b.Cmd) }
	case "flags":
		cmpFn = func(a, b Client) int { return cmp.Compare(a.Flags, b.Flags) }
	case "mem":
		cmpFn = func(a, b Client) int { return cmp.Compare(a.Mem, b.Mem) }
	default:
		cmpFn = func(a, b Client) int { return cmp.Compare(a.ID, b.ID) }
	}
	if desc {
		slices.SortStableFunc(cs, func(a, b Client) int { return cmpFn(b, a) })
		return
	}
	slices.SortStableFunc(cs, cmpFn)
}
