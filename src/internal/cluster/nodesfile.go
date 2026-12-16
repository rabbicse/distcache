// The nodes.conf file, in the line format of CLUSTER NODES.

package cluster

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// sortedNodesLocked returns the nodes ordered by ID.
func (c *Cluster) sortedNodesLocked() []*node {
	out := make([]*node, 0, len(c.nodes))
	for _, n := range c.nodes {
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b *node) int { return strings.Compare(a.id, b.id) })
	return out
}

// unixMilli returns t in milliseconds since the epoch, 0 for the zero time.
func unixMilli(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// appendNodeLine appends the description of n with client port port,
// without a newline:
//
//	<id> <ip>:<port>@<busport>[,,<tcp|tls>-port=<n>,shard-id=<id>] <flags> <primary-id|->
//	<ping-sent> <pong-recv> <config-epoch> <connected|disconnected> [slots...]
//
// The fields after the hostname are written to nodes.conf only (persist), as
// in Redis: there port is n.port and the other client port, when known (0
// for a node without one), follows as tcp-port (with the bus on TLS) or
// tls-port.
func (c *Cluster) appendNodeLine(b []byte, n *node, port int, persist bool) []byte {
	b = append(b, n.id...)
	b = append(b, ' ')
	b = append(b, n.ip...)
	b = append(b, ':')
	b = strconv.AppendInt(b, int64(port), 10)
	b = append(b, '@')
	b = strconv.AppendInt(b, int64(n.busPort), 10)
	if persist {
		b = append(b, ',', ',')
		if n.altKnown {
			if c.tlsBus() {
				b = append(b, "tcp-port="...)
			} else {
				b = append(b, "tls-port="...)
			}
			b = strconv.AppendInt(b, int64(n.altPort), 10)
			b = append(b, ',')
		}
		b = append(b, "shard-id="...)
		b = append(b, n.shardID...)
	}
	b = append(b, ' ')
	b = append(b, n.flags.String()...)
	b = append(b, ' ')
	epoch := n.configEpoch
	if n.isReplica() && n.primary != nil {
		b = append(b, n.primary.id...)
		epoch = n.primary.configEpoch
	} else {
		b = append(b, '-')
	}
	ping, pong := unixMilli(n.pingSent), unixMilli(n.pongReceived)
	b = append(b, ' ')
	b = strconv.AppendInt(b, ping, 10)
	b = append(b, ' ')
	b = strconv.AppendInt(b, pong, 10)
	b = append(b, ' ')
	b = strconv.AppendUint(b, epoch, 10)
	if n.link != nil || n == c.myself {
		b = append(b, " connected"...)
	} else {
		b = append(b, " disconnected"...)
	}
	for _, r := range n.slots.ranges() {
		b = append(b, ' ')
		b = strconv.AppendInt(b, int64(r.Start), 10)
		if r.End != r.Start {
			b = append(b, '-')
			b = strconv.AppendInt(b, int64(r.End), 10)
		}
	}
	if n == c.myself {
		for slot := range NumSlots {
			if t := c.migrating[slot]; t != nil {
				b = fmt.Appendf(b, " [%d->-%s]", slot, t.id)
			} else if s := c.importing[slot]; s != nil {
				b = fmt.Appendf(b, " [%d-<-%s]", slot, s.id)
			}
		}
	}
	return b
}

// encodeConfigLocked returns the contents of nodes.conf. Nodes still in
// handshake are left out.
func (c *Cluster) encodeConfigLocked() []byte {
	var b []byte
	for _, n := range c.sortedNodesLocked() {
		if n.flags.Has(FlagHandshake) {
			continue
		}
		b = c.appendNodeLine(b, n, n.port, true)
		b = append(b, '\n')
	}
	return fmt.Appendf(b, "vars currentEpoch %d lastVoteEpoch %d\n", c.currentEpoch, c.lastVoteEpoch)
}

// save writes nodes.conf atomically. It must be called without mu.
func (c *Cluster) save() error {
	if c.cfg.File == "" {
		return nil
	}
	c.saveMu.Lock()
	defer c.saveMu.Unlock()
	c.mu.Lock()
	data := c.encodeConfigLocked()
	c.mu.Unlock()
	return writeFileAtomic(c.cfg.File, data)
}

// writeFileAtomic replaces path with data, readable by the owner only: it
// writes a temporary file, syncs it, renames it over path and syncs the
// directory.
func writeFileAtomic(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*") // mode 0600
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()      // already failed
			_ = os.Remove(tmp) // best-effort cleanup
		}
	}()
	if err = f.Chmod(0o600); err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// load reads nodes.conf into an empty table. It reports false, without error,
// if the file does not exist or is empty.
func (c *Cluster) load(path string) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cluster: reading config: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return false, nil
	}
	if err := c.parseConfig(data); err != nil {
		return false, fmt.Errorf("cluster: corrupted cluster config file %s: %w", path, err)
	}
	return true, nil
}

// parseConfig fills the table from the contents of nodes.conf.
func (c *Cluster) parseConfig(data []byte) error {
	now := time.Now()
	// lookup returns the node with id, creating it if it is referred to
	// before its own line.
	defined := make(map[string]bool)
	lookup := func(id string) (*node, error) {
		if !validID(id) {
			return nil, fmt.Errorf("invalid node id %q", id)
		}
		n := c.nodes[id]
		if n == nil {
			n = &node{id: id, created: now}
			c.nodes[id] = n
		}
		return n, nil
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, 1<<20)
	line := 0
	for sc.Scan() {
		line++
		f := strings.Fields(sc.Text())
		if len(f) == 0 {
			continue
		}
		bad := func(what string) error { return fmt.Errorf("line %d: %s", line, what) }
		if f[0] == "vars" {
			for i := 1; i+1 < len(f); i += 2 {
				v, err := strconv.ParseUint(f[i+1], 10, 64)
				if err != nil {
					return bad("bad vars value")
				}
				switch f[i] {
				case "currentEpoch":
					c.currentEpoch = v
				case "lastVoteEpoch":
					c.lastVoteEpoch = v
				}
			}
			continue
		}
		if len(f) < 8 {
			return bad("too few fields")
		}
		n, err := lookup(f[0])
		if err != nil {
			return bad(err.Error())
		}
		if defined[n.id] {
			return bad("node listed twice")
		}
		defined[n.id] = true
		ports, err := parseAddress(n, f[1])
		if err != nil {
			return bad(err.Error())
		}
		alt := ports.tls
		if c.tlsBus() {
			alt = ports.tcp
		}
		n.altPort, n.altKnown = max(alt, 0), alt >= 0
		flags, ok := parseFlags(f[2])
		if !ok {
			return bad("unknown flag")
		}
		n.flags = flags
		if flags.Has(FlagMyself) {
			if c.myself != nil {
				return bad("two nodes flagged myself")
			}
			c.myself = n
		}
		if flags.Has(FlagFail) {
			n.failTime = now
		}
		if f[3] != "-" {
			if n.primary, err = lookup(f[3]); err != nil {
				return bad(err.Error())
			}
		}
		if n.configEpoch, err = strconv.ParseUint(f[6], 10, 64); err != nil {
			return bad("bad config epoch")
		}
		for _, s := range f[8:] {
			if err := c.parseSlotField(n, s, lookup); err != nil {
				return bad(err.Error())
			}
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if c.myself == nil {
		return errors.New("no node is flagged myself")
	}
	for id := range c.nodes {
		if !defined[id] {
			return fmt.Errorf("node %s is referred to but not listed", id)
		}
	}
	for _, n := range c.nodes {
		if n.shardID == "" {
			if n.primary != nil && n.primary.shardID != "" {
				n.shardID = n.primary.shardID
			} else {
				n.shardID = newID()
			}
		}
	}
	c.currentEpoch = max(c.currentEpoch, c.maxEpochLocked())
	return nil
}

// auxPorts are the tcp-port and tls-port fields of a nodes.conf address, -1
// when absent.
type auxPorts struct{ tcp, tls int }

// parseAddress parses "ip:port@busport[,hostname[,key=value...]]" into n and
// returns the tcp-port and tls-port fields; the caller knows which of them is
// n's other client port.
func parseAddress(n *node, s string) (auxPorts, error) {
	ports := auxPorts{tcp: -1, tls: -1}
	s, aux, _ := strings.Cut(s, ",")
	addr, bus, ok := strings.Cut(s, "@")
	i := strings.LastIndexByte(addr, ':')
	if !ok || i < 0 || !validHost(addr[:i]) {
		return ports, fmt.Errorf("bad address %q", s)
	}
	port, err1 := strconv.ParseUint(addr[i+1:], 10, 16)
	busPort, err2 := strconv.ParseUint(bus, 10, 16)
	if err1 != nil || err2 != nil {
		return ports, fmt.Errorf("bad port in %q", s)
	}
	n.ip, n.port, n.busPort = addr[:i], int(port), int(busPort)
	for _, field := range strings.Split(aux, ",") {
		k, v, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		switch k {
		case "shard-id":
			if !validID(v) {
				return ports, fmt.Errorf("bad shard id %q", v)
			}
			n.shardID = v
		case "tcp-port", "tls-port":
			p, err := strconv.ParseUint(v, 10, 16)
			if err != nil {
				return ports, fmt.Errorf("bad %s %q", k, v)
			}
			if k == "tcp-port" {
				ports.tcp = int(p)
			} else {
				ports.tls = int(p)
			}
		}
	}
	return ports, nil
}

// parseSlotField parses one slot field of a node line: "7", "0-5460",
// "[7->-<id>]" (migrating) or "[7-<-<id>]" (importing).
func (c *Cluster) parseSlotField(n *node, s string, lookup func(string) (*node, error)) error {
	if strings.HasPrefix(s, "[") {
		body := strings.TrimSuffix(s[1:], "]")
		marks := &c.migrating
		num, id, ok := strings.Cut(body, "->-")
		if !ok {
			marks = &c.importing
			num, id, ok = strings.Cut(body, "-<-")
		}
		slot, err := ParseSlot(num)
		if !ok || err != nil {
			return fmt.Errorf("bad slot field %q", s)
		}
		other, err := lookup(id)
		if err != nil {
			return err
		}
		marks[slot] = other
		return nil
	}
	first, last, isRange := strings.Cut(s, "-")
	start, err := ParseSlot(first)
	if err != nil {
		return fmt.Errorf("bad slot field %q", s)
	}
	end := start
	if isRange {
		if end, err = ParseSlot(last); err != nil || end < start {
			return fmt.Errorf("bad slot range %q", s)
		}
	}
	for slot := start; slot <= end; slot++ {
		if c.owner[slot] != nil {
			return fmt.Errorf("slot %d has two owners", slot)
		}
		c.assignLocked(n, slot)
	}
	return nil
}
