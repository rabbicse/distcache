// Test-only exports: hooks that let the server_test package reach a few
// internals (test commands, dispatch, recovered-panic count, link timeout).

package server

import (
	"io"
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

// UnexpectedErrors returns how many handler or client-loop panics the server
// has recovered from.
func (s *Server) UnexpectedErrors() int64 { return s.stats.unexpectedErrors.Load() }

// SetReplReadTimeout makes the replica drop its master link after d without
// input instead of the default 60 s. Call it before REPLICAOF; it applies
// from the next stream the replica starts.
func (s *Server) SetReplReadTimeout(d time.Duration) { s.replication.readTimeout.Store(int64(d)) }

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
