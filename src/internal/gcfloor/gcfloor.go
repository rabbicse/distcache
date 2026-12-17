// Package gcfloor keeps the garbage collector from running needlessly often
// while the heap is small.
//
// Go collects when the heap has grown by GOGC percent over what survived the
// last collection. A server holding a few megabytes therefore collects dozens
// of times a second under write load, at a visible cost in throughput. The
// floor raises GOGC just far enough that the heap may reach a set size before
// the next collection, and leaves it at the default 100 once that would take no
// raise. The heap goal is thus bounded by the floor. The runtime scales the
// goal with goroutine stacks and globals as well as the live heap, so many
// goroutines make the raise smaller, or unnecessary.
//
// A server with thousands of connections also gets headroom in proportion to
// them: every cycle scans each connection's stack, so cycles must stay rare,
// and per-connection state is too small to provide that room by itself.
package gcfloor

import (
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"sync/atomic"
)

const (
	// defaultPercent is Go's default GOGC.
	defaultPercent = 100
	// driftPercent is the relative change of GOGC, in percent, below which
	// the watcher leaves the setting alone.
	driftPercent = 5
	// maxPercent bounds the setting for very large floors.
	maxPercent = 100_000
	// runtimeMinHeap is the runtime's own smallest heap goal at GOGC=100; it
	// scales with GOGC, so a smaller live heap counts as this much.
	runtimeMinHeap = 4 << 20
	// headroomPerGoroutine is the least heap growth between collections
	// allowed per goroutine, while the floor is on. At 10,000 connections
	// pipelining GET and SET it keeps collections as rare as they were when
	// every connection held 20 KiB of buffers.
	headroomPerGoroutine = 24 << 10
)

// Percent returns the GOGC value under which a heap with live bytes
// surviving may grow to about floor bytes before the next collection, given
// roots bytes of goroutine stacks and globals. The runtime's goal is
// live + (live+roots)*GOGC/100. The result is never below the default.
func Percent(floor, live, roots int64) int {
	headroom := floor - max(live, runtimeMinHeap)
	scanned := max(live+roots, runtimeMinHeap)
	if headroom <= scanned {
		return defaultPercent
	}
	return int(min(headroom/(scanned/100), maxPercent))
}

// raisedFor returns the floor to apply with live bytes of heap surviving and
// the given number of goroutines: floor itself, or enough above live to give
// every goroutine headroomPerGoroutine, whichever is more. A floor that is
// off stays off.
func raisedFor(floor, live, goroutines int64) int64 {
	if floor <= 0 {
		return floor
	}
	return max(floor, live+goroutines*headroomPerGoroutine)
}

// sentinel is an object nothing refers to, so that its cleanup runs after the
// next collection. It holds a pointer to keep it out of the tiny allocator,
// whose objects can outlive their last reference.
type sentinel struct{ _ *byte }

// Policy says where the watcher reads the floor from.
type Policy struct {
	// Floor returns the setting: a heap size in bytes, 0 for off, or Auto.
	Floor func() int64
	// MaxMemory returns maxmemory for Auto (nil or 0: not set). It is read
	// on every pass, so a CONFIG SET takes effect at the next collection.
	MaxMemory func() int64
	// Limit is the memory limit Auto sizes from (see MemoryLimit); 0 when
	// unknown.
	Limit int64
}

// applied is the floor the running watcher set last; 0 when it is off or no
// watcher runs.
var applied atomic.Int64

// Applied returns the heap floor in effect: the one the watcher applied after
// the last collection, raised for the number of goroutines. It is 0 when the
// floor is off or nothing manages GOGC (the GOGC environment variable is set,
// or the process is not the server).
func Applied() int64 { return applied.Load() }

// GOGC returns the runtime's current GOGC setting: the one the watcher set,
// the GOGC environment variable's, or the default.
func GOGC() int64 {
	s := []metrics.Sample{{Name: "/gc/gogc:percent"}}
	metrics.Read(s)
	return int64(s[0].Value.Uint64())
}

// watcher re-applies the floor after every collection.
type watcher struct {
	mu      sync.Mutex
	policy  Policy
	percent int
	stopped bool
	// setPercent sets GOGC; debug.SetGCPercent unless a test replaces it.
	setPercent func(int) int
}

// Start applies the floor now and again after every collection, reading it
// from floor each time, until the returned function is called, which restores
// the previous GOGC. It owns the process-wide GOGC setting meanwhile.
func Start(floor func() int64) (stop func()) {
	return StartPolicy(Policy{Floor: floor})
}

// StartPolicy is Start with the floor read from p, which may ask for Auto.
func StartPolicy(p Policy) (stop func()) {
	w := &watcher{policy: p, percent: defaultPercent, setPercent: debug.SetGCPercent}
	previous := debug.SetGCPercent(defaultPercent)
	w.adjust()
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if !w.stopped {
			w.stopped = true
			applied.Store(0)
			debug.SetGCPercent(previous)
		}
	}
}

// adjust sets GOGC for the current live heap and arranges to run again after
// the next collection.
func (w *watcher) adjust() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	w.apply()
	runtime.AddCleanup(new(sentinel), (*watcher).adjust, w)
}

// apply reads the heap and sets GOGC for the floor; the caller holds w.mu.
func (w *watcher) apply() {
	sample := []metrics.Sample{
		{Name: "/gc/heap/live:bytes"},
		{Name: "/gc/scan/stack:bytes"},
		{Name: "/gc/scan/globals:bytes"},
		{Name: "/sched/goroutines:goroutines"},
	}
	metrics.Read(sample)
	live := int64(sample[0].Value.Uint64())
	roots := int64(sample[1].Value.Uint64() + sample[2].Value.Uint64())
	var maxmemory int64
	if w.policy.MaxMemory != nil {
		maxmemory = w.policy.MaxMemory()
	}
	setting := resolve(w.policy.Floor(), live, maxmemory, w.policy.Limit)
	floor := raisedFor(setting, live, int64(sample[3].Value.Uint64()))
	applied.Store(max(floor, 0))
	w.update(Percent(floor, live, roots))
}

// update sets GOGC to p unless it is within driftPercent of the current
// value: under Auto the target moves with the live heap after nearly every
// collection, and each SetGCPercent stops the world. Changes to or from the
// default (the floor having no effect) or the cap are always applied.
func (w *watcher) update(p int) {
	if p == w.percent {
		return
	}
	edge := p == defaultPercent || w.percent == defaultPercent || p == maxPercent || w.percent == maxPercent
	if !edge && abs(p-w.percent)*100 <= w.percent*driftPercent {
		return
	}
	w.percent = p
	w.setPercent(p)
}

// abs returns the absolute value of n.
func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
