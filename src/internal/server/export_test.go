package server

import (
	"io"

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
