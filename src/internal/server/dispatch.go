// Command dispatch: pre-exec checks, shard locking and post-exec side effects.

package server

import (
	"bytes"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/acl"
	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// errInternal is the reply sent when a command handler panics.
const errInternal = "ERR internal error"

func (s *Server) lookupCommand(name []byte) *Command {
	var buf [32]byte
	if len(name) <= len(buf) {
		b := buf[:len(name)]
		for i, ch := range name {
			if ch >= 'A' && ch <= 'Z' {
				ch += 32
			}
			b[i] = ch
		}
		return s.commands[string(b)]
	}
	return s.commands[strings.ToLower(string(name))]
}

// pubsub context (RESP2) allows only these commands.
func allowedInPubSub(name string) bool {
	switch name {
	case "subscribe", "unsubscribe", "psubscribe", "punsubscribe", "ssubscribe", "sunsubscribe",
		"ping", "quit", "reset":
		return true
	}
	return false
}

func argsPreview(args [][]byte) string {
	var b strings.Builder
	for i, a := range args {
		if i >= 128 {
			break
		}
		b.WriteString("'")
		if len(a) > 128 {
			a = a[:128]
		}
		b.Write(a)
		b.WriteString("' ")
	}
	return b.String()
}

// processCommand performs the pre-execution checks of Redis' processCommand
// and then runs (or queues) the command.
func (s *Server) processCommand(c *Client, args [][]byte) {
	s.processLooked(c, s.lookupCommand(args[0]), args)
}

// processLooked is processCommand for a caller that has already looked the
// command up: cmd is lookupCommand(args[0]), nil for an unknown command.
func (s *Server) processLooked(c *Client, cmd *Command, args [][]byte) {
	w := c.writer
	switch c.replyMode {
	case replyOff, replySkip:
		w = resp.NewWriter(nil, c.proto)
		if c.replyMode == replySkip {
			c.replyMode = replyOn
		}
	case replySkipNext:
		c.replyMode = replySkip
	}
	if cmd == nil {
		s.stats.errorReplies.Add(1)
		w.WriteError("ERR unknown command '" + truncate(string(args[0]), 128) + "', with args beginning with: " + argsPreview(args[1:]))
		if c.multi != nil {
			c.multi.dirty = true
		}
		return
	}
	if (cmd.Arity > 0 && len(args) != cmd.Arity) || (cmd.Arity < 0 && len(args) < -cmd.Arity) {
		s.stats.errorReplies.Add(1)
		cmd.Rejected.Add(1)
		w.WriteError("ERR wrong number of arguments for '" + cmd.Name + "' command")
		if c.multi != nil {
			c.multi.dirty = true
		}
		return
	}
	if !c.authed && !cmd.Has(FlagNoAuth) {
		if !s.acl.authRequired.Load() {
			c.authed = true
		} else {
			s.stats.errorReplies.Add(1)
			cmd.Rejected.Add(1)
			w.WriteError(errNoAuth)
			if c.multi != nil {
				c.multi.dirty = true
			}
			return
		}
	}
	// ACL permissions: one load and a predictable branch for a user that may
	// run everything (perms nil), the full check otherwise.
	if u := c.perms.Load(); u != nil && s.aclDenied(c, u, cmd, args, w) {
		return
	}
	// Cluster routing: one nil check while cluster mode is off. The master
	// link and AOF loading (isMaster) are never redirected.
	if s.cluster != nil && !c.isMaster {
		if msg := s.clusterRedirect(c, cmd, args); msg != "" {
			s.clusterRejected(c, cmd, msg)
			w.WriteError(msg)
			return
		}
	}
	if c.multi != nil && !cmd.Has(FlagTxControl) {
		if cmd.Has(FlagNoMulti) {
			w.WriteError("ERR Command not allowed inside a transaction")
			c.multi.dirty = true
			return
		}
		if rejected := s.preExecRejection(c, cmd, args); rejected != "" {
			w.WriteError(rejected)
			c.multi.dirty = true
			return
		}
		cp := make([][]byte, len(args))
		copy(cp, args)
		c.multi.cmds = append(c.multi.cmds, queuedCmd{cmd: cmd, args: cp})
		c.multiLen.Store(int32(len(c.multi.cmds)))
		w.WriteSimple("QUEUED")
		return
	}
	if c.proto < 3 && c.inPubSub() && !allowedInPubSub(cmd.Name) {
		w.WriteError("ERR Can't execute '" + cmd.Name + "': only (P|S)SUBSCRIBE / (P|S)UNSUBSCRIBE / PING / QUIT / RESET are allowed in this context")
		return
	}
	if rejected := s.preExecRejection(c, cmd, args); rejected != "" {
		s.stats.errorReplies.Add(1)
		cmd.Rejected.Add(1)
		w.WriteError(rejected)
		return
	}
	if s.waitPause(cmd) {
		c.clockEnd = time.Time{} // time passed since the last command ended
	}
	// Only commands that can write reach enterWrite: a plain read skips the call.
	var tracked, waited bool
	if cmd.Flags&(pausableFlags|FlagTxControl) != 0 {
		tracked, waited = s.enterWrite(c, cmd)
	}
	if waited {
		c.clockEnd = time.Time{}
		// A failover pause ended: this node may have become a replica, or
		// (cluster mode) lost the slot.
		rejected := s.preExecRejection(c, cmd, args)
		if rejected == "" && s.cluster != nil && !c.isMaster {
			rejected = s.clusterRoute(c, cmd, args)
		}
		if rejected != "" {
			if tracked {
				c.inflight.Store(false)
			}
			s.stats.errorReplies.Add(1)
			cmd.Rejected.Add(1)
			w.WriteError(rejected)
			return
		}
	}
	s.feedMonitors(c, args)
	// The context of a top-level call goes back to the client for reuse,
	// so call returns nil here.
	s.call(c, cmd, args, w, nil, false, false)
	if tracked {
		c.inflight.Store(false)
	}
	if len(c.leftover) > 0 {
		s.runLeftover(c)
	}
}

// applyMaster runs args, whose command the replica's stream reader resolved
// as cmd, for c, a master-link client (the replica's applier or one of its
// parallel-apply workers). It does exactly what processCommand does for such
// a client, without the steps that cannot apply to one:
//
//   - the command is already looked up (the table does not change after
//     startup, so the reader's lookup is the one processCommand would make);
//   - preExecRejection returns "" for a master client (every check in it is
//     guarded by !c.isMaster), as do the cluster routing, enterWrite and
//     feedMonitors steps.
//
// Anything else goes through processCommand unchanged: an unknown command, a
// wrong arity (both answered with an error and counted), a client that is
// not authenticated, has ACL permissions, is inside MULTI, has a reply mode
// other than on, or is subscribed, and any client that is not a master
// client. The command still waits for CLIENT PAUSE, as in processCommand.
func (s *Server) applyMaster(c *Client, cmd *Command, args [][]byte) {
	if cmd == nil || !c.isMaster || !c.authed || c.multi != nil || c.replyMode != replyOn ||
		(cmd.Arity > 0 && len(args) != cmd.Arity) || (cmd.Arity < 0 && len(args) < -cmd.Arity) ||
		c.perms.Load() != nil || (c.proto < 3 && c.inPubSub()) {
		s.processCommand(c, args)
		return
	}
	s.waitPause(cmd)
	s.call(c, cmd, args, c.writer, nil, false, false)
	if len(c.leftover) > 0 {
		s.runLeftover(c)
	}
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// preExecRejection returns an error message when the command can't run now.
func (s *Server) preExecRejection(c *Client, cmd *Command, args [][]byte) string {
	if s.loading.Load() && !cmd.Has(FlagLoading) && !c.isMaster {
		return "LOADING DistCache is loading the dataset in memory"
	}
	if s.scripts.busy() && !cmd.Has(FlagAllowBusy) && !c.isMaster {
		switch cmd.Name {
		case "script", "function", "shutdown":
		default:
			return "BUSY Redis is busy running a script. You can only call SCRIPT KILL or SHUTDOWN NOSAVE."
		}
	}
	if cmd.Has(FlagWrite) && s.replication.isReplica() && s.cfg.ReplicaReadOnly.Load() && !c.isMaster {
		return errReadonly
	}
	if cmd.Has(FlagDenyOOM) && s.cfg.MaxMemory.Load() > 0 && !c.isMaster {
		c.clockEnd = time.Time{} // evicting takes time: commandTime reads the clock
		if s.performEvictions() == evictFail {
			return errOOM
		}
	}
	if cmd.Has(FlagWrite) && s.cfg.StopWritesOnBgsave.Load() && !s.stats.lastBgsaveOK.Load() &&
		len(s.cfg.Save) > 0 && !c.isMaster {
		return "MISCONF Errors writing to disk; write commands are disabled. Check logs for details."
	}
	if cmd.Has(FlagWrite) && !c.isMaster {
		if msg := s.propagator.aofWriteError(); msg != "" {
			return "MISCONF Errors writing to the AOF file: " + msg
		}
	}
	return ""
}

// waitPause holds a command back while CLIENT PAUSE pauses it: those with
// pausableFlags for WRITE, all for ALL. The failover pause is enterWrite's.
// Without a pause it costs one atomic load. It reports whether a pause
// applied to the command, so it may have waited.
func (s *Server) waitPause(cmd *Command) bool {
	end := s.pauseEnd.Load()
	if end == 0 {
		return false
	}
	if !s.pauseAll.Load() && cmd.Flags&pausableFlags == 0 {
		return false
	}
	for {
		end = s.pauseEnd.Load()
		d := time.Until(time.UnixMilli(end))
		if end == 0 || d <= 0 || s.execStopped.Load() { // shutdown must not wait for the pause
			return true
		}
		if d > 50*time.Millisecond {
			d = 50 * time.Millisecond
		}
		time.Sleep(d)
	}
}

// keysOf extracts key names; lockAll reports whether the command needs the
// whole keyspace locked.
func keysOf(cmd *Command, args [][]byte) ([]string, bool) {
	keys, lockAll, _ := keysInto(cmd, args, nil)
	return keys, lockAll
}

// keysInto is keysOf appending to buf. ranged reports that the keys are
// exactly the command's First/Last/Step range, in order; that common case
// needs no position list.
func keysInto(cmd *Command, args [][]byte, buf []string) (keys []string, lockAll, ranged bool) {
	if cmd.Keys == nil && cmd.LockKeys == nil {
		if cmd.First > 0 {
			last := cmd.Last
			if last < 0 {
				last = len(args) + last
			}
			last = min(last, len(args)-1)
			// One allocation for a command with more keys than buf holds
			// (MGET, MSET, DEL of many keys), instead of append doubling it
			// from the two the context provides.
			if n := len(buf); cmd.Step > 0 && last >= cmd.First {
				if want := (last-cmd.First)/cmd.Step + 1; want > cap(buf)-n {
					buf = append(make([]string, 0, n+want), buf...)
				}
			}
			for i := cmd.First; i <= last; i += cmd.Step {
				buf = append(buf, string(args[i]))
			}
		}
		return buf, cmd.Has(FlagLockAll), cmd.First > 0 && cmd.Step > 0
	}
	keys, lockAll = keysSlow(cmd, args)
	return keys, lockAll, false
}

// keysSlow handles commands whose keys come from a KeysFunc or LockKeys.
func keysSlow(cmd *Command, args [][]byte) ([]string, bool) {
	pos, lockAll := cmd.KeyPositions(args)
	if cmd.LockKeys != nil {
		extra, all := cmd.LockKeys(args)
		pos = append(slices.Clip(pos), extra...)
		lockAll = lockAll || all
	}
	if cmd.Has(FlagLockAll) {
		lockAll = true
	}
	keys := make([]string, 0, len(pos))
	for _, p := range pos {
		if p < len(args) {
			keys = append(keys, string(args[p]))
		}
	}
	return keys, lockAll
}

// call executes a command. When locked is true the caller (EXEC, scripts)
// already holds the needed shard locks and an execution unit, and call
// returns the command's context. A top-level call (locked false) runs in a
// context it takes from the client and hands back when done, saving an
// allocation per command; it returns nil.
func (s *Server) call(c *Client, cmd *Command, args [][]byte, w *resp.Writer, unit *executionUnit, locked, inScript bool) *Ctx {
	// One clock read serves the whole command: its duration, the keyspace
	// time for expiry, and the LFU clock.
	var start time.Time
	if c != nil {
		start = c.commandTime()
		// Recorded before the handler runs, as Redis does, so CLIENT LIST
		// shows a blocked client's blocking command.
		c.lastCmd.Store(&cmd.Name)
	} else {
		start = time.Now()
	}
	now := s.keyspace.NowAt(start)
	s.keyspace.SetTime(now)
	var ctx *Ctx
	if (!locked || inScript) && c != nil && c.spareCtx != nil {
		// Taken, not shared: a nested top-level call would allocate. A
		// command a script runs (c is the script client) takes it too, and
		// redisCall hands it back once it has read the result.
		ctx, c.spareCtx = c.spareCtx, nil
		// The spare is already cleared (see the end of call), so only the
		// fields set here are written instead of the whole struct again.
		ctx.server, ctx.client, ctx.Cmd, ctx.Args, ctx.W, ctx.inScript = s, c, cmd, args, w, inScript
	} else {
		ctx = &Ctx{server: s, client: c, Cmd: cmd, Args: args, W: w, inScript: inScript}
	}
	ctx.start = start
	keys, lockAll, ranged := keysInto(cmd, args, ctx.keyBuf[:0])
	ctx.keys = keys
	if ranged {
		ctx.keyFirst, ctx.keyStep = cmd.First, cmd.Step
	}
	ctx.isMaster = c != nil && c.isMaster
	ctx.inMulti = locked && !inScript
	// Scripts run under LockAll unless they run on their declared keys'
	// shards (unit.scriptShards); EXEC may hold only the shards of the queued
	// keys, which keysOf covers (keysLocked).
	ctx.allLocks = locked && ((inScript && unit.scriptShards == nil) || unit.allLocks)
	ctx.keysLocked = locked
	write := cmd.Has(FlagWrite)
	s.initDB(&ctx.db, c, write, now.UnixMilli())
	ctx.DB = &ctx.db
	// Commands from the master link (and AOF replay) never block: a blocked
	// master client would stall replication. Like a client inside MULTI, the
	// command then answers as if it timed out. Redis 8.4 asserts instead.
	ctx.canBlock = cmd.Has(FlagBlocking) && !locked && c != nil && !c.isMaster

	if locked {
		ctx.unit = unit
		ctx.writeLocked = unit.writeLocked && !inScript
		s.runHandler(ctx)
	} else {
		// lockWrite is the shard lock mode; write still decides everything
		// else (snapshot barrier, propagation, write stats).
		lockWrite := write || cmd.Has(FlagExclusive)
		ctx.writeLocked = lockWrite
		ctx.ownUnit = executionUnit{db: -1, commands: ctx.unitBuf[:0]}
		ctx.unit = &ctx.ownUnit
		if cmd.prepare != nil && c != nil && !c.isMaster {
			cmd.prepare(ctx)
		}
		// An EVAL whose script names keys only through KEYS holds just their
		// shards, outside the snapshot barrier and the script gate
		// (scripting_keys.go). Every other command reads one false field.
		onKeys := lockAll && cmd.evalScript != 0 && s.scriptOnKeys(ctx, keys)
		if onKeys {
			lockAll = false
		}
		barrier := lockAll && (write || cmd.Has(FlagLockAll))
		// EVAL, EVALSHA and FCALL (exclusive among these) leave the barrier
		// and the shard locks to the script gate. A debugged script waits on
		// its client, so it runs on that client's goroutine as before.
		gated := barrier && cmd.Has(FlagExclusive) && (c == nil || c.luaDebug == ldbOff)
		if barrier && !gated {
			s.keyspace.HoldSnapshots()
		}
		var idx []int
		// Room for the shards of a ten-key MGET or MSET without a heap
		// allocation; the slice stays on the stack.
		var shardBuf [16]int
		hasLocks, combined := false, false
		if !lockAll && !barrier && lockWrite && !ctx.canBlock && c != nil && len(keys) > 0 && !cmd.Has(FlagNoCombine) {
			idx = s.keyspace.ShardSet(keys, shardBuf[:0])
		}
		if len(idx) == 1 && c.isMaster && s.replication.isReplica() && s.cfg.ReplicaReadOnly.Load() {
			// The master link of a read-only replica is the only writer of
			// its shards (one applier, or one worker per shard), so there is
			// never a queue to combine: take the lock directly. Same steps
			// as Combine's uncontended path (RunLocked), without its
			// request, recover and interface call.
			s.keyspace.CountOps(idx)
			ctx.keysLocked = true
			s.runShardLocked(ctx, idx[0])
			combined = true
		} else if len(idx) == 1 {
			// A write to one shard that cannot block may run on that shard's
			// combiner when the shard is busy; see storage.Keyspace.Combine.
			// It never reaches callBlocking: handlers call Ctx.Block only when
			// canBlock is set, which excludes it from this path.
			s.keyspace.CountOps(idx)
			ctx.keysLocked = true
			if c.combineReq == nil {
				c.combineReq = storage.NewRequest()
			}
			var follow [][][]byte
			if cmd.batch && c.reader != nil && c.reader.Buffered() > 0 {
				follow = s.gatherBatch(c, cmd, args, w, start)
				ctx.follow = follow
			}
			s.keyspace.Combine(idx[0], c.combineReq, ctx)
			combined = true
			if len(follow) > 0 {
				// ctx now describes the batch's last command, which the rest
				// of this call accounts for.
				args = ctx.Args
				ran := follow[:len(follow)-len(c.leftover)]
				for range ran {
					s.keyspace.CountOps(idx)
				}
				clear(ran) // do not keep the arguments alive
			}
		} else if onKeys {
			s.runScriptOnKeys(ctx, keys, lockWrite)
			combined = true
		} else if gated {
			ctx.allLocks = true
			s.scripts.gate.run(s, ctx)
			combined = true
		} else if lockAll {
			s.keyspace.LockAll(lockWrite)
			ctx.allLocks = true
			hasLocks = true
		} else if len(keys) > 0 {
			if idx == nil {
				idx = s.keyspace.ShardSet(keys, shardBuf[:0])
			}
			s.keyspace.Lock(idx, lockWrite)
			// Counted once per command, not per blocking retry. LockAll
			// commands are deliberately not counted per shard: 256 atomic
			// adds per FLUSHALL/EVAL would cost more than the stat is worth,
			// and they already show up in the global command counter.
			s.keyspace.CountOps(idx)
			hasLocks = true
			ctx.keysLocked = true
		}
		if ctx.canBlock {
			// Runs the handler until it is served or gives up, and releases
			// the locks.
			s.callBlocking(c, cmd, args, w, ctx, idx, lockWrite, lockAll, hasLocks)
		} else {
			// Only a command that can block calls Ctx.Block, so one run of
			// the handler is all there is. The combiner has already run and
			// flushed a combined one.
			if !combined {
				s.runHandler(ctx)
				s.flushUnit(ctx)
			}
			if hasLocks {
				if lockAll {
					s.keyspace.UnlockAll(lockWrite)
				} else {
					s.keyspace.Unlock(idx, lockWrite)
				}
			}
		}
		if barrier && !gated {
			s.keyspace.ReleaseSnapshots()
		}
	}
	// time.Since reads only the monotonic clock, about half the cost of a
	// time.Now; the duration is the same monotonic difference as before.
	dur := ctx.ranFor
	if dur == 0 {
		dur = time.Since(start)
	}
	// A command of a rolled-back debugging session leaves no statistics.
	// inScript is false for every ordinary command, so they never read the flag.
	quiet := inScript && s.quiet.Load()
	if !quiet && c != nil && c.applyStats != nil {
		// A master-link client gathers its counts and flushes them per
		// applied run; error replies are counted at once.
		c.applyStats.count(cmd, dur, ctx.errored)
		if ctx.errored {
			s.stats.errorReplies.Add(1)
		}
	} else if !quiet {
		s.hot.countCall(c, cmd, int64(dur))
		s.hot.of(c).commands.Add(1)
		if ctx.errored {
			cmd.Failed.Add(1)
			s.stats.errorReplies.Add(1)
		}
	}
	if c != nil {
		if !quiet && !cmd.Has(FlagSkipSlowlog) && !cmd.Has(FlagBlocking) {
			s.slowlog.maybeAdd(s, c, redactArgs(cmd, args), dur)
		}
		if !locked {
			// The end of this command is the start of the next one in the
			// same batch, unless something waits in between (commandTime).
			// Only a client reading a socket (in) uses it.
			if c.in != nil {
				c.clockEnd, c.clockEndReads = start.Add(dur), c.in.reads
			}
			c.lastDur = dur
			if cmd.transientArgs {
				c.argsDone = true
			}
			// Cleared so an idle client does not keep its last command's
			// arguments alive.
			*ctx = Ctx{}
			c.spareCtx = ctx
			return nil
		}
	}
	return ctx
}

// runShardLocked runs ctx's command (Ctx.RunLocked: the handler, then its
// propagation) holding shard i's write lock, which it releases also when
// the command panics, as Combine does before it re-raises the panic.
func (s *Server) runShardLocked(ctx *Ctx, i int) {
	s.keyspace.LockShard(i, true)
	defer s.keyspace.UnlockShard(i, true)
	ctx.RunLocked()
}

// callBlocking is the part of a top-level call for a command that can block
// (ctx.canBlock, so c is not nil): it runs the handler, and while the handler
// asks to block it releases the locks, waits and runs it again. The caller
// holds the locks that idx, lockWrite and lockAll describe when hasLocks is
// set; callBlocking has released them when it returns.
//
// It is a method of its own so that commands that cannot block do not pay for
// its defer, closure and larger stack frame.
func (s *Server) callBlocking(c *Client, cmd *Command, args [][]byte, w *resp.Writer, ctx *Ctx, idx []int, lockWrite, lockAll, hasLocks bool) {
	// waiter is registered on the first block and kept across retries so
	// the client keeps its FIFO position on the keys.
	var waiter *waiter
	// timerWoke is set when the last wake-up was a timer, not a write:
	// the next waiter on the keys has nothing new to look at.
	timerWoke := false
	markBlocking := cmd.Has(FlagWrite)
	// Deferred so a recovered handler panic cannot leave a dead waiter
	// at the head of a key's queue, nor the in-flight mark set.
	defer func() {
		if waiter != nil {
			s.blocker.unregister(waiter)
		}
		if markBlocking {
			c.inflight.Store(false)
		}
	}()
	// unblocked writes the reply of a blocked command that ended without
	// being served.
	unblocked := func(outcome int) {
		switch outcome {
		case blockUnblockErr:
			w.WriteError("UNBLOCKED client unblocked via CLIENT UNBLOCK")
		case blockStateChange:
			w.WriteError("UNBLOCKED force unblock from blocking operation, instance state changed (master -> replica?)")
			c.closeAfterReply = true
		case blockTimeout, blockUnblockTimeout:
			if ctx.timeoutReply != nil {
				ctx.timeoutReply(w)
			}
		}
	}
	// A blocking write is marked in flight (see enterWrite) around each
	// run of its handler, from the pause check to the flush of what it
	// propagates, but not while it waits for data. A run that finds the
	// pause holds back like a held write.
	for {
		if markBlocking {
			c.inflight.Store(true)
			if s.failoverPaused.Load() {
				c.inflight.Store(false)
				if hasLocks {
					if lockAll {
						s.keyspace.UnlockAll(lockWrite)
					} else {
						s.keyspace.Unlock(idx, lockWrite)
					}
				}
				if outcome := s.holdForFailover(c, ctx); outcome != blockWoken {
					unblocked(outcome)
					hasLocks = false
					break
				}
				if hasLocks {
					if lockAll {
						s.keyspace.LockAll(lockWrite)
					} else {
						s.keyspace.Lock(idx, lockWrite)
					}
				}
				if s.replication.isReplica() && s.cfg.ReplicaReadOnly.Load() {
					w.WriteError(errReadonly) // the node was demoted meanwhile
					ctx.errored = true
					break
				}
				continue
			}
		}
		s.runHandler(ctx)
		if !ctx.blocked {
			break
		}
		if waiter == nil {
			// Register while still holding the locks so no wake-up is lost.
			waiter = s.blocker.register(c, ctx.DB.Idx, ctx.blockKeys)
		} else if !timerWoke {
			// Woken but still blocked: let the next waiter try.
			s.blocker.passOn(waiter)
		}
		s.flushUnit(ctx)
		if markBlocking {
			c.inflight.Store(false)
		}
		if hasLocks {
			if lockAll {
				s.keyspace.UnlockAll(lockWrite)
			} else {
				s.keyspace.Unlock(idx, lockWrite)
			}
		}
		outcome := s.waitBlocked(c, waiter, ctx)
		timerWoke = outcome == blockTimerWake
		if timerWoke {
			outcome = blockWoken
		}
		if c.trackUsed {
			// waitBlocked's flush ended the busy period; the reply
			// still to come must again precede the pushes.
			c.trackBusy()
		}
		if outcome != blockWoken {
			unblocked(outcome)
			hasLocks = false
			break
		}
		// Redis re-runs a woken command through processCommand, so the
		// user's permissions, changed or revoked while it waited, are
		// checked again. The default user has no perms: no extra work.
		if u := c.perms.Load(); u != nil && s.aclDenied(c, u, cmd, args, w) {
			ctx.errored = true
			hasLocks = false
			break
		}
		if lockAll {
			s.keyspace.LockAll(lockWrite)
		} else {
			s.keyspace.Lock(idx, lockWrite)
		}
		// Time passed while the client was blocked.
		ctx.DB.Now = s.Now().UnixMilli()
		ctx.blocked = false
		ctx.dirty = 0
		ctx.memExact = false
		ctx.prop = nil
		ctx.propSet = false
		ctx.unit = &executionUnit{db: -1}
	}
	s.flushUnit(ctx)
	if markBlocking {
		c.inflight.Store(false)
	}
	if hasLocks {
		if lockAll {
			s.keyspace.UnlockAll(lockWrite)
		} else {
			s.keyspace.Unlock(idx, lockWrite)
		}
	}
}

func (s *Server) newDB(c *Client, write bool, nowMs int64) *storage.DB {
	db := &storage.DB{}
	s.initDB(db, c, write, nowMs)
	return db
}

// initDB fills a database handle for one command of client c.
func (s *Server) initDB(db *storage.DB, c *Client, write bool, nowMs int64) {
	*db = storage.DB{KS: s.keyspace, Write: write, Now: nowMs, OnExpire: s.expireHook}
	if c != nil {
		db.Idx = c.db
		db.NoTouch = c.noTouch
		if c.isMaster {
			db.IgnoreExpiry = true
		}
	}
	db.ReplicaMode = s.replication.isReplica()
}

// runHandler executes the handler and its post-processing (memory
// accounting, propagation, WATCH invalidation, wake-ups, notifications,
// client-side caching).
func (s *Server) runHandler(ctx *Ctx) {
	cmd := ctx.Cmd
	write := cmd.Has(FlagWrite)
	if write && s.keyspace.SnapshotActive() {
		for _, k := range ctx.keys {
			ctx.DB.Preserve(k)
		}
	}
	if !s.invokeHandler(ctx) {
		s.afterPanic(ctx)
		return
	}
	if ctx.blocked {
		return
	}
	// Client-side caching: for a read-only command, one plain field of the
	// client, no atomic, when the client does not track (see tracking.go).
	// A command of a rolled-back debugging session changes the data (the
	// script must see its own writes) but is not counted, propagated,
	// announced or tracked. inScript is false for every ordinary command.
	quiet := ctx.inScript && s.quiet.Load()
	if cmd.Has(FlagReadonly) && !quiet {
		if cl := ctx.client; cl != nil && cl.trackOn {
			s.trackRead(ctx)
		}
	}
	if ctx.dirty > 0 {
		if !ctx.memExact {
			for _, k := range ctx.keys {
				ctx.DB.Updated(k)
			}
		}
		if s.keyObservers != nil {
			s.observeKeys(ctx.DB, ctx.keys)
		}
		if quiet {
			return
		}
		if as := ctx.applyStats(); as != nil {
			as.dirty += ctx.dirty
		} else {
			s.stats.dirtySinceSave.Add(ctx.dirty)
		}
		if !cmd.Has(FlagNoPropagate) && !ctx.isMaster {
			if ctx.propSet {
				for _, p := range ctx.prop {
					ctx.unit.add(ctx.DB.Idx, p)
				}
			} else {
				ctx.unit.add(ctx.DB.Idx, ctx.Args)
			}
		}
		if len(ctx.keys) > 0 && !ctx.noSignal {
			s.watches.touch(ctx.DB.Idx, ctx.keys)
			s.blocker.signal(ctx.DB.Idx, ctx.keys)
			if cmd.NotifyClass != 0 {
				for _, k := range ctx.keys {
					s.notify(cmd.NotifyClass, cmd.Event, k, ctx.DB.Idx)
				}
			}
			// One atomic load while nothing is tracked.
			if s.tracking.active.Load() != 0 {
				s.trackWrite(ctx)
			}
		}
	} else if ctx.propSet && len(ctx.prop) > 0 && !cmd.Has(FlagNoPropagate) && !ctx.isMaster && !quiet {
		for _, p := range ctx.prop {
			ctx.unit.add(ctx.DB.Idx, p)
		}
	}
	if write {
		if as := ctx.applyStats(); as != nil {
			as.writes++
		} else {
			s.stats.totalWritesProc.Add(1)
		}
	}
}

// applyStats returns the statistics a master-link client gathers for the
// shared counters (see applyStats), or nil when the command counts at once.
func (c *Ctx) applyStats() *applyStats {
	if cl := c.client; cl != nil {
		return cl.applyStats
	}
	return nil
}

// invokeHandler runs the command handler and reports whether it returned
// normally. A panic is logged with its stack, counted, and answered with
// errInternal instead of crashing the process. Recovery happens here, below
// call, so the lock release, the blocking loop (callBlocking) and call's
// snapshot barrier run
// exactly as for a normal return; EXEC and scripts (locked=true) likewise
// keep ownership of their locks.
//
// Any partial reply the handler produced is discarded first so the pipelined
// stream stays in sync. If part of it was already flushed to the socket it
// cannot be retracted; then nothing more is written (an extra reply would
// desync the client) and the connection is closed after replying.
func (s *Server) invokeHandler(ctx *Ctx) (ok bool) {
	mark, flushes := ctx.W.Len(), ctx.W.Flushes()
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		ok = false
		s.log.Error("handler panic", "cmd", ctx.Cmd.Name, "err", r, "stack", string(debug.Stack()))
		if ctx.dirty > 0 {
			s.log.Warn("possible AOF/replica divergence", "cmd", ctx.Cmd.Name, "keys", ctx.keys)
		}
		s.stats.unexpectedErrors.Add(1)
		ctx.errored = true
		ctx.blocked = false
		if ctx.W.Flushes() != flushes {
			if ctx.client != nil {
				ctx.client.closeAfterReply = true
			}
			return
		}
		ctx.W.Truncate(mark)
		ctx.W.WriteError(errInternal)
	}()
	ctx.Cmd.Handler(ctx)
	return true
}

// afterPanic does the minimal post-processing for a handler that panicked.
// The write may be half applied, so it is deliberately NOT propagated to
// AOF/replicas (and no keyspace events fire): replaying a partial effect, or
// a command that fails deterministically, would poison the log and could
// crash every replica. Watchers are still invalidated if anything changed,
// since the keys may have been modified in memory.
func (s *Server) afterPanic(ctx *Ctx) {
	ctx.prop = nil
	ctx.propSet = false
	if ctx.dirty > 0 && len(ctx.keys) > 0 {
		s.watches.touch(ctx.DB.Idx, ctx.keys)
		if s.keyObservers != nil {
			s.observeKeys(ctx.DB, ctx.keys)
		}
	}
	ctx.dirty = 0
}

func (u *executionUnit) add(db int, args [][]byte) {
	u.commands = append(u.commands, propagatedCommand{db: db, args: args})
}

// flushUnit hands the propagated commands to AOF/replicas. Must be called
// while still holding the shard locks to preserve per-key ordering.
func (s *Server) flushUnit(ctx *Ctx) {
	u := ctx.unit
	if u == nil || len(u.commands) == 0 {
		return
	}
	ctx.client.noteAckTarget(s.propagator.propagate(u.commands, false))
	u.commands = nil
}

// onKeyExpired is called for lazily and actively expired keys: it records
// stats, propagates a DEL, invalidates watchers and client caches and emits
// the keyspace event.
func (s *Server) onKeyExpired(db int, key string) {
	s.stats.expiredKeys.Add(1)
	if s.keyObservers != nil {
		s.observeKey(db, key, nil)
	}
	s.propagator.propagate([]propagatedCommand{{db: db, args: [][]byte{[]byte("DEL"), []byte(key)}}}, false)
	// A key really expired, even inside a debugging session.
	s.watches.touchNow(db, []string{key})
	s.trackInvalidateKey(key)
	s.notifyNow(config.NotifyExpired, "expired", key, db)
}

// ---- MONITOR ----

// feedMonitors shows one command to the MONITOR clients the way Redis 8.4
// does: nothing for replication links, hidden sessions, commands flagged
// skip-monitor or admin, and the administrative CLIENT subcommands; AUTH and
// HELLO ... AUTH credentials are replaced by "(redacted)" in the copy fed.
func (s *Server) feedMonitors(c *Client, args [][]byte) {
	if s.monitorN.Load() == 0 || c.isMaster || c.monitorHidden.Load() {
		return
	}
	cmd := s.lookupCommand(args[0])
	if cmd != nil && (cmd.Has(FlagSkipMonitor) || cmd.Has(FlagAdmin)) {
		return
	}
	// Like Redis, an admin subcommand (ACL SETUSER, ...) is hidden even when
	// its container command is not.
	if cmd != nil && cmd.acl != nil && cmd.acl.Subs != nil {
		if sub := cmd.acl.Resolve(args); sub != nil && sub.Categories&acl.CatAdmin != 0 {
			return
		}
	}
	if cmd != nil && cmd.Name == "client" && len(args) > 1 {
		switch strings.ToLower(string(args[1])) {
		case "list", "kill", "no-evict", "pause", "unpause", "unblock":
			return
		}
	}
	s.feedMonitorsRaw(c.db, c.addr, redactArgs(cmd, args), false)
}

// redactedArg replaces a secret in what SLOWLOG and MONITOR record.
var redactedArg = []byte("(redacted)")

// sensitiveConfigs are the CONFIG SET parameters whose values are secrets.
var sensitiveConfigs = map[string]bool{"requirepass": true, "masterauth": true, "masteruser": true,
	"tls-key-file-pass": true, "tls-client-key-file-pass": true}

// redactArgs returns args with secrets masked for SLOWLOG and MONITOR: the
// AUTH and HELLO ... AUTH credentials and the values CONFIG SET gives to
// sensitive parameters. The slice handed in is never modified, since the
// command runs with its real arguments; when nothing needs masking it is
// returned as is.
func redactArgs(cmd *Command, args [][]byte) [][]byte {
	if cmd == nil {
		return args
	}
	switch cmd.Name {
	case "auth":
		out := append([][]byte(nil), args...)
		for i := 1; i < len(out); i++ {
			out[i] = redactedArg
		}
		return out
	case "hello":
		// Walk the options as Redis does: an optional numeric protover, then
		// AUTH user pass and SETNAME name; anything else ends the walk.
		i := 1
		if i < len(args) {
			if _, err := strconv.Atoi(string(args[i])); err == nil {
				i++
			}
		}
		for i < len(args) {
			switch strings.ToLower(string(args[i])) {
			case "auth":
				if i+2 >= len(args) {
					return args
				}
				out := append([][]byte(nil), args...)
				out[i+1], out[i+2] = redactedArg, redactedArg
				return out
			case "setname":
				i += 2
			default:
				return args
			}
		}
		return args
	case "migrate":
		return redactMigrate(args)
	case "acl":
		// ACL SETUSER, DELUSER and GETUSER hide everything after the
		// subcommand: the user name and its rules, passwords included.
		if len(args) < 3 {
			return args
		}
		switch strings.ToLower(string(args[1])) {
		case "setuser", "deluser", "getuser":
			out := append([][]byte(nil), args...)
			for i := 2; i < len(out); i++ {
				out[i] = redactedArg
			}
			return out
		}
		return args
	case "config":
		if len(args) < 4 || !strings.EqualFold(string(args[1]), "set") {
			return args
		}
		var out [][]byte
		for i := 2; i+1 < len(args); i += 2 {
			if !sensitiveConfigs[strings.ToLower(string(args[i]))] {
				continue
			}
			if out == nil {
				out = append([][]byte(nil), args...)
			}
			out[i+1] = redactedArg
		}
		if out != nil {
			return out
		}
	}
	return args
}

func (s *Server) feedMonitorsRaw(db int, addr string, args [][]byte, lua bool) {
	if s.monitorN.Load() == 0 {
		return
	}
	now := time.Now()
	var b bytes.Buffer
	b.WriteString(strconv.FormatInt(now.Unix(), 10))
	b.WriteByte('.')
	us := strconv.FormatInt(int64(now.Nanosecond()/1000), 10)
	b.WriteString(strings.Repeat("0", 6-len(us)) + us)
	b.WriteString(" [")
	b.WriteString(strconv.Itoa(db))
	b.WriteByte(' ')
	if lua {
		b.WriteString("lua")
	} else {
		b.WriteString(addr)
	}
	b.WriteString("]")
	for _, a := range args {
		b.WriteString(" \"")
		b.WriteString(quoteMonitor(a))
		b.WriteByte('"')
	}
	line := b.String()
	lims, unix := s.cfg.OutputLimits(), s.unixTime.Load()
	s.monitorsMu.RLock()
	defer s.monitorsMu.RUnlock()
	for m := range s.monitors {
		w := resp.NewWriter(nil, m.proto)
		w.WriteSimple(line)
		m.push(append([]byte(nil), w.Bytes()...), &lims, unix)
	}
}

func quoteMonitor(a []byte) string {
	var b strings.Builder
	for _, ch := range a {
		switch ch {
		case '\\', '"':
			b.WriteByte('\\')
			b.WriteByte(ch)
		case '\n':
			b.WriteString("\\n")
		case '\r':
			b.WriteString("\\r")
		case '\t':
			b.WriteString("\\t")
		case '\a':
			b.WriteString("\\a")
		case '\b':
			b.WriteString("\\b")
		default:
			if ch < 32 || ch > 126 {
				b.WriteString("\\x")
				b.WriteString(strconv.FormatInt(int64(ch)>>4, 16))
				b.WriteString(strconv.FormatInt(int64(ch)&15, 16))
			} else {
				b.WriteByte(ch)
			}
		}
	}
	return b.String()
}

func (s *Server) removeMonitor(c *Client) {
	if !c.isMonitor {
		return
	}
	s.monitorsMu.Lock()
	if _, ok := s.monitors[c]; ok {
		delete(s.monitors, c)
		s.monitorN.Add(-1)
	}
	s.monitorsMu.Unlock()
}

// ---- iteration helpers for FlagGlobal commands ----

// forEachShard runs fn for every shard; when the context does not already
// hold all locks each shard is locked individually (non-atomic, like SCAN).
func (c *Ctx) forEachShard(write bool, fn func(i int) bool) {
	n := c.server.keyspace.NumShards()
	for i := 0; i < n; i++ {
		if !c.allLocks {
			c.server.keyspace.LockShard(i, write)
		}
		cont := fn(i)
		if !c.allLocks {
			c.server.keyspace.UnlockShard(i, write)
		}
		if !cont {
			return
		}
	}
}

// withShard runs fn holding the lock for shard i (if not already held).
func (c *Ctx) withShard(i int, write bool, fn func()) {
	if !c.allLocks {
		c.server.keyspace.LockShard(i, write)
		defer c.server.keyspace.UnlockShard(i, write)
	}
	fn()
}

// withKeys locks the shards of keys (if not already held) and runs fn. keys
// must be among keysOf(c.Cmd, c.Args) (declare them through Keys or LockKeys):
// inside EXEC only those shards are held, and locking more could deadlock.
func (c *Ctx) withKeys(keys []string, write bool, fn func()) {
	if c.allLocks || c.keysLocked {
		fn()
		return
	}
	idx := c.server.keyspace.ShardSet(keys, nil)
	c.server.keyspace.Lock(idx, write)
	defer c.server.keyspace.Unlock(idx, write)
	fn()
}

// RunLocked runs a command whose single shard's write lock is held, for
// storage.Keyspace.Combine: the handler, then its propagation while the lock
// is still held, then the same for the rest of its pipeline batch. It returns
// the number of commands run.
func (ctx *Ctx) RunLocked() int {
	ctx.server.runHandler(ctx)
	ctx.server.flushUnit(ctx)
	n := 1
	if len(ctx.follow) > 0 {
		n = ctx.runBatch(ctx.follow)
	}
	ctx.ranFor = time.Since(ctx.start)
	return n
}
