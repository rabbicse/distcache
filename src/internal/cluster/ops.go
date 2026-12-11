// The operations behind the CLUSTER subcommands that change the cluster.
//
// Each returns an error whose text is the exact Redis 8.4 error reply
// (starting with "ERR "), ready to be sent to the client as is. None of them
// may be called while the caller holds a lock that a Host method needs, since
// the Host may be called before they return. Operations that need to know
// whether the local dataset is empty or holds keys of a slot take that as an
// argument: the cluster package cannot see the data.

package cluster

import (
	"fmt"
	"net/netip"
	"strings"
	"time"
)

// Meet starts a handshake with the node at ip:port whose bus listens on
// busPort (0 means port+10000). It returns at once; the node joins when it
// answers.
func (c *Cluster) Meet(ip string, port, busPort int) error {
	if busPort == 0 {
		busPort = port + 10000
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil || addr.Zone() != "" || port <= 0 || port > 65535 || busPort <= 0 || busPort > 65535 {
		return fmt.Errorf("ERR Invalid node address specified: %s:%d", ip, port)
	}
	c.lock()
	defer c.unlock()
	c.startHandshakeLocked(addr.String(), port, busPort, true, time.Now())
	return nil
}

// checkSlotsLocked validates slots for ADDSLOTS (del false) or DELSLOTS.
func (c *Cluster) checkSlotsLocked(slots []int, del bool) error {
	seen := make(map[int]struct{}, len(slots))
	for _, s := range slots {
		if s < 0 || s >= NumSlots {
			return ErrInvalidSlot
		}
		if del && c.owner[s] == nil {
			return fmt.Errorf("ERR Slot %d is already unassigned", s)
		}
		if !del && c.owner[s] != nil {
			return fmt.Errorf("ERR Slot %d is already busy", s)
		}
		if _, dup := seen[s]; dup {
			return fmt.Errorf("ERR Slot %d specified multiple times", s)
		}
		seen[s] = struct{}{}
	}
	return nil
}

// AddSlots assigns the slots to this node (CLUSTER ADDSLOTS and ADDSLOTSRANGE
// after expanding the ranges). All or none are assigned.
func (c *Cluster) AddSlots(slots []int) error {
	c.lock()
	defer c.unlock()
	if err := c.checkSlotsLocked(slots, false); err != nil {
		return err
	}
	for _, s := range slots {
		c.importing[s] = nil
		c.assignLocked(c.myself, s)
	}
	c.updateStateLocked(time.Now())
	c.broadcastPongLocked()
	return nil
}

// DelSlots unassigns the slots, whoever owns them here (CLUSTER DELSLOTS).
// All or none are unassigned.
func (c *Cluster) DelSlots(slots []int) error {
	c.lock()
	defer c.unlock()
	if err := c.checkSlotsLocked(slots, true); err != nil {
		return err
	}
	for _, s := range slots {
		c.importing[s] = nil
		c.migrating[s] = nil
		c.unassignLocked(s)
	}
	c.updateStateLocked(time.Now())
	c.broadcastPongLocked()
	return nil
}

// FlushSlots unassigns every slot of this node. The server passes hasKeys, true
// if the dataset is not empty.
func (c *Cluster) FlushSlots(hasKeys bool) error {
	if hasKeys {
		return ErrFlushSlotsWithKeys
	}
	c.lock()
	defer c.unlock()
	c.unassignAllLocked(c.myself)
	c.clearMovesLocked()
	c.updateStateLocked(time.Now())
	c.broadcastPongLocked()
	return nil
}

// SetSlotMigrating marks slot as moving to the node nodeID.
func (c *Cluster) SetSlotMigrating(slot int, nodeID string) error {
	c.lock()
	defer c.unlock()
	if err := c.checkSetSlotLocked(slot); err != nil {
		return err
	}
	if c.owner[slot] != c.myself {
		return fmt.Errorf("ERR I'm not the owner of hash slot %d", slot)
	}
	n := c.nodes[nodeID]
	switch {
	case n == nil || n.flags.Has(FlagHandshake):
		return dontKnowNode(nodeID)
	case n == c.myself:
		return ErrMigrateToMyself
	case n.isReplica():
		return ErrTargetNotPrimary
	}
	c.migrating[slot] = n
	c.changedLocked()
	return nil
}

// SetSlotImporting marks slot as arriving from the node nodeID.
func (c *Cluster) SetSlotImporting(slot int, nodeID string) error {
	c.lock()
	defer c.unlock()
	if err := c.checkSetSlotLocked(slot); err != nil {
		return err
	}
	if c.owner[slot] == c.myself {
		return fmt.Errorf("ERR I'm already the owner of hash slot %d", slot)
	}
	n := c.nodes[nodeID]
	switch {
	case n == nil || n.flags.Has(FlagHandshake):
		return dontKnowNode(nodeID)
	case n == c.myself:
		return ErrImportFromMyself
	case n.isReplica():
		return ErrTargetNotPrimary
	}
	c.importing[slot] = n
	c.changedLocked()
	return nil
}

// SetSlotStable clears the migrating and importing marks of slot.
func (c *Cluster) SetSlotStable(slot int) error {
	c.lock()
	defer c.unlock()
	if err := c.checkSetSlotLocked(slot); err != nil {
		return err
	}
	c.migrating[slot], c.importing[slot] = nil, nil
	c.changedLocked()
	return nil
}

// SetSlotNode assigns slot to the node nodeID. keysInSlot is the number of
// keys this node holds in the slot; if it is not zero the slot cannot be
// given to another node. When this node was importing the slot and is now its
// owner it takes a new config epoch so the others accept the change.
func (c *Cluster) SetSlotNode(slot int, nodeID string, keysInSlot int) error {
	c.lock()
	defer c.unlock()
	if err := c.checkSetSlotLocked(slot); err != nil {
		return err
	}
	n := c.nodes[nodeID]
	switch {
	case n == nil || n.flags.Has(FlagHandshake):
		return unknownNode(nodeID)
	case n.isReplica():
		return ErrTargetNotPrimary
	}
	if c.owner[slot] == c.myself && n != c.myself && keysInSlot != 0 {
		return fmt.Errorf("ERR Can't assign hashslot %d to a different node while I still hold keys for this hash slot.", slot)
	}
	if keysInSlot == 0 && c.migrating[slot] != nil {
		c.migrating[slot] = nil
	}
	c.assignLocked(n, slot)
	if n == c.myself && c.importing[slot] != nil {
		// The other nodes need an epoch that beats the old owner's.
		c.bumpEpochLocked()
		c.importing[slot] = nil
		c.broadcastPongLocked()
	}
	c.updateStateLocked(time.Now())
	return nil
}

// checkSetSlotLocked validates the common part of CLUSTER SETSLOT.
func (c *Cluster) checkSetSlotLocked(slot int) error {
	if c.myself.isReplica() {
		return ErrSetSlotReplica
	}
	if slot < 0 || slot >= NumSlots {
		return ErrInvalidSlot
	}
	return nil
}

// Forget removes a node from the table and keeps it out for the forget TTL
// (CLUSTER FORGET).
func (c *Cluster) Forget(id string) error {
	c.lock()
	defer c.unlock()
	n := c.nodes[id]
	switch {
	case n == nil:
		return unknownNode(id)
	case n == c.myself:
		return ErrForgetMyself
	case c.myself.isReplica() && c.myself.primary == n:
		return ErrForgetPrimary
	}
	c.forgotten[id] = time.Now().Add(c.timing.ForgetTTL)
	c.removeNodeLocked(n)
	c.updateStateLocked(time.Now())
	return nil
}

// Replicate makes this node a replica of the node id (CLUSTER REPLICATE). A
// primary must be empty: no slots, and hasKeys false.
func (c *Cluster) Replicate(id string, hasKeys bool) error {
	c.lock()
	defer c.unlock()
	n := c.nodes[id]
	me := c.myself
	switch {
	case n == nil:
		return unknownNode(id)
	case n == me:
		return ErrReplicateMyself
	case n.isReplica():
		return ErrReplicateReplica
	case me.isPrimary() && (me.numSlots != 0 || hasKeys):
		return ErrReplicateNotEmpty
	}
	c.setMyPrimaryLocked(n)
	c.updateStateLocked(time.Now())
	return nil
}

// Reset resets this node (CLUSTER RESET): it drops every other node, every
// slot and all migration marks and, if hard, takes a new ID and epochs of
// zero. A primary holding keys cannot be reset. flush is true when the node
// was a replica: it is now an empty-primary candidate and the server must
// discard its dataset.
func (c *Cluster) Reset(hard, hasKeys bool) (flush bool, err error) {
	c.lock()
	defer c.unlock()
	me := c.myself
	if me.isPrimary() && hasKeys {
		return false, ErrResetWithKeys
	}
	if me.isReplica() {
		flush = true
		c.setPrimaryRoleLocked(me)
		c.becomePrimaryLocked()
	}
	c.resetManualLocked()
	c.election.reset()
	c.clearMovesLocked()
	for _, n := range c.sortedNodesLocked() {
		if n != me {
			c.removeNodeLocked(n)
		}
	}
	c.unassignAllLocked(me)
	c.forgotten = make(map[string]time.Time)
	if hard {
		c.currentEpoch, c.lastVoteEpoch, me.configEpoch = 0, 0, 0
		delete(c.nodes, me.id)
		me.id = newID()
		c.nodes[me.id] = me
	}
	me.shardID = newID()
	c.changedLocked()
	c.stateOK = false
	c.minorityTime = time.Time{}
	c.updateStateLocked(time.Now())
	return flush, nil
}

// BumpEpoch gives this node a config epoch greater than every other
// (CLUSTER BUMPEPOCH). bumped is false if it already has the greatest.
func (c *Cluster) BumpEpoch() (bumped bool, epoch uint64) {
	c.lock()
	defer c.unlock()
	bumped = c.bumpEpochLocked()
	return bumped, c.myself.configEpoch
}

// SetConfigEpoch sets this node's config epoch (CLUSTER SET-CONFIG-EPOCH). It
// is allowed only on a node that knows no other node and has epoch zero.
func (c *Cluster) SetConfigEpoch(epoch int64) error {
	if epoch < 0 {
		return fmt.Errorf("ERR Invalid config epoch specified: %d", epoch)
	}
	c.lock()
	defer c.unlock()
	switch {
	case len(c.nodes) > 1:
		return ErrConfigEpochKnowsNodes
	case c.myself.configEpoch != 0:
		return ErrConfigEpochSet
	}
	c.myself.configEpoch = uint64(epoch)
	c.currentEpoch = max(c.currentEpoch, uint64(epoch))
	c.changedLocked()
	return nil
}

// FailoverMode selects how CLUSTER FAILOVER proceeds.
type FailoverMode int

// The failover modes.
const (
	// FailoverDefault makes the primary pause writes until the replica has
	// caught up, then holds a normal election.
	FailoverDefault FailoverMode = iota
	// FailoverForce skips the handshake with the primary and starts the
	// election at once; the voters grant it even if the primary is up.
	FailoverForce
	// FailoverTakeover skips the election: this replica takes a new config
	// epoch without consensus and takes over the slots.
	FailoverTakeover
)

// Failover starts a manual failover on this replica (CLUSTER FAILOVER). It
// returns when the attempt has begun; the replica becomes primary shortly
// after (or never, if the attempt times out).
func (c *Cluster) Failover(mode FailoverMode) error {
	c.lock()
	defer c.unlock()
	me := c.myself
	p := me.primary
	switch {
	case me.isPrimary():
		return ErrFailoverOnPrimary
	case p == nil:
		return ErrFailoverNoPrimary
	case mode == FailoverDefault && (p.failed() || p.link == nil):
		return ErrFailoverPrimaryDown
	}
	now := time.Now()
	c.resetManualLocked()
	c.manual.end = now.Add(c.timing.ManualFailoverTimeout)
	switch mode {
	case FailoverTakeover:
		c.bumpEpochLocked()
		c.takeOverLocked(now)
	case FailoverForce:
		c.manual.canStart = true
		c.failoverTickLocked(now)
	default:
		c.sendLocked(p.link, c.newMessageLocked(msgMFStart))
	}
	return nil
}

// CountFailureReports returns how many primaries currently report the node id
// as failing (CLUSTER COUNT-FAILURE-REPORTS).
func (c *Cluster) CountFailureReports(id string) (int, error) {
	c.lock()
	defer c.unlock()
	n := c.nodes[id]
	if n == nil {
		return 0, unknownNode(id)
	}
	return c.validReportsLocked(n, time.Now()), nil
}

// SaveConfig writes nodes.conf now (CLUSTER SAVECONFIG).
func (c *Cluster) SaveConfig() error {
	if err := c.save(); err != nil {
		return fmt.Errorf("ERR error saving the cluster node config: %s", strings.TrimSpace(err.Error()))
	}
	return nil
}
