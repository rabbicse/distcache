//go:build linux

// net-mode epoll: a fixed pool of event loops, one per thread, each owning
// an epoll descriptor. A loop waits for readable client sockets, reads what
// arrived, runs every complete request through serveCommand (the same path
// as goroutine mode) and writes each client's replies once its input is used
// up, so a request costs no goroutine wake-up or park.
//
// A loop must never wait for long, so a client leaves it for a goroutine of
// its own (serveClientFrom) for good before a request that can wait: a
// blocking command, WAIT, Pub/Sub, MONITOR, replication, scripts, DEBUG,
// MIGRATE, a paced AUTH, anything while CLIENT PAUSE, a failover pause or
// a script is in progress, and input the non-blocking parser does not take
// (inline commands, protocol errors, requests larger than the read buffer).
// That keeps every Redis behaviour of goroutine mode. A client whose socket
// cannot take its replies is handed over too: the loop never waits for room
// in a socket, it keeps the rest and the client's goroutine sends it.
//
// Only plain TCP connections use the loops; Unix sockets and the protobuf
// port stay on goroutines.

package server

import (
	"errors"
	"fmt"
	"io"
	"net"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// Event loop tuning.
const (
	// loopWaitMs bounds one epoll wait, so a loop notices shutdown and runs
	// its idle-timeout sweep.
	loopWaitMs = 100
	// loopEvents is how many events one epoll wait returns at most.
	loopEvents = 256
	// loopReadBudget is how many socket reads one client gets per pass, so a
	// client streaming a long pipeline does not starve the others.
	loopReadBudget = 16
)

// netLoops is the pool of event loops.
type netLoops struct {
	s     *Server
	loops []*netLoop
	next  atomic.Uint32
}

// netLoop is one event loop: an epoll descriptor and the clients on it.
type netLoop struct {
	s    *Server
	epfd int
	mu   sync.Mutex
	// conns maps each registered descriptor to its connection (guarded by
	// mu: accept adds, the loop removes).
	conns map[int32]*loopConn
	// byFD is conns as a table indexed by descriptor, for the loop's lookup
	// of every event without taking mu. Writers hold mu; a table that must
	// grow is copied and the copy published.
	byFD atomic.Pointer[[]atomic.Pointer[loopConn]]
	// lastSweep is when the idle-timeout sweep last ran (loop only).
	lastSweep time.Time
}

// newEventLoops starts one loop per thread (threads, else GOMAXPROCS).
func newEventLoops(s *Server) (eventLoops, error) {
	n := s.cfg.EffectiveThreads()
	ls := &netLoops{s: s}
	for range n {
		epfd, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
		if err != nil {
			for _, l := range ls.loops {
				_ = syscall.Close(l.epfd)
			}
			return nil, fmt.Errorf("epoll_create1: %w", err)
		}
		ls.loops = append(ls.loops, &netLoop{s: s, epfd: epfd, conns: map[int32]*loopConn{}})
	}
	for _, l := range ls.loops {
		s.wg.Add(1)
		go l.run()
	}
	s.log.Info("serving TCP connections from event loops", "net-mode", "epoll", "loops", n)
	return ls, nil
}

// name is INFO's multiplexing_api.
func (ls *netLoops) name() string { return "epoll" }

// clients is INFO's loop_clients: the clients registered on every loop.
func (ls *netLoops) clients() int {
	n := 0
	for _, l := range ls.loops {
		l.mu.Lock()
		n += len(l.conns)
		l.mu.Unlock()
	}
	return n
}

// accept takes a plain TCP connection: it moves the socket to a raw
// descriptor outside Go's poller, creates the client and registers it with
// the next loop. Other connection types are left to the goroutine path. A
// connection that fails here is closed and reported as taken.
func (ls *netLoops) accept(conn net.Conn) bool {
	tc, ok := conn.(*net.TCPConn)
	if !ok {
		return false
	}
	fd, err := rawDup(tc)
	laddr, raddr := tc.LocalAddr(), tc.RemoteAddr()
	_ = tc.Close() // the socket lives on in fd; Go's poller lets go of it
	if err != nil {
		ls.s.log.Warn("event loop: cannot take connection", "err", err)
		return true
	}
	h := &loopConn{fd: fd, laddr: laddr, raddr: raddr}
	c := ls.s.newClient(h)
	c.onLoop = true
	h.c = c
	l := ls.loops[int(ls.next.Add(1))%len(ls.loops)]
	if err := l.register(h); err != nil {
		ls.s.log.Warn("event loop: cannot register connection", "err", err)
		ls.s.closeClient(c)
		h.release()
	}
	return true
}

// rawDup returns a close-on-exec, non-blocking duplicate of tc's socket.
func rawDup(tc *net.TCPConn) (int, error) {
	rc, err := tc.SyscallConn()
	if err != nil {
		return -1, err
	}
	nfd, derr := -1, error(nil)
	if err := rc.Control(func(fd uintptr) {
		r, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_DUPFD_CLOEXEC, 0)
		if errno != 0 {
			derr = errno
			return
		}
		nfd = int(r)
	}); err != nil {
		return -1, err
	}
	if derr != nil {
		return -1, fmt.Errorf("dup: %w", derr)
	}
	if err := syscall.SetNonblock(nfd, true); err != nil {
		_ = syscall.Close(nfd)
		return -1, err
	}
	return nfd, nil
}

// register adds h to the loop and to its epoll set, level-triggered. The
// descriptor is read before h is published, and added to epoll under mu:
// once h is in conns the loop may close or hand it over, which changes
// h.fd, and closeAll must not tear it down before it is in the epoll set.
func (l *netLoop) register(h *loopConn) error {
	fd := h.fd
	ev := syscall.EpollEvent{Events: syscall.EPOLLIN | syscall.EPOLLRDHUP, Fd: int32(fd)}
	l.mu.Lock()
	defer l.mu.Unlock()
	// Published before epoll can report it, so its first event finds it.
	l.slotLocked(fd).Store(h)
	if err := syscall.EpollCtl(l.epfd, syscall.EPOLL_CTL_ADD, fd, &ev); err != nil {
		l.slotLocked(fd).Store(nil)
		return err
	}
	l.conns[int32(fd)] = h
	return nil
}

// slotLocked returns fd's entry in byFD, growing the table to hold it. The
// caller holds mu.
func (l *netLoop) slotLocked(fd int) *atomic.Pointer[loopConn] {
	var tab []atomic.Pointer[loopConn]
	if p := l.byFD.Load(); p != nil {
		tab = *p
	}
	if fd >= len(tab) {
		grown := make([]atomic.Pointer[loopConn], max(fd+1, 2*len(tab), 64))
		for i := range tab {
			grown[i].Store(tab[i].Load())
		}
		l.byFD.Store(&grown)
		tab = grown
	}
	return &tab[fd]
}

// unregister removes h from the epoll set and the loop. Loop only. The
// entry is cleared before the descriptor is closed, so a reused descriptor
// number never finds h.
func (l *netLoop) unregister(h *loopConn) {
	fd := h.fd
	if fd < 0 {
		return
	}
	_ = syscall.EpollCtl(l.epfd, syscall.EPOLL_CTL_DEL, fd, nil)
	l.mu.Lock()
	if l.conns[int32(fd)] == h {
		delete(l.conns, int32(fd))
	}
	l.slotLocked(fd).CompareAndSwap(h, nil)
	l.mu.Unlock()
}

// lookup returns the connection registered on fd, or nil, without taking
// mu: one atomic load of the table and one of the entry.
func (l *netLoop) lookup(fd int32) *loopConn {
	p := l.byFD.Load()
	if p == nil || int(fd) < 0 || int(fd) >= len(*p) {
		return nil
	}
	return (*p)[fd].Load()
}

// run is the loop: wait for readable sockets, serve each, sweep idle
// clients, and at shutdown close what is left.
func (l *netLoop) run() {
	defer l.s.wg.Done()
	events := make([]syscall.EpollEvent, loopEvents)
	for {
		if l.s.closing.Load() {
			l.closeAll()
			return
		}
		n, err := syscall.EpollWait(l.epfd, events, loopWaitMs)
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			l.s.log.Error("event loop: epoll_wait failed", "err", err)
			l.closeAll()
			return
		}
		for i := range n {
			if h := l.lookup(events[i].Fd); h != nil {
				l.serve(h)
			}
		}
		l.sweepIdle()
	}
}

// closeAll closes every client still on the loop and its epoll descriptor.
func (l *netLoop) closeAll() {
	l.mu.Lock()
	hs := make([]*loopConn, 0, len(l.conns))
	for _, h := range l.conns {
		hs = append(hs, h)
	}
	l.mu.Unlock()
	for _, h := range hs {
		l.teardown(h)
	}
	_ = syscall.Close(l.epfd)
}

// sweepIdle closes clients idle for longer than timeout, about once a
// second, as goroutine mode's read deadline does. Pub/Sub clients and
// replicas never reach a loop.
func (l *netLoop) sweepIdle() {
	to := l.s.cfg.Timeout.Load()
	if to <= 0 || time.Since(l.lastSweep) < time.Second {
		return
	}
	l.lastSweep = time.Now()
	now := l.s.unixTime.Load()
	var idle []*loopConn
	l.mu.Lock()
	for _, h := range l.conns {
		if now-h.c.lastInteraction.Load() > to {
			idle = append(idle, h)
		}
	}
	l.mu.Unlock()
	for _, h := range idle {
		l.teardown(h)
	}
}

// teardown closes the client and releases its descriptor. Loop only.
func (l *netLoop) teardown(h *loopConn) {
	l.unregister(h)
	l.s.closeClient(h.c)
	h.release()
}

// serve reads h's input and runs every complete request in it, then writes
// what the requests replied. A panic closes only this client, as in
// serveClient.
func (l *netLoop) serve(h *loopConn) {
	s, c := l.s, h.c
	defer func() {
		if r := recover(); r != nil {
			s.log.Error("client loop panic", "client", c.id, "err", r, "stack", string(debug.Stack()))
			s.stats.unexpectedErrors.Add(1)
			l.teardown(h)
		}
	}()
	c.clockBase = time.Time{} // the loop waited for this input
	budget := loopReadBudget
	// drained is set by a read that came back short: it took all the input
	// that had arrived, so once that input is used up the loop writes the
	// replies and goes back to epoll, which reports the socket again
	// (level-triggered) when more arrives. Reading again instead would cost
	// a system call that, without pipelining, nearly always fails with
	// EAGAIN.
	drained := false
	// slow is loop-slow-handoff-us, read once per event: a client whose
	// command ran longer leaves the loop after it, so it can hold up the
	// loop's other clients once at most. 0 turns it off.
	slow := time.Duration(s.cfg.LoopSlowHandoffUs.Load()) * time.Microsecond
	for {
		c.reader.Unauthenticated = !c.authed && s.acl.authRequired.Load()
		args, res := c.reader.TryReadCommand()
		switch res {
		case resp.TryOK:
			cmd, why := s.loopHandOff(c, args)
			if why != loopStay {
				l.handOff(h, args, why)
				return
			}
			c.lastDur = 0
			if !s.serveLooked(c, cmd, args) {
				l.teardown(h)
				return
			}
			if slow > 0 && c.lastDur > slow {
				s.latency.add("loop-stall", time.Now(), c.lastDur)
				l.handOff(h, nil, loopLeaveSlow)
				return
			}
			if c.trackUsed || c.inPubSub() || c.luaDebug != ldbOff || h.backlogged() {
				// The request left the client needing pushes or a debugger,
				// or with output its socket cannot take yet: each wants a
				// goroutine.
				l.handOff(h, nil, loopLeaveWait)
				return
			}
		case resp.TryMore:
			if budget == 0 || drained {
				l.flush(h)
				return
			}
			budget--
			short, err := c.reader.Fill()
			drained = short
			if err == nil {
				continue
			}
			if errors.Is(err, errWouldBlock) {
				l.flush(h)
				return
			}
			if !errors.Is(err, io.EOF) && !errors.Is(err, errLoopConnClosed) {
				s.log.Debug("event loop: read failed", "client", c.id, "err", err)
			}
			l.teardown(h)
			return
		default: // resp.TrySlow: let ReadCommand parse it
			l.handOff(h, nil, loopLeaveWait)
			return
		}
	}
}

// flush writes h's buffered replies, if any; a failed write closes it and
// output the socket cannot take yet hands it over.
func (l *netLoop) flush(h *loopConn) {
	c := h.c
	if c.writer.Len() == 0 {
		return
	}
	if !l.s.flushBatchNow(c) {
		l.teardown(h)
		return
	}
	if h.backlogged() {
		l.handOff(h, nil, loopLeaveWait)
	}
}

// handOff moves h's client to a goroutine of its own for good: the socket
// leaves epoll and becomes a goroutine-mode connection. The goroutine sends
// the backlog the loop could not write, then the replies still buffered,
// then runs first (when not nil) and the client's input from where the loop
// left it (serveClientFrom). The client's write mutex is held from before
// the hand-over until the backlog is out, so no other output (a push)
// overtakes it. why is counted in INFO stats, and the client's onLoop is
// cleared.
func (l *netLoop) handOff(h *loopConn, first [][]byte, why loopReason) {
	s, c := l.s, h.c
	s.countHandOff(why)
	c.onLoop = false
	l.unregister(h)
	c.writeMu.Lock()
	backlog, err := h.detach()
	if err != nil {
		c.writeMu.Unlock()
		s.closeClient(c)
		h.release()
		return
	}
	c.clockBase = time.Time{}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		var werr error
		if len(backlog) > 0 {
			_, werr = c.conn.Write(backlog)
		}
		c.writeMu.Unlock()
		if werr != nil || (c.writer.Len() > 0 && !s.flushBatchNow(c)) {
			s.closeClient(c)
			return
		}
		s.serveClientFrom(c, first)
	}()
}
