//go:build linux

// Which requests make an event loop hand its client to a goroutine
// (net-mode epoll; see netloop_linux.go).

package server

import "slices"

// loopHandOffCommands are the commands that always leave the event loop,
// besides the blocking ones: WAIT, Pub/Sub, MONITOR, replication, scripts,
// DEBUG, MIGRATE, SAVE and SHUTDOWN. markLoopHandOff flags them by their
// original names, so a renamed command keeps its policy.
var loopHandOffCommands = []string{"wait", "waitaof", "subscribe", "psubscribe", "ssubscribe", "monitor",
	"sync", "psync", "replicaof", "slaveof", "failover", "migrate", "debug",
	"eval", "evalsha", "eval_ro", "evalsha_ro", "fcall", "fcall_ro",
	"save", "shutdown"}

// loopSlowCommands are the commands, besides the global and lockall ones,
// whose cost can grow with the data rather than with the request: set and
// sorted-set algebra over whole keys, and SORT. A client leaves its loop
// before running one (loopLeavePredicted), so it cannot hold up the other
// clients on the loop. Single-key reads with a range the request bounds
// (LRANGE, ZRANGE, HGETALL) stay; the measured hand-off (loop-slow-handoff-us)
// catches the large ones.
var loopSlowCommands = []string{"sort", "sort_ro",
	"sunion", "sinter", "sdiff", "sunionstore", "sinterstore", "sdiffstore", "sintercard",
	"zunion", "zinter", "zdiff", "zunionstore", "zinterstore", "zdiffstore", "zintercard", "zrangestore"}

// loopBoundedGlobal are the global commands that stay on the loop: SCAN's
// COUNT bounds each call, and RANDOMKEY samples.
var loopBoundedGlobal = []string{"scan", "randomkey"}

// markLoopHandOff sets Command.loopLeave and loopAOF; registerCommands calls
// it once the table, module commands included, is built. The blocking
// commands and loopHandOffCommands may wait (loopLeaveWait). The global and
// lockall commands, other than loopBoundedGlobal, and loopSlowCommands may
// run long (loopLeavePredicted). Names are the original ones, so a renamed
// command keeps its policy.
func markLoopHandOff(table map[string]*Command) {
	for _, cmd := range table {
		cmd.loopAOF = cmd.Has(FlagWrite) || cmd.Name == "exec"
		switch {
		case cmd.Has(FlagBlocking) || slices.Contains(loopHandOffCommands, cmd.Name):
			cmd.loopLeave = loopLeaveWait
		case slices.Contains(loopSlowCommands, cmd.Name),
			(cmd.Has(FlagGlobal) || cmd.Has(FlagLockAll)) && !slices.Contains(loopBoundedGlobal, cmd.Name):
			cmd.loopLeave = loopLeavePredicted
		}
	}
}

// loopHandOff looks up the command of args, returned for the caller to run
// (nil when unknown), and reports whether, and why, c must leave its event
// loop before running it: loopStay to run it on the loop. The request, or
// the server's state, could make it wait: CLIENT PAUSE, a failover pause or
// a running script (a command would wait for them holding up the loop), a
// command markLoopHandOff flagged, a write under appendfsync always (its
// reply waits for an fsync), a paced AUTH or HELLO, and CLIENT and CLUSTER
// subcommands other than the quick ones clients send when they connect, and
// a VSIM ... TRUTH while the distcache-gpu helper may answer it (it waits
// for the helper; every other VSIM stays and runs on the CPU). An unknown
// command stays: it only gets an error reply.
func (s *Server) loopHandOff(c *Client, args [][]byte) (*Command, loopReason) {
	cmd := s.lookupCommand(args[0])
	if s.pauseEnd.Load() != 0 || s.failoverPaused.Load() || s.scripts.active.Load() > 0 {
		return cmd, loopLeaveWait
	}
	if cmd == nil {
		return nil, loopStay
	}
	if cmd.loopLeave != loopStay {
		return cmd, cmd.loopLeave
	}
	if cmd.loopAOF && s.propagator.aofAlways() {
		return cmd, loopLeavePredicted
	}
	leave := false
	switch cmd.Name {
	case "auth", "hello":
		leave = s.cfg.AuthThrottle.Load() && s.authThrottle.pacedNow(c.authSrc)
	case "client":
		leave = len(args) < 2 || !loopClientSub(args[1])
	case "cluster":
		leave = len(args) < 2 || !loopClusterSub(args[1])
	case "vsim":
		leave = s.gpuMayRouteTruth() && vsimHasTruth(args)
	}
	if leave {
		return cmd, loopLeaveWait
	}
	return cmd, loopStay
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
