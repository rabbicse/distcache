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
// costs a wake-up before the next script can even start. So one goroutine,
// the leader, takes the locks and runs the scripts of every connection that
// is waiting, one after another, before releasing them.
//
// Atomicity is what it would be with one acquisition per script: the leader
// holds every lock from before a script's first statement until after its
// effects are propagated, and runs nothing else in between. Releasing the
// locks less often only keeps other commands out for longer, which
// gateMaxScripts and gateMaxHold bound. Larger bounds run more scripts per
// second but make commands that compete with them wait longer than they did
// when every script took the locks itself.
const (
	// gateMaxScripts is the most waiting scripts one acquisition runs,
	// besides the leader's own.
	gateMaxScripts = 8
	// gateMaxHold ends a leader's run of waiting scripts once it has held
	// the locks this long. A script is never interrupted for it.
	gateMaxHold = 50 * time.Microsecond
)

// scriptGate queues the scripts that wait while another goroutine leads.
type scriptGate struct {
	mu      sync.Mutex
	led     bool // a goroutine is leading, or has been told to
	waiting []*gateWaiter
}

// gateWaiter is one script waiting at the gate. Its connection's goroutine
// sleeps on wake, and the context belongs to the leader until it receives.
type gateWaiter struct {
	ctx *Ctx
	// wake receives false when a leader has run the script, or true when
	// the receiver must lead and run it itself.
	wake chan bool
}

var gateWaiters = sync.Pool{New: func() any { return &gateWaiter{wake: make(chan bool, 1)} }}

// run executes the command in ctx and propagates its effects while holding
// the snapshot barrier and every shard write lock, either on this goroutine
// or on the leader's. The caller must hold none of those locks.
func (g *scriptGate) run(s *Server, ctx *Ctx) {
	g.mu.Lock()
	if !g.led {
		g.led = true
		g.mu.Unlock()
	} else {
		w := gateWaiters.Get().(*gateWaiter)
		w.ctx = ctx
		g.waiting = append(g.waiting, w)
		g.mu.Unlock()
		lead := <-w.wake
		w.ctx = nil
		gateWaiters.Put(w)
		if !lead {
			return
		}
		// The last leader has just released the locks. Let the commands
		// that woke up for them run first; without this the next scripts
		// take the locks back before those commands get a processor.
		runtime.Gosched()
	}
	g.lead(s, ctx)
}

// lead takes the locks, runs waiting scripts and then own, releases the locks
// and passes the lead on if more scripts have arrived.
//
// own runs last so that no script that has already run waits for a later one,
// which may be endless, before its client gets the reply: a waiting script's
// goroutine is woken as soon as it has run, and the leader replies as soon as
// its own has.
//
// The price is that scripts do not run in the order they arrived: a leader's
// own script runs after up to gateMaxScripts that arrived later. If one of
// those is endless, the leader's script, however short, does not run until
// that one is killed.
func (g *scriptGate) lead(s *Server, own *Ctx) {
	s.keyspace.HoldSnapshots()
	s.keyspace.LockAll(true)
	held := time.Now()
	for range gateMaxScripts {
		w := g.next()
		if w == nil {
			break
		}
		end := s.runGated(w.ctx)
		w.wake <- false
		if end.Sub(held) >= gateMaxHold {
			break
		}
	}
	s.runGated(own)
	s.keyspace.UnlockAll(true)
	s.keyspace.ReleaseSnapshots()

	g.mu.Lock()
	w := g.pop()
	g.led = w != nil
	g.mu.Unlock()
	if w != nil {
		w.wake <- true
	}
}

// next removes and returns the script that has waited longest, or nil.
func (g *scriptGate) next() *gateWaiter {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pop()
}

// pop is next for a caller that holds g.mu.
func (g *scriptGate) pop() *gateWaiter {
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

// runGated runs one command under the leader's locks and returns when it
// ended. Its duration, for SLOWLOG and the command statistics, is the time it
// ran, without the time it waited.
func (s *Server) runGated(ctx *Ctx) time.Time {
	start := time.Now()
	s.runHandler(ctx)
	s.flushUnit(ctx)
	end := time.Now()
	ctx.ranFor = max(end.Sub(start), 1)
	return end
}
