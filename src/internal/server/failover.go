// FAILOVER: coordinated hand-over of the master role to one of the replicas.

package server

import (
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// failoverState is the phase of a coordinated failover, as Redis'
// failover_state.
type failoverState int32

const (
	// noFailover: none is running.
	noFailover failoverState = iota
	// failoverWaitForSync: writes are paused and the master waits for a
	// replica to acknowledge its whole replication stream.
	failoverWaitForSync
	// failoverInProgress: this node became a replica of the target and
	// sends it PSYNC ... FAILOVER until the target answers.
	failoverInProgress
)

// failoverPollPeriod is how often the failover goroutine re-checks the
// replicas' acknowledged offsets and the deadline. Redis checks once per
// replication cron second; polling faster only shortens the wait for the
// next REPLCONF ACK, which a replica still sends once a second.
const failoverPollPeriod = 100 * time.Millisecond

// failover is the state of FAILOVER (Redis' server.failover_* fields).
// Its lock ranks before replication.mu: it is held while the link to the
// target starts or stops, and never taken with replication.mu held.
type failover struct {
	mu      sync.Mutex
	state   atomic.Int32 // a failoverState; written under mu, read lock-free
	host    string       // the target; set once resolved for "any replica"
	port    int64
	hasHost bool
	endMs   int64 // deadline in Unix milliseconds, 0 for none
	force   bool
}

// failoverStateString is INFO's master_failover_state value.
func (r *replication) failoverStateString() string {
	switch failoverState(r.fo.state.Load()) {
	case failoverWaitForSync:
		return "waiting-for-sync"
	case failoverInProgress:
		return "failover-in-progress"
	}
	return "no-failover"
}

// failoverActive reports whether a failover is running (any phase).
func (r *replication) failoverActive() bool { return failoverState(r.fo.state.Load()) != noFailover }

// failoverInProgress reports whether this node already turned replica of the
// failover target and is waiting for its answer to PSYNC ... FAILOVER.
func (r *replication) failoverInProgress() bool {
	return failoverState(r.fo.state.Load()) == failoverInProgress
}

// failoverWaiting reports whether the master is waiting for a replica to
// catch up, the phase that pauses writes, expiry and PINGs.
func (r *replication) failoverWaiting() bool {
	return failoverState(r.fo.state.Load()) == failoverWaitForSync
}

// findReplica returns the attached replica that announced host:port (its
// peer address and REPLCONF listening-port), or nil.
func (r *replication) findReplica(host string, port int64) *replicaConn {
	p := r.server.propagator
	p.lock()
	defer p.unlock()
	for rc := range p.replicas {
		if replicaMatches(rc, host, port) {
			return rc
		}
	}
	return nil
}

// replicaMatches reports whether rc is the replica at host:port.
func replicaMatches(rc *replicaConn, host string, port int64) bool {
	h, _, _ := net.SplitHostPort(rc.c.addr)
	n, err := strconv.ParseInt(rc.port, 10, 64)
	return err == nil && n == port && strings.EqualFold(h, host)
}

// cmdFailover is FAILOVER [TO host port [FORCE]] [ABORT] [TIMEOUT ms],
// Redis' failoverCommand: it pauses writes and starts a goroutine that
// hands the master role to a caught-up replica.
func cmdFailover(c *Ctx) {
	r := c.server.replication
	if len(c.Args) == 2 && c.Is(1, "abort") {
		if !r.failoverActive() {
			c.Err("ERR No failover in progress.")
			return
		}
		r.abortFailover("Failover manually aborted")
		c.W.WriteOK()
		return
	}
	var timeoutMs, port int64
	var host string
	var hasHost, force bool
	for j := 1; j < len(c.Args); j++ {
		switch {
		case c.Is(j, "timeout") && j+1 < len(c.Args) && timeoutMs == 0:
			n, ok := parseInt(c.Args[j+1])
			if !ok {
				c.Err(errNotInt)
				return
			}
			if n <= 0 {
				c.Err("ERR FAILOVER timeout must be greater than 0")
				return
			}
			timeoutMs = n
			j++
		case c.Is(j, "to") && j+2 < len(c.Args) && !hasHost:
			n, ok := parseInt(c.Args[j+2])
			if !ok {
				c.Err(errNotInt)
				return
			}
			port, host, hasHost = n, c.Arg(j+1), true
			j += 2
		case c.Is(j, "force") && !force:
			force = true
		default:
			c.SyntaxErr()
			return
		}
	}
	if r.failoverActive() {
		c.Err("ERR FAILOVER already in progress.")
		return
	}
	if r.isReplica() {
		c.Err("ERR FAILOVER is not valid when server is a replica.")
		return
	}
	if c.server.propagator.nreplicas.Load() == 0 {
		c.Err("ERR FAILOVER requires connected replicas.")
		return
	}
	if force && (timeoutMs == 0 || !hasHost) {
		c.Err("ERR FAILOVER with force option requires both a timeout and target HOST and IP.")
		return
	}
	if hasHost {
		rc := r.findReplica(host, port)
		if rc == nil {
			c.Err("ERR FAILOVER target HOST and PORT is not a replica.")
			return
		}
		if rc.state.Load() != "online" {
			c.Err("ERR FAILOVER target replica is not online.")
			return
		}
		c.server.log.Info("FAILOVER requested", "host", host, "port", port)
	} else {
		c.server.log.Info("FAILOVER requested to any replica")
	}
	r.fo.mu.Lock()
	if r.failoverActive() { // two FAILOVERs raced past the check above
		r.fo.mu.Unlock()
		c.Err("ERR FAILOVER already in progress.")
		return
	}
	r.fo.host, r.fo.port, r.fo.hasHost, r.fo.force = host, port, hasHost, force
	r.fo.endMs = 0
	if timeoutMs > 0 {
		r.fo.endMs = time.Now().UnixMilli() + timeoutMs
	}
	r.fo.state.Store(int32(failoverWaitForSync))
	c.server.failoverPaused.Store(true)
	r.fo.mu.Unlock()
	go r.failoverLoop()
	c.W.WriteOK()
}

// failoverLoop drives a failover that is waiting for sync until it either
// starts the hand-over or ends, polling like Redis' replication cron.
func (r *replication) failoverLoop() {
	t := time.NewTicker(failoverPollPeriod)
	defer t.Stop()
	for {
		r.updateFailoverStatus()
		if !r.failoverWaiting() {
			return
		}
		select {
		case <-r.server.done:
			return
		case <-t.C:
		}
	}
}

// updateFailoverStatus is Redis' updateFailoverStatus: on timeout it forces
// the failover or aborts, and once the target (or any replica) has
// acknowledged the master's whole offset it makes this node a replica of
// that target, so that syncOverConn sends it PSYNC ... FAILOVER.
func (r *replication) updateFailoverStatus() {
	r.fo.mu.Lock()
	defer r.fo.mu.Unlock()
	if !r.failoverWaiting() {
		return
	}
	if r.fo.endMs != 0 && r.fo.endMs <= time.Now().UnixMilli() {
		if r.fo.force {
			r.server.log.Info("FAILOVER time out exceeded, failing over", "host", r.fo.host, "port", r.fo.port)
			r.startFailoverLocked()
			return
		}
		r.abortFailoverLocked("Replica never caught up before timeout")
		return
	}
	off := r.server.propagator.offsetValue()
	var target *replicaConn
	if r.fo.hasHost {
		target = r.findReplica(r.fo.host, r.fo.port)
	} else {
		p := r.server.propagator
		p.lock()
		for rc := range p.replicas {
			if rc.ackOffset.Load() == off {
				h, _, _ := net.SplitHostPort(rc.c.addr)
				n, _ := strconv.ParseInt(rc.port, 10, 64)
				r.fo.host, r.fo.port, r.fo.hasHost = h, n, true
				target = rc
				break
			}
		}
		p.unlock()
	}
	if target != nil && target.ackOffset.Load() == off {
		r.server.log.Info("Failover target is synced, failing over", "host", r.fo.host, "port", r.fo.port)
		r.startFailoverLocked()
	}
}

// startFailoverLocked moves to failover-in-progress and makes this node a
// replica of the target; fo.mu is held. The new link's PSYNC carries
// FAILOVER while the state is failoverInProgress.
func (r *replication) startFailoverLocked() {
	r.fo.state.Store(int32(failoverInProgress))
	r.startReplica(r.fo.host, strconv.FormatInt(r.fo.port, 10), false, nil)
}

// abortFailover ends a failover: it makes a node that already turned replica
// a master again, drops the target and lifts the write pause. It does nothing
// when none is running.
func (r *replication) abortFailover(reason string) {
	r.fo.mu.Lock()
	defer r.fo.mu.Unlock()
	r.abortFailoverLocked(reason)
}

// abortFailoverLocked is abortFailover with fo.mu held.
func (r *replication) abortFailoverLocked(reason string) {
	st := failoverState(r.fo.state.Load())
	if st == noFailover {
		return
	}
	if r.fo.hasHost {
		r.server.log.Info("FAILOVER aborted", "host", r.fo.host, "port", r.fo.port, "reason", reason)
	} else {
		r.server.log.Info("FAILOVER to any replica aborted", "reason", reason)
	}
	if st == failoverInProgress {
		r.promote(false, nil)
	}
	r.clearFailoverLocked()
}

// clearFailoverState resets the failover after it succeeded or failed.
func (r *replication) clearFailoverState() {
	r.fo.mu.Lock()
	defer r.fo.mu.Unlock()
	r.clearFailoverLocked()
}

// clearFailoverLocked is clearFailoverState with fo.mu held.
func (r *replication) clearFailoverLocked() {
	r.fo.endMs, r.fo.force = 0, false
	r.fo.host, r.fo.port, r.fo.hasHost = "", 0, false
	r.fo.state.Store(int32(noFailover))
	r.server.failoverPaused.Store(false)
}

// waitFailoverPause blocks a write (or may-replicate) command while a
// failover pauses writes. It reports whether it waited; the caller must then
// repeat its pre-execution checks, since the node may have become a replica.
func (s *Server) waitFailoverPause() bool {
	if !s.failoverPaused.Load() {
		return false
	}
	for s.failoverPaused.Load() && !s.execStopped.Load() {
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

// execQueuesWrite reports whether the transaction c has queued holds a write
// or may-replicate command, which a failover pause holds back at EXEC.
func execQueuesWrite(c *Client) bool {
	if c.multi == nil {
		return false
	}
	for _, q := range c.multi.cmds {
		if q.cmd.Has(FlagWrite) || q.cmd.Has(FlagMayReplicate) {
			return true
		}
	}
	return false
}
