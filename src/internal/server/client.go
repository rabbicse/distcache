// Per-connection client state and the read/dispatch/reply loop.

package server

import (
	"errors"
	"fmt"
	"io"
	"net"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

const (
	replyOn = iota
	replyOff
	replySkip
	replySkipNext
)

// Client is one connection.
type Client struct {
	s       *Server
	id      int64
	conn    net.Conn
	reader  *resp.Reader
	in      *countingReader // reader's source; nil for the master link
	writer  *resp.Writer
	writeMu sync.Mutex // serialises every write to conn: replies (via w.Mu), pushes, replication
	db      int
	proto   int

	name    atomic.Value // string
	libName atomic.Value
	libVer  atomic.Value
	authed  bool
	user    string

	multi    *multiState
	watched  []watchKey
	casDirty atomic.Bool

	subs, psubs, ssubs    map[string]struct{}
	subCount              atomic.Int32
	nsubs, npsubs, nssubs atomic.Int32
	multiLen              atomic.Int32
	watchCount            atomic.Int32
	replPort              string

	pushMu sync.Mutex
	pushCh chan []byte
	dead   bool

	isMaster  bool
	isReplica bool
	isMonitor bool
	replica   *replicaConn

	created         time.Time
	lastInteraction atomic.Int64
	lastCmd         atomic.Pointer[string] // name of the last command; see setLastCmd
	blockedNow      atomic.Bool
	unblockCh       chan int
	replyMode       int
	noEvict         bool
	noTouch         bool
	addr, laddr     string
	closeAfterReply bool
	// shutdownReq is set by SHUTDOWN; the caller of processCommand runs the
	// shutdown (saving when shutdownSave) after leaving execGate.
	shutdownReq  bool
	shutdownSave bool
	dbAtomic     atomic.Int32

	// Shard locks kept from one pipelined command to the next; see
	// holdLocks. Only the client's own goroutine touches these.
	heldIdx    []int // nil when nothing is held
	heldBuf    [4]int
	heldWrite  bool
	heldCmds   int  // commands run since the locks were taken
	pipelining bool // serveClient: another complete command is buffered
}

// maxHeldCommands caps how many pipelined commands run under one
// acquisition of the shard locks, so a long pipeline on a hot key still
// lets other clients in.
const maxHeldCommands = 32

// releaseHeld drops the shard locks kept from earlier pipelined commands.
func (c *Client) releaseHeld() {
	if c.heldIdx == nil {
		return
	}
	c.s.keyspace.Unlock(c.heldIdx, c.heldWrite)
	c.heldIdx = nil
	c.heldCmds = 0
}

// reuseHeld reports whether the held locks are exactly the shards idx in a
// mode at least as strong as write. Anything else is released, so the caller
// can lock afresh: holding a different set while locking would break the
// ascending lock order.
func (c *Client) reuseHeld(idx []int, write bool) bool {
	if c.heldIdx == nil {
		return false
	}
	if (c.heldWrite || !write) && slices.Equal(c.heldIdx, idx) {
		return true
	}
	c.releaseHeld()
	return false
}

// holdLocks keeps the shard locks idx after a command instead of releasing
// them, for the next pipelined command to reuse.
func (c *Client) holdLocks(idx []int, write bool) {
	if c.heldIdx == nil {
		c.heldIdx = append(c.heldBuf[:0], idx...)
		c.heldWrite = write
	}
	c.heldCmds++
}

func (s *Server) newClient(conn net.Conn) *Client {
	c := &Client{
		s:         s,
		id:        s.nextID.Add(1),
		conn:      conn,
		in:        &countingReader{r: conn, n: &s.stats.netInput},
		proto:     2,
		created:   time.Now(),
		unblockCh: make(chan int, 1),
		addr:      conn.RemoteAddr().String(),
		laddr:     conn.LocalAddr().String(),
	}
	c.reader = resp.NewReader(c.in, 16*1024)
	c.writer = resp.NewWriter(&countingWriter{conn, &s.stats.netOutput}, 2)
	c.writer.Mu = &c.writeMu
	c.reader.MaxBulkLen = s.cfg.ProtoMaxBulkLen.Load()
	c.name.Store("")
	c.libName.Store("")
	c.libVer.Store("")
	c.setLastCmd("NULL")
	c.lastInteraction.Store(time.Now().Unix())
	c.multiLen.Store(-1)
	c.authed = !s.cfg.RequirePassSet.Load()
	c.user = "default"
	s.clientsMu.Lock()
	s.clients[c.id] = c
	s.clientsMu.Unlock()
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
}

func (c *countingReader) Read(p []byte) (int, error) {
	if len(c.pending) > 0 {
		n := copy(p, c.pending)
		c.pending = c.pending[n:]
		return n, nil
	}
	if c.err != nil {
		return 0, c.err
	}
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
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

type countingWriter struct {
	w io.Writer
	n *atomic.Int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n.Add(int64(n))
	return n, err
}

// flush sends buffered replies. The writer takes wmu itself (see newClient),
// so callers must not hold wmu.
func (c *Client) flush() error {
	return c.writer.Flush()
}

func (c *Client) inPubSub() bool { return c.subCount.Load() > 0 }

// serveClient runs the read-execute-reply loop for one connection. A panic
// outside command handlers (parsing, reply writing, replication hand-over) is
// logged and closes only this client, never the process. Limit: such a panic
// is not expected while shard locks are held (call releases them on the
// normal path, and handler panics are recovered below it); if one did occur
// the locks would stay held, so this guard is a last resort, not a proof.
func (s *Server) serveClient(c *Client) {
	defer s.closeClient(c)
	defer func() {
		if r := recover(); r != nil {
			s.log.Error("client loop panic", "client", c.id, "err", r, "stack", string(debug.Stack()))
			s.stats.unexpectedErrors.Add(1)
		}
	}()
	// Pipelined commands that need the same shards share one acquisition of
	// their locks (see holdLocks). The locks are only kept while the next
	// command is already buffered, and never outside the command gate, so a
	// client never waits on the network or on shutdown while holding them.
	inGate := false
	defer func() {
		c.releaseHeld()
		if inGate {
			s.endCommand()
		}
	}()
	for {
		if to := s.cfg.Timeout.Load(); to > 0 && !c.inPubSub() && !c.isMaster && !c.isReplica {
			_ = c.conn.SetReadDeadline(time.Now().Add(time.Duration(to) * time.Second))
		} else if to > 0 {
			_ = c.conn.SetReadDeadline(time.Time{})
		}
		c.reader.Unauthenticated = !c.authed && s.cfg.RequirePassSet.Load()
		args, err := c.reader.ReadCommand()
		if err != nil {
			var pe *resp.ProtocolError
			if errors.As(err, &pe) {
				c.writer.WriteError("ERR " + pe.Error())
				_ = c.flush()
			}
			return
		}
		if args == nil {
			continue
		}
		// Seconds are enough for idle time, so use the cron's cached clock.
		c.lastInteraction.Store(s.unixTime.Load())
		if !inGate {
			if !s.beginCommand() {
				// Shutting down: replies to commands already run are sent,
				// this one gets none.
				_ = c.flush()
				return
			}
			inGate = true
		}
		c.pipelining = c.heldCmds < maxHeldCommands && c.writer.Len() <= 64*1024 && c.reader.CommandBuffered()
		s.processCommand(c, args)
		c.pipelining = false
		if c.heldIdx == nil || c.shutdownReq || c.closeAfterReply || c.isReplica || c.writer.Len() > 64*1024 {
			c.releaseHeld()
			s.endCommand()
			inGate = false
		}
		if c.shutdownReq {
			c.shutdownReq = false
			if err := s.shutdown(c.shutdownSave, true); err == nil {
				return
			}
			c.writer.WriteError("ERR Errors trying to SHUTDOWN. Check logs.")
		}
		if c.closeAfterReply {
			_ = c.flush()
			return
		}
		if c.reader.Buffered() == 0 || c.writer.Len() > 64*1024 {
			if err := c.flush(); err != nil {
				return
			}
		}
		if c.isReplica {
			// Connection handed over to replication streaming.
			s.replication.serveReplica(c)
			return
		}
	}
}

func (s *Server) closeClient(c *Client) {
	_ = c.conn.Close() // best-effort: cleanup after failure or teardown
	s.pubsub.unsubscribeAll(c)
	s.watches.unwatchAll(c)
	s.removeMonitor(c)
	c.pushMu.Lock()
	c.closePushLocked()
	c.pushMu.Unlock()
	s.clientsMu.Lock()
	delete(s.clients, c.id)
	s.clientsMu.Unlock()
	if c.replica != nil {
		s.replication.removeReplica(c.replica)
	}
}

// closePushLocked marks the client dead and closes its push queue exactly
// once. Both an overflowing push and client teardown end up here, so the queue
// is cleared after closing. The caller holds pushMu.
func (c *Client) closePushLocked() {
	c.dead = true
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
	go func() {
		for msg := range ch {
			c.writeMu.Lock()
			_, err := c.writer.Out.Write(msg)
			c.writeMu.Unlock()
			if err != nil {
				_ = c.conn.Close() // best-effort: cleanup after failure or teardown
				for range ch {
				}
				return
			}
		}
	}()
}

// push queues an encoded message; a full queue disconnects the client
// (equivalent to Redis' client-output-buffer-limit for pubsub).
func (c *Client) push(msg []byte) {
	c.pushMu.Lock()
	defer c.pushMu.Unlock()
	if c.dead || c.pushCh == nil {
		return
	}
	select {
	case c.pushCh <- msg:
	default:
		c.closePushLocked()
		c.s.stats.evictedClients.Add(1)
		c.s.log.Warn("client closed for overcoming of output buffer limits", "id", c.id, "addr", c.addr)
		_ = c.conn.Close() // best-effort: cleanup after failure or teardown
	}
}

// flags renders CLIENT LIST flags.
func (c *Client) flagString() string {
	var b strings.Builder
	if c.isMaster {
		b.WriteByte('M')
	}
	if c.isReplica {
		b.WriteByte('S')
	}
	if c.isMonitor {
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

func (c *Client) info() string {
	now := time.Now()
	multi := int(c.multiLen.Load())
	return fmt.Sprintf("id=%d addr=%s laddr=%s fd=8 name=%s age=%d idle=%d flags=%s db=%d sub=%d psub=%d ssub=%d multi=%d qbuf=0 qbuf-free=0 argv-mem=0 multi-mem=0 tot-mem=0 rbs=16384 rbp=0 obl=0 oll=0 omem=0 events=r cmd=%s user=%s redir=-1 resp=%d lib-name=%s lib-ver=%s",
		c.id, c.addr, c.laddr, c.name.Load().(string), int64(now.Sub(c.created).Seconds()),
		now.Unix()-c.lastInteraction.Load(), c.flagString(), c.dbAtomic.Load(), c.nsubs.Load(), c.npsubs.Load(), c.nssubs.Load(),
		multi, c.lastCommand(), c.user, c.proto, c.libName.Load().(string), c.libVer.Load().(string))
}
