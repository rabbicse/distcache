// The Config and Replication tabs' parsers: CONFIG GET pairs grouped by name
// prefix with the reason a setting is read-only, and the text of INFO
// replication.

package srvview

import (
	"slices"
	"strconv"
	"strings"
)

// Reasons a config row is read-only.
const (
	whyImmutable = "set at startup only"
	whyProtected = "protected: CONFIG SET from the console is refused unless enable-protected-configs is yes"
)

// ConfigRow is one setting.
type ConfigRow struct {
	// Name and Value are the setting as CONFIG GET returns it.
	Name, Value string
	// ReadOnly is true when CONFIG SET would be refused; Why says why.
	ReadOnly bool
	Why      string
}

// ConfigGroup is the settings that share a name prefix.
type ConfigGroup struct {
	// Prefix is the text of the names before their first "-", or the whole name.
	Prefix string
	// Rows are the group's settings, sorted by name.
	Rows []ConfigRow
}

// GroupConfig groups CONFIG GET name/value pairs by name prefix. q keeps the
// settings whose name or value contains it, ignoring case. Groups and rows are
// sorted by name. mutable and protected tell which settings CONFIG SET may
// change; a protected one is read-only even when mutable.
func GroupConfig(pairs [][2]string, q string, mutable, protected func(string) bool) []ConfigGroup {
	q = strings.ToLower(q)
	byPrefix := map[string]*ConfigGroup{}
	for _, p := range pairs {
		name, value := p[0], p[1]
		if q != "" && !strings.Contains(strings.ToLower(name), q) && !strings.Contains(strings.ToLower(value), q) {
			continue
		}
		row := ConfigRow{Name: name, Value: value}
		switch {
		case protected(name):
			row.ReadOnly, row.Why = true, whyProtected
		case !mutable(name):
			row.ReadOnly, row.Why = true, whyImmutable
		}
		prefix, _, _ := strings.Cut(name, "-")
		g := byPrefix[prefix]
		if g == nil {
			g = &ConfigGroup{Prefix: prefix}
			byPrefix[prefix] = g
		}
		g.Rows = append(g.Rows, row)
	}
	out := make([]ConfigGroup, 0, len(byPrefix))
	for _, g := range byPrefix {
		slices.SortFunc(g.Rows, func(a, b ConfigRow) int { return strings.Compare(a.Name, b.Name) })
		out = append(out, *g)
	}
	slices.SortFunc(out, func(a, b ConfigGroup) int { return strings.Compare(a.Prefix, b.Prefix) })
	return out
}

// Replica is one "slaveN:" line of INFO replication.
type Replica struct {
	// Name is the line's key, such as "slave0".
	Name, IP string
	Port     int
	// State is the replica's sync state, such as "online".
	State string
	// Offset is the replication offset the replica acknowledged; Lag is the
	// seconds since its last acknowledgement.
	Offset, Lag int64
}

// Backlog is the replication backlog's numbers.
type Backlog struct {
	// Active is true while a backlog exists.
	Active bool
	// Size is its capacity in bytes, FirstByte the offset of its first byte
	// and HistLen how many bytes it holds.
	Size, FirstByte, HistLen int64
}

// Replication is the parsed INFO replication section.
type Replication struct {
	// Role is "master" or "slave".
	Role string
	// MasterHost, MasterPort and LinkStatus describe a replica's master link.
	MasterHost, MasterPort, LinkStatus string
	// Offset is master_repl_offset.
	Offset int64
	// Replicas are a master's connected replicas, in the server's order.
	Replicas []Replica
	// Backlog is the replication backlog.
	Backlog Backlog
}

// ParseReplication decodes the text of INFO replication. Unknown lines are
// ignored and a missing or malformed number is 0.
func ParseReplication(info string) Replication {
	var r Replication
	for line := range strings.SplitSeq(info, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		n, _ := strconv.ParseInt(v, 10, 64)
		switch k {
		case "role":
			r.Role = v
		case "master_host":
			r.MasterHost = v
		case "master_port":
			r.MasterPort = v
		case "master_link_status":
			r.LinkStatus = v
		case "master_repl_offset":
			r.Offset = n
		case "repl_backlog_active":
			r.Backlog.Active = n == 1
		case "repl_backlog_size":
			r.Backlog.Size = n
		case "repl_backlog_first_byte_offset":
			r.Backlog.FirstByte = n
		case "repl_backlog_histlen":
			r.Backlog.HistLen = n
		default:
			if rest, isRep := strings.CutPrefix(k, "slave"); isRep {
				if _, err := strconv.Atoi(rest); err == nil {
					r.Replicas = append(r.Replicas, parseReplica(k, v))
				}
			}
		}
	}
	return r
}

// parseReplica decodes the value of a "slaveN:" line: ip=..,port=..,state=..,
// offset=..,lag=...
func parseReplica(name, v string) Replica {
	rep := Replica{Name: name}
	for f := range strings.SplitSeq(v, ",") {
		k, val, _ := strings.Cut(f, "=")
		n, _ := strconv.ParseInt(val, 10, 64)
		switch k {
		case "ip":
			rep.IP = val
		case "port":
			rep.Port = int(n)
		case "state":
			rep.State = val
		case "offset":
			rep.Offset = n
		case "lag":
			rep.Lag = n
		}
	}
	return rep
}
