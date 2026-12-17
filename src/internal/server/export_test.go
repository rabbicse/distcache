// Test-only exports: hooks that let the server_test package reach a few
// internals (test commands, dispatch, recovered-panic count, link timeout).

package server

import (
	"context"
	"io"
	"net"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// RegisterTestCommand adds a write command named name (arity -1) running h.
// It writes to s.cmds without synchronisation, so call it before any client
// connects (right after testutil.StartServer returns, before dialling) and
// never while commands are executing.
func (s *Server) RegisterTestCommand(name string, h func(*Ctx)) {
	s.addCommand(commandSpec{name, -1, "write", 1, 1, 1, "test", h, nil}, nil, nil)
}

// ClientReplyWrites returns how many times the reply writer of the client
// with CLIENT ID id has written to its socket, or 0 when no such client is
// connected. Reply-write tests compare it before and after a pipeline.
func (s *Server) ClientReplyWrites(id int64) uint64 {
	s.clientsMu.RLock()
	c := s.clients[id]
	s.clientsMu.RUnlock()
	if c == nil {
		return 0
	}
	return c.writer.Flushes()
}

// CommandNames returns the sorted names of every registered top-level command.
// It reads s.cmds unsynchronised, so call it when no commands are executing.
func (s *Server) CommandNames() []string { return s.sortedCommandNames() }

// DispatchFunc returns a function that runs argv through processCommand on a
// private in-process client whose replies are discarded. It measures dispatch
// cost without RESP parsing or socket I/O (BenchmarkProcessCommandGet). The
// returned function is not safe for concurrent use.
func (s *Server) DispatchFunc(argv [][]byte) func() {
	c := s.NewSession().c
	c.writer = resp.NewWriter(io.Discard, 2)
	c.writer.Mu = &c.writeMu
	return func() {
		s.processCommand(c, argv)
		c.writer.Reset()
	}
}

// DispatchFuncAs is DispatchFunc for a client authenticated as user, for
// measuring the permission check of a restricted user.
func (s *Server) DispatchFuncAs(user, pass string, argv [][]byte) func() {
	ss := s.NewSession()
	if !s.authenticate(ss.c, user, pass) {
		panic("DispatchFuncAs: AUTH " + user + " failed")
	}
	c := ss.c
	c.writer = resp.NewWriter(io.Discard, 2)
	c.writer.Mu = &c.writeMu
	return func() {
		s.processCommand(c, argv)
		c.writer.Reset()
	}
}

// UnexpectedErrors returns how many handler or client-loop panics the server
// has recovered from.
func (s *Server) UnexpectedErrors() int64 { return s.stats.unexpectedErrors.Load() }

// SetReplReadTimeout makes the replica drop its master link after d without
// input instead of the default 60 s. Call it before REPLICAOF; it applies
// from the next handshake or stream the replica starts.
func (s *Server) SetReplReadTimeout(d time.Duration) { s.replication.readTimeout.Store(int64(d)) }

// SetReplKeepalive makes the master send its full sync keepalives every d
// instead of the default period.
func (s *Server) SetReplKeepalive(d time.Duration) { s.replication.keepalive.Store(int64(d)) }

// HoldSnapshots keeps any snapshot from starting until release is called, so
// a full sync takes as long as a test needs.
func (s *Server) HoldSnapshots() (release func()) {
	s.keyspace.HoldSnapshots()
	return s.keyspace.ReleaseSnapshots
}

// LockPropagator takes the propagator mutex directly, without draining the
// units writers have pushed, as a stalled lock holder would. Release it with
// exactly one of the returned functions: unlockRaw releases the mutex and
// nothing else; unlockDrain releases it through propagator.unlock, which
// drains whatever was pushed while it was held.
func (s *Server) LockPropagator() (unlockRaw, unlockDrain func()) {
	p := s.propagator
	p.mu.Lock()
	return p.mu.Unlock, p.unlock
}

// SetApplyWorkerHook makes every replica's parallel-apply workers run h
// before each command they apply; nil removes it. Set it before the link
// starts applying and clear it after the link has ended.
func SetApplyWorkerHook(h func(args [][]byte)) {
	if h == nil {
		applyWorkerHook.Store(nil)
		return
	}
	applyWorkerHook.Store(&h)
}

// SetReaderBatchHook makes every replica's stream reader run h when it
// starts a batch, right after deciding whether the batch is forwarded; nil
// removes it. Set it before the link starts reading and clear it after the
// link has ended.
func SetReaderBatchHook(h func(forward bool)) {
	if h == nil {
		readerBatchHook.Store(nil)
		return
	}
	readerBatchHook.Store(&h)
}

// MigrateCached returns how many idle MIGRATE target connections are cached.
func (s *Server) MigrateCached() int { return s.migrate.cachedCount() }

// MigrateCloseIdle runs the cron's idle sweep of the MIGRATE connection cache
// as if the time were now.
func (s *Server) MigrateCloseIdle(now time.Time) { s.migrate.closeIdle(now) }

// SetMigrateDial replaces the dialer MIGRATE uses for new target
// connections. Call it before any MIGRATE runs.
func (s *Server) SetMigrateDial(dial func(ctx context.Context, network, addr string) (net.Conn, error)) {
	s.migrate.mu.Lock()
	defer s.migrate.mu.Unlock()
	s.migrate.dial = dial
}

// RedactArgs exposes redactArgs for its benchmark.
func RedactArgs(cmd *Command, args [][]byte) [][]byte { return redactArgs(cmd, args) }

// LookupCommand returns the command table entry for name.
func (s *Server) LookupCommand(name string) *Command { return s.lookupCommand([]byte(name)) }

// SignalBlockedForTest wakes every blocked client, as a replica's dataset
// load does, so each re-runs its command.
func (s *Server) SignalBlockedForTest() { s.blocker.signalAll() }

// SetInflightForTest sets or clears the failover in-flight mark of ss, to
// stand in for a write that is stuck mid-execution.
func (ss *Session) SetInflightForTest(v bool) { ss.c.inflight.Store(v) }

// BlockWaits returns how many times a command has gone to sleep waiting for
// a key since startup (a re-block after a wake-up counts again). It is for
// tests and diagnostics.
func (s *Server) BlockWaits() int64 { return s.stats.totalBlocking.Load() }
