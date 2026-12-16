// Master/replica replication with PSYNC-style partial resync.

package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// Master/replica replication modelled on Redis PSYNC2:
//
//   - The master keeps the propagation stream in one shared block stream
//     (replstream.go) whose retained window is the backlog, and a
//     replication ID + offset. Replicas connect, send REPLCONF and
//     PSYNC <replid> <offset>. If the requested offset is still in the
//     window the master answers +CONTINUE and the replica's writer streams
//     from there (replwriter.go), otherwise +FULLRESYNC followed by a
//     point-in-time snapshot.
//   - Snapshots are produced with copy-on-write, so a full sync never blocks
//     writers on the master.
//   - Replicas apply the stream through the normal dispatcher, forward it
//     verbatim to their own replicas (chained replication) and acknowledge
//     their offset every second (used by WAIT).

const replPingPeriod = 10 * time.Second

// pingFrame and getackFrame are the PING the cron and the REPLCONF GETACK *
// that WAIT append to the replication stream.
var (
	pingFrame   = resp.AppendCommand(nil, []byte("PING"))
	getackFrame = resp.AppendCommandStrings(nil, "REPLCONF", "GETACK", "*")
)

type replication struct {
	server *Server

	mu           sync.Mutex
	replID       string
	replID2      string
	secondOffset int64

	// replica side
	replicaMode atomic.Bool
	masterHost  string
	masterPort  string
	linkUp      atomic.Bool
	linkState   atomic.Value // string
	stopCh      chan struct{}
	// linkDone is closed when the link goroutine started with stopCh has
	// returned, after its applier, reader, workers and ACK goroutine. A new
	// link waits for it before its PSYNC reads the offset, and REPLICAOF
	// waits for it before it replies.
	linkDone     chan struct{}
	masterOffset atomic.Int64
	lastIO       atomic.Int64
	syncing      atomic.Bool
	masterConn   net.Conn
	lastPingOut  time.Time

	// fullSyncNeeded makes the next sync with the master a full resync
	// (PSYNC ? -1). Set when a parallel-apply worker panicked: other
	// workers may have applied commands past the published offset, so a
	// partial resync from it would apply them twice. Cleared when a
	// FULLRESYNC starts.
	fullSyncNeeded atomic.Bool

	// applyMu is held by the replica's applier (replApplier.apply) from the
	// first command of a batch until the batch is published, and by
	// beginSnapshotCut across a snapshot cut that starts a stream consumer,
	// so the cut never sees a command applied to the dataset but not yet
	// counted in the offset.
	// Lock order: applyMu, then the snapshot barrier and shard locks, then
	// propagator.ioMu and propagator.mu.
	applyMu sync.Mutex
	// readTimeout overrides replReadTimeout when non-zero (nanoseconds).
	// Only tests set it, to see the master link time out in seconds.
	readTimeout atomic.Int64
	// keepalive overrides replKeepalivePeriod when non-zero (nanoseconds).
	// Only tests set it.
	keepalive atomic.Int64

	// master side: WAIT parks on ackCh, which notifyAck closes when a
	// replica acknowledges while ackWaiters > 0.
	ackWaiters atomic.Int32
	ackMu      sync.Mutex
	ackCh      chan struct{}

	// fo is the state of FAILOVER (failover.go).
	fo failover
}

// newReplication returns the replication state of s: a master with a fresh
// replication ID and no history.
func newReplication(s *Server) *replication {
	r := &replication{server: s, replID: randomHex(40), secondOffset: -1}
	r.linkState.Store("none")
	return r
}

// randomHex returns n random hexadecimal characters (n/2 random bytes).
func randomHex(n int) string {
	b := make([]byte, n/2)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// isReplica reports whether this node follows a master (REPLICAOF host port).
func (r *replication) isReplica() bool { return r.replicaMode.Load() }

// changeReplID gives this node a new random replication ID.
func (r *replication) changeReplID() {
	r.mu.Lock()
	r.replID = randomHex(40)
	r.mu.Unlock()
}

// backlogBytes is the replication history the backlog retains now (end
// minus the first retained offset), which MEMORY STATS reports as
// replication.backlog like Redis; 0 while there is no replication stream.
func (r *replication) backlogBytes() int64 {
	p := r.server.propagator
	p.lock()
	defer p.unlock()
	if !p.stream.on {
		return 0
	}
	return p.stream.end.Load() - p.stream.first()
}

// stop ends replication at shutdown: it stops the master link, if any,
// without waiting for it, and closes every attached replica.
func (r *replication) stop() {
	r.mu.Lock()
	if r.stopCh != nil {
		close(r.stopCh)
		r.stopCh = nil
	}
	if r.masterConn != nil {
		_ = r.masterConn.Close() // best-effort: cleanup after failure or teardown
	}
	r.mu.Unlock()
	r.closeReplicas()
}

// closeReplicas detaches every attached replica under p.mu and closes the
// links once it is released.
func (r *replication) closeReplicas() {
	p := r.server.propagator
	p.lock()
	reps := p.detachReplicasLocked()
	p.unlock()
	for _, rc := range reps {
		rc.close()
	}
}

// expireBacklog frees the replication stream once no replica has been
// attached for repl-backlog-ttl seconds (now is Unix time). It also gives the
// server a new replication ID, since the history is gone, and clears
// everActive when neither the AOF nor a rewrite needs the serialized path.
// It reports whether it dropped the stream. A replica never expires its
// backlog (it keeps it for promotion), and ttl 0 means never.
func (r *replication) expireBacklog(now int64) bool {
	ttl := r.server.cfg.ReplBacklogTTL.Load()
	if ttl <= 0 || r.isReplica() {
		return false
	}
	p := r.server.propagator
	r.mu.Lock()
	defer r.mu.Unlock()
	p.lock()
	defer p.unlock()
	if !p.stream.on || len(p.replicas) > 0 || now-p.noReplicasSince < ttl {
		return false
	}
	r.replID = randomHex(40)
	r.replID2 = ""
	r.secondOffset = -1
	p.stream.drop()
	if p.aofFile == nil && p.rewrite == nil {
		p.everActive.Store(false)
	}
	return true
}

// cron runs once per second. Only a master PINGs its replicas: a replica
// forwards its master's stream, PINGs included, byte for byte, so that its
// sub-replicas' offsets stay those of the top-level master (Redis'
// replicationFeedSlaves returns early on a replica for the same reason).
func (r *replication) cron() {
	r.expireBacklog(r.server.unixTime.Load())
	p := r.server.propagator
	p.lock()
	if !r.isReplica() && len(p.replicas) > 0 && p.stream.on && !r.failoverWaiting() && time.Since(r.lastPingOut) >= replPingPeriod {
		r.lastPingOut = time.Now()
		p.appendReplicasLocked(pingFrame)
	}
	p.unlock()
	p.stream.wake()
}

// ---- master side ----

// capaCompression is the REPLCONF capability of a replica that can load a
// compressed snapshot and skips blank lines while it waits for one. A master
// with rdbcompression yes compresses a full sync, and any master sends
// keepalives during one, only for a replica that announced it: older
// replicas take a blank line for a bad reply. Redis and older DistCache
// masters ignore capabilities they do not know.
const capaCompression = "dcsnap-compression"

// replKeepalivePeriod is how often a master writes a blank line to a replica
// while it builds that replica's snapshot, as Redis does, so that the wait
// does not run into the replica's link timeout however large the dataset is.
const replKeepalivePeriod = time.Second

// startKeepalive writes a blank line to rc every replKeepalivePeriod, if the
// replica can take them, until stop is called. stop returns once no more will
// be written, so the caller may then send the reply.
func (r *replication) startKeepalive(rc *replicaConn) (stop func()) {
	if !rc.c.replCompress {
		return func() {}
	}
	period := replKeepalivePeriod
	if d := r.keepalive.Load(); d > 0 {
		period = time.Duration(d)
	}
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(period)
		defer t.Stop()
		for {
			select {
			case <-quit:
				return
			case <-t.C:
			}
			rc.c.writeMu.Lock()
			_, err := rc.c.conn.Write([]byte("\n"))
			rc.c.writeMu.Unlock()
			if err != nil {
				return // the write of the snapshot will report it
			}
		}
	}()
	return func() {
		close(quit)
		<-done
	}
}

// cmdReplconf is REPLCONF option value ...: listening-port, ip-address and
// the compression capability are recorded, other capabilities are ignored,
// ACK and FACK record a replica's offset (no reply), and GETACK from the
// master link is answered with an ACK on that link.
func cmdReplconf(c *Ctx) {
	if len(c.Args)%2 != 1 {
		c.SyntaxErr()
		return
	}
	cl := c.client
	for i := 1; i < len(c.Args); i += 2 {
		opt := strings.ToLower(c.Arg(i))
		val := c.Arg(i + 1)
		switch opt {
		case "listening-port":
			cl.replPort = val
		case "ip-address":
			cl.replIP = val
		case "capa":
			if strings.EqualFold(val, capaCompression) {
				cl.replCompress = true
			}
		case "rdb-only", "rdb-filter-only", "rdb-channel":
		case "ack", "fack":
			if cl.replica != nil {
				n, _ := strconv.ParseInt(val, 10, 64)
				cl.replica.recordAck(n)
			}
			return // no reply to ACK
		case "getack":
			if cl.isMaster {
				c.server.replication.sendAck(cl.conn)
			}
			return
		default:
			c.Err("ERR Unrecognized REPLCONF option: " + c.Arg(i))
			return
		}
	}
	c.W.WriteOK()
}

// cmdSync is SYNC and PSYNC replid offset: the connection becomes a replica
// link, which attachReplica serves with a partial resync from the backlog
// or a full sync.
func cmdSync(c *Ctx) {
	cl := c.client
	if cl.isMaster || c.inMulti || c.inScript {
		c.Err("ERR Replica can't interact with the keyspace")
		return
	}
	if cl.viaProtobuf() {
		c.Err(errProtobufReplication)
		return
	}
	replid, off := "?", int64(-1)
	psync := strings.EqualFold(c.Cmd.Name, "psync")
	// PSYNC replid offset FAILOVER: the master hands its role to this node,
	// which must be a replica of the sender (same replication ID).
	if psync && len(c.Args) > 3 && c.Is(3, "failover") {
		r := c.server.replication
		c.server.log.Info("Failover request received", "replid", c.Arg(1))
		if !r.isReplica() {
			c.Err("ERR PSYNC FAILOVER can't be sent to a master.")
			return
		}
		r.mu.Lock()
		match := strings.EqualFold(c.Arg(1), r.replID)
		r.mu.Unlock()
		if !match {
			c.Err("ERR PSYNC FAILOVER replid must match my replid.")
			return
		}
		r.promote(true, nil)
		c.server.log.Info("MASTER MODE enabled (failover request)", "client", cl.addr)
	}
	if c.server.replication.failoverActive() {
		c.Err("NOMASTERLINK Can't SYNC while failing over")
		return
	}
	if psync {
		replid = c.Arg(1)
		n, ok := parseInt(c.Args[2])
		if !ok {
			c.Err(errNotInt)
			return
		}
		off = n
	}
	// Flush pending replies first; from now on the connection carries the
	// replication stream.
	_ = cl.flush()
	rc := newReplicaConn(cl, &c.server.propagator.stream)
	cl.replica = rc
	cl.replicaLink.Store(rc)
	cl.setFixedClass(config.ClassReplica)
	cl.isReplica = true
	c.server.replication.attachReplica(rc, replid, off, psync)
}

// attachReplica serves a PSYNC (psync true) or legacy SYNC request on rc:
// a partial resync from the stream's window when possible, otherwise a full
// resync. Like Redis, only PSYNC clients get the +FULLRESYNC line before the
// snapshot. Either way rc's writer then streams from its cursor.
func (r *replication) attachReplica(rc *replicaConn, replid string, off int64, psync bool) {
	s := r.server
	p := s.propagator
	go rc.writeLoop()
	// Partial resync attempt. replication.mu is held across the check (it
	// orders before p.mu), so the ids read here are current when the cursor
	// is taken. discardHistory and expireBacklog change the ids under
	// replication.mu; discardHistory resets the stream later under p.mu
	// alone, so a PSYNC that slips into that gap is attached to the old
	// stream and then closed by the detach that precedes the reset.
	r.mu.Lock()
	id, id2, second := r.replID, r.replID2, r.secondOffset
	preamble := []byte("+CONTINUE " + id + "\r\n")
	p.lock()
	if p.stream.on && off > 0 && (replid == id || (replid == id2 && off <= second)) {
		// PSYNC offsets are 1-based: off is the first byte wanted.
		if cur, ok := p.stream.cursorAt(off - 1); ok {
			rc.cur = cur
			rc.sent.Store(cur.pos)
			rc.preamble = preamble
			p.addReplicaLocked(rc)
			p.unlock()
			r.mu.Unlock()
			rc.state.Store("online")
			close(rc.ready)
			s.stats.syncPartialOK.Add(1)
			s.log.Info("partial resynchronization accepted", "replica", rc.c.addr, "offset", off)
			return
		}
	}
	p.unlock()
	r.mu.Unlock()
	if replid != "?" {
		s.stats.syncPartialErr.Add(1)
	}
	// Full resync with a copy-on-write snapshot.
	s.stats.syncFull.Add(1)
	var startOff int64
	var cutErr error
	var buf bytes.Buffer
	compress := s.cfg.RDBCompression.Load() && rc.c.replCompress
	stopKeepalive := r.startKeepalive(rc)
	err := s.writeSnapshot(&buf, compress, func() {
		p.lock()
		p.everActive.Store(true)
		p.startDrainer()
		if !p.stream.on {
			p.stream.reset(p.offset)
		}
		p.lastDB = -1
		startOff = p.offset
		// Invariant: while the stream is on, p.offset == stream.end, so
		// the cursor at startOff always exists.
		cur, ok := p.stream.cursorAt(startOff)
		if !ok {
			cutErr = fmt.Errorf("replication stream does not hold offset %d (end %d)", startOff, p.stream.end.Load())
			p.unlock()
			return
		}
		rc.cur = cur
		rc.sent.Store(startOff)
		p.addReplicaLocked(rc)
		p.unlock()
	})
	stopKeepalive()
	if err == nil {
		err = cutErr
	}
	if err != nil {
		s.log.Warn("full sync snapshot failed", "err", err)
		r.removeReplica(rc)
		rc.close()
		return
	}
	// The replica is in p.replicas now, so expireBacklog can no longer
	// change the id; an expiry between the first read and the cut did.
	r.mu.Lock()
	id = r.replID
	r.mu.Unlock()
	rc.state.Store("send_bulk")
	header := fmt.Sprintf("$%d\r\n", buf.Len())
	if psync {
		header = fmt.Sprintf("+FULLRESYNC %s %d\r\n", id, startOff) + header
	}
	rc.c.writeMu.Lock()
	_, err = rc.c.conn.Write([]byte(header))
	if err == nil {
		_, err = rc.c.conn.Write(buf.Bytes())
	}
	rc.c.writeMu.Unlock()
	if err != nil {
		r.removeReplica(rc)
		rc.close()
		return
	}
	rc.state.Store("online")
	close(rc.ready)
	s.log.Info("synchronization with replica succeeded", "replica", rc.c.addr, "bytes", buf.Len())
}

// removeReplica marks rc dead and detaches it from the propagator.
func (r *replication) removeReplica(rc *replicaConn) {
	// Mark it dead first (atomic, no lock): once it is out of p.replicas an
	// expiry may drop the stream and a full sync may reset it at the same
	// offset, and a live writer must not follow its old cursor into that.
	rc.dead.Store(true)
	p := r.server.propagator
	p.lock()
	p.removeReplicaLocked(rc)
	p.unlock()
}

// serveReplica keeps reading REPLCONF ACKs from a replica connection.
func (r *replication) serveReplica(c *Client) {
	rc := c.replica
	defer func() {
		r.removeReplica(rc)
		rc.close()
	}()
	for {
		args, err := c.reader.ReadCommand()
		if err != nil {
			return
		}
		if len(args) >= 3 && strings.EqualFold(string(args[0]), "replconf") && strings.EqualFold(string(args[1]), "ack") {
			n, _ := strconv.ParseInt(string(args[2]), 10, 64)
			rc.recordAck(n)
		}
	}
}

// waitReplicas implements WAIT.
func (r *replication) waitReplicas(n int, timeoutMs int64) int {
	p := r.server.propagator
	p.lock()
	target := p.offset
	reps := make([]*replicaConn, 0, len(p.replicas))
	for rc := range p.replicas {
		reps = append(reps, rc)
	}
	if len(reps) > 0 && target > 0 && p.stream.on {
		p.appendReplicasLocked(getackFrame)
	}
	p.unlock()
	p.stream.wake()
	count := func() int {
		k := 0
		for _, rc := range reps {
			if rc.ackOffset.Load() >= target {
				k++
			}
		}
		return k
	}
	var timeout <-chan time.Time
	if timeoutMs > 0 {
		t := time.NewTimer(time.Duration(timeoutMs) * time.Millisecond)
		defer t.Stop()
		timeout = t.C
	}
	r.ackWaiters.Add(1)
	defer r.ackWaiters.Add(-1)
	for {
		// Take the channel before counting: an ack stored after the count
		// closes this channel, so it is never missed.
		ch := r.ackChan()
		k := count()
		if k >= n || len(reps) == 0 {
			return k
		}
		select {
		case <-r.server.done:
			return k
		case <-timeout:
			return count()
		case <-ch:
		}
	}
}

// ackChan returns the channel the next acknowledgement closes.
func (r *replication) ackChan() <-chan struct{} {
	r.ackMu.Lock()
	defer r.ackMu.Unlock()
	if r.ackCh == nil {
		r.ackCh = make(chan struct{})
	}
	return r.ackCh
}

// notifyAck wakes every WAIT after a replica acknowledged. Without a waiting
// WAIT it costs one atomic load.
func (r *replication) notifyAck() {
	if r.ackWaiters.Load() == 0 {
		return
	}
	r.ackMu.Lock()
	if r.ackCh != nil {
		close(r.ackCh)
		r.ackCh = nil
	}
	r.ackMu.Unlock()
}

// ---- replica side ----

// cmdReplicaOf is REPLICAOF (and SLAVEOF) host port, or NO ONE to promote
// this node to a master. Outside EXEC it replies only once the old master
// link has stopped.
func cmdReplicaOf(c *Ctx) {
	s := c.server
	if s.cluster != nil {
		c.Err(errReplicaOfClust)
		return
	}
	// Inside EXEC the transaction may hold shard locks the old link's
	// applier waits for, so the command does not wait for that link to
	// stop; a new link still waits before its PSYNC. Nor does a REPLICAOF
	// that arrives on the master link itself: that link's applier is the
	// one running it, so waiting for the link would wait for itself.
	wait := !c.inMulti && !c.isMaster
	// The check takes the lock FAILOVER starts under. The role change must
	// not hold it: it can wait for a link whose applier runs a REPLICAOF
	// of its own. A FAILOVER that starts in between ends itself, since it
	// finds the node a replica (updateFailoverStatus).
	fo := &s.replication.fo
	fo.mu.Lock()
	active := s.replication.failoverActive()
	fo.mu.Unlock()
	if active {
		c.Err("ERR REPLICAOF not allowed while failing over.")
		return
	}
	// A REPLICAOF from the master link acts only while that link is the
	// current one (promote and startReplica check under r.mu).
	from := c.client.linkStop
	if c.Is(1, "no") && c.Is(2, "one") {
		if s.replication.isReplica() {
			s.replication.promote(wait, from)
		}
		c.W.WriteOK()
		return
	}
	if _, err := strconv.Atoi(c.Arg(2)); err != nil {
		c.Err("ERR Invalid master port")
		return
	}
	// REPLICAOF to the master already followed restarts the link (a way to
	// force a resync) but, like Redis, which does nothing then, does not
	// disconnect blocked clients.
	r := s.replication
	same := false
	if r.isReplica() {
		r.mu.Lock()
		p1, _ := strconv.Atoi(r.masterPort)
		p2, _ := strconv.Atoi(c.Arg(2))
		same = strings.EqualFold(r.masterHost, c.Arg(1)) && p1 == p2
		r.mu.Unlock()
	}
	r.startReplicaLink(c.Arg(1), c.Arg(2), wait, from, !same)
	c.W.WriteSimple("OK")
}

// promote turns a replica into a master (REPLICAOF NO ONE). The former
// master's id becomes replid2, so siblings can continue with PSYNC, and the
// repl-backlog-ttl clock restarts, as in Redis replicationUnsetMaster:
// otherwise a node whose last replica left long ago would free its backlog,
// and replid2 with it, at the next cron tick.
//
// With wait, promote first waits, outside r.mu, for the master link to stop
// (at most the batch its applier is on), so nothing from the old master is
// applied after the caller replies, and replid2's offset covers everything
// applied. Without wait (REPLICAOF inside EXEC) the link may still apply
// that batch afterwards; secondOffset is then lower than it could be, which
// only makes a sibling's PSYNC fall back to a full resync sooner. If another
// REPLICAOF started a new link meanwhile, that one wins and promote does
// nothing more.
//
// from is the stop channel of the link a REPLICAOF arrived on, or nil for a
// command from a user. If it is no longer the current link's (r.stopCh), the
// master that sent it was already replaced, and promote does nothing.
func (r *replication) promote(wait bool, from chan struct{}) {
	r.mu.Lock()
	if from != nil && r.stopCh != from {
		r.mu.Unlock()
		return
	}
	if r.stopCh != nil {
		close(r.stopCh)
		r.stopCh = nil
	}
	if r.masterConn != nil {
		_ = r.masterConn.Close() // best-effort: cleanup after failure or teardown
	}
	if done := r.linkDone; wait && done != nil {
		r.mu.Unlock()
		<-done
		r.mu.Lock()
		if r.stopCh != nil || !r.replicaMode.Load() {
			// A new link started, or a concurrent REPLICAOF NO ONE
			// already promoted: promoting again would replace replid2
			// with that promotion's id.
			r.mu.Unlock()
			return
		}
	}
	r.replID2 = r.replID
	r.secondOffset = r.server.propagator.offsetValue() + 1
	r.replID = randomHex(40)
	p := r.server.propagator
	p.lock()
	p.noReplicasSince = time.Now().Unix()
	p.unlock()
	r.replicaMode.Store(false) // under r.mu: the recheck above reads it
	r.mu.Unlock()
	r.linkUp.Store(false)
	r.server.log.Info("MASTER MODE enabled")
}

// offsetValue returns the replication offset under the propagator lock.
func (p *propagator) offsetValue() int64 {
	p.lock()
	defer p.unlock()
	return p.offset
}

// startReplica makes this node a replica of host:port: it stops the current
// master link, if any, and starts a new one. The new link waits for the old
// one to return before it dials, so its PSYNC offset counts everything the
// old applier applied and nothing is applied twice. With wait, startReplica
// itself also waits for the old link (at most the batch its applier is on)
// before it returns.
//
// from is as in promote: a REPLICAOF from a replaced master link is ignored.
func (r *replication) startReplica(host, port string, wait bool, from chan struct{}) {
	r.startReplicaLink(host, port, wait, from, true)
}

// startReplicaLink is startReplica; unblock says whether clients blocked on
// keys are disconnected (not when the master is unchanged).
func (r *replication) startReplicaLink(host, port string, wait bool, from chan struct{}, unblock bool) {
	r.mu.Lock()
	if from != nil && r.stopCh != from {
		r.mu.Unlock()
		return
	}
	if r.stopCh != nil {
		close(r.stopCh)
	}
	if r.masterConn != nil {
		_ = r.masterConn.Close() // best-effort: cleanup after failure or teardown
	}
	prev := r.linkDone
	stop, done := make(chan struct{}), make(chan struct{})
	r.stopCh, r.linkDone = stop, done
	r.masterHost, r.masterPort = host, port
	// Under r.mu, so the last REPLICAOF to take it decides the role: a
	// promote that runs while this one waits for prev is not undone.
	r.replicaMode.Store(true)
	r.linkUp.Store(false)
	r.linkState.Store("connect")
	r.mu.Unlock()
	// Clients blocked as a master would be served by replicated pushes.
	if unblock {
		r.server.disconnectBlockedClients()
	}
	if wait && prev != nil {
		<-prev
	}
	// Disconnect our own replicas: they must resync with the new history.
	r.closeReplicas()
	r.server.log.Info("connecting to MASTER", "host", host, "port", port)
	go func() {
		defer close(done)
		if prev != nil {
			<-prev
		}
		r.linkLoop(host, port, stop)
	}()
}

// linkLoop keeps a master link to host:port: it runs syncOnce, and retries
// a second after each failure, until stop is closed.
func (r *replication) linkLoop(host, port string, stop chan struct{}) {
	for {
		select {
		case <-stop:
			return
		default:
		}
		err := r.syncOnce(host, port, stop)
		r.linkUp.Store(false)
		select {
		case <-stop:
			return
		default:
		}
		if err != nil {
			r.server.log.Warn("replication link error, retrying", "err", err)
		}
		r.linkState.Store("connect")
		select {
		case <-stop:
			return
		case <-time.After(time.Second):
		}
	}
}

// readSyncLine reads the next line a master sends while preparing a full
// sync, skipping its blank keepalive lines. Each line moves the deadline of
// conn forward, so the wait is bounded by the master's silence, not by how
// long its snapshot takes.
func (r *replication) readSyncLine(conn net.Conn, br *resp.Reader) (string, error) {
	for {
		line, err := br.ReadLine()
		if err != nil {
			return "", err
		}
		_ = conn.SetDeadline(time.Now().Add(r.linkTimeout()))
		if line != "" {
			return line, nil
		}
	}
}

// sendCmd writes args as a command on conn and returns the reply line read
// from br (handshake use only).
func (r *replication) sendCmd(conn net.Conn, br *resp.Reader, args ...string) (string, error) {
	if _, err := conn.Write(resp.AppendCommandStrings(nil, args...)); err != nil {
		return "", err
	}
	line, err := br.ReadLine()
	if err != nil {
		return "", err
	}
	return line, nil
}

// maxFullSyncBytes bounds the snapshot length a master may announce for a
// full sync (1 TiB). Larger, negative or unparsable lengths fail the sync.
const maxFullSyncBytes = 1 << 40

// fullSyncChunk is the copy buffer size for streaming a full-sync payload to
// its temp file.
const fullSyncChunk = 64 * 1024

// syncHook, when non-nil, runs at the start of every syncOnce. Tests use it
// to make the link goroutine panic; it is nil in production.
var syncHook func()

// syncOnce runs one syncWithMaster attempt and turns a panic in it into an
// error, logging the panic with its stack, so a malicious or broken master
// cannot crash the replica. The connection is closed by syncOverConn's
// deferred cleanup while the panic unwinds; linkLoop then retries.
func (r *replication) syncOnce(host, port string, stop chan struct{}) (err error) {
	defer func() {
		if p := recover(); p != nil {
			r.server.log.Error("replication link panicked", "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			err = fmt.Errorf("replication link panic: %v", p)
		}
	}()
	if h := syncHook; h != nil {
		h()
	}
	return r.syncWithMaster(host, port, stop)
}

// syncWithMaster dials the master at host:port and runs the replication
// protocol on that connection until it fails or stop is closed. Closing stop
// also cancels the dial, so REPLICAOF, which waits for the old link, does
// not wait out the dial timeout of an unreachable master.
func (r *replication) syncWithMaster(host, port string, stop chan struct{}) error {
	ctx, cancel := context.WithCancel(context.Background())
	dialed := make(chan struct{})
	go func() {
		select {
		case <-stop:
			cancel()
		case <-dialed:
		}
	}()
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if err == nil && r.server.cfg.TLS().Replication {
		// tls-replication: the master is reached on its tls-port and its
		// certificate chain is checked against the CA (see dialTLS).
		conn, err = r.server.dialTLS(ctx, conn, r.linkTimeout())
	}
	close(dialed)
	cancel()
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.masterConn = conn
	r.mu.Unlock()
	return r.syncOverConn(conn, stop)
}

// syncOverConn runs the replica side of the replication protocol on an
// established master connection: handshake, PSYNC, full sync or partial
// resync, then the command stream. It closes conn before returning, and also
// when stop is closed. Every length the master sends is bounded.
func (r *replication) syncOverConn(conn net.Conn, stop chan struct{}) error {
	defer func() { _ = conn.Close() }() // best-effort: read-only or teardown
	defer r.syncing.Store(false)
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-stop:
		case <-done:
		}
		_ = conn.Close() // best-effort: cleanup after failure or teardown
	}()
	r.linkState.Store("handshake")
	_ = conn.SetDeadline(time.Now().Add(r.linkTimeout()))
	lr := &linkReader{r: conn}
	br := resp.NewReader(lr, replReadBufSize)
	br.MaxBulkLen = r.server.cfg.ProtoMaxBulkLen.Load()
	br.MaxMultiBulk = resp.DefaultMaxMultiBulk
	if pass := r.server.cfg.MasterAuth(); pass != "" {
		// AUTH masteruser masterauth when masteruser is set (Redis 6+),
		// else the one-argument form for the default user.
		auth := []string{"AUTH", pass}
		if mu := r.server.cfg.MasterUser(); mu != "" {
			auth = []string{"AUTH", mu, pass}
		}
		line, err := r.sendCmd(conn, br, auth...)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(line, "+") {
			return errors.New("master AUTH failed: " + line)
		}
	}
	line, err := r.sendCmd(conn, br, "PING")
	if err != nil {
		return err
	}
	if strings.HasPrefix(line, "-NOAUTH") {
		return errors.New("master requires authentication (set masterauth)")
	}
	if _, err := r.sendCmd(conn, br, "REPLCONF", "listening-port", strconv.Itoa(r.server.replListeningPort())); err != nil {
		return err
	}
	if _, err := r.sendCmd(conn, br, "REPLCONF", "capa", "eof", "capa", "psync2", "capa", capaCompression); err != nil {
		return err
	}
	r.mu.Lock()
	cachedID := r.replID
	r.mu.Unlock()
	cachedOff := r.server.propagator.offsetValue()
	psyncID, psyncOff := "?", "-1"
	failover := r.failoverInProgress()
	if failover {
		// A REPLICAOF that slipped in may have pointed the link elsewhere:
		// FAILOVER is only sent to its target.
		r.mu.Lock()
		h, p := r.masterHost, r.masterPort
		r.mu.Unlock()
		if !r.isFailoverTarget(h, p) {
			r.clearFailoverState()
			failover = false
		}
	}
	// A failover always offers this node's own history, like Redis, which
	// caches itself as the master: the target must see the matching ID.
	if failover || ((r.masterOffset.Load() > 0 || cachedOff > 0) && !r.fullSyncNeeded.Load()) {
		psyncID = cachedID
		psyncOff = strconv.FormatInt(cachedOff+1, 10)
	}
	if failover {
		// Only a failed write aborts the failover; a lost reply retries.
		if _, err := conn.Write(resp.AppendCommandStrings(nil, "PSYNC", psyncID, psyncOff, "FAILOVER")); err != nil {
			r.abortFailover("Write error to failover target")
			return err
		}
		line, err = r.readSyncLine(conn, br)
	} else if _, err = conn.Write(resp.AppendCommandStrings(nil, "PSYNC", psyncID, psyncOff)); err == nil {
		line, err = r.readSyncLine(conn, br)
	}
	if err != nil {
		return err
	}
	if failover {
		// Redis expects +CONTINUE but accepts a full resync too; anything
		// else means the target refused to take over.
		if strings.HasPrefix(line, "+CONTINUE") || strings.HasPrefix(line, "+FULLRESYNC") {
			r.clearFailoverState()
		} else {
			r.abortFailover("Failover target rejected psync request")
			return errors.New("failover target rejected PSYNC: " + line)
		}
	}
	r.syncing.Store(true)
	switch {
	case strings.HasPrefix(line, "+FULLRESYNC"):
		f := strings.Fields(line)
		if len(f) != 3 {
			return errors.New("bad FULLRESYNC reply: " + line)
		}
		off, _ := strconv.ParseInt(f[2], 10, 64)
		r.linkState.Store("sync")
		// The dataset is about to be replaced: whatever happens next, our
		// old history no longer describes it.
		r.discardHistory()
		// From here a failed load retries with PSYNC ? -1 anyway, since
		// discardHistory reset the offset.
		r.fullSyncNeeded.Store(false)
		hdr, err := r.readSyncLine(conn, br)
		if err != nil {
			return err
		}
		// A large payload takes longer than one timeout: every piece that
		// arrives moves the deadline forward.
		path, n, err := r.receiveFullSync(br, hdr, func() {
			_ = conn.SetDeadline(time.Now().Add(r.linkTimeout()))
		})
		if err != nil {
			return err
		}
		if err := r.loadFromMasterFile(path); err != nil {
			return err
		}
		r.mu.Lock()
		r.replID = f[1]
		r.replID2 = ""
		r.secondOffset = -1
		r.mu.Unlock()
		p := r.server.propagator
		// A sub-replica that attached during the load follows the old
		// stream: close it before the stream restarts at off.
		p.lock()
		reps := p.detachReplicasLocked()
		p.offset = off
		p.lastDB = -1
		if p.stream.on {
			p.stream.reset(off)
		}
		p.unlock()
		for _, rc := range reps {
			rc.close()
		}
		r.masterOffset.Store(off)
		if err := r.rewriteAOFAfterSync(); err != nil {
			return err
		}
		r.server.log.Info("MASTER <-> REPLICA sync: finished with success", "bytes", n)
	case strings.HasPrefix(line, "+CONTINUE"):
		f := strings.Fields(line)
		if len(f) == 2 && f[1] != cachedID {
			r.mu.Lock()
			r.replID2 = cachedID
			r.secondOffset = cachedOff + 1
			r.replID = f[1]
			r.mu.Unlock()
		}
		r.server.log.Info("MASTER <-> REPLICA sync: partial resynchronization accepted")
	default:
		return errors.New("unexpected PSYNC reply: " + line)
	}
	r.syncing.Store(false)
	r.linkUp.Store(true)
	r.linkState.Store("connected")
	r.lastIO.Store(time.Now().Unix())
	_ = conn.SetDeadline(time.Time{})
	return r.streamFromMaster(conn, br, lr, stop)
}

// receiveFullSync reads a full-sync payload announced by the bulk header hdr
// ("$<n>") from br into <dir>/temp-replsync-<pid>.dcs (mode 0600, dataFileMode), copying in
// chunks of at most 64 KiB so nothing allocates the announced length. The
// length must be in [0, maxFullSyncBytes]. progress is called before each
// read. It returns the file's path and the payload length; on any error the
// file is removed.
func (r *replication) receiveFullSync(br *resp.Reader, hdr string, progress func()) (path string, n int64, err error) {
	if !strings.HasPrefix(hdr, "$") {
		return "", 0, errors.New("bad bulk header: " + hdr)
	}
	n, perr := strconv.ParseInt(hdr[1:], 10, 64)
	if perr != nil || n < 0 || n > maxFullSyncBytes {
		return "", 0, fmt.Errorf("bad full sync length: %q", hdr[1:])
	}
	path = filepath.Join(r.server.cfg.Dir, fmt.Sprintf("temp-replsync-%d.dcs", os.Getpid()))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, dataFileMode)
	if err != nil {
		return "", 0, fmt.Errorf("creating full sync temp file: %w", err)
	}
	defer func() {
		if cerr := f.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("writing full sync temp file: %w", cerr)
		}
		if err != nil {
			_ = os.Remove(path) // best-effort: discard the partial payload
			path = ""
		}
	}()
	buf := make([]byte, fullSyncChunk)
	src := br.Underlying()
	for remaining := n; remaining > 0; {
		chunk := buf
		if remaining < int64(len(chunk)) {
			chunk = chunk[:remaining]
		}
		progress()
		got, rerr := src.Read(chunk)
		if _, err = f.Write(chunk[:got]); err != nil {
			return path, n, fmt.Errorf("writing full sync temp file: %w", err)
		}
		remaining -= int64(got)
		if rerr != nil && remaining > 0 {
			if errors.Is(rerr, io.EOF) {
				rerr = io.ErrUnexpectedEOF
			}
			return path, n, fmt.Errorf("reading full sync payload: %w", rerr)
		}
	}
	return path, n, nil
}

// loadFromMasterFile replaces the dataset with the snapshot in the file at
// path, decoding it with the validating snapshot decoder, and removes the
// file when it returns. If decoding fails the replica is left with an empty
// dataset, as Redis does, and the error is returned so linkLoop logs it and
// retries. A snapshot with state of a module this server does not have is
// refused before the dataset is touched: every retry would fail the same way,
// and a save of the emptied dataset would destroy the replica's own copy.
func (r *replication) loadFromMasterFile(path string) error {
	// The file holds a full copy of the dataset: remove it as soon as the
	// load ends, whether it succeeds, fails or panics (after f is closed).
	defer func() { _ = os.Remove(path) }() // best-effort: the temp file is no longer needed
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("opening full sync temp file: %w", err)
	}
	defer func() { _ = f.Close() }() // best-effort: read-only
	s := r.server
	if err := s.checkModuleAux(bufio.NewReader(f)); err != nil {
		return fmt.Errorf("loading full sync payload: %w", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewinding full sync temp file: %w", err)
	}
	s.keyspace.HoldSnapshots()
	defer s.keyspace.ReleaseSnapshots()
	s.keyspace.LockAll(true)
	defer s.keyspace.UnlockAll(true)
	// Runs before the shard locks are released, also when loading panics.
	defer func() {
		s.watches.touchDB(-1)
		s.trackFlush()
		s.blocker.signalAll()
	}()
	s.keyspace.FlushAll()
	_, err = s.loadSnapshot(bufio.NewReaderSize(f, fullSyncChunk))
	if err != nil {
		s.keyspace.FlushAll()
		s.resetModuleStates()
		err = fmt.Errorf("loading full sync payload: %w", err)
	}
	return err
}

// discardHistory forgets this node's replication history when a full sync
// from its master starts, as Redis does (disconnectSlaves,
// freeReplicationBacklog, no cached master): it takes a fresh replication ID,
// drops replID2, resets the offset and empties the backlog, and disconnects
// its own replicas. A sub-replica's PSYNC with the old ID then gets a full
// resync, and if the load fails this node's retry sends PSYNC ? -1.
func (r *replication) discardHistory() {
	r.mu.Lock()
	r.replID = randomHex(40)
	r.replID2 = ""
	r.secondOffset = -1
	r.mu.Unlock()
	r.masterOffset.Store(0)
	p := r.server.propagator
	p.lock()
	reps := p.detachReplicasLocked()
	p.offset = 0
	p.lastDB = -1
	if p.stream.on {
		p.stream.reset(0)
	}
	p.unlock()
	for _, rc := range reps {
		rc.close()
	}
}

// rewriteAOFAfterSync rewrites the AOF from the dataset just loaded from the
// master, like Redis' restartAOFAfterSYNC: the old file only holds this
// node's pre-sync history, so without it a restart would lose the synced
// data. It runs before streaming starts, so the master's stream follows the
// new preamble.
func (r *replication) rewriteAOFAfterSync() error {
	s := r.server
	if !s.cfg.AppendOnly.Load() {
		return nil
	}
	// A rewrite already running snapshotted the pre-sync dataset; let it
	// finish and rewrite again.
	for s.aofRewriting.Load() {
		time.Sleep(10 * time.Millisecond)
	}
	if err := s.rewriteAOF(); err != nil {
		return fmt.Errorf("rewriting AOF after full sync: %w", err)
	}
	return nil
}

// ackMu serializes the REPLCONF ACK writes of a link's ACK goroutine and
// its applier (GETACK).
var ackMu sync.Mutex

// sendAck writes REPLCONF ACK <offset> on conn, the connection of the master
// link the caller belongs to, never the current r.masterConn: a link that
// is stopping must not acknowledge on its successor's connection. The write
// has a deadline of linkTimeout (replReadTimeout, 60 s, unless a test
// overrides it), the same bound the link allows a silent master, so a master
// that stopped reading cannot hold the link's teardown, which waits for the
// ACK goroutine. Errors are ignored: the read side ends a dead link.
func (r *replication) sendAck(conn net.Conn) {
	if conn == nil || !r.linkUp.Load() {
		return
	}
	off := r.server.propagator.offsetValue()
	ackMu.Lock()
	_ = conn.SetWriteDeadline(time.Now().Add(r.linkTimeout()))
	_, _ = conn.Write(resp.AppendCommandStrings(nil, "REPLCONF", "ACK", strconv.FormatInt(off, 10)))
	ackMu.Unlock()
}

// Replica read side of the master link.
const (
	// replReadBufSize is the replica's read buffer on the master link. One
	// buffer's worth of commands is applied and published as one batch.
	replReadBufSize = 256 << 10
	// replReadTimeout is how long the replica waits for anything (commands
	// or the master's PINGs) from its master before it drops the link.
	replReadTimeout = 60 * time.Second
)

// linkTimeout returns how long the replica waits for input from its master
// before it drops the link: replReadTimeout unless a test overrides it.
func (r *replication) linkTimeout() time.Duration {
	if d := r.readTimeout.Load(); d > 0 {
		return time.Duration(d)
	}
	return replReadTimeout
}

// linkReader is the replica's reader on the master link. It counts the
// network reads it starts and finishes, so the ACK goroutine can tell
// whether the stream reader is waiting for the master (an odd count) and
// whether input arrived since it last looked, without a clock read or a
// deadline update per read or per command.
type linkReader struct {
	r io.Reader
	// reads is incremented when a read starts and again when it returns.
	reads atomic.Uint64
}

// Read reads from the connection, counting the read's start and end.
func (lr *linkReader) Read(b []byte) (int, error) {
	lr.reads.Add(1)
	n, err := lr.r.Read(b)
	lr.reads.Add(1)
	return n, err
}

// Command names the replica's stream reader and applier compare against
// without allocating.
var (
	bPing     = []byte("PING")
	bReplconf = []byte("REPLCONF")
	bGetack   = []byte("GETACK")
)

// newMasterClient returns a client that runs commands from the master on
// conn: authenticated, flagged isMaster, with a reply writer that discards
// and no reader, since the stream is read on another goroutine and nothing
// on the apply path may touch it. The applier and each parallel-apply worker
// have their own. Its command statistics are gathered in applyStats, which
// the applier flushes when it publishes a batch and a worker at the end of
// each run.
func (r *replication) newMasterClient(conn net.Conn) *Client {
	mc := &Client{s: r.server, conn: conn, isMaster: true, proto: 2, unblockCh: make(chan int, 1), created: time.Now(), authed: true,
		applyStats: &applyStats{}}
	mc.writer = resp.NewWriter(nil, 2)
	mc.name.Store("")
	mc.libName.Store("")
	mc.libVer.Store("")
	mc.setLastCmd("")
	mc.addr = conn.RemoteAddr().String()
	return mc
}

// streamFromMaster applies the master's command stream until the link fails
// or stop is closed (which closes conn). A reader goroutine (readStream)
// parses the stream into batches and an applier on this goroutine
// (replApplier) applies them in master order, publishing each with one
// feedApplied call; see replapply.go. The batches are those the loop has
// always had, so offsets, ACKs and the forwarded bytes do not change. When
// the applier returns, after the reader's error or a panic that syncOnce
// recovers, the commands already applied are published (a partial resync
// must not resend them), applyMu is released, and the reader and the ACK
// goroutine and the parallel-apply workers have exited before
// streamFromMaster returns.
//
// The read deadline is kept by the 1 Hz ACK goroutine from lr's read count
// and the applier's batch count: it is pushed forward while no read is in
// progress (the reader is parsing or waiting for a free batch), while input
// keeps arriving, and while the applier is busy or has been since the last
// tick (however long one command or batch takes), and left alone while one
// read waits with nothing left to apply, so the link drops only after
// linkTimeout without input from the master.
func (r *replication) streamFromMaster(conn net.Conn, br *resp.Reader, lr *linkReader, stop chan struct{}) error {
	mc := r.newMasterClient(conn)
	mc.linkStop = stop
	pl := newReplPipeline()
	timeout := r.linkTimeout()
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	ackStop, ackDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ackDone)
		t := time.NewTicker(time.Second)
		defer t.Stop()
		seen, seenApply := lr.reads.Load(), pl.applying.Load()
		for {
			select {
			case <-ackStop:
				return
			case <-stop:
				return
			case <-t.C:
				r.sendAck(conn)
				// Re-arm unless the same read has been waiting since the
				// last tick with nothing applied meanwhile: an even read
				// count means no read is in progress, a changed one that
				// input arrived, an odd or changed batch count that the
				// replica is (or was) behind on its own. A waiting read is
				// armed at most a tick after the applier went idle, so a
				// silent master still times out.
				n, a := lr.reads.Load(), pl.applying.Load()
				if n%2 == 0 || n != seen || a%2 == 1 || a != seenApply {
					seen, seenApply = n, a
					_ = conn.SetReadDeadline(time.Now().Add(timeout))
				}
			}
		}
	}()
	go r.readStream(pl, br)
	ap := &replApplier{r: r, mc: mc, pl: pl, stop: stop}
	defer func() {
		if ap.b != nil {
			ap.publish()
		}
		// The workers are idle here: the applier waits for them before
		// it runs anything itself, returns or panics.
		ap.stopWorkers()
		// Stop the reader: it returns once it sees quit, or once its
		// pending read fails on the expired deadline. The ACK goroutine
		// goes first so it cannot re-arm that deadline.
		close(pl.quit)
		close(ackStop)
		<-ackDone
		_ = conn.SetReadDeadline(time.Unix(1, 0))
		<-pl.done
	}()
	return ap.run()
}

// writeRole writes the ROLE reply: the master link's state and offset on a
// replica, the offset and attached replicas on a master.
func (r *replication) writeRole(c *Ctx) {
	if r.isReplica() {
		state := r.linkState.Load().(string)
		port, _ := strconv.Atoi(r.masterPort)
		c.W.WriteArrayLen(5)
		c.W.WriteBulkString("slave")
		c.W.WriteBulkString(r.masterHost)
		c.W.WriteInt(int64(port))
		c.W.WriteBulkString(state)
		c.W.WriteInt(r.server.propagator.offsetValue())
		return
	}
	p := r.server.propagator
	p.lock()
	off := p.offset
	var reps []*replicaConn
	for rc := range p.replicas {
		reps = append(reps, rc)
	}
	p.unlock()
	c.W.WriteArrayLen(3)
	c.W.WriteBulkString("master")
	c.W.WriteInt(off)
	c.W.WriteArrayLen(len(reps))
	for _, rc := range reps {
		host, _, _ := net.SplitHostPort(rc.c.addr)
		c.W.WriteArrayLen(3)
		c.W.WriteBulkString(host)
		c.W.WriteBulkString(rc.port)
		c.W.WriteBulkString(strconv.FormatInt(rc.ackOffset.Load(), 10))
	}
}

// infoSection returns INFO's # Replication section.
func (r *replication) infoSection() string {
	var b strings.Builder
	b.WriteString("# Replication\r\n")
	p := r.server.propagator
	p.lock()
	off := p.offset
	var reps []*replicaConn
	for rc := range p.replicas {
		reps = append(reps, rc)
	}
	var blFirst, blHist, blSize int64
	blOn := p.stream.on
	if blOn {
		blFirst = p.stream.first() + 1 // 1-based, like Redis
		blHist = p.stream.end.Load() - p.stream.first()
		blSize = p.backlogLimit()
	}
	p.unlock()
	r.mu.Lock()
	id, id2, second := r.replID, r.replID2, r.secondOffset
	r.mu.Unlock()
	if id2 == "" {
		id2 = strings.Repeat("0", 40)
	}
	if r.isReplica() {
		link := "down"
		if r.linkUp.Load() {
			link = "up"
		}
		fmt.Fprintf(&b, "role:slave\r\nmaster_host:%s\r\nmaster_port:%s\r\nmaster_link_status:%s\r\n", r.masterHost, r.masterPort, link)
		fmt.Fprintf(&b, "master_last_io_seconds_ago:%d\r\nmaster_sync_in_progress:%d\r\n", time.Now().Unix()-r.lastIO.Load(), b2i(r.syncing.Load()))
		fmt.Fprintf(&b, "slave_read_repl_offset:%d\r\nslave_repl_offset:%d\r\nslave_priority:100\r\nslave_read_only:%d\r\nreplica_announced:1\r\n",
			off, off, b2i(r.server.cfg.ReplicaReadOnly.Load()))
	} else {
		b.WriteString("role:master\r\n")
	}
	fmt.Fprintf(&b, "connected_slaves:%d\r\n", len(reps))
	for i, rc := range reps {
		host, _, _ := net.SplitHostPort(rc.c.addr)
		lag := time.Now().Unix() - rc.ackTime.Load()
		if rc.ackTime.Load() == 0 {
			lag = 0
		}
		fmt.Fprintf(&b, "slave%d:ip=%s,port=%s,state=%s,offset=%d,lag=%d\r\n", i, host, rc.port, rc.state.Load(), rc.ackOffset.Load(), lag)
	}
	fmt.Fprintf(&b, "master_failover_state:%s\r\nmaster_replid:%s\r\nmaster_replid2:%s\r\nmaster_repl_offset:%d\r\nsecond_repl_offset:%d\r\n",
		r.failoverStateString(), id, id2, off, second)
	fmt.Fprintf(&b, "repl_backlog_active:%d\r\nrepl_backlog_size:%d\r\nrepl_backlog_first_byte_offset:%d\r\nrepl_backlog_histlen:%d\r\n",
		b2i(blOn), blSize, blFirst, blHist)
	return b.String()
}

var _ = storage.EntryOverhead

// replListeningPort is the port a replica reports with REPLCONF
// listening-port: as in Redis, its tls-port when it replicates over TLS and
// has one, else its port.
func (s *Server) replListeningPort() int {
	if t := s.cfg.TLS(); t.Replication && t.Port != 0 {
		return t.Port
	}
	return s.cfg.Port
}
