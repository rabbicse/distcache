// The immutable routing table read on every command.

package cluster

import (
	"net"
	"strconv"
)

// Owner says who serves a slot.
type Owner uint8

// The possible owners of a slot.
const (
	// OwnerNone means no node serves the slot.
	OwnerNone Owner = iota
	// OwnerSelf means this node serves the slot as its primary.
	OwnerSelf
	// OwnerOther means another node serves the slot.
	OwnerOther
)

// Endpoint is the client address of a node.
type Endpoint struct {
	// Addr is "ip:port" as MOVED and ASK replies print it (an IPv6 address is
	// not bracketed, as in Redis), for a client connected over TLS.
	Addr string
	// IP is the node's address; it can be empty if not yet learned.
	IP string
	// Port is the node's client port: its TLS port when the bus is TLS.
	Port int
	// PlainAddr and PlainPort are Addr and Port for a client connected on
	// the plain port. They differ only when the bus is TLS and the node
	// announced a plain port too.
	PlainAddr string
	PlainPort int
}

// HostPort returns the endpoint in the form net.Dial accepts.
func (e Endpoint) HostPort() string { return net.JoinHostPort(e.IP, strconv.Itoa(e.Port)) }

// AddrFor returns the "ip:port" to give a client connected over TLS
// (tlsClient) or on the plain port.
func (e Endpoint) AddrFor(tlsClient bool) string {
	if tlsClient {
		return e.Addr
	}
	return e.PlainAddr
}

// Route is what routing needs to know about one slot.
type Route struct {
	// Owner says who serves the slot.
	Owner Owner
	// Node is the owner's address, set when Owner is OwnerOther.
	Node Endpoint
	// ReplicaOfOwner is true when this node is a replica of the owner, so it
	// may serve read-only commands of a READONLY client.
	ReplicaOfOwner bool
	// Migrating is true when this node is moving the slot away; commands on
	// absent keys are redirected with ASK to Target.
	Migrating bool
	// Target is where the slot is moving, set when Migrating.
	Target Endpoint
	// Importing is true when this node is receiving the slot; it serves a
	// client that sent ASKING.
	Importing bool
}

// Snapshot is an immutable view of the slot table. The zero index of
// endpoints means "nobody" and index one means this node.
type Snapshot struct {
	ok      bool
	replica bool
	// primary is the endpoint index of this replica's primary, or 0.
	primary   uint16
	endpoints []Endpoint
	owner     [NumSlots]uint16
	migrating [NumSlots]uint16
	importing slotBitmap
}

const (
	endpointNone = 0
	endpointSelf = 1
)

// OK reports whether the cluster state is ok. When it is not, key commands
// are refused with CLUSTERDOWN.
func (s *Snapshot) OK() bool { return s.ok }

// IsReplica reports whether this node is a replica.
func (s *Snapshot) IsReplica() bool { return s.replica }

// Route returns the routing facts of slot, which must be below NumSlots. It
// does not allocate.
func (s *Snapshot) Route(slot uint16) Route {
	var r Route
	switch i := s.owner[slot]; i {
	case endpointNone:
	case endpointSelf:
		r.Owner = OwnerSelf
	default:
		r.Owner = OwnerOther
		r.Node = s.endpoints[i]
		r.ReplicaOfOwner = i == s.primary
	}
	if i := s.migrating[slot]; i != endpointNone {
		r.Migrating = true
		r.Target = s.endpoints[i]
	}
	r.Importing = s.importing.has(int(slot))
	return r
}

// Snapshot returns the current routing table. It takes no lock and does not
// allocate. The result never changes; call again for newer information.
func (c *Cluster) Snapshot() *Snapshot { return c.snap.Load() }

// publishLocked builds a snapshot of the current table and makes it visible.
func (c *Cluster) publishLocked() {
	s := &Snapshot{
		ok:        c.stateOK && c.promoting == 0,
		replica:   c.myself.isReplica(),
		endpoints: make([]Endpoint, 2, len(c.nodes)+2),
	}
	s.endpoints[endpointSelf] = c.endpointOf(c.myself)
	index := map[*node]uint16{c.myself: endpointSelf}
	of := func(n *node) uint16 {
		if n == nil {
			return endpointNone
		}
		i, ok := index[n]
		if !ok {
			i = uint16(len(s.endpoints))
			s.endpoints = append(s.endpoints, c.endpointOf(n))
			index[n] = i
		}
		return i
	}
	if s.replica {
		s.primary = of(c.myself.primary)
	}
	for slot := range NumSlots {
		s.owner[slot] = of(c.owner[slot])
		s.migrating[slot] = of(c.migrating[slot])
		if c.importing[slot] != nil {
			s.importing.set(slot)
		}
	}
	c.snap.Store(s)
}

// endpointOf returns the client addresses of n.
func (c *Cluster) endpointOf(n *node) Endpoint {
	e := Endpoint{Addr: n.ip + ":" + strconv.Itoa(n.port), IP: n.ip, Port: n.port}
	e.PlainAddr, e.PlainPort = e.Addr, e.Port
	if p := c.clientPort(n, false); p != n.port {
		e.PlainAddr, e.PlainPort = n.ip+":"+strconv.Itoa(p), p
	}
	return e
}
