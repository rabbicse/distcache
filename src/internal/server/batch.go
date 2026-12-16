// Pipeline batching: consecutive pipelined writes to one key run under one
// acquisition of its shard's lock.

package server

import (
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// Without batching, a connection pipelining writes to a hot key queues for the
// shard lock, sleeps and is woken once per command, which costs more than the
// commands themselves. With it, the connection takes the repeats already in
// its read buffer and submits them together. Each command still runs, is
// propagated, notified and counted on its own, in order.

const (
	// batchMax is the most commands one batch runs, so that a batch holds the
	// lock for microseconds.
	batchMax = 16
	// batchReplyRoom is the most reply bytes that may be buffered when a batch
	// starts, or when it goes on to its next command. Most batchable commands
	// reply with a few bytes; pops reply with data of any size. Stopping here,
	// at half the size at which the writer writes to the socket by itself,
	// makes that rare inside a batch, and a batch ends as soon as it happens,
	// so the lock is never held across a second such write.
	batchReplyRoom = 32 << 10
	// batchBackoff is how many commands a connection runs without looking
	// ahead after the next request turned out to be for something else, so
	// that a pipeline over many keys hardly pays for the looking.
	batchBackoff = 15
)

// batchableCommands are the writes that may be batched: commands whose only
// key is their first argument, that cannot block, and whose reply is either
// small whatever the data or, for the pops, bounded by what they remove.
// XADD replies with one ID (or a null with NOMKSTREAM); it rewrites itself
// for propagation and fires its own events, which runBatch does per command
// as the handler is run per command.
var batchableCommands = []string{
	"sadd", "srem", "zadd", "zrem", "zincrby", "hset", "hsetnx", "hincrby",
	"incr", "incrby", "decr", "decrby", "lpush", "rpush", "lpop", "rpop",
	"spop", "xadd",
}

// batchHook, set only by tests, sees the size of each batch that ran.
var batchHook func(n int)

// gatherBatch takes from c's read buffer the commands following args, which
// has passed every pre-execution check and started at now, that run the same
// command on the same key. It returns nil whenever something must see commands
// one at a time: MONITOR, CLIENT PAUSE, CLIENT REPLY, client-side caching, a
// restricted ACL user, the replication link, or anything else batchAdmits
// refuses.
func (s *Server) gatherBatch(c *Client, cmd *Command, args [][]byte, w *resp.Writer, now time.Time) [][][]byte {
	if c.batchSkip > 0 {
		c.batchSkip--
		return nil
	}
	if w != c.writer || c.replyMode != replyOn || w.Len() >= batchReplyRoom ||
		c.isMaster || c.trackUsed || c.draining || !s.batchAdmits(c, cmd, now) {
		return nil
	}
	// The repeats skip routing, so in cluster mode the slot must be plainly
	// this node's.
	if s.cluster != nil && !s.clusterBatchable(args[1]) {
		return nil
	}
	follow := c.follow[:0]
	for len(follow) < batchMax-1 {
		next, ok := c.reader.NextRepeat(args[0], args[1], cmd.Arity)
		if !ok {
			break
		}
		follow = append(follow, next)
	}
	// With little buffered, the next request may be a repeat that has not
	// wholly arrived, which says nothing about the pipeline.
	if len(follow) == 0 && c.reader.Buffered() >= len(args[1])+64 {
		c.batchSkip = batchBackoff
	}
	c.follow = follow
	c.batchFlushes = w.Flushes()
	return follow
}

// batchAdmits reports whether another command of a batch may run without
// going through processCommand's checks. It is asked right before each one,
// since the answer can change as the batch runs, and with the shard lock held,
// so it must not evict or block: whenever the answer could be anything but a
// plain yes it says no, and the command takes the normal path.
func (s *Server) batchAdmits(c *Client, cmd *Command, now time.Time) bool {
	if c.perms.Load() != nil || s.monitorN.Load() != 0 || s.loading.Load() || s.scripts.busy() {
		return false
	}
	if end := s.pauseEnd.Load(); end != 0 && end > now.UnixMilli() {
		return false
	}
	if s.failoverPaused.Load() {
		return false
	}
	if s.replication.isReplica() && s.cfg.ReplicaReadOnly.Load() {
		return false
	}
	if limit := s.cfg.MaxMemory.Load(); limit > 0 && cmd.Has(FlagDenyOOM) && s.evictionMemory() > limit {
		return false
	}
	if s.cfg.StopWritesOnBgsave.Load() && !s.stats.lastBgsaveOK.Load() && len(s.cfg.Save) > 0 {
		return false
	}
	return s.propagator.aofWriteError() == ""
}

// runLeftover runs, one by one, the commands a batch took from the read buffer
// but did not admit. They come before whatever is still buffered, so none of
// them may start a batch of its own.
func (s *Server) runLeftover(c *Client) {
	rest := c.leftover
	c.leftover = nil
	c.draining = true
	for _, args := range rest {
		// A failed writer, usually one over its output limit, closes the
		// connection: what is left must not run.
		if c.closeAfterReply || c.writer.Err() != nil {
			break
		}
		s.processCommand(c, args)
	}
	c.draining = false
	clear(rest) // do not keep the arguments alive
}

// runBatch runs the commands of follow after ctx's first one has run, with the
// shard lock still held. It records every command's statistics but the last
// one's, which call does as for any command, and returns how many ran. The
// batch ends at the first command batchAdmits refuses, once batchReplyRoom
// reply bytes are buffered, or once the writer has written to the socket or
// failed; the commands not run are left in c.leftover.
func (ctx *Ctx) runBatch(follow [][][]byte) int {
	s, c, cmd, w := ctx.server, ctx.client, ctx.Cmd, ctx.W
	// Every command of a batch has the same key (NextRepeat compares the
	// bytes), so one string serves them all.
	key := ctx.Arg(1)
	n := 1
	for i, args := range follow {
		if c.closeAfterReply {
			break
		}
		took := time.Since(ctx.start)
		start := ctx.start.Add(took)
		if w.Len() >= batchReplyRoom || w.Flushes() != c.batchFlushes || w.Err() != nil ||
			!s.batchAdmits(c, cmd, start) {
			c.leftover = follow[i:]
			break
		}
		s.recordBatched(ctx, took)
		now := s.keyspace.NowAt(start)
		s.keyspace.SetTime(now)
		*ctx = Ctx{server: s, client: c, Cmd: cmd, Args: args, W: w, start: start,
			writeLocked: true, keysLocked: true}
		ctx.keyBuf[0] = key
		ctx.keys = ctx.keyBuf[:1]
		ctx.keyFirst, ctx.keyStep = 1, 1
		s.initDB(&ctx.db, c, true, now.UnixMilli())
		ctx.DB = &ctx.db
		ctx.ownUnit = executionUnit{db: -1, commands: ctx.unitBuf[:0]}
		ctx.unit = &ctx.ownUnit
		s.runHandler(ctx)
		s.flushUnit(ctx)
		n++
	}
	if batchHook != nil {
		batchHook(n)
	}
	return n
}

// recordBatched counts a command that ran in a batch and logs it if slow.
func (s *Server) recordBatched(ctx *Ctx, took time.Duration) {
	cmd := ctx.Cmd
	s.hot.countCall(ctx.client, cmd, int64(took))
	s.hot.of(ctx.client).commands.Add(1)
	if ctx.errored {
		cmd.Failed.Add(1)
		s.stats.errorReplies.Add(1)
	}
	if !cmd.Has(FlagSkipSlowlog) {
		s.slowlog.maybeAdd(s, ctx.client, redactArgs(cmd, ctx.Args), took)
	}
}
