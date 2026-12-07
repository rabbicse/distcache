// Replica apply pipeline: streamFromMaster reads and parses the master's
// command stream on one goroutine (readStream) and applies it on another
// (replApplier), in exactly the master's order. The two stages pass batches
// through a bounded channel; batches are reused through a free list, so the
// steady state allocates no batch, and at most replPipelineDepth batches
// (about that many read buffers of input) exist per link.

package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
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

// replCmd is one command of a batch, as the reader parsed it.
type replCmd struct {
	// args are the command's arguments; they own their memory. Empty for a
	// blank line or an empty multibulk, which count in the offset but are
	// not applied.
	args [][]byte
	// end is the reader's consumed-byte count right after the command.
	end int64
	// rawEnd is len(raw) of the batch right after the command, when the
	// batch is forwarded.
	rawEnd int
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
// It closes pl.done when it returns.
func (r *replication) readStream(pl *replPipeline, br *resp.Reader) {
	defer close(pl.done)
	p := r.server.propagator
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
				r.lastIO.Store(time.Now().Unix())
			}
			getack := false
			if len(args) > 0 {
				if b.forward {
					b.raw = resp.AppendCommand(b.raw, args...)
				}
				getack = len(args) >= 2 && bytes.EqualFold(args[0], bReplconf) && bytes.EqualFold(args[1], bGetack)
			}
			end := br.Consumed()
			b.cmds = append(b.cmds, replCmd{args: args, end: end, rawEnd: len(b.raw)})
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
// the batch. It runs on streamFromMaster's goroutine.
type replApplier struct {
	r  *replication
	mc *Client
	pl *replPipeline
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

// run applies batches until the reader's last batch, whose error it returns
// (io.EOF as "master closed the connection"). A batch without commands is
// neither applied nor published.
func (a *replApplier) run() error {
	for {
		b := <-a.pl.full
		if len(b.cmds) > 0 {
			a.apply(b)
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

// apply applies b under r.applyMu, so a snapshot cut on this node (see
// beginSnapshotCut) falls between batches, then publishes it and, when b
// ends with a GETACK, answers it. PING and REPLCONF are counted and
// forwarded but not executed. If a consumer started since the reader
// decided not to forward b, b is re-encoded here: a consumer starts only
// inside a snapshot cut, which waits for applyMu, so the decision made under
// applyMu is the one feedApplied relies on.
func (a *replApplier) apply(b *replBatch) {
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
	mc := a.mc
	for i := range b.cmds {
		c := &b.cmds[i]
		if args := c.args; len(args) > 0 {
			switch {
			case bytes.EqualFold(args[0], bReplconf), bytes.EqualFold(args[0], bPing):
			default:
				if len(args) == 2 && bytes.EqualFold(args[0], bSelect) {
					if n, ok := parseInt(args[1]); ok {
						a.selectDB = int(n)
					}
				}
				s.processCommand(mc, args)
				mc.writer.Reset()
			}
		}
		a.done, a.rawDone = c.end, c.rawEnd
	}
	a.publish()
	if b.getack {
		// GETACK accounts for its own bytes before replying.
		r.sendAck()
	}
}

// publish ends the current batch at its last handled command: it counts and
// forwards that much with one feedApplied call, stores the offset, and
// releases applyMu so a waiting snapshot cut can run. After a panic in a
// command it publishes the commands before that one.
func (a *replApplier) publish() {
	b, p := a.b, a.r.server.propagator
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
