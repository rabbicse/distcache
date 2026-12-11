// The periodic work: pings, failure detection, handshake expiry.

package cluster

import (
	"math/rand/v2"
	"time"
)

// timerLoop runs tick every Timing.Tick until the cluster is closed.
func (c *Cluster) timerLoop() {
	defer c.wg.Done()
	t := time.NewTicker(c.timing.Tick)
	defer t.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-t.C:
		}
		off, down := c.host.ReplicationOffset(), c.host.PrimaryLinkDownFor()
		c.lock()
		if c.closed {
			c.mu.Unlock()
			return
		}
		c.myOffset, c.primaryDown = off, down
		c.tickLocked(time.Now())
		c.unlock()
	}
}

// tickLocked does one round of periodic work.
func (c *Cluster) tickLocked(now time.Time) {
	me := c.myself
	timeout := c.nodeTimeout
	handshakeTimeout := max(timeout, c.timing.MinHandshakeTimeout)

	for id, until := range c.forgotten {
		if !now.Before(until) {
			delete(c.forgotten, id)
		}
	}

	// Ping one random node now and then: the one we heard from least
	// recently among a few, so every node is covered even with no traffic.
	if now.Sub(c.lastRandomPing) >= min(time.Second, timeout/4) {
		c.lastRandomPing = now
		var best *node
		for range 5 {
			n := c.randomNodeLocked()
			if n == nil || n.link == nil || !n.pingSent.IsZero() || n.flags.Has(FlagHandshake) {
				continue
			}
			if best == nil || n.pongReceived.Before(best.pongReceived) {
				best = n
			}
		}
		if best != nil {
			c.pingLocked(best, msgPing, now)
		}
	}

	for _, n := range c.nodes {
		if n == me || n.flags.Has(FlagNoAddr) {
			continue
		}
		if n.flags.Has(FlagHandshake) {
			if now.Sub(n.created) > handshakeTimeout {
				c.removeNodeLocked(n)
				continue
			}
		}
		if n.link == nil && !n.dialing && !c.closed && n.ip != "" && n.busPort != 0 {
			n.dialing = true
			c.wg.Add(1)
			go c.dialNode(n, nodeBusAddr(n))
		}
		if l := n.link; l != nil {
			// A link that has been quiet for half a timeout after a ping is
			// probably dead: reconnect before declaring the node failed.
			if now.Sub(l.created) > timeout && !n.pingSent.IsZero() &&
				now.Sub(n.pingSent) > timeout/2 && now.Sub(n.dataReceived) > timeout/2 {
				l.close()
				n.link = nil
			}
		}
		if n.link != nil {
			switch {
			case n.pingSent.IsZero() && now.Sub(n.pongReceived) > timeout/2:
				c.pingLocked(n, msgPing, now)
			case c.manual.replica == n:
				c.pingLocked(n, msgPing, now)
			}
		}
		if n.link == nil && n.pingSent.IsZero() && !n.flags.Has(FlagHandshake) {
			n.pingSent = now
		}
		if n.pingSent.IsZero() || n.flags.Has(FlagHandshake) {
			continue
		}
		delay := now.Sub(n.pingSent)
		if !n.dataReceived.IsZero() {
			delay = min(delay, now.Sub(n.dataReceived))
		}
		if delay > timeout && !n.flags.Has(FlagPFail|FlagFail) {
			c.log.Warn("node is possibly failing", "node", n.id)
			n.flags |= FlagPFail
			c.changedLocked()
			c.markFailIfNeededLocked(n, now)
		}
	}

	if !c.manual.end.IsZero() && now.After(c.manual.end) {
		c.log.Warn("manual failover timed out")
		c.resetManualLocked()
	}
	if me.isReplica() {
		c.checkManualReadyLocked()
		c.failoverTickLocked(now)
	}
	c.updateStateLocked(now)
}

// randomNodeLocked returns a random node other than this one, or nil.
func (c *Cluster) randomNodeLocked() *node {
	if len(c.nodes) <= 1 {
		return nil
	}
	i := rand.IntN(len(c.nodes))
	for _, n := range c.nodes {
		if i == 0 {
			if n == c.myself {
				return nil
			}
			return n
		}
		i--
	}
	return nil
}
