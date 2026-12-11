// The script gate: scripts waiting for the keyspace share one acquisition of
// its locks.

package server

import (
	"runtime"
	"sync"
	"time"
)

// A script that may write holds the snapshot barrier and every shard lock, so
// scripts run one at a time. Taking those locks costs more than a short
// script does, and passing them from one connection's goroutine to the next
// costs a wake-up before the next script can even start.
//
// So a script that finds the gate free runs on its connection's goroutine, and
// those that arrive meanwhile queue. A goroutine started for the queue then
// takes the locks and runs the queued scripts one after another, several to an
// acquisition, until none are left.
//
// Scripts run in the order they reach the gate, and each connection is woken
// as soon as its script has run, so no reply waits for a later script, which
// may be endless.
//
// Atomicity is what it would be with one acquisition per script: every lock is
// held from before a script's first statement until after its effects are
// propagated, and one goroutine runs nothing else in between. Releasing the
// locks less often only keeps other commands out for longer, which
// gateMaxScripts and gateMaxHold bound. Larger bounds run more scripts per
// second but make commands that compete with them wait longer than they did
// when every script took the locks itself.
const (
	// gateMaxScripts is the most queued scripts one acquisition runs.
	gateMaxScripts = 8
	// gateMaxHold releases the locks once they have been held this long,
	// before the next queued script. A script is never interrupted for it.
	gateMaxHold = 50 * time.Microsecond
)

// scriptGate queues the scripts that arrive while another one runs.
type scriptGate struct {
	mu sync.Mutex
	// busy is set while a script runs through the gate or the queue is being
	// drained; whoever set it, or drain, clears it.
	busy    bool
	waiting []*gateWaiter
}

// gateWaiter is one queued script. Its connection's goroutine sleeps on done,
// and the context belongs to drain until then.
type gateWaiter struct {
	ctx  *Ctx
	done chan struct{}
}

var gateWaiters = sync.Pool{New: func() any { return &gateWaiter{done: make(chan struct{}, 1)} }}

// run executes the command in ctx and propagates its effects while holding
// the snapshot barrier and every shard write lock, either on this goroutine
// or on the one draining the queue. The caller must hold none of those locks.
func (g *scriptGate) run(s *Server, ctx *Ctx) {
	g.mu.Lock()
	if g.busy {
		w := gateWaiters.Get().(*gateWaiter)
		w.ctx = ctx
		g.waiting = append(g.waiting, w)
		g.mu.Unlock()
		<-w.done
		w.ctx = nil
		gateWaiters.Put(w)
		return
	}
	g.busy = true
	g.mu.Unlock()

	s.lockForScripts()
	s.runGated(ctx)
	s.unlockForScripts()

	// This connection has its reply to send, so it does not stay to run the
	// scripts that arrived in the meantime.
	if !g.idle() {
		go g.drain(s)
	}
}

// drain runs queued scripts until there are none.
func (g *scriptGate) drain(s *Server) {
	for {
		// The locks have just been released. Let the commands that woke up
		// for them run first; without this the next scripts take the locks
		// back before those commands get a processor.
		runtime.Gosched()
		s.lockForScripts()
		held := time.Now()
		for range gateMaxScripts {
			w := g.next()
			if w == nil {
				break
			}
			end := s.runGated(w.ctx)
			w.done <- struct{}{}
			if end.Sub(held) >= gateMaxHold {
				break
			}
		}
		s.unlockForScripts()
		if g.idle() {
			return
		}
	}
}

// idle marks the gate free if nothing is queued, and reports whether it did.
func (g *scriptGate) idle() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.busy = len(g.waiting) > 0
	return !g.busy
}

// next removes and returns the script that has waited longest, or nil.
func (g *scriptGate) next() *gateWaiter {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.waiting) == 0 {
		return nil
	}
	w := g.waiting[0]
	// Slicing off the front costs the same however long the queue is;
	// append moves what is left to a new array when this one runs out.
	g.waiting[0] = nil
	g.waiting = g.waiting[1:]
	return w
}

// lockForScripts takes the snapshot barrier and every shard write lock.
func (s *Server) lockForScripts() {
	s.keyspace.HoldSnapshots()
	s.keyspace.LockAll(true)
}

// unlockForScripts releases what lockForScripts took.
func (s *Server) unlockForScripts() {
	s.keyspace.UnlockAll(true)
	s.keyspace.ReleaseSnapshots()
}

// runGated runs one command under the gate's locks and returns when it ended.
// Its duration, for SLOWLOG and the command statistics, is the time it ran,
// without the time it waited.
func (s *Server) runGated(ctx *Ctx) time.Time {
	start := time.Now()
	s.runHandler(ctx)
	s.flushUnit(ctx)
	end := time.Now()
	ctx.ranFor = max(end.Sub(start), 1)
	return end
}
