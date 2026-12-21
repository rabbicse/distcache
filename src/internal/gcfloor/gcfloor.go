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
//
// The same watcher also applies the soft memory limit (gc-memory-limit, see
// memlimit.go), which takes that headroom back as the process nears a known
// memory ceiling.
package gcfloor

import (
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"sync/atomic"
	"time"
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

// Policy says where the watcher reads the floor and the memory limit from.
type Policy struct {
	// Floor returns the setting: a heap size in bytes, 0 for off, or Auto.
	// When nil the watcher leaves GOGC alone (it is set in the environment).
	Floor func() int64
	// MaxMemory returns maxmemory for Auto (nil or 0: not set). It is read
	// on every pass, so a CONFIG SET takes effect at the next collection.
	MaxMemory func() int64
	// Limit is the memory limit the floor's Auto sizes from (see
	// MemoryLimit); 0 when unknown.
	Limit int64
	// MemoryLimit returns the gc-memory-limit setting: a size in bytes, 0
	// for off, or Auto (see ResolveLimit). When nil the watcher leaves the
	// runtime's memory limit alone.
	MemoryLimit func() int64
	// Cgroup is the cgroup memory limit (see CgroupLimit); 0 when none.
	Cgroup int64
	// EnvLimit is the limit GOMEMLIMIT set (see EnvLimit): 0 when the
	// variable is unset.
	EnvLimit int64
	// Info logs a line at info level, such as a first raise of the memory
	// limit; nil drops them.
	Info func(string)
	// Warn logs a warning, such as a memory limit raised repeatedly or held
	// below a container's limit; nil drops them.
	Warn func(string)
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

// HeapGoal returns the runtime's heap goal now: the heap size at which the
// next collection is due, the smaller of the GOGC goal and the memory
// limit's.
func HeapGoal() int64 {
	s := []metrics.Sample{{Name: "/gc/heap/goal:bytes"}}
	metrics.Read(s)
	return int64(s[0].Value.Uint64())
}

// watcher re-applies the floor and the memory limit after every collection.
type watcher struct {
	// mu serialises passes, Reapply and stop.
	mu sync.Mutex
	// policy is where the settings are read from.
	policy Policy
	// percent is the GOGC the watcher set last.
	percent int
	// stopped is set once stop has run.
	stopped bool
	// setPercent sets GOGC; debug.SetGCPercent unless a test replaces it.
	setPercent func(int) int
	// limit is the memory limit the watcher applied last; 0 when it applies
	// none and the runtime has startLimit.
	limit int64
	// startLimit is the runtime's memory limit when the watcher started
	// (GOMEMLIMIT's, or math.MaxInt64 for none); it is put back when the
	// watcher applies no limit or stops.
	startLimit int64
	// setLimit sets the memory limit; debug.SetMemoryLimit unless a test
	// replaces it. A negative argument only reads it.
	setLimit func(int64) int64
	// now returns the time for rate-limiting log lines; time.Now unless a
	// test replaces it.
	now func() time.Time
	// raised is when the limit was last raised above its target.
	raised time.Time
	// raiseLogged is when a raise was last logged.
	raiseLogged time.Time
	// capLogged is when the limit held at a container's ceiling was last
	// logged.
	capLogged time.Time
}

// Start applies the floor now and again after every collection, reading it
// from floor each time, until the returned function is called, which restores
// the previous GOGC. It owns the process-wide GOGC setting meanwhile.
func Start(floor func() int64) (stop func()) {
	return StartPolicy(Policy{Floor: floor})
}

// StartPolicy is Start with the floor read from p, which may ask for Auto,
// and the memory limit managed as p says. The returned function also restores
// the memory limit the runtime had.
func StartPolicy(p Policy) (stop func()) {
	w := &watcher{policy: p, percent: defaultPercent, setPercent: debug.SetGCPercent,
		setLimit: debug.SetMemoryLimit, now: time.Now}
	return w.start()
}

// start applies w now and after every collection, making it the watcher
// Reapply runs, and returns the function that stops it.
func (w *watcher) start() (stop func()) {
	previous := 0
	if w.policy.Floor != nil {
		previous = w.setPercent(defaultPercent)
	}
	w.startLimit = w.setLimit(-1)
	running.Store(w)
	w.adjust()
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.stopped {
			return
		}
		w.stopped = true
		running.CompareAndSwap(w, nil)
		applied.Store(0)
		appliedLimit.Store(0)
		if w.policy.Floor != nil {
			w.setPercent(previous)
		}
		if w.limit != 0 {
			w.setLimit(w.startLimit)
			w.limit = 0
		}
	}
}

// adjust runs a pass for the heap as it is now and arranges to run again
// after the next collection.
func (w *watcher) adjust() {
	if w.pass(readHeapState()) {
		runtime.AddCleanup(new(sentinel), (*watcher).adjust, w)
	}
}

// pass applies the settings for h under w.mu and logs what it noted after
// releasing it, so a slow log never holds up a collection's cleanups or a
// CONFIG SET. It reports false, doing nothing, once the watcher is stopped.
func (w *watcher) pass(h heapState) bool {
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return false
	}
	n := w.apply(h)
	w.mu.Unlock()
	w.emit(n)
	return true
}

// heapState is what one pass reads from runtime/metrics.
type heapState struct {
	// live is the heap that survived the last collection.
	live int64
	// roots is the goroutine stacks and globals the collector scans.
	roots int64
	// goroutines is the number of goroutines.
	goroutines int64
	// inUse is the memory the runtime counts against its limit, less the
	// garbage not swept yet and free pages it can return (see inUseFrom).
	inUse int64
	// limiterOn reports that the GC CPU limiter was on in the last cycle.
	limiterOn bool
}

// readHeapState reads the heap's state from runtime/metrics.
func readHeapState() heapState {
	sample := []metrics.Sample{
		{Name: "/gc/heap/live:bytes"},
		{Name: "/gc/scan/stack:bytes"},
		{Name: "/gc/scan/globals:bytes"},
		{Name: "/sched/goroutines:goroutines"},
		{Name: "/memory/classes/total:bytes"},
		{Name: "/memory/classes/heap/released:bytes"},
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/memory/classes/heap/free:bytes"},
		{Name: "/gc/limiter/last-enabled:gc-cycle"},
		{Name: "/gc/cycles/total:gc-cycles"},
	}
	metrics.Read(sample)
	u := func(i int) int64 { return int64(sample[i].Value.Uint64()) }
	live := u(0)
	return heapState{
		live:       live,
		roots:      u(1) + u(2),
		goroutines: u(3),
		inUse:      inUseFrom(live, u(4), u(5), u(6), u(7)),
		limiterOn:  limiterOn(sample[8].Value.Uint64(), sample[9].Value.Uint64()),
	}
}

// apply sets GOGC for the floor and the memory limit for h, and returns what
// to log; the caller holds w.mu.
func (w *watcher) apply(h heapState) note {
	var maxmemory int64
	if w.policy.MaxMemory != nil {
		maxmemory = w.policy.MaxMemory()
	}
	if w.policy.Floor != nil {
		setting := resolve(w.policy.Floor(), h.live, maxmemory, w.policy.Limit)
		floor := raisedFor(setting, h.live, h.goroutines)
		applied.Store(max(floor, 0))
		w.update(Percent(floor, h.live, h.roots))
	}
	return w.applyLimit(h, maxmemory)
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
