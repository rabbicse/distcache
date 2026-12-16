// Building and sending bus messages.

package cluster

import (
	"math/rand/v2"
	"time"
)

// newMessageLocked returns a message of type t with this node's header.
func (c *Cluster) newMessageLocked(t messageType) *message {
	me := c.myself
	m := &message{typ: t}
	h := &m.header
	h.sender = me.id
	h.shardID = me.shardID
	h.flags = me.flags & (FlagPrimary | FlagReplica | FlagNoFailover)
	h.stateOK = c.stateOK
	h.currentEpoch = c.currentEpoch
	h.configEpoch = me.configEpoch
	h.replOffset = c.myOffset
	h.port, h.busPort, h.ip = me.port, me.busPort, c.announceIP
	h.altPort = me.altPort
	h.mflags = mflagExt
	if me.isReplica() {
		if p := me.primary; p != nil {
			h.primary = p.id
			h.configEpoch = p.configEpoch
			h.slots = p.slots
		}
	} else {
		h.slots = me.slots
	}
	if c.manual.replica != nil && c.manual.paused {
		h.mflags |= mflagPaused
	}
	return m
}

// sendLocked encodes m and queues it on l.
func (c *Cluster) sendLocked(l *link, m *message) {
	if l == nil {
		return
	}
	frame, ok := c.encodeLocked(m)
	if ok {
		l.send(frame)
	}
}

// encodeLocked returns the frame of m and counts it as sent.
func (c *Cluster) encodeLocked(m *message) ([]byte, bool) {
	payload, err := m.encode()
	if err != nil {
		c.log.Warn("cannot send cluster message", "type", typeNames[m.typ], "err", err)
		return nil, false
	}
	c.statsSent[m.typ]++
	return appendFrame(make([]byte, 0, frameHeader+len(payload)), m.typ, payload), true
}

// broadcastLocked sends m to every node that has a link.
func (c *Cluster) broadcastLocked(m *message) {
	frame, ok := c.encodeLocked(m)
	if !ok {
		return
	}
	for _, n := range c.nodes {
		if n == c.myself || n.link == nil || n.flags.Has(FlagHandshake) {
			continue
		}
		n.link.send(frame)
		c.statsSent[m.typ]++
	}
	c.statsSent[m.typ]-- // encodeLocked counted one
}

// broadcastPongLocked tells everyone the current configuration.
func (c *Cluster) broadcastPongLocked() {
	c.broadcastLocked(c.newMessageLocked(msgPong))
}

// pingLocked sends a PING (or MEET) with gossip to n on its outgoing link.
func (c *Cluster) pingLocked(n *node, t messageType, now time.Time) {
	if n.link == nil {
		return
	}
	m := c.newMessageLocked(t)
	m.gossip = c.gossipLocked(n)
	m.ext = n.link.peerExt
	c.sendLocked(n.link, m)
	if t == msgPing && n.pingSent.IsZero() {
		n.pingSent = now
	}
}

// pongLocked answers a heartbeat on l.
func (c *Cluster) pongLocked(l *link) {
	m := c.newMessageLocked(msgPong)
	m.gossip = c.gossipLocked(nil)
	m.ext = l.peerExt
	c.sendLocked(l, m)
}

// gossipLocked picks what a heartbeat says about other nodes: a few random
// ones, and every node suspected to have failed, so suspicion spreads quickly.
func (c *Cluster) gossipLocked(to *node) []gossip {
	var pool []*node
	var out []gossip
	add := func(n *node) {
		out = append(out, gossip{
			id: n.id, flags: n.flags & (FlagPrimary | FlagReplica | FlagPFail | FlagFail | FlagNoFailover),
			port: n.port, busPort: n.busPort, ip: n.ip,
		})
	}
	for _, n := range c.nodes {
		if n == c.myself || n == to || n.flags.Has(FlagHandshake|FlagNoAddr) || n.ip == "" {
			continue
		}
		if n.flags.Has(FlagPFail) {
			add(n)
		} else {
			pool = append(pool, n)
		}
	}
	want := max(3, len(c.nodes)/10)
	rand.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	for _, n := range pool[:min(want, len(pool))] {
		add(n)
	}
	return out
}

// sendUpdateLocked tells l's peer that n owns its slots under n's config epoch.
func (c *Cluster) sendUpdateLocked(l *link, n *node) {
	m := c.newMessageLocked(msgUpdate)
	m.nodeID = n.id
	m.updateEpoch = n.configEpoch
	m.updateSlots = n.slots
	c.sendLocked(l, m)
}

// Publish sends a message published on this node to the other nodes of the
// cluster, or, if sharded, to the nodes of this node's shard. It never
// blocks. It does not deliver to local subscribers.
func (c *Cluster) Publish(channel, message []byte, sharded bool) {
	c.lock()
	defer c.unlock()
	t := msgPublish
	if sharded {
		t = msgPublishShard
	}
	m := c.newMessageLocked(t)
	m.channel, m.body = channel, message
	if !sharded {
		c.broadcastLocked(m)
		return
	}
	frame, ok := c.encodeLocked(m)
	if !ok {
		return
	}
	me := c.myself
	primary := me
	if me.isReplica() {
		primary = me.primary
	}
	for _, n := range c.nodes {
		if n == me || n.link == nil || n.flags.Has(FlagHandshake) {
			continue
		}
		if n == primary || (primary != nil && n.primary == primary) {
			n.link.send(frame)
		}
	}
}
