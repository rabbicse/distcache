//go:build linux

// Which requests make an event loop hand its client to a goroutine
// (net-mode epoll; see netloop_linux.go).

package server

// loopHandOffCommands are the commands that always leave the event loop,
// besides the blocking ones: WAIT, Pub/Sub, MONITOR, replication, scripts,
// DEBUG, MIGRATE, SAVE and SHUTDOWN. markLoopHandOff flags them by their
// original names, so a renamed command keeps its policy.
var loopHandOffCommands = []string{"wait", "waitaof", "subscribe", "psubscribe", "ssubscribe", "monitor",
	"sync", "psync", "replicaof", "slaveof", "failover", "migrate", "debug",
	"eval", "evalsha", "eval_ro", "evalsha_ro", "fcall", "fcall_ro",
	"save", "shutdown"}

// markLoopHandOff sets Command.loopHandOff on the blocking commands and on
// loopHandOffCommands; registerCommands calls it once the table is built.
func markLoopHandOff(table map[string]*Command) {
	for _, cmd := range table {
		if cmd.Has(FlagBlocking) {
			cmd.loopHandOff = true
			continue
		}
		for _, n := range loopHandOffCommands {
			if cmd.Name == n {
				cmd.loopHandOff = true
				break
			}
		}
	}
}

// loopHandOff looks up the command of args, returned for the caller to run
// (nil when unknown), and reports whether c must leave its event loop before
// running it, because the request, or the server's state, could make it
// wait: CLIENT PAUSE, a failover pause or a running script (a command would
// wait for them holding up the loop), a command flagged by markLoopHandOff,
// a paced AUTH or HELLO, and CLIENT and CLUSTER subcommands other than the
// quick ones clients send when they connect. An unknown command stays: it
// only gets an error reply.
func (s *Server) loopHandOff(c *Client, args [][]byte) (*Command, bool) {
	cmd := s.lookupCommand(args[0])
	if s.pauseEnd.Load() != 0 || s.failoverPaused.Load() || s.scripts.active.Load() > 0 {
		return cmd, true
	}
	if cmd == nil {
		return nil, false
	}
	if cmd.loopHandOff {
		return cmd, true
	}
	switch cmd.Name {
	case "auth", "hello":
		return cmd, s.cfg.AuthThrottle.Load() && s.authThrottle.pacedNow(c.authSrc)
	case "client":
		return cmd, len(args) < 2 || !loopClientSub(args[1])
	case "cluster":
		return cmd, len(args) < 2 || !loopClusterSub(args[1])
	}
	return cmd, false
}

// loopClientSub reports whether a CLIENT subcommand runs on the loop: the
// ones that only read or set this connection's own fields.
func loopClientSub(sub []byte) bool {
	for _, n := range []string{"setname", "getname", "setinfo", "id", "info", "list", "no-evict", "no-touch", "reply"} {
		if isLowerASCII(sub, n) {
			return true
		}
	}
	return false
}

// loopClusterSub reports whether a CLUSTER subcommand runs on the loop: the
// ones that only read the node's view of the cluster.
func loopClusterSub(sub []byte) bool {
	for _, n := range []string{"slots", "shards", "nodes", "info", "myid", "myshardid", "keyslot",
		"countkeysinslot", "getkeysinslot", "links"} {
		if isLowerASCII(sub, n) {
			return true
		}
	}
	return false
}
