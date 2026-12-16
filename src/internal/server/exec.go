// exec.go runs commands in-process, without a TCP listener, for tests and
// microbenchmarks. A Session is a client connection whose socket is an
// in-memory buffer; commands go through the same processCommand path as
// network clients, including MULTI state, SELECT, pub/sub registration and
// authentication rejections.

package server

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// ErrWouldBlock is returned by Exec for a blocking command whose timeout is
// zero (block forever), which an in-process caller could never wake.
var ErrWouldBlock = errors.New("exec: blocking command with zero timeout")

// ErrNoPush is returned by ReadPush when no frame arrived before its timeout.
var ErrNoPush = errors.New("exec: no push before timeout")

// ErrSessionRevoked is returned by ReadPush once the session lost its user
// (see Session.Revoked): a network connection would have been closed.
var ErrSessionRevoked = errors.New("exec: session revoked: its user was deleted or lost a subscribed channel")

// ErrSessionOverflow is returned by ReadPush and Exec once the session was
// dropped because its unread push frames exceeded the push limit (see
// SetPushLimit), the in-process equivalent of Redis disconnecting a slow
// subscriber. The session is dead; Close it.
var ErrSessionOverflow = errors.New("exec: session dropped: unread pushes exceeded its buffer limit")

// defaultPushLimit is how many bytes of unread push frames (pub/sub messages,
// MONITOR lines) a Session holds before it is dropped. A network client's
// backlog is bounded by pubsub-max-queued-messages and its socket; a
// Session's push goroutine copies straight into memory, so without this cap
// a reader that falls behind would let the buffer grow without limit.
const defaultPushLimit = 8 << 20

// errShuttingDown is returned by Session.Exec once shutdown stopped execution.
var errShuttingDown = errors.New("exec: server is shutting down")

// syncBuf is a bytes.Buffer safe for the push goroutine (writer, under the
// client's wmu) and Session.Exec (reader) to use concurrently. Push frames
// are bounded by pushLimit (see writePush); command replies are not.
type syncBuf struct {
	mu        sync.Mutex // guards every field
	b         bytes.Buffer
	pushLimit int  // most unread bytes a push frame may leave buffered
	overflow  bool // a push crossed pushLimit; the session is dead
}

// writePush appends an out-of-band frame unless that would leave more than
// pushLimit bytes unread; then it marks the buffer overflowed, drops what it
// holds and fails, which ends the client's push goroutine.
func (s *syncBuf) writePush(p []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.overflow && s.b.Len()+len(p) > s.pushLimit {
		s.overflowLocked()
	}
	if s.overflow {
		return ErrSessionOverflow
	}
	_, _ = s.b.Write(p) // bytes.Buffer.Write only fails by panicking
	return nil
}

// markOverflow marks the buffer overflowed and releases its contents.
func (s *syncBuf) markOverflow() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.overflowLocked()
}

func (s *syncBuf) overflowLocked() {
	s.overflow = true
	s.b = bytes.Buffer{}
}

// overflowed reports whether the session was dropped for falling behind.
func (s *syncBuf) overflowed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.overflow
}

// setPushLimit changes pushLimit; n <= 0 restores the default.
func (s *syncBuf) setPushLimit(n int) {
	if n <= 0 {
		n = defaultPushLimit
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pushLimit = n
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) Read(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Read(p)
}

func (s *syncBuf) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Len()
}

// Session is an in-process client connection. Apart from Close, which may be
// called from another goroutine to release a blocked Exec, it is not safe
// for concurrent use; create one Session per goroutine.
//
// Once a session has SUBSCRIBEd, push frames can arrive between calls, so an
// Exec result on a subscribed session may be a push frame rather than the
// command's reply. Use ReadPush to consume pushes deliberately.
type Session struct {
	s      *Server
	c      *Client
	buf    *syncBuf
	r      *resp.Reader
	closed atomic.Bool
}

// NewSession returns a fresh in-process client on database 0, authenticated
// as the default user and speaking RESP2. It is not listed in CLIENT LIST.
// Call Close when done so subscriptions and watches are released.
func (s *Server) NewSession() *Session {
	ss := &Session{s: s, buf: &syncBuf{pushLimit: defaultPushLimit}}
	c := &Client{
		s:         s,
		id:        s.nextID.Add(1),
		proto:     2,
		authed:    true,
		created:   time.Now(),
		unblockCh: make(chan int, 1),
	}
	c.writer = resp.NewWriter(ss.buf, 2)
	c.writer.Mu = &c.writeMu
	c.boundary = make(chan struct{}, 1)
	c.writer.OnBoundary = c.signalBoundary
	c.writer.AckGate = c.ackGate
	c.name.Store("")
	c.libName.Store("")
	c.libVer.Store("")
	c.setLastCmd("NULL")
	c.lastInteraction.Store(time.Now().Unix())
	c.multiLen.Store(-1)
	s.attachDefault(c, func() {
		s.clientsMu.Lock()
		s.sessions[c] = struct{}{}
		s.clientsMu.Unlock()
	})
	ss.c = c
	ss.r = resp.NewReader(ss.buf, 4096)
	ss.r.MaxBulkLen = resp.Unlimited
	ss.r.MaxMultiBulk = resp.Unlimited
	return ss
}

// Exec runs one command on a fresh Session and returns its reply. The
// session is closed before returning, so state such as SELECT, MULTI or
// SUBSCRIBE does not carry over.
func (s *Server) Exec(args ...string) (resp.Value, error) {
	ss := s.NewSession()
	defer ss.Close()
	return ss.Exec(args...)
}

// Exec runs one command and returns the parsed reply. A Redis error reply is
// returned as a value of type '-' with a nil error. It returns ErrWouldBlock
// for blocking commands with a zero timeout. Extra frames produced
// synchronously by the same command (e.g. SUBSCRIBE with several channels)
// are discarded after the first. On a subscribed session the returned value
// may be a push frame that arrived earlier; see Session.
func (ss *Session) Exec(args ...string) (resp.Value, error) {
	if len(args) == 0 {
		return resp.Value{}, errors.New("exec: empty command")
	}
	if ss.buf.overflowed() {
		return resp.Value{}, ErrSessionOverflow
	}
	argv := make([][]byte, len(args))
	for i, a := range args {
		argv[i] = []byte(a)
	}
	if ss.c.multi == nil && blockingZeroTimeout(ss.s, argv) {
		return resp.Value{}, ErrWouldBlock
	}
	if !ss.s.beginCommand(ss.c) {
		return resp.Value{}, errShuttingDown
	}
	tracked := ss.c.trackUsed // one check per command; see serveClient
	if tracked {
		ss.c.trackBusy()
	}
	ss.s.processCommand(ss.c, argv)
	ss.s.endCommand(ss.c)
	if tracked {
		ss.s.trackAfterCommand(ss.c, argv[0])
	}
	if ss.c.shutdownReq {
		ss.c.shutdownReq = false
		if err := ss.s.shutdown(ss.c.shutdownSave, true); err != nil {
			ss.c.writer.WriteError("ERR Errors trying to SHUTDOWN. Check logs.")
		} else {
			return resp.Value{}, errShuttingDown
		}
	}
	if err := ss.c.flushAs(tracked); err != nil {
		return resp.Value{}, fmt.Errorf("exec: flush reply: %w", err)
	}
	v, err := ss.r.ReadValue()
	if err != nil {
		return resp.Value{}, fmt.Errorf("exec: read reply: %w", err)
	}
	for ss.r.Buffered() > 0 || ss.buf.len() > 0 {
		if _, err := ss.r.ReadValue(); err != nil {
			break
		}
	}
	return v, nil
}

// DB returns the index of the database the session has selected, after any
// SELECT it ran directly or inside an executed transaction. Like Exec, it
// must not run concurrently with Exec on the same session.
func (ss *Session) DB() int { return ss.c.db }

// SetPushLimit sets how many bytes of unread push frames the session may
// hold before it is dropped with ErrSessionOverflow (default 8 MiB); n <= 0
// restores the default. Set it before subscribing.
func (ss *Session) SetPushLimit(n int) { ss.buf.setPushLimit(n) }

// ReadPush returns the next frame the server sent to this session (typically
// a pub/sub message), waiting up to timeout for one to arrive. It returns
// ErrNoPush when none arrives in time, and ErrSessionOverflow once the
// session was dropped for letting too many pushes pile up unread.
// It returns ErrSessionRevoked once the session lost its user.
func (ss *Session) ReadPush(timeout time.Duration) (resp.Value, error) {
	if ss.c.revoked.Load() {
		return resp.Value{}, ErrSessionRevoked
	}
	deadline := time.Now().Add(timeout)
	for ss.r.Buffered() == 0 && ss.buf.len() == 0 {
		if ss.buf.overflowed() {
			return resp.Value{}, ErrSessionOverflow
		}
		if ss.c.revoked.Load() {
			return resp.Value{}, ErrSessionRevoked
		}
		if time.Now().After(deadline) {
			return resp.Value{}, ErrNoPush
		}
		time.Sleep(time.Millisecond)
	}
	if ss.buf.overflowed() {
		return resp.Value{}, ErrSessionOverflow
	}
	v, err := ss.r.ReadValue()
	if err != nil {
		return resp.Value{}, fmt.Errorf("exec: read push: %w", err)
	}
	return v, nil
}

// Close releases the session's watches and pub/sub subscriptions, and wakes
// a blocked Exec. It is idempotent.
func (ss *Session) Close() {
	if !ss.closed.CompareAndSwap(false, true) {
		return
	}
	c, s := ss.c, ss.s
	s.pubsub.unsubscribeAll(c)
	s.watches.unwatchAll(c)
	s.removeMonitor(c)
	s.trackDisable(c)
	// Give back a CLIENT COMPRESSION ON. The field is only read here: an
	// Exec still running may read it too.
	if c.compression == compressionOn {
		s.cfg.AddCompressionClient(-1)
	}
	// Release an Exec blocked in waitBlocked (no socket, so no EOF signal).
	select {
	case c.unblockCh <- blockClosed:
	default:
	}
	c.pushMu.Lock()
	c.closePushLocked()
	c.pushMu.Unlock()
	s.clientsMu.Lock()
	delete(s.pushSessions, c)
	delete(s.sessions, c)
	s.clientsMu.Unlock()
}

// timeoutRule locates the timeout (or BLOCK) value in a blocking command's
// arguments; args[0] is the command name. ok is false when absent.
type timeoutRule func(args [][]byte) (val []byte, ok bool)

// lastArg: BLPOP, BRPOP, BZPOPMIN, BZPOPMAX, BLMOVE, BRPOPLPUSH end with the timeout.
func lastArg(args [][]byte) ([]byte, bool) {
	if len(args) < 2 {
		return nil, false
	}
	return args[len(args)-1], true
}

// secondArg: BLMPOP and BZMPOP are "<cmd> timeout numkeys key... ".
func secondArg(args [][]byte) ([]byte, bool) {
	if len(args) < 2 {
		return nil, false
	}
	return args[1], true
}

// blockOption: XREAD and XREADGROUP take "BLOCK ms" among their options; the
// last one wins, exactly as in the handler (see scanXReadOptions).
func blockOption(args [][]byte) ([]byte, bool) {
	_, block, ok := scanXReadOptions(args)
	return block, ok
}

// blockingTimeoutRules maps each FlagBlocking command to where its timeout
// lives. A new blocking command must be added here or Exec could hang forever.
var blockingTimeoutRules = map[string]timeoutRule{
	"blpop":      lastArg,
	"brpop":      lastArg,
	"bzpopmin":   lastArg,
	"bzpopmax":   lastArg,
	"blmove":     lastArg,
	"brpoplpush": lastArg,
	"blmpop":     secondArg,
	"bzmpop":     secondArg,
	"xread":      blockOption,
	"xreadgroup": blockOption,
}

// blockingZeroTimeout reports whether args invoke a blocking command with a
// timeout of zero (wait forever). Unparsable timeouts are left to the
// handler to reject.
func blockingZeroTimeout(s *Server, args [][]byte) bool {
	cmd := s.lookupCommand(args[0])
	if cmd == nil || !cmd.Has(FlagBlocking) {
		return false
	}
	rule := blockingTimeoutRules[cmd.Name]
	if rule == nil {
		return false
	}
	val, ok := rule(args)
	if !ok {
		return false
	}
	f, err := strconv.ParseFloat(string(val), 64)
	return err == nil && f == 0
}

// SetMonitorHidden controls whether the commands this session runs are shown
// to MONITOR clients. While hidden, nothing it runs is fed, MULTI/EXEC
// included. It may be flipped between calls.
func (ss *Session) SetMonitorHidden(hidden bool) {
	ss.c.monitorHidden.Store(hidden)
}

// Monitors returns the number of clients currently in MONITOR mode.
func (s *Server) Monitors() int {
	return int(s.monitorN.Load())
}

// KeyPositions returns the indexes in args that are keys according to the
// command table's key spec, without executing anything. It returns nil for an
// unknown command or a wrong arity.
func (s *Server) KeyPositions(args []string) []int {
	if len(args) == 0 {
		return nil
	}
	cmd := s.lookupCommand([]byte(args[0]))
	if cmd == nil {
		return nil
	}
	if (cmd.Arity > 0 && len(args) != cmd.Arity) || (cmd.Arity < 0 && len(args) < -cmd.Arity) {
		return nil
	}
	argv := make([][]byte, len(args))
	for i, a := range args {
		argv[i] = []byte(a)
	}
	pos, _ := cmd.KeyPositions(argv)
	return pos
}

// CommandKeyCount returns how many key arguments args carries according to
// the command table's key spec, without executing anything. It returns 0 for
// an unknown command or a wrong arity.
func (s *Server) CommandKeyCount(args []string) int {
	return len(s.KeyPositions(args))
}

// CommandName returns the canonical name of a registered command, or "" when
// name is not in the command table.
func (s *Server) CommandName(name string) string {
	if cmd := s.lookupCommand([]byte(name)); cmd != nil {
		return cmd.Name
	}
	return ""
}
