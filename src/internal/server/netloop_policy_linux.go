//go:build linux

// Which requests make an event loop hand its client to a goroutine
// (net-mode epoll; see netloop_linux.go).

package server

// loopHandOff reports whether c must leave its event loop before running
// args, because the request, or the server's state, could make it wait:
// CLIENT PAUSE, a failover pause or a running script (a command would wait
// for them holding up the loop), a blocking command, WAIT, Pub/Sub, MONITOR,
// replication, scripts, DEBUG, MIGRATE, SAVE, SHUTDOWN, a paced AUTH or
// HELLO, and CLIENT and CLUSTER subcommands other than the quick ones
// clients send when they connect. An unknown command stays: it only gets an
// error reply.
func (s *Server) loopHandOff(c *Client, args [][]byte) bool {
	if s.pauseEnd.Load() != 0 || s.failoverPaused.Load() || s.scripts.active.Load() > 0 {
		return true
	}
	cmd := s.lookupCommand(args[0])
	if cmd == nil {
		return false
	}
	if cmd.Has(FlagBlocking) {
		return true
	}
	switch cmd.Name {
	case "wait", "waitaof", "subscribe", "psubscribe", "ssubscribe", "monitor",
		"sync", "psync", "replicaof", "slaveof", "failover", "migrate", "debug",
		"eval", "evalsha", "eval_ro", "evalsha_ro", "fcall", "fcall_ro",
		"save", "shutdown":
		return true
	case "auth", "hello":
		return s.cfg.AuthThrottle.Load() && s.authThrottle.pacedNow(c.authSrc)
	case "client":
		return len(args) < 2 || !loopClientSub(args[1])
	case "cluster":
		return len(args) < 2 || !loopClusterSub(args[1])
	}
	return false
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
