// Per-connection client state and the read/dispatch/reply loop.

package server

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/acl"
	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/storage"
)

const (
	replyOn = iota
	replyOff
	replySkip
	replySkipNext
)

// Buffer sizes of a connection. Every connection holds both buffers for as
// long as it lives, so with thousands of them these sizes are most of the
// server's memory.
const (
	// clientReadBufferStart holds a pipeline of a few dozen small commands.
	// A connection whose input fills it moves to clientReadBuffer for good
	// (resp.NewGrowingReader).
	clientReadBufferStart = 2 * 1024
	clientReadBuffer      = 16 * 1024
	// clientWriteBufferStart holds the replies to a pipeline of small
	// commands; the buffer grows to what the connection's replies need.
	clientWriteBufferStart = 512
)

// Client is one connection.
type Client struct {
	s      *Server
	id     int64
	conn   net.Conn
	reader *resp.Reader
	in     *countingReader // reader's source; nil for the master link
	// batchCmds counts the commands since the replies were last written,
	// and coalesced records that reply-coalesce looked for more input
	// since then (reply_coalesce.go). Owned by the client loop.
	batchCmds int
	coalesced bool
	writer    *resp.Writer
	writeMu   sync.Mutex // serialises every write to conn: replies (via w.Mu), pushes, replication
	db        int
	proto     int
	// overTLS says conn is a tls-port connection, so cluster redirects
	// and CLUSTER SLOTS and NODES give it the nodes' TLS ports.
	overTLS bool

	name    atomic.Value // string
	libName atomic.Value
	libVer  atomic.Value
	authed  bool

	multi    *multiState
	watched  []watchKey
	casDirty atomic.Bool

	subs, psubs, ssubs    map[string]struct{}
	subCount              atomic.Int32
	nsubs, npsubs, nssubs atomic.Int32
	multiLen              atomic.Int32
	watchCount            atomic.Int32
	replPort              string
	replIP                string // REPLCONF ip-address, when the replica announced one
	replCompress          bool   // REPLCONF capa dcsnap-compression: reads compressed snapshots

	pushMu sync.Mutex
	pushCh chan []byte
	dead   bool

	isMaster bool
	// linkStop, on a master client, is its link's stop channel: REPLICAOF
	// from that master acts only while it is still the current link's.
	linkStop chan struct{}
	// applyStats, on a replica's master-link client, gathers the command
	// statistics its commands would add to the shared counters; the link
	// flushes them once per applied run (replstats.go). Nil on every other
	// client, which counts each command at once.
	applyStats *applyStats
	isReplica  bool
	isMonitor  bool
	// monitorHidden keeps this client's commands out of MONITOR (set for
	// the web console's own sessions).
	monitorHidden atomic.Bool
	replica       *replicaConn

	created         time.Time
	lastInteraction atomic.Int64
	lastCmd         atomic.Pointer[string] // name of the last command; see setLastCmd
	blockedNow      atomic.Bool
	// respVer mirrors proto for other goroutines, which encode
	// invalidations in the receiver's protocol; 0 means RESP2. It fills
	// padding, so the struct does not grow.
	respVer   atomic.Int32
	unblockCh chan int
	replyMode int
	// ackTarget is the propagator ack target of this client's latest pushed
	// write (see propagator.ackGate); 0 before any. Replies wait for it, so
	// a write is acknowledged only once its AOF bytes (and those of every
	// write pushed before it) are in the kernel; a read reply does not wait
	// for the AOF bytes of other clients' writes it returns.
	ackTarget atomic.Int64
	noEvict   bool
	noTouch   bool
	// compression is CLIENT COMPRESSION (compression.go); change it only
	// through Server.setCompressionMode, which keeps the write gate right.
	compression compressionMode
	// Client-side caching flags, owned by the client's goroutine and kept
	// in this padding next to noTouch, which every command reads: trackOn
	// is CLIENT TRACKING ON (read-only commands remember their keys);
	// trackUsed says tracking was ever on, so the client loop parks pushes
	// while a batch runs (see tracking.go); trackCaching is CLIENT CACHING,
	// which lasts for one command.
	trackOn, trackUsed, trackCaching bool
	// Cluster mode flags, owned by the client's goroutine (cluster_route.go):
	// asking is set by ASKING until the next command but one (or the end of
	// a transaction), askingCmd is the ASKING state the current command runs
	// with, and readonly is READONLY.
	asking, askingCmd, readonly bool
	addr, laddr                 string
	closeAfterReply             bool
	// drainOnClose makes the close after the reply a gentle one (see
	// drainBeforeClose). Only a debugger session that ended sets it.
	drainOnClose bool
	// inflight is set while a write that may have passed the failover pause
	// check executes; FAILOVER waits for it to clear (see enterWrite).
	inflight atomic.Bool
	// shutdownReq is set by SHUTDOWN; the caller of processCommand runs the
	// shutdown (saving when shutdownSave) after leaving execGate.
	shutdownReq  bool
	shutdownSave bool
	dbAtomic     atomic.Int32
	// onLoop is set while an event loop serves the client (net-mode epoll),
	// from registration until handOff gives it a goroutine of its own. A
	// command on the loop must not wait, so prepareVSim routes to the GPU
	// helper only a TRUTH search from it (one loopHandOff let stay because
	// the helper connected after that check).
	onLoop bool
	// spareCtx is a cleared command context that the client's next
	// top-level command reuses instead of allocating one; see call.
	spareCtx *Ctx
	// combineReq carries this client's commands through a busy shard's
	// combining stack (storage.Keyspace.Combine); created on first use.
	combineReq *storage.Request
	// follow is the reused buffer of a pipeline batch's commands (batch.go).
	follow [][][]byte
	// batchFlushes is the writer's flush count when that batch was gathered.
	batchFlushes uint64
	// batchSkip is how many commands to run before looking for a batch again.
	batchSkip int
	// leftover holds commands a batch read but did not run, and draining is
	// set while they run one by one.
	leftover [][][]byte
	draining bool

	// out counts push messages queued and not yet written; see obuf.go.
	out outputMeter
	// replyBytes counts reply bytes being written to the socket right now.
	replyBytes atomic.Int64
	// fixedClass, when non-zero, is the output class plus one that MONITOR
	// or replication fixed for this client; see outputClass.
	fixedClass atomic.Int32
	// obufClosed is set once the client was closed for going over its
	// output buffer limit, so it is logged and counted once.
	obufClosed atomic.Bool
	// replicaLink is replica, readable from other goroutines (CLIENT LIST).
	replicaLink atomic.Pointer[replicaConn]
	// authSrc is the AUTH throttle source of the peer; zero for clients
	// without a socket. Like the fields above it, it comes after master's
	// fields so their offsets are unchanged.
	authSrc netip.Prefix
	// trk is the client's tracking state, created when it turns tracking on
	// or first receives an invalidation; nil for every other client. A
	// script's internal client shares its caller's. See tracking.go.
	trk atomic.Pointer[clientTracking]
	// boundary is signalled when a Flush ends a reply that an auto-flush
	// split, and when the client is closed: the push goroutine waits on it
	// in lockWriteAtBoundary.
	boundary chan struct{}
	// userRef is the ACL user the connection is authenticated as; perms is
	// that user's rules, or nil when the user may run everything, so the
	// command path checks nothing for it (see acl.go). Both are written under
	// the ACL lock and read without it.
	userRef atomic.Pointer[aclHandle]
	perms   atomic.Pointer[acl.User]
	// revoked is set once the connection's user was deleted, or lost a
	// channel the connection subscribes to: it runs nothing but no_auth
	// commands, cannot authenticate again, and is being closed.
	revoked atomic.Bool
	// luaDebug is the client's SCRIPT DEBUG mode (ldbOff, ldbYes, ldbSync);
	// only the client's own goroutine touches it.
	luaDebug uint8
	// argsDone is set when the command just run is done with its argument
	// memory (Command.transientArgs); serveClient then hands it back to the
	// reader.
	argsDone bool
	// clockBase is the last full clock reading commandTime took, zero when
	// the next command must take one; only the goroutine running the
	// client's commands touches it.
	clockBase time.Time
	// clockEnd is when the client's last top-level command ended, kept for
	// commandTime while nothing has waited since: zero once used, once the
	// client's replies were written (flushAs), once its input was looked at
	// again (coalesceReplies) and after a wait before a command (pause,
	// failover, eviction, execGate). clockEndReads is in.reads at that end:
	// a read from the socket since, which may have waited, also voids it.
	// Same goroutine as clockBase.
	clockEnd      time.Time
	clockEndReads uint64
	// lastDur is how long the client's last top-level command ran, as
	// commandstats counts it. An event loop clears it before each request
	// and reads it after, to move a client whose command ran long
	// (loop-slow-handoff-us).
	lastDur time.Duration
	// idleDeadline is the read deadline the client loop last set on conn
	// for timeout, in Unix seconds, 0 when none is set (see
	// refreshIdleDeadline). Only the goroutine running the client's loop
	// touches it.
	idleDeadline int64
}

// clockMaxAge is how long commandTime derives times from one full clock
// reading, and so how late a step of the system clock can be seen.
const clockMaxAge = time.Millisecond

// commandTime returns the current time, for the start of a command. The first
// command after a wait for input reads the system clock. The commands
// pipelined behind it add the time elapsed on the monotonic clock to that
// reading, which costs about half as much and gives the same time unless the
// system clock was stepped in between. A command that directly follows the
// previous one, with nothing waited for in between, starts when that one
// ended (clockEnd) and reads no clock: the time between them is the parsing
// of a buffered request, well under a microsecond.
func (c *Client) commandTime() time.Time {
	if !c.clockBase.IsZero() {
		if t := c.clockEnd; !t.IsZero() {
			c.clockEnd = time.Time{}
			if d := t.Sub(c.clockBase); d >= 0 && d < clockMaxAge && c.in.reads == c.clockEndReads {
				return t
			}
		}
		if d := time.Since(c.clockBase); d < clockMaxAge {
			return c.clockBase.Add(d)
		}
	}
	c.clockEnd = time.Time{} // from before the wait that cleared clockBase
	c.clockBase = time.Now()
	return c.clockBase
}

func (s *Server) newClient(conn net.Conn) *Client {
	c := &Client{
		s:         s,
		id:        s.nextID.Add(1),
		conn:      conn,
		overTLS:   isTLSConn(conn),
		proto:     2,
		created:   time.Now(),
		unblockCh: make(chan int, 1),
		addr:      conn.RemoteAddr().String(),
		laddr:     conn.LocalAddr().String(),
		authSrc:   sourceKey(conn.RemoteAddr()),
	}
	// The byte counters are the client's stripe of the server's (stripes.go).
	st := s.hot.of(c)
	c.in = &countingReader{r: conn, n: &st.netIn}
	c.reader = resp.NewGrowingReader(c.in, clientReadBufferStart, clientReadBuffer)
	c.writer = resp.NewWriterSize(&countingWriter{conn, &st.netOut}, 2, clientWriteBufferStart)
	c.writer.Mu = &c.writeMu
	c.boundary = make(chan struct{}, 1)
	c.writer.OnBoundary = c.signalBoundary
	c.writer.Meter = c
	c.writer.AckGate = c.ackGate
	c.reader.MaxBulkLen = s.cfg.ProtoMaxBulkLen.Load()
	c.name.Store("")
	c.libName.Store("")
	c.libVer.Store("")
	c.setLastCmd("NULL")
	c.lastInteraction.Store(time.Now().Unix())
	c.multiLen.Store(-1)
	s.attachDefault(c, func() {
		c.authed = !s.acl.authRequired.Load()
		s.clientsMu.Lock()
		s.clients[c.id] = c
		s.clientsMu.Unlock()
	})
	return c
}

// countingReader is a client's socket source. While the client is blocked,
// waitBlocked reads ahead into pending to notice a disconnect even when more
// input follows the blocking command; Read serves those bytes first. Only one
// goroutine uses it at a time (the client loop, or waitBlocked's watcher
// while the loop waits for it).
type countingReader struct {
	r       io.Reader
	n       *atomic.Int64
	pending []byte // input read ahead while blocked, not yet consumed
	err     error  // read error seen while reading ahead, returned after pending
	// spare is the buffer reply-coalesce reads into (readNow); allocated
	// on first use, so only pipelining clients with it on carry one.
	spare []byte
	// reads counts the reads from the socket through Read, which may have
	// waited (see Client.clockEnd).
	reads uint64
}

// Read serves the bytes read ahead first, then reads the socket, adding
// what it reads to the client's stripe of total_net_input_bytes.
func (c *countingReader) Read(p []byte) (int, error) {
	if len(c.pending) > 0 {
		n := copy(p, c.pending)
		c.pending = c.pending[n:]
		return n, nil
	}
	if c.err != nil {
		return 0, c.err
	}
	c.reads++
	n, err := c.r.Read(p)
	if n > 0 { // an event loop's read that would block returns 0
		c.n.Add(int64(n))
	}
	return n, err
}

// readAhead reads from the socket into pending until it fails, and returns
// the error. limit caps pending: past it, it stops reading and returns nil,
// as Redis stops reading a client over its query buffer limit.
func (c *countingReader) readAhead(limit int) error {
	var buf [4096]byte
	for len(c.pending) < limit {
		n, err := c.r.Read(buf[:])
		c.n.Add(int64(n))
		c.pending = append(c.pending, buf[:n]...)
		if err != nil {
			if !isTimeoutErr(err) {
				c.err = err
			}
			return err
		}
	}
	return nil
}

// countingWriter is a client's socket sink; n is the client's stripe of
// total_net_output_bytes.
type countingWriter struct {
	w io.Writer
	n *atomic.Int64
}

// Write writes p to the socket and counts the bytes written.
func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n.Add(int64(n))
	return n, err
}

// flush sends buffered replies. The writer takes wmu itself (see newClient),
// so callers must not hold wmu. A client that has used client-side caching
// also writes its parked invalidations (see flushTracked).
func (c *Client) flush() error {
	return c.flushAs(c.trackUsed)
}

// flushAs is flush with trackUsed already read by the caller, so a command
// costs one check of it however many places need it. A write can wait for
// the socket, so the next command reads the clock again (commandTime).
func (c *Client) flushAs(tracked bool) error {
	c.clockEnd = time.Time{}
	if tracked {
		return c.flushTracked()
	}
	return c.writer.Flush()
}

func (c *Client) inPubSub() bool { return c.subCount.Load() > 0 }

// flushBatch writes the buffered replies once no more input is buffered (the
// end of a pipelined batch) or once they pass 64 KiB; tracked is the
// client's trackUsed (see flushAs). With reply-coalesce yes a pipelining
// client's input is looked at once more before the write (coalesceReplies).
// It reports false when the flush failed and the connection must close; a
// flush over the output limit closes the client for it first.
func (s *Server) flushBatch(c *Client, tracked bool) bool {
	c.batchCmds++
	// A reply an auto-flush split is finished now: send its tail even with
	// more input buffered, so the push goroutine is not held back until the
	// client sends more (the owner may read its writer's MidReply).
	if c.reader.Buffered() != 0 && c.writer.Len() <= 64*1024 && !c.writer.MidReply() {
		return true
	}
	if c.batchCmds > 1 && s.coalesceReplies(c) {
		return true
	}
	c.batchCmds, c.coalesced = 0, false
	if err := c.flushAs(tracked); err != nil {
		if errors.Is(err, resp.ErrOutputLimit) {
			s.closeForOutputLimit(c)
		}
		return false
	}
	return true
}

// serveClient runs the read-execute-reply loop for one connection. A panic
// outside command handlers (parsing, reply writing, replication hand-over) is
// logged and closes only this client, never the process. Limit: such a panic
// is not expected while shard locks are held (call releases them on the
// normal path, and handler panics are recovered below it); if one did occur
// the locks would stay held, so this guard is a last resort, not a proof.
func (s *Server) serveClient(c *Client) { s.serveClientFrom(c, nil) }

// serveClientFrom is serveClient that first runs first, a request already
// read, when it is not nil: the event loop (net-mode epoll) hands a client
// over this way with the request that needs a goroutine of its own.
func (s *Server) serveClientFrom(c *Client, first [][]byte) {
	defer s.closeClient(c)
	defer func() {
		if r := recover(); r != nil {
			s.log.Error("client loop panic", "client", c.id, "err", r, "stack", string(debug.Stack()))
			s.stats.unexpectedErrors.Add(1)
		}
	}()
	if first != nil && !s.serveCommand(c, first) {
		return
	}
	for {
		s.refreshIdleDeadline(c)
		c.reader.Unauthenticated = !c.authed && s.acl.authRequired.Load()
		if c.reader.Buffered() == 0 {
			c.clockBase = time.Time{} // ReadCommand will wait for input
		}
		args, err := c.reader.ReadCommand()
		if err != nil {
			var pe *resp.ProtocolError
			if errors.As(err, &pe) {
				c.writer.WriteError("ERR " + pe.Error())
				_ = c.flush()
			}
			return
		}
		if len(args) == 0 {
			// Blank inline lines and "*0" carry no command, but they can end
			// a batch: send what earlier commands in it replied, as Redis
			// does, through the same flush as after a command.
			c.lastInteraction.Store(s.unixTime.Load())
			if !s.flushBatch(c, c.trackUsed) {
				return
			}
			continue
		}
		if !s.serveCommand(c, args) {
			return
		}
	}
}

// idleDeadlineSlack is how many seconds past timeout the client loop puts
// its read deadline. The deadline is moved once it is less than slack-1
// seconds past timeout, so about once a second for a busy client.
const idleDeadlineSlack = 3

// refreshIdleDeadline keeps the read deadline that backs up timeout on c's
// socket before the client loop reads the next request. The cron closes
// clients idle for longer than timeout (checkClientTimeouts), as Redis does;
// the deadline is a backstop that lies between timeout+1 and timeout+3
// seconds ahead. Moving it costs a runtime timer update on the socket, and
// can wake an idle thread, so it is moved about once a second instead of
// before every request. It is cleared when timeout is 0 and for the clients
// timeout does not apply to: subscribers, the master link and replicas.
func (s *Server) refreshIdleDeadline(c *Client) {
	to := s.cfg.Timeout.Load()
	if to <= 0 || c.inPubSub() || c.isMaster || c.isReplica {
		if c.idleDeadline != 0 {
			c.idleDeadline = 0
			_ = c.conn.SetReadDeadline(time.Time{})
		}
		return
	}
	// The cron's clock in whole seconds, at most a tick behind: the
	// deadline stays at least timeout+1 seconds ahead of the real time
	// without a clock read per request.
	now := s.unixTime.Load()
	if c.idleDeadline-now >= to+idleDeadlineSlack-1 {
		return
	}
	c.idleDeadline = now + to + idleDeadlineSlack
	_ = c.conn.SetReadDeadline(time.Unix(c.idleDeadline, 0))
}

// serveCommand runs one request read from c and sends its reply when the
// batch ends (flushBatch). It reports false when the connection must close
// or has been handed to replication streaming.
func (s *Server) serveCommand(c *Client, args [][]byte) bool {
	return s.serveLooked(c, s.lookupCommand(args[0]), args)
}

// serveLooked is serveCommand for a caller that has already looked the
// command up (the event loop's loopHandOff): cmd is lookupCommand(args[0]).
func (s *Server) serveLooked(c *Client, cmd *Command, args [][]byte) bool {
	// Seconds are enough for idle time, so use the cron's cached clock.
	c.lastInteraction.Store(s.unixTime.Load())
	// Pace AUTH after repeated failures before admitting it, outside
	// execGate and every lock (MULTI queues AUTH instead of running it).
	// Only a 4- or 5-byte name can be AUTH or HELLO, so every other
	// command pays one length compare; the config atomic is read last.
	if n := len(args[0]); (n == 4 || n == 5) && c.multi == nil && !c.isMaster &&
		isAuthAttempt(args) && s.cfg.AuthThrottle.Load() && !s.paceAuth(c) {
		_ = c.flush()
		return false
	}
	if !s.beginCommand(c) {
		// Shutting down: replies to commands already run are sent, this
		// one gets none.
		_ = c.flush()
		return false
	}
	// The only client-side caching check of a command: one plain
	// field, read once for the hooks and the flush below.
	tracked := c.trackUsed
	if tracked {
		c.trackBusy()
	}
	s.processLooked(c, cmd, args)
	s.endCommand(c)
	if tracked {
		s.trackAfterCommand(c, args[0])
	}
	if c.argsDone {
		c.argsDone = false
		c.reader.Recycle(args) // nothing below uses args
	}
	// A sentinel compare: no call while the writer has no error.
	if err := c.writer.Err(); err != nil && err == resp.ErrOutputLimit {
		s.closeForOutputLimit(c)
		return false
	}
	if c.shutdownReq {
		c.shutdownReq = false
		if err := s.shutdown(c.shutdownSave, true); err == nil {
			return false
		}
		c.writer.WriteError("ERR Errors trying to SHUTDOWN. Check logs.")
	}
	if c.closeAfterReply {
		if c.flush() == nil && c.drainOnClose {
			drainBeforeClose(c.conn)
		}
		return false
	}
	if !s.flushBatch(c, tracked) {
		return false
	}
	if c.isReplica {
		// Connection handed over to replication streaming.
		s.replication.serveReplica(c)
		return false
	}
	return true
}

// closeClient tears down a connection: socket, subscriptions, watches,
// MONITOR, tracking, push queue, client table entry and, for a replica, its
// link.
func (s *Server) closeClient(c *Client) {
	_ = c.conn.Close() // best-effort: cleanup after failure or teardown
	s.setCompressionMode(c, compressionDefault)
	s.pubsub.unsubscribeAll(c)
	s.watches.unwatchAll(c)
	s.removeMonitor(c)
	s.trackDisable(c)
	c.pushMu.Lock()
	c.closePushLocked()
	c.pushMu.Unlock()
	s.clientsMu.Lock()
	delete(s.clients, c.id)
	s.clientsMu.Unlock()
	if c.replica != nil {
		s.replication.removeReplica(c.replica)
		// Release its queued output even when serveReplica never ran (the
		// loop ended between cmdSync and the hand-over); close is idempotent.
		c.replica.close()
	}
}

// closePushLocked marks the client dead and closes its push queue exactly
// once. Both an overflowing push and client teardown end up here, so the queue
// is cleared after closing. The caller holds pushMu.
func (c *Client) closePushLocked() {
	c.dead = true
	c.signalBoundary() // a push goroutine waiting for a boundary sees dead
	if c.pushCh != nil {
		close(c.pushCh)
		c.pushCh = nil
	}
}

// setLastCmd records a command name that is not in the command table. The
// dispatcher stores a pointer to the Command's own name instead, which costs
// nothing per command.
func (c *Client) setLastCmd(name string) { c.lastCmd.Store(&name) }

// lastCommand returns the name of the last command the client ran.
func (c *Client) lastCommand() string {
	if p := c.lastCmd.Load(); p != nil {
		return *p
	}
	return ""
}

// startPush lazily starts the goroutine delivering out-of-band messages
// (pub/sub, MONITOR) so slow subscribers never block publishers.
func (c *Client) startPush() {
	c.pushMu.Lock()
	defer c.pushMu.Unlock()
	if c.pushCh != nil || c.dead {
		return
	}
	limit := c.s.cfg.PubsubBufferLimit.Load()
	if limit < 16 {
		limit = 16
	}
	if limit > 1<<20 {
		limit = 1 << 20
	}
	ch := make(chan []byte, limit)
	c.pushCh = ch
	if c.conn == nil {
		// An in-process session is not in the client table; register it so
		// clientOutput counts its queued pushes.
		c.s.clientsMu.Lock()
		c.s.pushSessions[c] = struct{}{}
		c.s.clientsMu.Unlock()
	}
	go c.pushLoop(ch)
}

// pushLoop is the push goroutine: it writes the messages queued on ch and,
// when woken, the invalidations parked in the client's tracking state (see
// tracking.go), until ch is closed or a write fails.
func (c *Client) pushLoop(ch chan []byte) {
	for {
		// Read each time: the tracking state may appear after the loop
		// started; its creator then sends an empty message to get here.
		var wake chan struct{}
		if t := c.trk.Load(); t != nil {
			wake = t.wake
		}
		var err error
		select {
		case msg, ok := <-ch:
			if !ok {
				return
			}
			if len(msg) > 0 {
				err = c.writeQueued(msg)
			}
		case <-wake:
			err = c.writeParked()
		}
		if err != nil {
			// A session the byte limit already closed is counted once,
			// in closeForOutputLimit.
			if errors.Is(err, ErrSessionOverflow) && !c.obufClosed.Load() {
				c.s.stats.evictedClients.Add(1)
				c.s.log.Warn("in-process session closed for overcoming of output buffer limits", "id", c.id)
			}
			c.dropOutput()
			c.pushMu.Lock()
			c.closePushLocked() // publishers stop queueing for a dead client
			c.pushMu.Unlock()
			for msg := range ch {
				c.pushDone(int64(len(msg)))
			}
			return
		}
	}
}

// errPushClosed ends the push goroutine of a client closed while it waited
// for a reply boundary.
var errPushClosed = errors.New("push: client closed")

// lockWriteAtBoundary takes writeMu at a reply boundary: while the client's
// last write to the socket was an auto-flush that may have split a reply,
// it waits for the flush that ends it, so a push is never written inside a
// reply. It fails once the client is closed.
func (c *Client) lockWriteAtBoundary() error {
	for {
		c.writeMu.Lock()
		if !c.writer.MidReply() {
			return nil
		}
		c.writeMu.Unlock()
		c.pushMu.Lock()
		dead := c.dead
		c.pushMu.Unlock()
		if dead {
			return errPushClosed
		}
		<-c.boundary
	}
}

// signalBoundary wakes the push goroutine if it waits in
// lockWriteAtBoundary; a signal sent while nobody waits is kept for the
// next wait, which then re-checks. It never blocks.
func (c *Client) signalBoundary() {
	select {
	case c.boundary <- struct{}{}:
	default:
	}
}

// writeQueued writes one queued message, or parks it when the client is in
// a tracked batch (see clientTracking.busy).
func (c *Client) writeQueued(msg []byte) error {
	if err := c.lockWriteAtBoundary(); err != nil {
		c.pushDone(int64(len(msg)))
		return err
	}
	if t := c.trk.Load(); t != nil && t.park(msg) {
		c.writeMu.Unlock()
		return nil
	}
	err := c.writePush(msg)
	c.writeMu.Unlock()
	c.pushDone(int64(len(msg)))
	return err
}

// writeParked writes the parked messages unless the client is in a tracked
// batch, which writes them itself when it flushes.
func (c *Client) writeParked() error {
	if err := c.lockWriteAtBoundary(); err != nil {
		return err
	}
	defer c.writeMu.Unlock()
	p := c.trk.Load().takeIdle()
	for i, m := range p {
		if err := c.writePush(m); err != nil {
			for _, r := range p[i:] {
				c.pushDone(int64(len(r)))
			}
			return err
		}
		c.pushDone(int64(len(m)))
	}
	return nil
}

// pushSink is an output that bounds out-of-band frames itself: the buffer of
// an in-process Session, which has no socket to apply backpressure.
type pushSink interface {
	writePush(p []byte) error
	markOverflow()
}

// writePush writes one out-of-band frame. The caller holds writeMu.
func (c *Client) writePush(msg []byte) error {
	if ps, ok := c.writer.Out.(pushSink); ok {
		return ps.writePush(msg)
	}
	_, err := c.writer.Out.Write(msg)
	return err
}

// dropOutput disconnects a client whose output fell too far behind: it
// closes the socket or, for an in-process Session (which has none), marks
// the session's buffer overflowed so its reader gets ErrSessionOverflow.
func (c *Client) dropOutput() {
	if c.conn != nil {
		_ = c.conn.Close() // best-effort: cleanup after failure or teardown
		return
	}
	if ps, ok := c.writer.Out.(pushSink); ok {
		ps.markOverflow()
	}
}

// push queues an encoded message for the push goroutine. lims are the
// output limits and now the cron's clock in Unix seconds, both read once by
// the caller for all its receivers. A client whose queued bytes go over its
// class's output buffer limit, or whose queue is full
// (pubsub-max-queued-messages), is disconnected; push never blocks.
func (c *Client) push(msg []byte, lims *config.OutputLimits, now int64) {
	c.pushMu.Lock()
	defer c.pushMu.Unlock()
	if c.dead || c.pushCh == nil {
		return
	}
	n := int64(len(msg))
	if c.pushAdd(n, lims[c.outputClass()], now) {
		c.pushDone(n)
		c.closePushLocked()
		c.s.closeForOutputLimit(c)
		return
	}
	select {
	case c.pushCh <- msg:
	default:
		c.pushDone(n)
		c.closePushLocked()
		c.s.stats.evictedClients.Add(1)
		c.s.closeForOutputLimit(c)
	}
}

// flagString renders CLIENT LIST flags.
func (c *Client) flagString() string {
	var b strings.Builder
	if c.isMaster {
		b.WriteByte('M')
	}
	// S and O come from fixedClass, which is atomic: CLIENT LIST reads
	// other clients' flags while their own goroutines set them.
	switch c.fixedClass.Load() {
	case int32(config.ClassReplica) + 1:
		b.WriteByte('S')
	case int32(config.ClassPubSub) + 1:
		b.WriteByte('O')
	}
	if c.inPubSub() {
		b.WriteByte('P')
	}
	if c.multiLen.Load() >= 0 {
		b.WriteByte('x')
	}
	if c.blockedNow.Load() {
		b.WriteByte('b')
	}
	c.trackFlagString(&b)
	if c.casDirty.Load() {
		b.WriteByte('d')
	}
	if c.noEvict {
		b.WriteByte('e')
	}
	if c.noTouch {
		b.WriteByte('T')
	}
	if b.Len() == 0 {
		return "N"
	}
	return b.String()
}

// info renders the client's CLIENT LIST / CLIENT INFO line. omem and oll
// are its queued output (see outputMemory); rbs is the read buffer, which
// tot-mem includes.
func (c *Client) info() string {
	rbs := int64(clientReadBuffer) // in-process sessions have no reader
	if c.reader != nil {
		rbs = int64(c.reader.BufferSize())
	}
	now := time.Now()
	multi := int(c.multiLen.Load())
	omem, oll := c.outputMemory()
	return fmt.Sprintf("id=%d addr=%s laddr=%s fd=8 name=%s age=%d idle=%d flags=%s db=%d sub=%d psub=%d ssub=%d multi=%d qbuf=0 qbuf-free=0 argv-mem=0 multi-mem=0 tot-mem=%d rbs=%d rbp=0 obl=0 oll=%d omem=%d events=r cmd=%s user=%s redir=%d resp=%d lib-name=%s lib-ver=%s",
		c.id, c.addr, c.laddr, c.name.Load().(string), int64(now.Sub(c.created).Seconds()),
		now.Unix()-c.lastInteraction.Load(), c.flagString(), c.dbAtomic.Load(), c.nsubs.Load(), c.npsubs.Load(), c.nssubs.Load(),
		multi, rbs+omem, rbs, oll, omem, c.lastCommand(), c.userName(), c.trackRedirectShown(), c.proto, c.libName.Load().(string), c.libVer.Load().(string))
}

// ackGate is the client writer's resp.Writer.AckGate: the propagator's
// ackGate with this client's ack target.
func (c *Client) ackGate(wait bool) bool {
	return c.s.propagator.ackGate(c.ackTarget.Load(), wait)
}

// noteAckTarget records target, propagate's result for a write this client
// ran, as its ack target, so its next reply waits until that write is
// drained. A zero target (nothing pushed) or a nil client changes nothing.
func (c *Client) noteAckTarget(target int64) {
	if c != nil && target > 0 {
		c.ackTarget.Store(target)
	}
}

// drainMax bounds how long and how much drainBeforeClose reads.
const (
	drainMaxWait  = time.Second
	drainMaxBytes = 64 << 10
)

// drainBeforeClose ends the output side of conn and discards the client's
// input until it closes too, for at most drainMaxWait and drainMaxBytes. A
// client that sends one more command after the server decided to close (a
// debugger session cut off by its time limits) otherwise gets a reset when
// the socket closes with that command unread, and on Windows a reset throws
// away the final reply the client has not read yet. It runs on the client's
// goroutine with no locks held.
func drainBeforeClose(conn net.Conn) {
	cw, ok := conn.(interface{ CloseWrite() error })
	if !ok || cw.CloseWrite() != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(drainMaxWait))
	_, _ = io.Copy(io.Discard, io.LimitReader(conn, drainMaxBytes))
}
