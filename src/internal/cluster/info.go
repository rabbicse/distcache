// Read access for CLUSTER INFO, NODES, SLOTS, SHARDS, LINKS, REPLICAS and MYID.

package cluster

import (
	"fmt"
	"slices"
	"strings"
)

// MyID returns this node's ID.
func (c *Cluster) MyID() string {
	c.lock()
	defer c.unlock()
	return c.myself.id
}

// MyShardID returns this node's shard ID.
func (c *Cluster) MyShardID() string {
	c.lock()
	defer c.unlock()
	return c.myself.shardID
}

// CurrentEpoch returns the cluster's current epoch as this node knows it.
func (c *Cluster) CurrentEpoch() uint64 {
	c.lock()
	defer c.unlock()
	return c.currentEpoch
}

// ConfigEpoch returns this node's config epoch (its primary's, for a replica).
func (c *Cluster) ConfigEpoch() uint64 {
	c.lock()
	defer c.unlock()
	return c.myEpochLocked()
}

// myEpochLocked is the epoch CLUSTER INFO calls cluster_my_epoch.
func (c *Cluster) myEpochLocked() uint64 {
	if p := c.myself.primary; c.myself.isReplica() && p != nil {
		return p.configEpoch
	}
	return c.myself.configEpoch
}

// KnownNodes returns the number of nodes in the table, this one included.
func (c *Cluster) KnownNodes() int {
	c.lock()
	defer c.unlock()
	return len(c.nodes)
}

// InfoText returns the body of CLUSTER INFO, lines ending in "\r\n".
func (c *Cluster) InfoText() string {
	c.lock()
	defer c.unlock()
	assigned, ok, pfail, fail := 0, 0, 0, 0
	for slot := range NumSlots {
		n := c.owner[slot]
		if n == nil {
			continue
		}
		assigned++
		switch {
		case n.failed():
			fail++
		case n.flags.Has(FlagPFail):
			pfail++
		default:
			ok++
		}
	}
	state := "fail"
	if c.stateOK && c.promoting == 0 {
		state = "ok"
	}
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\r\n", a...) }
	line("cluster_state:%s", state)
	line("cluster_slots_assigned:%d", assigned)
	line("cluster_slots_ok:%d", ok)
	line("cluster_slots_pfail:%d", pfail)
	line("cluster_slots_fail:%d", fail)
	line("cluster_known_nodes:%d", len(c.nodes))
	line("cluster_size:%d", c.sizeLocked())
	line("cluster_current_epoch:%d", c.currentEpoch)
	line("cluster_my_epoch:%d", c.myEpochLocked())
	var sent, received uint64
	for t := messageType(0); t < numMessageTypes; t++ {
		if c.statsSent[t] != 0 {
			line("cluster_stats_messages_%s_sent:%d", typeNames[t], c.statsSent[t])
			sent += c.statsSent[t]
		}
	}
	line("cluster_stats_messages_sent:%d", sent)
	for t := messageType(0); t < numMessageTypes; t++ {
		if c.statsReceived[t] != 0 {
			line("cluster_stats_messages_%s_received:%d", typeNames[t], c.statsReceived[t])
			received += c.statsReceived[t]
		}
	}
	line("cluster_stats_messages_received:%d", received)
	line("total_cluster_links_buffer_limit_exceeded:%d", c.linksOverflow.Load())
	// Redis 8.4's asmCatInfoString: atomic slot migration, which DistCache
	// does not have, so always zero. Kept so INFO parsers see Redis's fields.
	b.WriteString("cluster_slot_migration_active_tasks:0\r\n" +
		"cluster_slot_migration_active_trim_running:0\r\n" +
		"cluster_slot_migration_active_trim_current_job_keys:0\r\n" +
		"cluster_slot_migration_active_trim_current_job_trimmed:0\r\n" +
		"cluster_slot_migration_stats_active_trim_started:0\r\n" +
		"cluster_slot_migration_stats_active_trim_completed:0\r\n" +
		"cluster_slot_migration_stats_active_trim_cancelled:0\r\n")
	return b.String()
}

// NodesText returns the body of CLUSTER NODES: one line per node, each ending
// in "\n", in the format described at appendNodeLine (without shard-id).
// Nodes in handshake are included. tlsClient says the client asking is
// connected over TLS, which picks the ports shown (see clientPort).
func (c *Cluster) NodesText(tlsClient bool) string {
	c.lock()
	defer c.unlock()
	return string(c.nodesTextLocked(nil, tlsClient))
}

// nodesTextLocked renders the nodes accepted by keep (all if nil) for a
// client connected over TLS (tlsClient) or not.
func (c *Cluster) nodesTextLocked(keep func(*node) bool, tlsClient bool) []byte {
	var b []byte
	for _, n := range c.sortedNodesLocked() {
		if keep != nil && !keep(n) {
			continue
		}
		b = c.appendNodeLine(b, n, c.clientPort(n, tlsClient), false)
		b = append(b, '\n')
	}
	return b
}

// Replicas returns the CLUSTER NODES lines of the replicas of primary id
// (CLUSTER REPLICAS and SLAVES), for a client connected over TLS (tlsClient)
// or not.
func (c *Cluster) Replicas(id string, tlsClient bool) ([]string, error) {
	c.lock()
	defer c.unlock()
	n := c.nodes[id]
	if n == nil {
		return nil, unknownNode(id)
	}
	if n.isReplica() {
		return nil, ErrNotPrimary
	}
	var out []string
	for _, r := range c.sortedNodesLocked() {
		if r.isReplica() && r.primary == n {
			out = append(out, string(c.appendNodeLine(nil, r, c.clientPort(r, tlsClient), false)))
		}
	}
	return out, nil
}

// SlotNode is a node as CLUSTER SLOTS lists it.
type SlotNode struct {
	ID   string
	IP   string
	Port int
}

// SlotRangeInfo is one entry of CLUSTER SLOTS: a range of slots, its primary
// and its replicas that have not failed.
type SlotRangeInfo struct {
	Start, End int
	Primary    SlotNode
	Replicas   []SlotNode
}

// Slots returns the data of CLUSTER SLOTS in ascending slot order, with the
// ports for a client connected over TLS (tlsClient) or not.
func (c *Cluster) Slots(tlsClient bool) []SlotRangeInfo {
	c.lock()
	defer c.unlock()
	var out []SlotRangeInfo
	for _, p := range c.sortedNodesLocked() {
		if !p.isPrimary() || p.numSlots == 0 {
			continue
		}
		var reps []SlotNode
		for _, r := range c.sortedNodesLocked() {
			if r.isReplica() && r.primary == p && !r.failed() {
				reps = append(reps, c.slotNodeOf(r, tlsClient))
			}
		}
		for _, rg := range p.slots.ranges() {
			out = append(out, SlotRangeInfo{Start: rg.Start, End: rg.End, Primary: c.slotNodeOf(p, tlsClient), Replicas: reps})
		}
	}
	slices.SortFunc(out, func(a, b SlotRangeInfo) int { return a.Start - b.Start })
	return out
}

// slotNodeOf describes n for CLUSTER SLOTS.
func (c *Cluster) slotNodeOf(n *node, tlsClient bool) SlotNode {
	return SlotNode{ID: n.id, IP: n.ip, Port: c.clientPort(n, tlsClient)}
}

// ShardNode is a node as CLUSTER SHARDS lists it.
type ShardNode struct {
	ID string
	IP string
	// Endpoint is the address clients should use; the same as IP.
	Endpoint string
	// Port is the plain client port and TLSPort the TLS one, 0 for one the
	// node has not announced; as in Redis, CLUSTER SHARDS lists both
	// whatever the client's connection.
	Port, TLSPort int
	// Role is "master" or "replica".
	Role       string
	ReplOffset int64
	// Health is "fail" for a node flagged FAIL, "loading" for a replica
	// that has not reported an offset yet, and otherwise "online".
	Health string
}

// ShardInfo is one entry of CLUSTER SHARDS.
type ShardInfo struct {
	Slots []SlotRange
	Nodes []ShardNode
}

// Shards returns the data of CLUSTER SHARDS: the nodes grouped by shard ID,
// each with the slots of its primary.
func (c *Cluster) Shards() []ShardInfo {
	c.lock()
	defer c.unlock()
	byShard := map[string]*ShardInfo{}
	var order []string
	for _, n := range c.sortedNodesLocked() {
		if n.flags.Has(FlagHandshake) {
			continue
		}
		s := byShard[n.shardID]
		if s == nil {
			s = &ShardInfo{}
			byShard[n.shardID] = s
			order = append(order, n.shardID)
		}
		if n.isPrimary() {
			s.Slots = append(s.Slots, n.slots.ranges()...)
		}
		sn := ShardNode{ID: n.id, IP: n.ip, Endpoint: n.ip, Role: "master", ReplOffset: n.replOffset, Health: "online"}
		sn.Port, sn.TLSPort = c.plainAndTLSPorts(n)
		if n == c.myself {
			sn.ReplOffset = c.myOffset
		}
		if n.isReplica() {
			sn.Role = "replica"
		}
		switch {
		case n.failed():
			sn.Health = "fail"
		case n.isReplica() && sn.ReplOffset == 0:
			sn.Health = "loading"
		}
		s.Nodes = append(s.Nodes, sn)
	}
	out := make([]ShardInfo, 0, len(order))
	for _, id := range order {
		out = append(out, *byShard[id])
	}
	return out
}

// LinkInfo is one entry of CLUSTER LINKS.
type LinkInfo struct {
	// Direction is "to" for a link this node dialed and "from" for one it
	// accepted.
	Direction string
	// Node is the ID of the peer.
	Node string
	// CreateTime is when the link was made, in milliseconds since the epoch.
	CreateTime int64
	// Events is "r" for an incoming link and "rw" for an outgoing one.
	Events string
	// SendBufferAllocated and SendBufferUsed are the bytes queued to send.
	SendBufferAllocated, SendBufferUsed int
}

// Links returns the data of CLUSTER LINKS.
func (c *Cluster) Links() []LinkInfo {
	c.lock()
	defer c.unlock()
	var out []LinkInfo
	for l := range c.links {
		li := LinkInfo{CreateTime: l.created.UnixMilli(), SendBufferUsed: l.queuedBytes()}
		li.SendBufferAllocated = li.SendBufferUsed
		if l.inbound {
			li.Direction, li.Node, li.Events = "from", l.peerID, "r"
		} else if l.node != nil {
			li.Direction, li.Node, li.Events = "to", l.node.id, "rw"
		}
		if li.Node == "" {
			continue
		}
		out = append(out, li)
	}
	slices.SortFunc(out, func(a, b LinkInfo) int {
		if d := strings.Compare(a.Node, b.Node); d != 0 {
			return d
		}
		return strings.Compare(a.Direction, b.Direction)
	})
	return out
}

// IsMyself reports whether id is this node's ID.
func (c *Cluster) IsMyself(id string) bool {
	c.lock()
	defer c.unlock()
	return c.myself.id == id
}

// NodeExists reports whether id is in the table.
func (c *Cluster) NodeExists(id string) bool {
	c.lock()
	defer c.unlock()
	return c.nodes[id] != nil
}

// SlotOwnerID returns the ID of the node serving slot, or "".
func (c *Cluster) SlotOwnerID(slot int) string {
	if slot < 0 || slot >= NumSlots {
		return ""
	}
	c.lock()
	defer c.unlock()
	if n := c.owner[slot]; n != nil {
		return n.id
	}
	return ""
}
