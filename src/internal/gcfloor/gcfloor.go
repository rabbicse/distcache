// Package gcfloor keeps the garbage collector from running needlessly often
// while the heap is small.
//
// Go collects when the heap has grown by GOGC percent over what survived the
// last collection. A server holding a few megabytes therefore collects dozens
// of times a second under write load, at a visible cost in throughput. The
// floor raises GOGC just far enough that the heap may reach a set size before
// the next collection, and leaves it at the default 100 once that would take no
// raise. The heap goal is thus bounded by the floor. The runtime scales the
// goal with goroutine stacks and globals as well as the live heap, so a server
// with thousands of connections gets a smaller raise, or none.
package gcfloor

import (
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sync"
)

const (
	defaultPercent = 100
	// maxPercent bounds the setting for very large floors.
	maxPercent = 100_000
	// runtimeMinHeap is the runtime's own smallest heap goal at GOGC=100; it
	// scales with GOGC, so a smaller live heap counts as this much.
	runtimeMinHeap = 4 << 20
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

// sentinel is an object nothing refers to, so that its cleanup runs after the
// next collection. It holds a pointer to keep it out of the tiny allocator,
// whose objects can outlive their last reference.
type sentinel struct{ _ *byte }

type watcher struct {
	mu      sync.Mutex
	floor   func() int64
	percent int
	stopped bool
}

// Start applies the floor now and again after every collection, reading it
// from floor each time, until the returned function is called, which restores
// the previous GOGC. It owns the process-wide GOGC setting meanwhile.
func Start(floor func() int64) (stop func()) {
	w := &watcher{floor: floor, percent: defaultPercent}
	previous := debug.SetGCPercent(defaultPercent)
	w.adjust()
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if !w.stopped {
			w.stopped = true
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
	sample := []metrics.Sample{
		{Name: "/gc/heap/live:bytes"},
		{Name: "/gc/scan/stack:bytes"},
		{Name: "/gc/scan/globals:bytes"},
	}
	metrics.Read(sample)
	live := int64(sample[0].Value.Uint64())
	roots := int64(sample[1].Value.Uint64() + sample[2].Value.Uint64())
	if p := Percent(w.floor(), live, roots); p != w.percent {
		w.percent = p
		debug.SetGCPercent(p)
	}
	runtime.AddCleanup(new(sentinel), (*watcher).adjust, w)
}
