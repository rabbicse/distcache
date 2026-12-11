// The node table's invariants and the cluster state (ok or fail).

package cluster

import "time"

// assignLocked makes n the owner of slot.
func (c *Cluster) assignLocked(n *node, slot int) {
	c.unassignLocked(slot)
	c.owner[slot] = n
	n.slots.set(slot)
	n.numSlots++
	c.changedLocked()
}

// unassignLocked removes the owner of slot, if any.
func (c *Cluster) unassignLocked(slot int) {
	c.unclaimed.clear(slot)
	n := c.owner[slot]
	if n == nil {
		return
	}
	n.slots.clear(slot)
	n.numSlots--
	c.owner[slot] = nil
	c.changedLocked()
}

// unassignAllLocked removes every slot of n.
func (c *Cluster) unassignAllLocked(n *node) {
	for slot := 0; n.numSlots > 0 && slot < NumSlots; slot++ {
		if c.owner[slot] == n {
			c.unassignLocked(slot)
		}
	}
}

// clearMovesLocked drops every migrating and importing mark.
func (c *Cluster) clearMovesLocked() {
	c.migrating = [NumSlots]*node{}
	c.importing = [NumSlots]*node{}
	c.changedLocked()
}

// removeNodeLocked deletes n from the table along with every reference to it.
func (c *Cluster) removeNodeLocked(n *node) {
	if n == c.myself {
		return
	}
	c.unassignAllLocked(n)
	for slot := range NumSlots {
		if c.migrating[slot] == n {
			c.migrating[slot] = nil
		}
		if c.importing[slot] == n {
			c.importing[slot] = nil
		}
	}
	for _, o := range c.nodes {
		delete(o.reports, n.id)
		if o.primary == n {
			o.primary = nil
		}
	}
	if c.manual.replica == n {
		c.resetManualLocked()
	}
	if n.link != nil {
		n.link.close()
		n.link = nil
	}
	delete(c.nodes, n.id)
	c.changedLocked()
}

// renameNodeLocked changes the ID of a node whose handshake completed.
func (c *Cluster) renameNodeLocked(n *node, id string) {
	delete(c.nodes, n.id)
	n.id = id
	c.nodes[id] = n
	c.changedLocked()
}

// setPrimaryRoleLocked records that n is a primary.
func (c *Cluster) setPrimaryRoleLocked(n *node) {
	if n.isPrimary() {
		return
	}
	n.flags = n.flags&^FlagReplica | FlagPrimary
	n.primary = nil
	c.changedLocked()
}

// setReplicaRoleLocked records that n is a replica of p, which may be nil if
// unknown. A replica serves no slots.
func (c *Cluster) setReplicaRoleLocked(n, p *node) {
	if n.isReplica() && n.primary == p {
		return
	}
	c.unassignAllLocked(n)
	n.flags = n.flags&^FlagPrimary | FlagReplica
	n.primary = p
	if p != nil {
		n.shardID = p.shardID
	}
	c.changedLocked()
}

// sizeLocked returns the number of primaries serving at least one slot: the
// voters.
func (c *Cluster) sizeLocked() int {
	size := 0
	for _, n := range c.nodes {
		if n.isPrimary() && n.numSlots > 0 {
			size++
		}
	}
	return size
}

// quorumLocked is the number of voters that make a majority.
func (c *Cluster) quorumLocked() int { return c.sizeLocked()/2 + 1 }

// maxEpochLocked returns the greatest epoch known.
func (c *Cluster) maxEpochLocked() uint64 {
	m := c.currentEpoch
	for _, n := range c.nodes {
		m = max(m, n.configEpoch)
	}
	return m
}

// bumpEpochLocked gives this node a config epoch greater than every other,
// without a vote. It reports false if it already has the greatest.
func (c *Cluster) bumpEpochLocked() bool {
	m := c.maxEpochLocked()
	if c.myself.configEpoch != 0 && c.myself.configEpoch == m {
		return false
	}
	c.currentEpoch = m + 1
	c.myself.configEpoch = c.currentEpoch
	c.changedLocked()
	return true
}

// updateStateLocked recomputes whether the cluster is ok: every slot served
// by a node that has not failed (unless partial coverage is allowed), and
// this node in touch with a majority of the voters.
func (c *Cluster) updateStateLocked(now time.Time) {
	me := c.myself
	// A starting primary waits, to hear of a newer configuration first.
	if !c.stateOK && me.isPrimary() && now.Sub(c.startTime) < c.timing.WritableDelay {
		return
	}
	ok := true
	if !c.partialCoverage {
		for slot := range NumSlots {
			if o := c.owner[slot]; o == nil || o.failed() {
				ok = false
				break
			}
		}
	}
	size, reachable := 0, 0
	for _, n := range c.nodes {
		if n.isPrimary() && n.numSlots > 0 {
			size++
			if !n.flags.Has(FlagPFail | FlagFail) {
				reachable++
			}
		}
	}
	if reachable < size/2+1 {
		ok = false
		// A node with no voters at all is not cut off from anyone.
		if size > 0 {
			c.minorityTime = now
		}
	}
	if ok == c.stateOK {
		return
	}
	if ok && me.isPrimary() && !c.minorityTime.IsZero() {
		delay := max(min(c.nodeTimeout, c.timing.RejoinDelayMax), c.timing.RejoinDelayMin)
		if now.Sub(c.minorityTime) < delay {
			return
		}
	}
	c.stateOK = ok
	c.needPublish = true
	if ok {
		c.log.Info("cluster state changed", "state", "ok")
	} else {
		c.log.Warn("cluster state changed", "state", "fail")
	}
}
