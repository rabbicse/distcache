// Package srvview turns replies from the server-inspection commands (SLOWLOG
// GET and, in later files, CLIENT LIST, INFO and CONFIG GET) into plain Go
// values for the web console's Server pages. It holds no HTML and runs no
// commands: callers pass in a decoded RESP reply.
//
// This file holds the slow log.
package srvview

import "github.com/rabbicse/distcache/src/internal/resp"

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
