// Nodes, their flags and slot sets.

package cluster

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"
)

// idLen is the length of node and shard IDs: 40 hexadecimal digits.
const idLen = 40

// Flags describes the role and health of a node.
type Flags uint16

// The node flags, named as CLUSTER NODES prints them.
const (
	// FlagMyself marks the local node ("myself").
	FlagMyself Flags = 1 << iota
	// FlagPrimary marks a primary ("master").
	FlagPrimary
	// FlagReplica marks a replica ("slave").
	FlagReplica
	// FlagPFail marks a node this one cannot reach ("fail?").
	FlagPFail
	// FlagFail marks a node the majority of primaries cannot reach ("fail").
	FlagFail
	// FlagHandshake marks a node that has been met but has not answered yet
	// ("handshake"); its ID is provisional.
	FlagHandshake
	// FlagNoAddr marks a node whose address is unknown ("noaddr").
	FlagNoAddr
	// FlagNoFailover marks a replica that never promotes itself
	// ("nofailover").
	FlagNoFailover
	// flagMeet marks a handshake node that must be sent MEET, not PING. It is
	// never printed or sent.
	flagMeet
)

// flagNames lists the printable flags in the order Redis prints them.
var flagNames = []struct {
	flag Flags
	name string
}{
	{FlagMyself, "myself"},
	{FlagPrimary, "master"},
	{FlagReplica, "slave"},
	{FlagPFail, "fail?"},
	{FlagFail, "fail"},
	{FlagHandshake, "handshake"},
	{FlagNoAddr, "noaddr"},
	{FlagNoFailover, "nofailover"},
}

// Has reports whether any of the flags in q is set.
func (f Flags) Has(q Flags) bool { return f&q != 0 }

// String returns the flags as CLUSTER NODES prints them, such as
// "myself,master", or "noflags".
func (f Flags) String() string {
	var b strings.Builder
	for _, n := range flagNames {
		if f.Has(n.flag) {
			if b.Len() > 0 {
				b.WriteByte(',')
			}
			b.WriteString(n.name)
		}
	}
	if b.Len() == 0 {
		return "noflags"
	}
	return b.String()
}

// parseFlags is the inverse of Flags.String.
func parseFlags(s string) (Flags, bool) {
	var f Flags
	if s == "noflags" {
		return 0, true
	}
	for _, part := range strings.Split(s, ",") {
		found := false
		for _, n := range flagNames {
			if part == n.name {
				f |= n.flag
				found = true
				break
			}
		}
		if !found {
			return 0, false
		}
	}
	return f, true
}

// slotBitmap is a set of slots, one bit each.
type slotBitmap [NumSlots / 8]byte

// has reports whether slot is in the set.
func (b *slotBitmap) has(slot int) bool { return b[slot>>3]&(1<<(slot&7)) != 0 }

// set adds slot to the set.
func (b *slotBitmap) set(slot int) { b[slot>>3] |= 1 << (slot & 7) }

// clear removes slot from the set.
func (b *slotBitmap) clear(slot int) { b[slot>>3] &^= 1 << (slot & 7) }

// SlotRange is an inclusive range of slots.
type SlotRange struct {
	Start, End int
}

// ranges returns the set as ascending maximal ranges.
func (b *slotBitmap) ranges() []SlotRange {
	var out []SlotRange
	for s := 0; s < NumSlots; s++ {
		if !b.has(s) {
			continue
		}
		start := s
		for s+1 < NumSlots && b.has(s+1) {
			s++
		}
		out = append(out, SlotRange{start, s})
	}
	return out
}

// node is what this node knows about one cluster member. All fields are
// guarded by Cluster.mu.
type node struct {
	id      string
	shardID string
	flags   Flags
	ip      string
	port    int
	busPort int
	// altPort is the node's client port of the other kind than port: its
	// plain port when the bus is TLS (tls-cluster yes, where port is the
	// TLS port), else its TLS port. 0 means it has none or has not said
	// (a node that predates the heartbeat extension).
	altPort int
	// altKnown says altPort is what the node announced (0 then meaning it
	// has no port of that kind), rather than unknown: the node sent the
	// heartbeat extension, nodes.conf recorded it, or it is myself.
	altKnown bool

	configEpoch uint64
	// primary is the node this replica follows, nil for a primary or if the
	// primary is unknown.
	primary  *node
	slots    slotBitmap
	numSlots int

	replOffset int64

	created time.Time
	// pingSent is when the oldest unanswered ping was sent (or the first
	// failed attempt to connect), zero if none is outstanding.
	pingSent     time.Time
	pongReceived time.Time
	dataReceived time.Time
	failTime     time.Time
	// votedTime is when this node last voted for a replica of this primary.
	votedTime time.Time

	// reports holds, by reporter ID, when each primary last said it cannot
	// reach this node.
	reports map[string]time.Time

	// link is the outgoing connection to the node, nil while there is none.
	link    *link
	dialing bool
}

// isPrimary reports whether n is a primary.
func (n *node) isPrimary() bool { return n.flags.Has(FlagPrimary) }

// isReplica reports whether n is a replica.
func (n *node) isReplica() bool { return n.flags.Has(FlagReplica) }

// failed reports whether n is flagged FAIL.
func (n *node) failed() bool { return n.flags.Has(FlagFail) }

// newID returns a random 40 digit hexadecimal ID.
func newID() string {
	var b [idLen / 2]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails
	return hex.EncodeToString(b[:])
}

// validID reports whether s is 40 lowercase hexadecimal digits.
func validID(s string) bool {
	if len(s) != idLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// validHost reports whether s can be stored as a node address: an IP address
// or host name that cannot break the nodes.conf line format or a redirect
// reply.
func validHost(s string) bool {
	if len(s) > 255 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == ':', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}
