// Replica apply pipeline: streamFromMaster reads and parses the master's
// command stream on one goroutine (readStream) and applies it on another
// (replApplier), in exactly the master's order. The two stages pass batches
// through a bounded channel; batches are reused through a free list, so the
// steady state allocates no batch, and at most replPipelineDepth batches
// (about that many read buffers of input) exist per link. The reader also
// classifies and looks up each command, so the applier only applies, through
// applyMaster, the master-link fast path of processCommand.
//
// With replica-apply-workers above 1 the applier also runs single-shard
// writes on per-shard workers (replWorker): within a batch, a command that
// replRoute accepts goes to worker shard % N, and every other command is a
// barrier that waits for the workers to finish what they were given and
// then runs on the applier. A batch is published only once its workers are
// idle, so offsets, GETACK, WAIT and forwarding see whole batches as before.

package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// replPipelineDepth is how many batches a master link has. The reader fills
// one while the rest wait to be applied or are being applied; when all are
// taken the reader blocks until the applier returns one. A single command
// larger than replReadBufSize forms its own batch, so in-flight memory can
// reach replPipelineDepth times the largest command.
const replPipelineDepth = 4

// replBatchKeepMax bounds the capacity, in bytes, that a batch's raw buffer
// and its command records keep between batches. One very large command grows
// them far beyond a normal batch; above this they are dropped on reset so
// that command is not pinned for the life of the link.
const replBatchKeepMax = 4 * replReadBufSize

// replKind is how the applier treats a command of the master's stream. The
// reader classifies each command by its name, exactly as the applier used
// to, so that the applier, the one serial stage of the pipeline when there
// is more than one CPU, compares no names.
type replKind uint8

const (
	// replRun is an ordinary command: it is applied.
	replRun replKind = iota
	// replSkip is PING or REPLCONF: counted and forwarded, not applied.
	replSkip
	// replSelect is SELECT with one argument: applied, and its database is
	// what the batch's publish tells the propagator.
	replSelect
	// replReplicaOf is REPLICAOF or SLAVEOF: applied, and nothing after it
	// is when it ended the link.
	replReplicaOf
)

// replCmd is one command of a batch, as the reader parsed it.
type replCmd struct {
	// args are the command's arguments; they own their memory. Empty for a
	// blank line or an empty multibulk, which count in the offset but are
	// not applied.
	args [][]byte
	// cmd is the command args[0] names, looked up by the reader; nil for an
	// unknown name or an empty command. The command table does not change
	// after startup, so this is the lookup processCommand would make.
	cmd *Command
	// end is the reader's consumed-byte count right after the command.
	end int64
	// rawEnd is len(raw) of the batch right after the command, when the
	// batch is forwarded.
	rawEnd int
	// kind is how the applier treats the command; see replKind.
	kind replKind
}

// classifyReplCmd returns how the applier treats args, a non-empty command
// of the master's stream, by its name: PING and REPLCONF are skipped, SELECT
// with one argument and REPLICAOF/SLAVEOF are marked, and anything else is
// run.
func classifyReplCmd(args [][]byte) replKind {
	name := args[0]
	switch {
	case bytes.EqualFold(name, bReplconf), bytes.EqualFold(name, bPing):
		return replSkip
	case len(args) == 2 && bytes.EqualFold(name, bSelect):
		return replSelect
	case isReplicaOf(name):
		return replReplicaOf
	}
	return replRun
}

// replBatch is a run of consecutive commands from the master's stream that
// is applied and then published as one unit. A batch ends when the read
// buffer is empty after a command, when it has consumed replReadBufSize
// bytes, at a REPLCONF GETACK (the batch's last command), or at a read error.
type replBatch struct {
	// cmds are the batch's commands in stream order.
	cmds []replCmd
	// start is the reader's consumed-byte count where the batch begins.
	start int64
	// getack is set when the last command is REPLCONF GETACK, which the
	// applier answers once the batch is published.
	getack bool
	// forward is set when raw holds the batch re-encoded for this node's
	// own stream consumers (sub-replicas, AOF, a rewrite).
	forward bool
	// raw is the batch's commands re-encoded, while forward.
	raw []byte
	// err ends the stream: the read error that followed the batch's
	// commands. A batch with err is the reader's last.
	err error
}

// reset empties b for reuse. It drops the references to the arguments so a
// batch on the free list keeps no command alive, and keeps the capacity of
// cmds and raw unless it exceeds replBatchKeepMax bytes.
func (b *replBatch) reset() {
	if cap(b.cmds)*int(unsafe.Sizeof(replCmd{})) > replBatchKeepMax {
		b.cmds = nil
	} else {
		clear(b.cmds)
		b.cmds = b.cmds[:0]
	}
	if cap(b.raw) > replBatchKeepMax {
		b.raw = nil
	} else {
		b.raw = b.raw[:0]
	}
	b.getack, b.forward, b.err = false, false, nil
}

// encode fills raw from cmds and marks b forwarded. The applier uses it when
// a stream consumer started after the reader filled b without raw.
func (b *replBatch) encode() {
	b.raw = b.raw[:0]
	for i := range b.cmds {
		c := &b.cmds[i]
		if len(c.args) > 0 {
			b.raw = resp.AppendCommand(b.raw, c.args...)
		}
		c.rawEnd = len(b.raw)
	}
	b.forward = true
}

// replPipeline connects the reader and the applier of one master link.
type replPipeline struct {
	// full carries filled batches from the reader to the applier, in
	// stream order.
	full chan *replBatch
	// free carries applied batches back to the reader for reuse.
	free chan *replBatch
	// quit is closed when the applier stops; the reader then returns
	// without sending more.
	quit chan struct{}
	// done is closed when the reader has returned.
	done chan struct{}
	// applying is incremented when the applier starts a batch and again
	// when it has published it, so it is odd while a batch is applied. The
	// ACK goroutine reads it to keep the read deadline from expiring while
	// the replica, not the master, is the one that is behind.
	applying atomic.Uint64
}

// newReplPipeline returns a pipeline with replPipelineDepth empty batches
// on its free list.
func newReplPipeline() *replPipeline {
	pl := &replPipeline{
		full: make(chan *replBatch, replPipelineDepth),
		free: make(chan *replBatch, replPipelineDepth),
		quit: make(chan struct{}),
		done: make(chan struct{}),
	}
	for range replPipelineDepth {
		pl.free <- &replBatch{}
	}
	return pl
}

// take returns an empty batch from the free list, waiting for the applier
// to return one, or nil once quit is closed.
func (pl *replPipeline) take() *replBatch {
	select {
	case b := <-pl.free:
		return b
	case <-pl.quit:
		return nil
	}
}

// send hands b to the applier. It reports false once quit is closed.
func (pl *replPipeline) send(b *replBatch) bool {
	select {
	case pl.full <- b:
		return true
	case <-pl.quit:
		return false
	}
}

// readStream is the pipeline's reader: it parses commands from br into
// batches and sends them to the applier until a read fails or quit is
// closed. On a read error (and on a panic, which it recovers and reports
// as an error) it sends a last batch carrying the commands parsed since the
// previous batch and the error. Forwarding is decided per batch from
// everActive, and the reader re-encodes the commands of a forwarded batch.
// It also classifies each command and looks it up (replCmd.kind, cmd), so
// the applier does neither. It closes pl.done when it returns.
func (r *replication) readStream(pl *replPipeline, br *resp.Reader) {
	defer close(pl.done)
	s := r.server
	p := s.propagator
	// With one P nothing runs in parallel; read once, not per batch.
	oneProc := runtime.GOMAXPROCS(0) == 1
	var b *replBatch // the batch being filled
	mark := br.Consumed()
	err := func() (err error) {
		defer func() {
			if v := recover(); v != nil {
				r.server.log.Error("replication reader panicked", "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
				err = fmt.Errorf("replication reader panic: %v", v)
			}
		}()
		for {
			args, rerr := br.ReadCommand()
			if rerr != nil {
				return rerr
			}
			if b == nil {
				if b = pl.take(); b == nil {
					return nil
				}
				b.start = mark
				b.forward = p.everActive.Load()
				if h := readerBatchHook.Load(); h != nil {
					(*h)(b.forward)
				}
				r.lastIO.Store(time.Now().Unix())
			}
			getack := false
			var cmd *Command
			kind := replSkip // an empty command is counted, not applied
			if len(args) > 0 {
				if b.forward {
					b.raw = resp.AppendCommand(b.raw, args...)
				}
				kind = classifyReplCmd(args)
				if kind == replSkip {
					getack = len(args) >= 2 && bytes.EqualFold(args[0], bReplconf) && bytes.EqualFold(args[1], bGetack)
				} else {
					cmd = s.lookupCommand(args[0])
				}
			}
			end := br.Consumed()
			b.cmds = append(b.cmds, replCmd{args: args, cmd: cmd, end: end, rawEnd: len(b.raw), kind: kind})
			// The size bound keeps offsets, ACKs and forwarding moving
			// and raw bounded while the replica catches up, when reads
			// rarely end on a command boundary, and lets a waiting
			// snapshot cut in after at most one buffer's worth.
			if getack || br.Buffered() == 0 || end-b.start >= replReadBufSize {
				b.getack = getack
				mark = end
				sent := pl.send(b)
				b = nil
				if !sent {
					return nil
				}
				if oneProc {
					// Nothing runs in parallel: let the applier take the
					// batch while it is still in the CPU cache rather
					// than after the reader has filled the free list.
					runtime.Gosched()
				}
			}
		}
	}()
	if err == nil {
		return // quit is closed
	}
	if b == nil {
		if b = pl.take(); b == nil {
			return
		}
		b.start = mark
	}
	b.err = err
	pl.send(b)
}

// replApplier is the pipeline's applier: it applies each batch's commands
// through processCommand as the master client mc, in order, and publishes
// the batch. It runs on streamFromMaster's goroutine. With
// replica-apply-workers above 1 it hands single-shard writes to workers;
// see applyParallel.
type replApplier struct {
	r  *replication
	mc *Client
	pl *replPipeline
	// stop is the link's stop channel, closed by REPLICAOF (a new master
	// or NO ONE) and at shutdown. The applier checks it before each batch
	// and, with workers, after each drain, and stops there: what it has not
	// applied it does not publish.
	stop <-chan struct{}
	// workers are the parallel-apply workers started so far, at most the
	// largest replica-apply-workers seen on this link; a batch uses the
	// first N. They are started on first use and stopped by stopWorkers.
	workers []*replWorker
	// running counts the workers applying their lists of the current run.
	running sync.WaitGroup
	// exited counts the worker goroutines that have not returned.
	exited sync.WaitGroup
	// b is the batch being applied, from when applyMu is taken until it is
	// published; nil between batches.
	b *replBatch
	// done and rawDone are the batch's end mark and raw length after its
	// last handled command; selectDB is the database of its last SELECT,
	// or -1.
	done     int64
	rawDone  int
	selectDB int
}

// errLinkStopped is what run returns when the link's stop channel closed.
var errLinkStopped = errors.New("replication link stopped")

// run applies batches until the reader's last batch, whose error it returns
// (io.EOF as "master closed the connection"), or until stop is closed, when
// it returns errLinkStopped without applying another batch. A batch without
// commands is neither applied nor published.
func (a *replApplier) run() error {
	for {
		var b *replBatch
		select {
		case b = <-a.pl.full:
		case <-a.stop:
			return errLinkStopped
		}
		// Both may have been ready: a closed stop wins, so a batch taken
		// after it is neither applied nor published.
		if a.stopped() {
			return errLinkStopped
		}
		if len(b.cmds) > 0 && a.apply(b) {
			return errLinkStopped
		}
		if err := b.err; err != nil {
			if errors.Is(err, io.EOF) {
				return errors.New("master closed the connection")
			}
			return err
		}
		b.reset()
		a.pl.free <- b // never blocks: free holds every batch
	}
}

// stopped reports whether the link's stop channel is closed, without
// waiting.
func (a *replApplier) stopped() bool {
	select {
	case <-a.stop:
		return true
	default:
		return false
	}
}

// apply applies b under r.applyMu, so a snapshot cut on this node (see
// beginSnapshotCut) falls between batches, then publishes it and, when b
// ends with a GETACK, answers it. replica-apply-workers is read once per
// batch: 1 runs the loop below, more runs applyParallel, which also
// returns with every command applied. PING and REPLCONF are counted and
// forwarded but not executed. If a consumer started since the reader
// decided not to forward b, b is re-encoded here: a consumer starts only
// inside a snapshot cut, which waits for applyMu, so the decision made under
// applyMu is the one feedApplied relies on. It reports true when stop closed
// while the workers applied b: b is then published only up to the last
// drain, and its GETACK is not answered.
func (a *replApplier) apply(b *replBatch) bool {
	r := a.r
	s := r.server
	a.pl.applying.Add(1)
	r.applyMu.Lock()
	// Reset the marks before a.b is set, so a deferred publish after a
	// panic never sees the previous batch's.
	a.done, a.rawDone, a.selectDB = b.start, 0, -1
	if !b.forward && s.propagator.everActive.Load() {
		b.encode()
	}
	a.b = b
	if n := s.cfg.ReplicaApplyWorkers.Load(); n > 1 {
		stopped := a.applyParallel(b, int(n))
		a.publish()
		if b.getack && !stopped {
			r.sendAck(a.mc.conn)
		}
		return stopped
	}
	mc := a.mc
	for i := range b.cmds {
		c := &b.cmds[i]
		if c.kind != replSkip {
			if a.applyCmd(c) {
				// The master's REPLICAOF ended this link: as in Redis,
				// nothing after it is applied.
				a.done, a.rawDone = c.end, c.rawEnd
				a.publish()
				return true
			}
		}
		a.done, a.rawDone = c.end, c.rawEnd
	}
	a.publish()
	if b.getack {
		// GETACK accounts for its own bytes before replying.
		r.sendAck(mc.conn)
	}
	return false
}

// applyCmd applies c, a command that is not skipped, on the applier's client:
// it notes the database of a SELECT, applies the command through
// applyMaster, discards its reply, and reports whether it was a REPLICAOF
// that ended the link.
func (a *replApplier) applyCmd(c *replCmd) bool {
	if c.kind == replSelect {
		if n, ok := parseInt(c.args[1]); ok {
			a.selectDB = int(n)
		}
	}
	mc := a.mc
	a.r.server.applyMaster(mc, c.cmd, c.args)
	mc.writer.Reset()
	return c.kind == replReplicaOf && a.stopped()
}

// isReplicaOf reports whether name is REPLICAOF or SLAVEOF.
func isReplicaOf(name []byte) bool {
	switch len(name) {
	case 9:
		return bytes.EqualFold(name, []byte("replicaof"))
	case 7:
		return bytes.EqualFold(name, []byte("slaveof"))
	}
	return false
}

// publish ends the current batch at its last handled command: it counts and
// forwards that much with one feedApplied call, stores the offset, and
// releases applyMu so a waiting snapshot cut can run. After a panic in a
// command it publishes the commands before that one.
func (a *replApplier) publish() {
	b, p := a.b, a.r.server.propagator
	// The workers flushed theirs at the end of their runs; they are idle.
	a.mc.applyStats.flush(a.r.server)
	var raw []byte
	if b.forward {
		raw = b.raw[:a.rawDone]
	}
	p.feedApplied(a.done-b.start, raw, a.selectDB)
	a.r.masterOffset.Store(p.offsetValue())
	a.b = nil
	a.r.applyMu.Unlock()
	a.pl.applying.Add(1)
}

// readerBatchHook, when set, runs on the replica's stream reader right after
// it has decided whether a new batch is forwarded, with that decision. Tests
// use it to start a stream consumer between that decision and the applier.
var readerBatchHook atomic.Pointer[func(forward bool)]

// applyWorkerHook, when set, runs on a parallel-apply worker before each
// command it applies, with the command's arguments. Tests use it to make a
// worker panic.
var applyWorkerHook atomic.Pointer[func(args [][]byte)]

// replWorker is one parallel-apply worker of a master link: a goroutine
// that applies, in stream order, the commands of the current batch that
// the applier assigned to it, as its own master client. A worker owns the
// shards whose index modulo N is its own, so two workers never apply
// commands on the same shard, and one worker applies a shard's commands in
// the master's order.
type replWorker struct {
	// mc is the worker's master client. Its db is set by the applier
	// before each run; nothing else of it is shared.
	mc *Client
	// run hands the worker the batch whose commands list indexes; the
	// worker applies them and then marks itself done on running. Closed by
	// stopWorkers.
	run chan *replBatch
	// list holds indexes into the batch's cmds, in stream order, assigned
	// since the last drain. Only the applier changes it, and only while
	// the worker is idle.
	list []int
	// panicked is the value recovered from a panic in the worker's last
	// run, or nil; failed is the position in list of the command it
	// panicked on.
	panicked any
	failed   int
}

// replBarrierFlags are the command flags that make a write a barrier: it
// touches more than its keys' shards, holds every shard, controls a
// transaction, may block, or is administrative.
const replBarrierFlags = FlagLockAll | FlagGlobal | FlagTxControl | FlagBlocking | FlagNoScript |
	FlagAdmin | FlagPubSub | FlagNoMulti | FlagExclusive

// replRoute returns the worker, out of n, that applies args, or -1 when the
// command is a barrier. A command goes to a worker only when it is a known
// write with none of replBarrierFlags, the right arity, a fixed key spec
// (First/Last/Step, no Keys or LockKeys function) naming at least one key,
// and all its keys in one shard; that shard picks the worker, shard % n.
// Anything inside MULTI ... EXEC is a barrier, so a transaction queues and
// runs on the applier's client. Everything else, including SELECT, PING,
// REPLCONF, keyless and multi-shard commands and unknown names, is a
// barrier. The command is the one the reader resolved (c.cmd); only a
// command of kind replRun can go to a worker.
func (a *replApplier) replRoute(c *replCmd, n int) int {
	if a.mc.multi != nil || c.kind != replRun {
		return -1
	}
	s := a.r.server
	cmd, args := c.cmd, c.args
	if cmd == nil || !cmd.Has(FlagWrite) || cmd.Flags&replBarrierFlags != 0 ||
		cmd.Keys != nil || cmd.LockKeys != nil || cmd.First <= 0 || cmd.Step <= 0 {
		return -1
	}
	if (cmd.Arity > 0 && len(args) != cmd.Arity) || (cmd.Arity < 0 && len(args) < -cmd.Arity) {
		return -1
	}
	last := cmd.Last
	if last < 0 {
		last += len(args)
	}
	if cmd.First > last || last >= len(args) {
		return -1
	}
	ks := s.keyspace
	shard := ks.ShardOfBytes(args[cmd.First])
	for i := cmd.First + cmd.Step; i <= last; i += cmd.Step {
		if ks.ShardOfBytes(args[i]) != shard {
			return -1
		}
	}
	return shard % n
}

// applyParallel applies b with n workers. It walks the batch once: a
// command replRoute assigns to a worker is appended to that worker's list;
// at a barrier the pending lists run (drain) and the barrier then runs on
// the applier's client, as in the single-goroutine loop. The batch's end
// drains too, so the workers are idle when apply publishes. The marks
// (done, rawDone) only move past a command once it has been applied. After
// a drain at a barrier it checks stop: if it is closed it returns true with
// the marks at the drain, and the rest of b is not applied.
func (a *replApplier) applyParallel(b *replBatch, n int) bool {
	a.startWorkers(n)
	pending := false
	for i := range b.cmds {
		c := &b.cmds[i]
		if len(c.args) > 0 {
			if w := a.replRoute(c, n); w >= 0 {
				a.workers[w].list = append(a.workers[w].list, i)
				pending = true
				continue
			}
			if pending {
				a.drain(b, i, n)
				pending = false
				if a.stopped() {
					return true
				}
			}
			if c.kind != replSkip && a.applyCmd(c) {
				// As in the serial loop: nothing after the master's
				// REPLICAOF is applied. No worker has pending work here.
				a.done, a.rawDone = c.end, c.rawEnd
				return true
			}
		}
		if !pending {
			a.done, a.rawDone = c.end, c.rawEnd
		}
	}
	if pending {
		a.drain(b, len(b.cmds), n)
	}
	return false
}

// drain runs the pending lists of the first n workers on b, each worker's
// client in the applier's current database, waits until all are idle, and
// moves the marks to the end of b.cmds[upTo-1]. If a worker panicked, the
// marks stop before the first command (in stream order) that was not
// applied, and drain panics so the link ends as for a panic on the applier:
// syncOnce recovers it and streamFromMaster publishes up to the marks.
// Commands after that one which other workers applied are not published,
// and a partial resync from the marks would apply them twice (an INCR, an
// APPEND), so drain first sets fullSyncNeeded: the next sync replaces the
// dataset.
func (a *replApplier) drain(b *replBatch, upTo, n int) {
	db := a.mc.db
	for _, w := range a.workers[:n] {
		if len(w.list) > 0 {
			w.mc.db = db
			w.mc.dbAtomic.Store(int32(db))
			a.running.Add(1)
			w.run <- b
		}
	}
	a.running.Wait()
	first := upTo // the first command not known to be applied
	var pv any
	for _, w := range a.workers[:n] {
		if w.panicked != nil {
			if ci := w.list[w.failed]; ci < first || pv == nil {
				first, pv = ci, w.panicked
			}
			w.panicked = nil
		}
		w.list = w.list[:0]
	}
	if first > 0 {
		c := &b.cmds[first-1]
		a.done, a.rawDone = c.end, c.rawEnd
	}
	if pv != nil {
		a.r.fullSyncNeeded.Store(true)
		if err, ok := pv.(error); ok {
			panic(fmt.Errorf("replication apply worker: %w", err))
		}
		panic(fmt.Errorf("replication apply worker: %v", pv))
	}
}

// startWorkers starts workers until there are n, each with its own master
// client on the link's connection.
func (a *replApplier) startWorkers(n int) {
	for len(a.workers) < n {
		w := &replWorker{mc: a.r.newMasterClient(a.mc.conn), run: make(chan *replBatch, 1)}
		a.workers = append(a.workers, w)
		a.exited.Add(1)
		go a.work(w)
	}
}

// stopWorkers ends every worker goroutine and waits for them to return. The
// workers must be idle.
func (a *replApplier) stopWorkers() {
	for _, w := range a.workers {
		close(w.run)
	}
	a.exited.Wait()
	a.workers = nil
}

// work is a worker's goroutine: it applies each run it is handed until run
// is closed.
func (a *replApplier) work(w *replWorker) {
	defer a.exited.Done()
	s := a.r.server
	for b := range w.run {
		w.apply(s, b)
		// Before Done: the batch's publish follows the drain, and its
		// counts must be in by then.
		w.mc.applyStats.flush(s)
		a.running.Done()
	}
}

// apply applies the commands of b that w.list names, in order. A panic is
// recovered and logged with its stack, and recorded in panicked and failed
// for the applier; the rest of the list is not applied.
func (w *replWorker) apply(s *Server, b *replBatch) {
	pos := 0
	defer func() {
		if v := recover(); v != nil {
			s.log.Error("replication apply worker panicked", "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			w.panicked, w.failed = v, pos
		}
	}()
	hook := applyWorkerHook.Load()
	mc := w.mc
	for i, ci := range w.list {
		pos = i
		c := &b.cmds[ci]
		if hook != nil {
			(*hook)(c.args)
		}
		s.applyMaster(mc, c.cmd, c.args)
		mc.writer.Reset()
	}
}
