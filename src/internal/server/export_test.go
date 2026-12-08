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
