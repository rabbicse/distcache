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
	// clients is the number of clients the loops serve now (INFO
	// loop_clients).
	clients() int
}

// loopReason says why a client leaves its event loop for a goroutine, or
// that it stays (loopStay). INFO counts hand-offs by it.
type loopReason uint8

const (
	// loopStay: the request runs on the loop.
	loopStay loopReason = iota
	// loopLeavePredicted: the command's cost can grow with the data and not
	// the request (KEYS, SORT, SUNION...), or it is a write under appendfsync
	// always, whose reply waits for an fsync (INFO loop_handoffs_predicted).
	loopLeavePredicted
	// loopLeaveWait: the request could wait (blocking commands, WAIT,
	// Pub/Sub, scripts, pauses...) or the client needs a goroutine for what
	// it left behind: pushes, a debugger, output the socket cannot take,
	// input the non-blocking parser refuses (INFO loop_handoffs_other).
	loopLeaveWait
	// loopLeaveSlow: the client's last command ran on the loop for longer
	// than loop-slow-handoff-us (INFO loop_handoffs_slow).
	loopLeaveSlow
)

// countHandOff records a hand-off for why in INFO stats.
func (s *Server) countHandOff(why loopReason) {
	switch why {
	case loopLeavePredicted:
		s.stats.loopHandoffsPredicted.Add(1)
	case loopLeaveSlow:
		s.stats.loopHandoffsSlow.Add(1)
	default:
		s.stats.loopHandoffsOther.Add(1)
	}
}

// loopClients is INFO loop_clients: the clients on event loops, 0 in
// goroutine mode.
func (s *Server) loopClients() int {
	if s.loops != nil {
		return s.loops.clients()
	}
	return 0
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
