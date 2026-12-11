// net-mode: how client connections are served. goroutine (the default)
// gives each connection its own goroutine (serveClient); epoll serves TCP
// connections from a few event loops on Linux (netloop_linux.go).

package server

import (
	"errors"
	"net"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
)

// eventLoops takes accepted connections in net-mode epoll.
type eventLoops interface {
	// accept takes over conn and reports true, or reports false and leaves
	// conn to the goroutine path (a connection type it does not serve).
	accept(conn net.Conn) bool
	// name is the INFO multiplexing_api value.
	name() string
}

// startEventLoops starts the event loops when net-mode is epoll and the
// system supports it; otherwise it logs why and leaves goroutine mode on.
func (s *Server) startEventLoops() {
	if s.cfg.NetMode() != config.NetModeEpoll {
		return
	}
	l, err := newEventLoops(s)
	if err != nil {
		s.log.Warn("net-mode epoll unavailable, serving connections on goroutines", "err", err)
		return
	}
	s.loops = l
}

// multiplexingAPI is INFO's multiplexing_api: how connections are served.
func (s *Server) multiplexingAPI() string {
	if s.loops != nil {
		return s.loops.name()
	}
	return "goroutines"
}

// flushBatchNow writes c's buffered replies whatever input is buffered, as
// flushBatch does at the end of a batch. It reports false when the write
// failed and the connection must close.
func (s *Server) flushBatchNow(c *Client) bool {
	c.batchCmds, c.coalesced = 0, false
	if err := c.flushAs(c.trackUsed); err != nil {
		if errors.Is(err, resp.ErrOutputLimit) {
			s.closeForOutputLimit(c)
		}
		return false
	}
	return true
}
