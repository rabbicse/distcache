// The execution gate: client commands enter it to run, and shutdown closes
// it to wait for the commands in flight.

package server

import (
	"sync"
	"sync/atomic"
	"time"
)

// execGateSlots is how many counters the gate spreads its commands over.
// A power of two; the client ID picks the slot.
const execGateSlots = 64

// execGatePoll is how often a closing gate looks again for commands still in
// flight.
const execGatePoll = 50 * time.Microsecond

// execGate admits client commands while it is open and lets shutdown close
// it and wait until the commands in flight have finished, like a
// sync.RWMutex whose readers are the commands and whose writer is shutdown.
//
// Every RLock and RUnlock of a sync.RWMutex adds to one counter, so commands
// on different cores keep taking its cache line from each other, twice per
// command. The gate counts each command on one of execGateSlots counters
// instead, each on a cache line of its own and picked by client ID, so a
// command updates a line that another core rarely touches.
type execGate struct {
	// The padding keeps the first counter off the cache line of whatever
	// comes before the gate; the last counter's own padding does the same
	// for closed, which every command reads.
	_     [execGatePad]byte
	slots [execGateSlots]execGateSlot
	// closed is set while the writer holds the gate or waits for it.
	closed atomic.Bool
	// mu is held by the writer from before it closes the gate until it
	// opens it again; a command that finds the gate closed waits on it, as
	// a reader of a sync.RWMutex waits for a writer.
	mu sync.RWMutex
}

// execGatePad is the distance kept between a counter and any other field:
// two 64-byte cache lines, since the processor may prefetch a line's
// neighbour along with it.
const execGatePad = 128

// execGateSlot is one command counter, alone on its cache lines.
type execGateSlot struct {
	n atomic.Int64
	_ [execGatePad - 8]byte
}

// enter admits a command of the client with ID id, waiting while the
// writer holds the gate, and reports whether it found the gate closed. The
// command must call leave with the same id when it is done.
func (g *execGate) enter(id int64) (waited bool) {
	s := &g.slots[id&(execGateSlots-1)]
	for {
		s.n.Add(1)
		// Sequentially consistent atomics: either close sees this count, or
		// this load sees closed.
		if !g.closed.Load() {
			return waited
		}
		s.n.Add(-1)
		waited = true
		g.mu.RLock() // waits until the writer opens the gate
		//nolint:staticcheck // SA2001: the empty section is the wait; nothing is guarded.
		g.mu.RUnlock()
	}
}

// leave ends a command admitted by enter(id).
func (g *execGate) leave(id int64) {
	g.slots[id&(execGateSlots-1)].n.Add(-1)
}

// close stops admitting commands and returns once none is in flight. The
// gate stays closed until open.
func (g *execGate) close() {
	g.mu.Lock()
	g.closed.Store(true)
	for g.inFlight() {
		time.Sleep(execGatePoll)
	}
}

// open lets commands in again after close; those waiting in enter go on.
func (g *execGate) open() {
	g.closed.Store(false)
	g.mu.Unlock()
}

// inFlight reports whether any admitted command has not left yet.
func (g *execGate) inFlight() bool {
	for i := range g.slots {
		if g.slots[i].n.Load() != 0 {
			return true
		}
	}
	return false
}
