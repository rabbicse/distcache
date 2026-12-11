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

// replicaAddr returns the address rc is known by: the ip it announced with
// REPLCONF ip-address, else its peer address, and the port it announced with
// listening-port (0 when it announced none or an invalid one).
func replicaAddr(rc *replicaConn) (host string, port int64) {
	host = rc.c.replIP
	if host == "" {
		host, _, _ = net.SplitHostPort(rc.c.addr)
	}
	n, err := strconv.ParseInt(rc.port, 10, 64)
	if err != nil || n <= 0 || n > 65535 {
		n = 0
	}
	return host, n
}

// replicaMatches reports whether rc is the replica at host:port. A replica
// that announced no listening port matches nothing: it cannot be dialled.
func replicaMatches(rc *replicaConn, host string, port int64) bool {
	h, n := replicaAddr(rc)
	return n != 0 && n == port && strings.EqualFold(h, host)
}

// cmdFailover is FAILOVER [TO host port [FORCE]] [ABORT] [TIMEOUT ms],
// Redis' failoverCommand: it pauses writes and starts a goroutine that
// hands the master role to a caught-up replica.
func cmdFailover(c *Ctx) {
	if c.server.cluster != nil {
		c.Err(errFailoverClust)
		return
	}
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
	if r.failoverActive() || r.isReplica() { // raced past the checks above
		r.fo.mu.Unlock()
		if r.isReplica() {
			c.Err("ERR FAILOVER is not valid when server is a replica.")
		} else {
			c.Err("ERR FAILOVER already in progress.")
		}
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
	// Writes that passed the pause check before it was set may still be
	// executing; the offset is read only once they are done.
	r.fo.mu.Lock()
	endMs := r.fo.endMs
	r.fo.mu.Unlock()
	r.server.drainWrites(endMs)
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
	if r.isReplica() { // a REPLICAOF raced with the start of this failover
		r.abortFailoverLocked("Server became a replica")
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
			if h, n := replicaAddr(rc); n != 0 && rc.ackOffset.Load() == off {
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

// isFailoverTarget reports whether host:port is the running failover's target.
func (r *replication) isFailoverTarget(host, port string) bool {
	r.fo.mu.Lock()
	defer r.fo.mu.Unlock()
	return r.fo.hasHost && r.fo.host == host && strconv.FormatInt(r.fo.port, 10) == port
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

// pausableFlags mark the commands CLIENT PAUSE WRITE and the failover pause
// hold back: writes, may-replicate commands and exclusive ones, which change
// data without being writes (CF.COMPACT).
const pausableFlags = FlagWrite | FlagMayReplicate | FlagExclusive

// execQueuesWrite reports whether the transaction c has queued holds a write
// or may-replicate command, which a failover pause holds back at EXEC.
func execQueuesWrite(c *Client) bool {
	if c.multi == nil {
		return false
	}
	for _, q := range c.multi.cmds {
		if q.cmd.Flags&pausableFlags != 0 {
			return true
		}
	}
	return false
}

// enterWrite is the failover pause gate of a command about to run. A write or
// may-replicate command (an EXEC holding one) marks the client in flight and
// then reads the pause flag; FAILOVER sets the flag and then looks for marked
// clients (drainWrites), so a write either sees the pause and waits, or is
// seen and waited for: none executes unnoticed after the offset is read.
// Blocking commands wait for the pause but are not marked, since they would
// stay marked while blocked. tracked says the client was marked (the caller
// clears it after the command); waited says the command waited for a pause,
// after which the caller repeats its pre-execution checks, since the node may
// now be a replica. Commands from the master link and non-writes pay one
// flag test.
func (s *Server) enterWrite(c *Client, cmd *Command) (tracked, waited bool) {
	if cmd.Flags&(pausableFlags|FlagTxControl) == 0 || c.isMaster {
		return false, false
	}
	if cmd.Flags&pausableFlags == 0 && !(cmd.Name == "exec" && execQueuesWrite(c)) {
		return false, false
	}
	if cmd.Has(FlagBlocking) {
		// callBlocking's loop marks and gates each run of the handler, and
		// can watch the client's socket, CLIENT UNBLOCK and its timeout
		// while it waits.
		return false, false
	}
	for {
		c.inflight.Store(true)
		if !s.failoverPaused.Load() {
			return true, waited
		}
		c.inflight.Store(false)
		waited = true
		s.waitFailoverPause()
		if s.execStopped.Load() {
			return false, waited
		}
	}
}

// drainWrites waits until no client or in-process session is executing a
// write that passed the failover pause check before the pause was set. It
// waits as long as the failover waits: it returns early if the failover ends
// (ABORT) and at endMs, the FAILOVER TIMEOUT deadline in Unix milliseconds
// (0 for none), after which the caller times the failover out or forces it.
// A write that long can still be lost, like a forced failover's.
func (s *Server) drainWrites(endMs int64) {
	s.clientsMu.RLock()
	cs := make([]*Client, 0, len(s.clients)+len(s.sessions))
	for _, c := range s.clients {
		cs = append(cs, c)
	}
	for c := range s.sessions {
		cs = append(cs, c)
	}
	s.clientsMu.RUnlock()
	for _, c := range cs {
		for c.inflight.Load() {
			if s.execStopped.Load() || !s.replication.failoverWaiting() || (endMs != 0 && time.Now().UnixMilli() >= endMs) {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
}

// disconnectBlockedClients unblocks every client blocked on keys with the
// -UNBLOCKED error and closes it after the reply, as Redis does when a node
// becomes a replica (disconnectAllBlockedClients).
func (s *Server) disconnectBlockedClients() {
	s.clientsMu.RLock()
	defer s.clientsMu.RUnlock()
	for _, c := range s.clients {
		if c.blockedNow.Load() {
			select {
			case c.unblockCh <- blockStateChange:
			default:
				// A signal is already queued (CLIENT UNBLOCK): replace it,
				// so the state change is not lost.
				select {
				case <-c.unblockCh:
				default:
				}
				select {
				case c.unblockCh <- blockStateChange:
				default:
				}
			}
		}
	}
}

// holdForFailover holds a blocking write that found the failover pause up,
// without its shard locks, until the pause ends (blockWoken) or the client
// goes away (blockClosed, no reply), is unblocked by CLIENT UNBLOCK, reaches
// its BLOCK timeout, or the node turns replica or shuts down. A command that
// has not run yet (ctx.timeoutReply nil) does not know its timeout, which is
// then honoured only after the pause, and is not reported as blocked, so
// CLIENT UNBLOCK does not see it.
func (s *Server) holdForFailover(c *Client, ctx *Ctx) int {
	known := ctx.timeoutReply != nil
	var timer <-chan time.Time
	if known && ctx.blockTimeout > 0 {
		remaining := ctx.blockTimeout - s.Now().UnixMilli()
		if remaining <= 0 {
			return blockTimeout
		}
		t := time.NewTimer(time.Duration(remaining) * time.Millisecond)
		defer t.Stop()
		timer = t.C
	}
	_ = c.flush()
	closed, stop := s.watchDisconnect(c)
	defer stop()
	if known {
		c.blockedNow.Store(true)
		defer func() {
			c.blockedNow.Store(false)
			select {
			case <-c.unblockCh:
			default:
			}
		}()
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if !s.failoverPaused.Load() {
			// A disconnect seen at the same time wins: no element is popped
			// for a client that has gone. Stop the watcher first, as
			// waitBlocked does, so a close the watcher is still reporting
			// is seen by the check below.
			stop()
			select {
			case <-closed:
				return blockClosed
			default:
			}
			return blockWoken
		}
		if s.execStopped.Load() {
			return blockClosed
		}
		select {
		case <-tick.C:
		case <-timer:
			return blockTimeout
		case how := <-c.unblockCh:
			if known {
				return how
			}
		case <-closed:
			return blockClosed
		case <-s.done:
			return blockClosed
		}
	}
}
