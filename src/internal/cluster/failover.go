// Replica election, voting and manual failover.

package cluster

import (
	"math/rand/v2"
	"time"
)

// election is the state of this replica's current attempt to take over.
type election struct {
	// authTime is when the attempt may send its request.
	authTime time.Time
	sent     bool
	epoch    uint64
	rank     int
	votes    map[string]struct{}
}

// reset forgets the attempt.
func (e *election) reset() { *e = election{} }

// manualFailover is the state of a CLUSTER FAILOVER, on either side.
type manualFailover struct {
	// end is when the attempt is abandoned; zero if none is in progress.
	end time.Time
	// replica is, on a primary, the replica taking over.
	replica *node
	// paused is true on a primary once the Host stopped accepting writes.
	paused bool
	// gen identifies the attempt for the asynchronous pause.
	gen uint64
	// hasOffset and offset are, on a replica, the primary's final offset.
	hasOffset bool
	offset    int64
	// canStart is true on a replica that may ask for votes at once.
	canStart bool
}

// resetManualLocked abandons a manual failover. On a primary it lifts the
// write pause.
func (c *Cluster) resetManualLocked() {
	if c.manual.replica != nil {
		c.queueLocked(func() { c.host.ResumeWrites() })
	}
	c.manual = manualFailover{gen: c.manual.gen + 1}
}

// checkManualReadyLocked lets a replica in a manual failover start once it
// has processed everything its primary wrote before pausing.
func (c *Cluster) checkManualReadyLocked() {
	m := &c.manual
	if !m.end.IsZero() && !m.canStart && m.hasOffset && c.myOffset == m.offset {
		m.canStart = true
	}
}

// startManualAsPrimaryLocked handles an MFSTART from replica r: pause writes,
// then tell the replica the final offset in the heartbeats.
func (c *Cluster) startManualAsPrimaryLocked(r *node, now time.Time) {
	c.resetManualLocked()
	c.manual.end = now.Add(c.timing.ManualFailoverTimeout)
	c.manual.replica = r
	gen := c.manual.gen
	until := now.Add(2 * c.timing.ManualFailoverTimeout)
	c.queueLocked(func() {
		c.host.PauseWrites(until)
		off := c.host.ReplicationOffset()
		c.lock()
		if c.manual.gen == gen && c.manual.replica == r {
			c.myOffset = off
			c.manual.paused = true
			c.pingLocked(r, msgPing, time.Now())
		}
		c.unlock()
	})
}

// voteLocked handles a FAILOVER_AUTH_REQUEST from replica sender: it votes
// at most once per epoch, for a replica of a primary it thinks has failed
// (or any, if the request is forced), unless a slot of the request is owned
// by a node with a newer config epoch. It reports whether it voted. The vote
// is sent once the vote is on disk.
func (c *Cluster) voteLocked(sender *node, m *message, now time.Time) bool {
	me := c.myself
	if me.isReplica() || me.numSlots == 0 {
		return false
	}
	if m.currentEpoch < c.currentEpoch || c.lastVoteEpoch == c.currentEpoch {
		return false
	}
	p := sender.primary
	if !sender.isReplica() || p == nil {
		return false
	}
	if !p.failed() && m.mflags&mflagForceAck == 0 {
		return false
	}
	if !p.votedTime.IsZero() && now.Sub(p.votedTime) < 2*c.nodeTimeout {
		return false
	}
	for slot := range NumSlots {
		if !m.slots.has(slot) {
			continue
		}
		if o := c.owner[slot]; o != nil && o.configEpoch > m.configEpoch {
			return false
		}
	}
	c.lastVoteEpoch = c.currentEpoch
	p.votedTime = now
	c.changedLocked()
	c.afterSave = append(c.afterSave, func() {
		c.lock()
		ack := c.newMessageLocked(msgAuthAck)
		c.sendLocked(sender.link, ack)
		c.unlock()
	})
	c.log.Info("failover auth granted", "replica", sender.id, "epoch", c.currentEpoch)
	return true
}

// rankLocked returns how many replicas of this node's primary have fresher
// data (ties go to the smaller ID); the best replica has rank 0.
func (c *Cluster) rankLocked() int {
	me := c.myself
	rank := 0
	for _, n := range c.nodes {
		if n == me || n.primary != me.primary || !n.isReplica() || n.failed() || n.flags.Has(FlagNoFailover) {
			continue
		}
		if n.replOffset > c.myOffset || (n.replOffset == c.myOffset && n.id < me.id) {
			rank++
		}
	}
	return rank
}

// failoverTickLocked advances this replica's attempt to replace its failed
// primary: schedule, ask for votes, and take over once a majority granted.
func (c *Cluster) failoverTickLocked(now time.Time) {
	me := c.myself
	p := me.primary
	e := &c.election
	manual := !c.manual.end.IsZero() && c.manual.canStart
	if !me.isReplica() || p == nil || (!p.failed() && !manual) ||
		(c.replicaNoFailover && !manual) || p.numSlots == 0 {
		return
	}
	if !manual {
		age := c.primaryDown
		if age > c.nodeTimeout {
			age -= c.nodeTimeout
		}
		if age > c.timing.ReplicaPingPeriod+10*c.nodeTimeout {
			return // our data is too old to be trusted
		}
	}
	authTimeout := max(2*c.nodeTimeout, c.timing.MinElectionTimeout)
	retry := 2 * authTimeout

	if now.Sub(e.authTime) > retry {
		e.reset()
		e.authTime = now.Add(c.timing.ElectionDelay)
		if j := c.timing.ElectionJitter; j > 0 {
			e.authTime = e.authTime.Add(rand.N(j))
		}
		e.rank = c.rankLocked()
		e.authTime = e.authTime.Add(time.Duration(e.rank) * c.timing.RankDelay)
		if manual {
			e.authTime, e.rank = now, 0
		}
		c.log.Info("failover election scheduled", "rank", e.rank, "in", e.authTime.Sub(now))
		c.broadcastPongLocked() // let the other replicas see our offset
		if !manual {
			return
		}
	}
	if !e.sent && !manual {
		if r := c.rankLocked(); r > e.rank {
			e.authTime = e.authTime.Add(time.Duration(r-e.rank) * c.timing.RankDelay)
			e.rank = r
		}
	}
	if now.Before(e.authTime) || now.Sub(e.authTime) > authTimeout {
		return
	}
	if !e.sent {
		c.currentEpoch++
		e.epoch = c.currentEpoch
		e.sent = true
		e.votes = make(map[string]struct{})
		c.changedLocked()
		req := c.newMessageLocked(msgAuthRequest)
		if manual {
			req.mflags |= mflagForceAck
		}
		c.broadcastLocked(req)
		c.log.Info("starting failover election", "epoch", e.epoch)
		return
	}
	if len(e.votes) >= c.quorumLocked() {
		me.configEpoch = max(me.configEpoch, e.epoch)
		c.log.Info("failover election won", "epoch", e.epoch)
		c.takeOverLocked(now)
	}
}

// takeOverLocked turns this replica into the primary and owner of its old
// primary's slots, and tells the cluster.
func (c *Cluster) takeOverLocked(now time.Time) {
	me := c.myself
	old := me.primary
	if !me.isReplica() || old == nil {
		return
	}
	c.setPrimaryRoleLocked(me)
	c.becomePrimaryLocked()
	for j := range NumSlots {
		if c.owner[j] == old {
			c.assignLocked(me, j)
		}
	}
	c.resetManualLocked()
	c.election.reset()
	c.updateStateLocked(now)
	c.changedLocked()
	c.broadcastPongLocked()
}
