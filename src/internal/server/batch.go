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
	// starts. The replies of batchable commands are a few bytes each, so a
	// batch never fills the writer to the point where it writes to the socket
	// with the lock held.
	batchReplyRoom = 32 << 10
	// batchBackoff is how many commands a connection runs without looking
	// ahead after the next request turned out to be for something else, so
	// that a pipeline over many keys hardly pays for the looking.
	batchBackoff = 15
)

// batchableCommands are the writes that may be batched: single-key commands
// that cannot block and whose reply is small whatever the data.
var batchableCommands = []string{
	"sadd", "srem", "zadd", "zrem", "zincrby", "hset", "hsetnx", "hincrby",
	"incr", "incrby", "decr", "decrby", "lpush", "rpush",
}

// batchHook, set only by tests, sees the size of each batch that ran.
var batchHook func(n int)

// gatherBatch takes from c's read buffer the commands following args, which
// has passed every pre-execution check, that run the same command on the same
// key. It returns nil whenever something must see commands one at a time:
// MONITOR, CLIENT PAUSE, client-side caching, a restricted ACL user, or the
// replication link.
func (s *Server) gatherBatch(c *Client, cmd *Command, args [][]byte, w *resp.Writer) [][][]byte {
	if c.batchSkip > 0 {
		c.batchSkip--
		return nil
	}
	if w != c.writer || w.Len() >= batchReplyRoom || c.isMaster || c.trackUsed ||
		c.perms.Load() != nil || s.monitorN.Load() != 0 || s.pauseEnd.Load() != 0 {
		return nil
	}
	follow := c.follow[:0]
	for len(follow) < batchMax-1 {
		// Checked for each, as when they run one by one: memory may run out.
		// A refused command stays buffered and gets its error in its turn.
		if s.preExecRejection(c, cmd, args) != "" {
			break
		}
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
	return follow
}

// runBatch runs the commands of follow after ctx's first one has run, with the
// shard lock still held. It records every command's statistics but the last
// one's, which call does as for any command, and returns how many ran.
func (ctx *Ctx) runBatch(follow [][][]byte) int {
	s, c, cmd, w := ctx.server, ctx.client, ctx.Cmd, ctx.W
	n := 1
	for _, args := range follow {
		if c.closeAfterReply {
			break
		}
		took := time.Since(ctx.start)
		s.recordBatched(ctx, took)
		start := ctx.start.Add(took)
		now := s.keyspace.NowAt(start)
		s.keyspace.SetTime(now)
		*ctx = Ctx{server: s, client: c, Cmd: cmd, Args: args, W: w, start: start,
			writeLocked: true, keysLocked: true}
		keys, _, ranged := keysInto(cmd, args, ctx.keyBuf[:0])
		ctx.keys = keys
		if ranged {
			ctx.keyFirst, ctx.keyStep = cmd.First, cmd.Step
		}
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
	cmd.Calls.Add(1)
	cmd.Usec.Add(took.Microseconds())
	s.stats.commands.Add(1)
	if ctx.errored {
		cmd.Failed.Add(1)
		s.stats.errorReplies.Add(1)
	}
	if !cmd.Has(FlagSkipSlowlog) {
		s.slowlog.maybeAdd(s, ctx.client, redactArgs(cmd, ctx.Args), took)
	}
}
