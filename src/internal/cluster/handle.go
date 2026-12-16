// Processing of received bus messages.

package cluster

import (
	"net"
	"time"
)

// failReportValidity is how many node timeouts a failure report stays valid.
const failReportValidity = 2

// failUndoTime is how many node timeouts a primary with slots stays FAIL
// after it is reachable again, so the cluster does not flap.
const failUndoTime = 2

// handle processes one message received on l.
func (c *Cluster) handle(l *link, m *message) {
	var off int64
	readOffset := m.typ != msgPublish && m.typ != msgPublishShard
	if readOffset {
		off = c.host.ReplicationOffset()
	}
	remoteIP, localIP := ipOf(l.conn.RemoteAddr()), ipOf(l.conn.LocalAddr())
	c.lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	now := time.Now()
	if readOffset {
		c.myOffset = off
	}
	var deliver func()
	c.handleLocked(l, m, remoteIP, localIP, now, &deliver)
	c.unlock()
	if deliver != nil {
		deliver()
	}
}

// ipOf returns the host part of a TCP address.
func ipOf(a net.Addr) string {
	if t, ok := a.(*net.TCPAddr); ok {
		return t.IP.String()
	}
	return ""
}

// handleLocked processes m. deliver is set to a function the caller runs
// without locks.
func (c *Cluster) handleLocked(l *link, m *message, remoteIP, localIP string, now time.Time, deliver *func()) {
	c.statsReceived[m.typ]++
	l.peerExt = m.mflags&mflagExt != 0
	me := c.myself
	if m.sender == me.id {
		return // a node cannot talk to itself, or somebody replays us
	}
	sender := c.nodes[m.sender]
	if sender != nil && sender.flags.Has(FlagHandshake) {
		sender = nil
	}
	if sender != nil {
		c.noteHeaderLocked(l, sender, m, now)
	}

	switch m.typ {
	case msgPing, msgPong, msgMeet:
		c.handleHeartbeatLocked(l, m, sender, remoteIP, localIP, now)
	case msgFail:
		if sender == nil {
			return
		}
		if n := c.nodes[m.nodeID]; n != nil && n != me && !n.failed() && !n.flags.Has(FlagHandshake) {
			n.flags = n.flags&^FlagPFail | FlagFail
			n.failTime = now
			c.changedLocked()
			c.updateStateLocked(now)
		}
	case msgPublish, msgPublishShard:
		if sender == nil {
			return
		}
		ch, body, sharded := m.channel, m.body, m.typ == msgPublishShard
		*deliver = func() { c.host.DeliverPublish(ch, body, sharded) }
	case msgAuthRequest:
		if sender != nil {
			c.voteLocked(sender, m, now)
		}
	case msgAuthAck:
		if sender != nil && sender.isPrimary() && sender.numSlots > 0 &&
			c.election.sent && m.currentEpoch >= c.election.epoch {
			c.election.votes[sender.id] = struct{}{}
			c.failoverTickLocked(now)
		}
	case msgMFStart:
		if sender != nil && sender.primary == me {
			c.startManualAsPrimaryLocked(sender, now)
		}
	case msgUpdate:
		if sender == nil {
			return
		}
		n := c.nodes[m.nodeID]
		if n == nil || n == me || n.configEpoch >= m.updateEpoch {
			return
		}
		if n.isReplica() {
			c.setPrimaryRoleLocked(n)
		}
		n.configEpoch = m.updateEpoch
		c.changedLocked()
		c.updateSlotsConfigLocked(n, m.updateEpoch, &m.updateSlots, now)
	}
}

// noteHeaderLocked records what every message header says about its known
// sender: liveness, epochs, replication offset and, on a replica in a manual
// failover, the paused primary's final offset.
func (c *Cluster) noteHeaderLocked(l *link, sender *node, m *message, now time.Time) {
	me := c.myself
	sender.dataReceived = now
	l.peerID = sender.id
	if m.currentEpoch > c.currentEpoch {
		c.currentEpoch = m.currentEpoch
		c.changedLocked()
	}
	if m.flags.Has(FlagPrimary) && m.configEpoch > sender.configEpoch {
		sender.configEpoch = m.configEpoch
		c.changedLocked()
	}
	sender.replOffset = m.replOffset
	if me.isReplica() && me.primary == sender && !c.manual.end.IsZero() &&
		m.mflags&mflagPaused != 0 && !c.manual.hasOffset {
		c.manual.hasOffset, c.manual.offset = true, m.replOffset
		c.checkManualReadyLocked()
	}
}

// handleHeartbeatLocked processes a PING, PONG or MEET.
func (c *Cluster) handleHeartbeatLocked(l *link, m *message, sender *node, remoteIP, localIP string, now time.Time) {
	me := c.myself
	senderIP := m.ip
	if senderIP == "" {
		senderIP = remoteIP
	}

	if (m.typ == msgMeet || me.ip == "") && c.announceIP == "" && localIP != "" && me.ip != localIP {
		me.ip = localIP
		c.changedLocked()
	}

	if m.typ == msgPing || m.typ == msgMeet {
		if sender == nil && m.typ == msgMeet && senderIP != "" {
			c.startHandshakeLocked(senderIP, m.port, m.busPort, false, now)
			c.processGossipLocked(nil, m, now)
		}
		c.pongLocked(l)
	}

	// An outgoing link: the answer completes a handshake, or tells us the
	// node at that address is not the one we expect.
	if !l.inbound && l.node != nil {
		n := l.node
		if c.nodes[n.id] != n {
			return // removed while the answer was on its way
		}
		switch {
		case n.flags.Has(FlagHandshake):
			if sender != nil {
				c.updateAddressLocked(sender, senderIP, m.port, m.busPort)
				c.removeNodeLocked(n)
				return
			}
			c.renameNodeLocked(n, m.sender)
			n.flags &^= FlagHandshake | flagMeet
			n.flags |= m.flags & (FlagPrimary | FlagReplica)
			n.shardID = m.shardID
			sender = n
			// This header was skipped above while n was in handshake; its
			// epochs must count before the slots below are assigned.
			c.noteHeaderLocked(l, sender, m, now)
			c.log.Info("handshake completed", "node", n.id)
		case n.id != m.sender:
			n.flags |= FlagNoAddr
			n.ip, n.port, n.busPort = "", 0, 0
			l.close()
			c.changedLocked()
			return
		}
	}
	if sender == nil {
		return
	}

	if m.typ == msgPing {
		c.updateAddressLocked(sender, senderIP, m.port, m.busPort) // the timer redials
	}
	c.noteAltPortLocked(sender, m)
	if m.typ == msgPong && !l.inbound && l.node == sender {
		sender.pongReceived = now
		sender.pingSent = time.Time{}
		switch {
		case sender.flags.Has(FlagPFail):
			sender.flags &^= FlagPFail
			c.changedLocked()
			c.updateStateLocked(now)
		case sender.failed():
			c.clearFailIfNeededLocked(sender, now)
		}
	}

	// Role.
	switch {
	case m.flags.Has(FlagPrimary):
		c.setPrimaryRoleLocked(sender)
	case m.flags.Has(FlagReplica):
		c.setReplicaRoleLocked(sender, c.nodes[m.primary])
	}
	if m.shardID != sender.shardID && validID(m.shardID) {
		sender.shardID = m.shardID
		c.changedLocked()
	}
	if m.flags.Has(FlagNoFailover) != sender.flags.Has(FlagNoFailover) {
		sender.flags ^= FlagNoFailover
	}

	// Slots.
	claimant := sender
	if sender.isReplica() {
		claimant = sender.primary
	}
	if sender.isPrimary() && sender.slots != m.slots {
		c.updateSlotsConfigLocked(sender, m.configEpoch, &m.slots, now)
	}
	if claimant == nil || claimant.slots != m.slots {
		// The sender's view is stale if it claims a slot we know a higher
		// config epoch owner for.
		for slot := range NumSlots {
			if !m.slots.has(slot) {
				continue
			}
			o := c.owner[slot]
			if o == nil || o == sender || o == claimant {
				continue
			}
			if o.configEpoch > m.configEpoch {
				c.sendUpdateLocked(sender.link, o)
				break
			}
		}
	}

	// Two primaries with the same config epoch: the one with the smaller ID
	// takes a new epoch.
	if sender.isPrimary() && me.isPrimary() && sender.configEpoch == me.configEpoch && m.sender > me.id {
		c.currentEpoch++
		me.configEpoch = c.currentEpoch
		c.changedLocked()
		c.log.Info("config epoch collision, took a new epoch", "epoch", me.configEpoch)
	}

	c.processGossipLocked(sender, m, now)
	c.updateStateLocked(now)
}

// updateAddressLocked updates the address of n if it changed, dropping the
// link so the timer reconnects. It reports whether it changed.
func (c *Cluster) updateAddressLocked(n *node, ip string, port, busPort int) bool {
	if ip == "" || n == c.myself || (n.ip == ip && n.port == port && n.busPort == busPort) {
		return false
	}
	c.log.Info("node address changed", "node", n.id, "ip", ip, "port", port)
	n.ip, n.port, n.busPort = ip, port, busPort
	n.flags &^= FlagNoAddr
	if n.link != nil {
		n.link.close()
		n.link = nil
	}
	if c.myself.primary == n && c.myself.isReplica() {
		c.followLocked(n)
	}
	c.changedLocked()
	return true
}

// noteAltPortLocked records the client port of the other kind a heartbeat
// from n announces. A heartbeat without the extension block leaves it as it
// is, unless the sender does not read the block (a node that predates it,
// perhaps after a downgrade), whose other port is then unknown.
func (c *Cluster) noteAltPortLocked(n *node, m *message) {
	alt, known := n.altPort, n.altKnown
	switch {
	case m.ext:
		alt, known = m.altPort, true
	case m.mflags&mflagExt == 0:
		alt, known = 0, false
	}
	if (alt != n.altPort || known != n.altKnown) && n != c.myself {
		n.altPort, n.altKnown = alt, known
		c.changedLocked()
	}
}

// startHandshakeLocked records a node met at ip:port, to be identified by its
// first answer. It does nothing if a handshake with that address is already
// in progress.
func (c *Cluster) startHandshakeLocked(ip string, port, busPort int, meet bool, now time.Time) {
	for _, n := range c.nodes {
		if n.flags.Has(FlagHandshake) && n.ip == ip && n.port == port && n.busPort == busPort {
			return
		}
	}
	n := &node{id: newID(), flags: FlagHandshake, ip: ip, port: port, busPort: busPort, created: now}
	if meet {
		n.flags |= flagMeet
	}
	n.shardID = newID()
	c.nodes[n.id] = n
}

// processGossipLocked applies what a heartbeat says about other nodes.
// sender is nil for a MEET from an unknown node, whose gossip is only used to
// learn of nodes.
func (c *Cluster) processGossipLocked(sender *node, m *message, now time.Time) {
	for _, g := range m.gossip {
		n := c.nodes[g.id]
		if n != nil {
			if n == c.myself {
				continue
			}
			if sender != nil && sender.isPrimary() {
				if g.flags.Has(FlagPFail | FlagFail) {
					if n.reports == nil {
						n.reports = make(map[string]time.Time)
					}
					n.reports[sender.id] = now
					c.markFailIfNeededLocked(n, now)
				} else {
					delete(n.reports, sender.id)
				}
			}
			// A node we think has failed is reachable for the sender at
			// another address: it moved.
			if n.flags.Has(FlagPFail|FlagFail) && !g.flags.Has(FlagPFail|FlagFail) && g.ip != "" &&
				(n.ip != g.ip || n.port != g.port || n.busPort != g.busPort) {
				c.updateAddressLocked(n, g.ip, g.port, g.busPort)
			}
			continue
		}
		if sender == nil || g.flags.Has(FlagNoAddr) || g.ip == "" {
			continue
		}
		if until, ok := c.forgotten[g.id]; ok && now.Before(until) {
			continue
		}
		nn := &node{
			id: g.id, flags: g.flags & (FlagPrimary | FlagReplica | FlagNoFailover),
			ip: g.ip, port: g.port, busPort: g.busPort, created: now, shardID: newID(),
		}
		if nn.flags&(FlagPrimary|FlagReplica) == 0 {
			nn.flags |= FlagPrimary
		}
		c.nodes[nn.id] = nn
		c.changedLocked()
	}
}

// validReportsLocked returns the number of unexpired failure reports on n,
// discarding the expired ones.
func (c *Cluster) validReportsLocked(n *node, now time.Time) int {
	ttl := failReportValidity * c.nodeTimeout
	count := 0
	for id, t := range n.reports {
		if now.Sub(t) > ttl {
			delete(n.reports, id)
			continue
		}
		count++
	}
	return count
}

// markFailIfNeededLocked flags n as FAIL if it is PFAIL here and a majority
// of the primaries agree, and tells everybody.
func (c *Cluster) markFailIfNeededLocked(n *node, now time.Time) {
	if !n.flags.Has(FlagPFail) || n.failed() {
		return
	}
	failures := c.validReportsLocked(n, now)
	if c.myself.isPrimary() {
		failures++
	}
	if failures < c.quorumLocked() {
		return
	}
	c.log.Warn("marking node as failing (quorum reached)", "node", n.id)
	n.flags = n.flags&^FlagPFail | FlagFail
	n.failTime = now
	m := c.newMessageLocked(msgFail)
	m.nodeID = n.id
	c.broadcastLocked(m)
	c.changedLocked()
	c.updateStateLocked(now)
}

// clearFailIfNeededLocked clears FAIL on a node that is reachable again: at
// once for a replica or a primary without slots, and for a primary with slots
// after a while without a new failure.
func (c *Cluster) clearFailIfNeededLocked(n *node, now time.Time) {
	if !n.failed() {
		return
	}
	if n.isReplica() || n.numSlots == 0 || now.Sub(n.failTime) > failUndoTime*c.nodeTimeout {
		c.log.Info("clear FAIL state, node is reachable again", "node", n.id)
		n.flags &^= FlagFail
		c.changedLocked()
		c.updateStateLocked(now)
	}
}

// updateSlotsConfigLocked applies the slots sender claims under config epoch
// epoch: it takes every slot that is unassigned, whose owner no longer claims
// it, or whose owner has a lower epoch.
//
// If this node loses slots it served as a primary, it follows the sender when
// the sender took all of the slots of this node's primary, and otherwise
// deletes the keys of the slots it lost.
func (c *Cluster) updateSlotsConfigLocked(sender *node, epoch uint64, slots *slotBitmap, now time.Time) {
	me := c.myself
	cur := me
	if me.isReplica() {
		cur = me.primary
	}
	var newPrimary *node
	var dirty []uint16
	senderSlots, migrated := 0, 0
	for j := range NumSlots {
		if !slots.has(j) {
			if c.owner[j] == sender {
				c.unclaimed.set(j)
			}
			continue
		}
		senderSlots++
		o := c.owner[j]
		if o == sender {
			c.unclaimed.clear(j)
			continue
		}
		if c.importing[j] != nil {
			continue
		}
		if o != nil && !c.unclaimed.has(j) && o.configEpoch >= epoch {
			continue
		}
		if o == me && sender != me {
			dirty = append(dirty, uint16(j))
			c.migrating[j] = nil
		}
		if o != nil && o == cur {
			newPrimary = sender
			migrated++
		}
		c.assignLocked(sender, j)
	}
	switch {
	case newPrimary != nil && cur != nil && cur.numSlots == 0 && senderSlots == migrated:
		c.log.Info("configuration changed: following the new owner of our slots", "primary", sender.id)
		c.setMyPrimaryLocked(sender)
	case len(dirty) > 0 && me.isPrimary():
		c.queueLocked(func() { c.host.DropSlots(dirty) })
	}
	c.updateStateLocked(now)
}

// setMyPrimaryLocked makes this node a replica of p.
func (c *Cluster) setMyPrimaryLocked(p *node) {
	me := c.myself
	if me.isPrimary() {
		c.unassignAllLocked(me)
		c.clearMovesLocked()
		me.flags = me.flags&^FlagPrimary | FlagReplica
	}
	me.primary = p
	me.shardID = p.shardID
	c.changedLocked()
	c.followLocked(p)
	c.resetManualLocked()
	c.election.reset()
	c.broadcastPongLocked()
}
