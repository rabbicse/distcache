// This file holds the cluster replies: CLUSTER INFO, CLUSTER NODES and
// CLUSTER SHARDS, the grouping of nodes into shards, and the slot coverage
// built from them, for the Server section's Cluster tab.

package srvview

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// NumSlots is the number of hash slots in a cluster.
const NumSlots = 16384

// ClusterInfo is the part of CLUSTER INFO the console shows.
type ClusterInfo struct {
	// State is cluster_state: "ok" or "fail".
	State string
	// SlotsAssigned, SlotsOK, SlotsPFail and SlotsFail count the slots that
	// have an owner, and of those the ones whose owner is healthy, suspected
	// failing and failed.
	SlotsAssigned, SlotsOK, SlotsPFail, SlotsFail int
	// KnownNodes is cluster_known_nodes, this node included; Size is
	// cluster_size, the number of primaries serving at least one slot.
	KnownNodes, Size int
	// CurrentEpoch and MyEpoch are cluster_current_epoch and cluster_my_epoch.
	CurrentEpoch, MyEpoch int64
}

// ParseClusterInfo decodes the text of CLUSTER INFO. A RESP3 verbatim format
// prefix is dropped, unknown lines are ignored and a missing or malformed
// number is 0.
func ParseClusterInfo(s string) ClusterInfo {
	var ci ClusterInfo
	for line := range strings.SplitSeq(string(VerbatimText([]byte(s))), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		n, _ := strconv.ParseInt(v, 10, 64)
		switch k {
		case "cluster_state":
			ci.State = v
		case "cluster_slots_assigned":
			ci.SlotsAssigned = int(n)
		case "cluster_slots_ok":
			ci.SlotsOK = int(n)
		case "cluster_slots_pfail":
			ci.SlotsPFail = int(n)
		case "cluster_slots_fail":
			ci.SlotsFail = int(n)
		case "cluster_known_nodes":
			ci.KnownNodes = int(n)
		case "cluster_size":
			ci.Size = int(n)
		case "cluster_current_epoch":
			ci.CurrentEpoch = n
		case "cluster_my_epoch":
			ci.MyEpoch = n
		}
	}
	return ci
}

// SlotRange is an inclusive range of hash slots.
type SlotRange struct {
	Start, End int
}

// Len returns the number of slots in r.
func (r SlotRange) Len() int { return r.End - r.Start + 1 }

// String returns r as CLUSTER NODES writes it: "5" or "0-5460".
func (r SlotRange) String() string {
	if r.Start == r.End {
		return strconv.Itoa(r.Start)
	}
	return strconv.Itoa(r.Start) + "-" + strconv.Itoa(r.End)
}

// RangesText joins rs with ", ", or returns "" for none.
func RangesText(rs []SlotRange) string {
	parts := make([]string, len(rs))
	for i, r := range rs {
		parts[i] = r.String()
	}
	return strings.Join(parts, ", ")
}

// SlotMove is a slot this node is migrating to, or importing from, another
// node, as the "[slot->-id]" and "[slot-<-id]" entries of CLUSTER NODES list.
type SlotMove struct {
	Slot int
	// Importing is true for "[slot-<-id]": the slot is coming to this node.
	Importing bool
	// Peer is the ID of the node the slot moves to or comes from.
	Peer string
}

// ClusterNode is one line of CLUSTER NODES.
type ClusterNode struct {
	// ID is the 40-character node ID.
	ID string
	// Addr is the client address, "ip:port"; BusPort the cluster bus port.
	Addr    string
	BusPort int
	// Hostname is the announced hostname, "" when none.
	Hostname string
	// Flags are the comma-separated flags: myself, master, slave, fail?,
	// fail, handshake, noaddr, nofailover or noflags.
	Flags []string
	// PrimaryID is the primary's ID for a replica, "" for a primary.
	PrimaryID string
	// PingSent and PongRecv are the Unix milliseconds of the pending ping and
	// the last pong, 0 for none.
	PingSent, PongRecv int64
	// ConfigEpoch is the node's (or its primary's) config epoch.
	ConfigEpoch int64
	// Connected is the link state: true for "connected".
	Connected bool
	// Slots are the slot ranges the node serves.
	Slots []SlotRange
	// Moves are the slots in migration, listed on this node's own line only.
	Moves []SlotMove
}

// Has reports whether n carries flag.
func (n ClusterNode) Has(flag string) bool { return slices.Contains(n.Flags, flag) }

// IsReplica reports whether n is a replica ("slave" flag).
func (n ClusterNode) IsReplica() bool { return n.Has("slave") || n.Has("replica") }

// Failed reports whether n is flagged fail or fail?.
func (n ClusterNode) Failed() bool { return n.Has("fail") || n.Has("fail?") }

// SlotCount returns how many slots n serves.
func (n ClusterNode) SlotCount() int {
	total := 0
	for _, r := range n.Slots {
		total += r.Len()
	}
	return total
}

// nodeFields is the number of fixed fields on a CLUSTER NODES line.
const nodeFields = 8

// ParseClusterNodes decodes the text of CLUSTER NODES, keeping the server's
// order. A RESP3 verbatim prefix is dropped; lines with fewer than eight
// fields and slot entries that are not numbers are skipped.
func ParseClusterNodes(s string) []ClusterNode {
	var out []ClusterNode
	for line := range strings.SplitSeq(string(VerbatimText([]byte(s))), "\n") {
		f := strings.Fields(line)
		if len(f) < nodeFields {
			continue
		}
		n := ClusterNode{ID: f[0], Flags: strings.Split(f[2], ","), Connected: f[7] == "connected"}
		addr, host, _ := strings.Cut(f[1], ",")
		n.Hostname = host
		addr, bus, _ := strings.Cut(addr, "@")
		n.Addr = addr
		n.BusPort, _ = strconv.Atoi(bus)
		if f[3] != "-" {
			n.PrimaryID = f[3]
		}
		n.PingSent, _ = strconv.ParseInt(f[4], 10, 64)
		n.PongRecv, _ = strconv.ParseInt(f[5], 10, 64)
		n.ConfigEpoch, _ = strconv.ParseInt(f[6], 10, 64)
		for _, tok := range f[nodeFields:] {
			if m, ok := parseMove(tok); ok {
				n.Moves = append(n.Moves, m)
				continue
			}
			if r, ok := parseRange(tok); ok {
				n.Slots = append(n.Slots, r)
			}
		}
		out = append(out, n)
	}
	return out
}

// parseRange parses "5" or "0-5460" into a range of valid slots.
func parseRange(tok string) (SlotRange, bool) {
	a, b, isRange := strings.Cut(tok, "-")
	start, err := strconv.Atoi(a)
	if err != nil {
		return SlotRange{}, false
	}
	end := start
	if isRange {
		if end, err = strconv.Atoi(b); err != nil {
			return SlotRange{}, false
		}
	}
	if start < 0 || end < start || end >= NumSlots {
		return SlotRange{}, false
	}
	return SlotRange{Start: start, End: end}, true
}

// parseMove parses "[slot->-id]" (migrating) or "[slot-<-id]" (importing).
func parseMove(tok string) (SlotMove, bool) {
	body, ok := strings.CutPrefix(tok, "[")
	if !ok {
		return SlotMove{}, false
	}
	body, ok = strings.CutSuffix(body, "]")
	if !ok {
		return SlotMove{}, false
	}
	var m SlotMove
	slot, peer, found := strings.Cut(body, "->-")
	if !found {
		if slot, peer, found = strings.Cut(body, "-<-"); !found {
			return SlotMove{}, false
		}
		m.Importing = true
	}
	n, err := strconv.Atoi(slot)
	if err != nil || n < 0 || n >= NumSlots {
		return SlotMove{}, false
	}
	m.Slot, m.Peer = n, peer
	return m, true
}

// ShardNode is a node as CLUSTER SHARDS lists it.
type ShardNode struct {
	ID string
	// Role is "master" or "replica".
	Role string
	// Offset is the replication offset.
	Offset int64
	// Health is "online", "fail" or "loading".
	Health string
}

// ClusterShard is one entry of CLUSTER SHARDS.
type ClusterShard struct {
	Slots []SlotRange
	Nodes []ShardNode
}

// ParseClusterShards decodes a CLUSTER SHARDS reply, as RESP2 arrays or
// RESP3 maps (both hold key, value, key, value...). Unknown keys are ignored.
func ParseClusterShards(v resp.Value) []ClusterShard {
	var out []ClusterShard
	for _, sh := range v.Elems {
		var cs ClusterShard
		for k, val := range pairs(sh) {
			switch k {
			case "slots":
				for i := 0; i+1 < len(val.Elems); i += 2 {
					r := SlotRange{Start: int(val.Elems[i].Int), End: int(val.Elems[i+1].Int)}
					if r.Start >= 0 && r.End >= r.Start && r.End < NumSlots {
						cs.Slots = append(cs.Slots, r)
					}
				}
			case "nodes":
				for _, nv := range val.Elems {
					var sn ShardNode
					for nk, f := range pairs(nv) {
						switch nk {
						case "id":
							sn.ID = string(f.Str)
						case "role":
							sn.Role = string(f.Str)
						case "replication-offset":
							sn.Offset = f.Int
						case "health":
							sn.Health = string(f.Str)
						}
					}
					cs.Nodes = append(cs.Nodes, sn)
				}
			}
		}
		out = append(out, cs)
	}
	return out
}

// pairs yields the key, value pairs of a map or flat key-value array.
func pairs(v resp.Value) func(yield func(string, resp.Value) bool) {
	return func(yield func(string, resp.Value) bool) {
		for i := 0; i+1 < len(v.Elems); i += 2 {
			if !yield(string(v.Elems[i].Str), v.Elems[i+1]) {
				return
			}
		}
	}
}

// ShardGroup is a primary and its replicas. Primary is nil for replicas
// whose primary is not in the node list.
type ShardGroup struct {
	Primary  *ClusterNode
	Replicas []ClusterNode
}

// Nodes returns the group's primary (when known) followed by its replicas.
func (g ShardGroup) Nodes() []ClusterNode {
	var out []ClusterNode
	if g.Primary != nil {
		out = append(out, *g.Primary)
	}
	return append(out, g.Replicas...)
}

// GroupShards groups nodes by primary. Every node that is not a replica heads
// a group; groups with slots come first, ordered by their first slot, then
// those without, by ID. Replicas follow their primary, by ID. Replicas of an
// unknown primary form groups of their own at the end, one per primary ID.
func GroupShards(nodes []ClusterNode) []ShardGroup {
	var groups []ShardGroup
	index := map[string]int{}
	for i := range nodes {
		if !nodes[i].IsReplica() {
			n := nodes[i]
			groups = append(groups, ShardGroup{Primary: &n})
		}
	}
	slices.SortStableFunc(groups, func(a, b ShardGroup) int {
		sa, sb := firstSlot(*a.Primary), firstSlot(*b.Primary)
		if sa != sb {
			return cmp.Compare(sa, sb)
		}
		return cmp.Compare(a.Primary.ID, b.Primary.ID)
	})
	for i, g := range groups {
		index[g.Primary.ID] = i
	}
	for _, n := range nodes {
		if !n.IsReplica() {
			continue
		}
		i, ok := index[n.PrimaryID]
		if !ok {
			i = len(groups)
			index[n.PrimaryID] = i
			groups = append(groups, ShardGroup{})
		}
		groups[i].Replicas = append(groups[i].Replicas, n)
	}
	for i := range groups {
		slices.SortStableFunc(groups[i].Replicas, func(a, b ClusterNode) int { return cmp.Compare(a.ID, b.ID) })
	}
	return groups
}

// firstSlot returns n's lowest slot, or NumSlots when it has none.
func firstSlot(n ClusterNode) int {
	low := NumSlots
	for _, r := range n.Slots {
		low = min(low, r.Start)
	}
	return low
}

// Segment is a contiguous run of slots with one owner.
type Segment struct {
	SlotRange
	// Owner is the index of the owning group in the GroupShards result, or
	// -1 for slots no node serves.
	Owner int
}

// Coverage returns the slots 0 to NumSlots-1 as contiguous segments, each
// owned by a group's primary or unassigned (-1). Adjacent ranges of the same
// owner are merged; a range that overlaps an earlier one is clipped.
func Coverage(groups []ShardGroup) []Segment {
	var owned []Segment
	for i, g := range groups {
		if g.Primary == nil {
			continue
		}
		for _, r := range g.Primary.Slots {
			owned = append(owned, Segment{SlotRange: r, Owner: i})
		}
	}
	slices.SortStableFunc(owned, func(a, b Segment) int { return cmp.Compare(a.Start, b.Start) })
	var out []Segment
	add := func(s Segment) {
		if k := len(out) - 1; k >= 0 && out[k].Owner == s.Owner && out[k].End+1 == s.Start {
			out[k].End = s.End
			return
		}
		out = append(out, s)
	}
	next := 0
	for _, s := range owned {
		if s.End < next {
			continue
		}
		s.Start = max(s.Start, next)
		if s.Start > next {
			add(Segment{SlotRange: SlotRange{Start: next, End: s.Start - 1}, Owner: -1})
		}
		add(s)
		next = s.End + 1
	}
	if next < NumSlots {
		add(Segment{SlotRange: SlotRange{Start: next, End: NumSlots - 1}, Owner: -1})
	}
	return out
}

// SlotOwner returns the index of the group whose primary serves slot, or -1.
func SlotOwner(groups []ShardGroup, slot int) int {
	for i, g := range groups {
		if g.Primary == nil {
			continue
		}
		for _, r := range g.Primary.Slots {
			if slot >= r.Start && slot <= r.End {
				return i
			}
		}
	}
	return -1
}
