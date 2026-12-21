// The soft memory limit for the Go heap (gc-memory-limit).
//
// Under GOGC the heap goal is about twice the live heap, and the floor adds
// more while the heap is small. A memory limit (runtime/debug.SetMemoryLimit)
// makes the runtime collect sooner as the process nears it: the goal is the
// smaller of the GOGC goal and the limit's. Far below the limit the floor's
// headroom is used freely; near it, the headroom is given up instead of
// memory.
//
// With the setting at Auto the limit comes from a ceiling the server knows:
// 90% of a cgroup memory limit, or maxmemory plus room for what used_memory
// leaves out (Go's object and map overhead, per-connection state), the
// smaller when both are known. GOMEMLIMIT in the environment is left to the
// runtime. Physical RAM alone sets no limit, as other processes share the
// machine.
//
// A limit at or below what the runtime uses would make the collector run
// nearly all the time (the runtime caps it at about half the CPU). After
// every collection the watcher therefore compares the limit with the memory
// the runtime counts against it, raises the limit when that comes near it,
// and returns to the target as it shrinks. Inside a container it never
// raises the limit above 98% of the container's: there the collector working
// harder is better than the kernel killing the process.

package gcfloor

import (
	"fmt"
	"math"
	"os"
	"runtime/debug"
	"sync/atomic"
	"time"
)

const (
	// cgroupLimitPercent is the share of a cgroup memory limit Auto uses; the
	// rest is left for memory the Go runtime does not count (the binary, C
	// and signal stacks, page cache charged to the cgroup).
	cgroupLimitPercent = 90
	// cgroupCeilingPercent is the share of a cgroup memory limit the guard
	// never raises the limit above.
	cgroupCeilingPercent = 98
	// MinLimitOverhead is the least room Auto leaves above maxmemory for the
	// memory used_memory does not count. A limit at maxmemory itself would
	// keep the collector running once the data fills maxmemory.
	MinLimitOverhead = 64 << 20
	// MinMemoryLimit is the smallest explicit gc-memory-limit accepted: below
	// it the collector would run back to back from the start.
	MinMemoryLimit = 32 << 20
	// lowerDriftShare: a raised limit is lowered only by more than
	// 1/lowerDriftShare of it at a time (or straight to the target), so the
	// limit does not follow every small change of memory in use.
	lowerDriftShare = 20
	// warnInterval is the least time between two lines about the limit of
	// the same kind (raised, or held at the container's ceiling).
	warnInterval = time.Minute
	// repeatWindow: a raise within this time of the previous one is logged
	// as a warning, a first one at info level.
	repeatWindow = 10 * time.Minute
)

// LimitSource says where a resolved memory limit came from.
type LimitSource string

// The sources ResolveLimit reports.
const (
	// LimitOff: the setting is off; the runtime's limit is left as it was.
	LimitOff LimitSource = "off"
	// LimitSetting: the setting is an explicit size.
	LimitSetting LimitSource = "setting"
	// LimitGOMEMLIMIT: auto defers to GOMEMLIMIT in the environment.
	LimitGOMEMLIMIT LimitSource = "GOMEMLIMIT"
	// LimitCgroup: auto took 90% of the cgroup memory limit.
	LimitCgroup LimitSource = "cgroup"
	// LimitMaxMemory: auto took maxmemory plus room for Go's overhead.
	LimitMaxMemory LimitSource = "maxmemory"
	// LimitNone: auto knows no ceiling and sets no limit.
	LimitNone LimitSource = "none"
)

// ResolveLimit returns the memory limit for a gc-memory-limit setting (a
// size, 0 for off, or Auto) and where it came from, given maxmemory (0 when
// unset), the cgroup memory limit (0 when none), the limit GOMEMLIMIT set (0
// when the variable is unset, see EnvLimit) and the number of goroutines,
// about one per connection. A result of 0 means the watcher sets no limit of
// its own.
func ResolveLimit(setting, maxmemory, cgroup, env, goroutines int64) (int64, LimitSource) {
	switch {
	case setting == 0:
		return 0, LimitOff
	case setting != Auto:
		return setting, LimitSetting
	case env != 0:
		return 0, LimitGOMEMLIMIT
	}
	var fromCgroup int64
	if cgroup > 0 {
		fromCgroup = cgroup / 100 * cgroupLimitPercent
	}
	fromMaxMemory := maxMemoryLimit(maxmemory, goroutines)
	switch {
	case fromCgroup > 0 && (fromMaxMemory == 0 || fromCgroup <= fromMaxMemory):
		return fromCgroup, LimitCgroup
	case fromMaxMemory > 0:
		return fromMaxMemory, LimitMaxMemory
	}
	return 0, LimitNone
}

// maxMemoryLimit returns the limit Auto derives from maxmemory: maxmemory
// plus the larger of half of it and MinLimitOverhead, plus the floor's
// headroomPerGoroutine for each goroutine (per-connection state is not in
// used_memory). It returns 0 when maxmemory is unset or so large that the
// sum overflows.
func maxMemoryLimit(maxmemory, goroutines int64) int64 {
	if maxmemory <= 0 {
		return 0
	}
	overhead := max(maxmemory/2, MinLimitOverhead) + max(goroutines, 0)*headroomPerGoroutine
	if maxmemory > math.MaxInt64-overhead {
		return 0
	}
	return maxmemory + overhead
}

// ceilingFor returns the highest limit the guard applies in a cgroup with
// the given memory limit: 98% of it, or 0 (no ceiling) when there is none.
func ceilingFor(cgroup int64) int64 {
	if cgroup <= 0 {
		return 0
	}
	return cgroup / 100 * cgroupCeilingPercent
}

// nearLimit returns n plus 10%: a limit below it is too close to n bytes in
// use.
func nearLimit(n int64) int64 { return n + n/10 }

// raisedLimit returns n plus 25%, the limit applied when the target is too
// close to n bytes in use.
func raisedLimit(n int64) int64 { return n + n/4 }

// inUseFrom returns the memory the guard compares with the limit, from the
// live heap and the runtime's memory classes: everything the runtime counts
// against the limit (total less released) except heap objects, which right
// after a collection still hold garbage not swept yet, and free heap pages,
// which the runtime returns to the system near the limit, with the live heap
// added back. That is the live heap plus fragmentation, stacks and runtime
// metadata. It is never less than live.
func inUseFrom(live, total, released, objects, free int64) int64 {
	return live + max(total-released-objects-free, 0)
}

// limiterOn reports whether the GC CPU limiter was on in the last cycle,
// given /gc/limiter/last-enabled and /gc/cycles/total.
func limiterOn(lastEnabled, cycles uint64) bool {
	return lastEnabled > 0 && lastEnabled >= cycles
}

// guard returns the limit to apply for a target (0: none), given the limit
// applied now (0: none), the memory in use (see inUseFrom) and whether the
// GC CPU limiter was on. Near the memory in use the limit is raised to
// raisedLimit of it; once that shrinks it goes back toward the target, in
// steps of more than 1/lowerDriftShare, but not while the limiter was on.
func guard(target, current, inUse int64, limiterOn bool) int64 {
	if target <= 0 {
		return 0
	}
	current = max(current, target)
	if nearLimit(inUse) > current {
		return raisedLimit(inUse)
	}
	if current == target || limiterOn {
		return current
	}
	lower := max(target, raisedLimit(inUse))
	if lower >= current {
		return current
	}
	if lower == target || current-lower > current/lowerDriftShare {
		return lower
	}
	return current
}

// appliedLimit is the memory limit in effect as the running watcher left it:
// its own, or GOMEMLIMIT's when it sets none; 0 when there is no limit or no
// watcher runs.
var appliedLimit atomic.Int64

// EffectiveLimit returns the memory limit in effect after the last
// collection: the one the watcher applied (raised above the memory in use
// when needed, capped below a container's limit), else GOMEMLIMIT's; 0 when
// there is none or no watcher runs (the process is not the server).
func EffectiveLimit() int64 { return appliedLimit.Load() }

// running is the watcher StartPolicy started last; nil when none runs.
var running atomic.Pointer[watcher]

// Reapply runs the running watcher's pass now rather than after the next
// collection, so a CONFIG SET of gc-memory-limit takes effect at once. It
// does nothing when no watcher runs.
func Reapply() {
	if w := running.Load(); w != nil {
		w.pass(readHeapState())
	}
}

// note is a line a pass logs once it has released the watcher's mutex; an
// empty msg logs nothing.
type note struct {
	// warn logs at warning level instead of info.
	warn bool
	// msg is the line.
	msg string
}

// emit logs n through the policy's Info or Warn; the caller does not hold
// w.mu.
func (w *watcher) emit(n note) {
	switch {
	case n.msg == "":
	case n.warn:
		if w.policy.Warn != nil {
			w.policy.Warn(n.msg)
		}
	default:
		if w.policy.Info != nil {
			w.policy.Info(n.msg)
		}
	}
}

// applyLimit sets the runtime's memory limit for the setting, maxmemory and
// h, and returns what to log; the caller holds w.mu. It does nothing when
// the policy has no MemoryLimit, and calls the setter only when the limit
// changes.
func (w *watcher) applyLimit(h heapState, maxmemory int64) note {
	if w.policy.MemoryLimit == nil {
		return note{}
	}
	target, _ := ResolveLimit(w.policy.MemoryLimit(), maxmemory, w.policy.Cgroup, w.policy.EnvLimit, h.goroutines)
	next := guard(target, w.limit, h.inUse, h.limiterOn)
	var n note
	if ceiling := ceilingFor(w.policy.Cgroup); ceiling > 0 && next > ceiling {
		next = ceiling
		n = w.capNote(ceiling, h.inUse)
	} else if next > target && next > w.limit {
		n = w.raiseNote(next, target, h.inUse)
	}
	if next != w.limit {
		if next > 0 {
			w.setLimit(next)
		} else {
			w.setLimit(w.startLimit)
		}
		w.limit = next
	}
	switch {
	case next > 0:
		appliedLimit.Store(next)
	case w.startLimit > 0 && w.startLimit < math.MaxInt64:
		appliedLimit.Store(w.startLimit)
	default:
		appliedLimit.Store(0)
	}
	return n
}

// raiseNote returns the line for a limit raised above its target: info level
// for a first raise, a warning when the previous raise was within
// repeatWindow, and nothing within warnInterval of the last such line. The
// caller holds w.mu.
func (w *watcher) raiseNote(limit, target, inUse int64) note {
	now := w.now()
	repeated := !w.raised.IsZero() && now.Sub(w.raised) < repeatWindow
	w.raised = now
	if !w.raiseLogged.IsZero() && now.Sub(w.raiseLogged) < warnInterval {
		return note{}
	}
	w.raiseLogged = now
	if repeated {
		return note{warn: true, msg: fmt.Sprintf("gc-memory-limit raised again, to %d MB above its target of %d MB: "+
			"the Go heap and runtime use %d MB and keep outgrowing the target, which would keep the garbage "+
			"collector running; lower maxmemory or raise gc-memory-limit if this persists",
			limit>>20, target>>20, inUse>>20)}
	}
	return note{msg: fmt.Sprintf("gc-memory-limit raised to %d MB above its target of %d MB: the Go heap and "+
		"runtime use %d MB after collection (Go's per-key overhead can exceed the room left above maxmemory); "+
		"the limit returns to the target as memory shrinks", limit>>20, target>>20, inUse>>20)}
}

// capNote returns the warning for a limit held at the container's ceiling,
// or nothing within warnInterval of the last one. The caller holds w.mu.
func (w *watcher) capNote(ceiling, inUse int64) note {
	now := w.now()
	if !w.capLogged.IsZero() && now.Sub(w.capLogged) < warnInterval {
		return note{}
	}
	w.capLogged = now
	return note{warn: true, msg: fmt.Sprintf("gc-memory-limit held at %d MB, %d%% of the container memory limit "+
		"(%d MB): the Go heap and runtime use %d MB, so the server is near its container limit and the garbage "+
		"collector will work harder; set maxmemory or raise the container limit",
		ceiling>>20, cgroupCeilingPercent, w.policy.Cgroup>>20, inUse>>20)}
}

// CgroupLimit returns the smallest cgroup memory limit on the path of the
// process's cgroup, or 0 when there is none (or the system has no cgroups).
func CgroupLimit() int64 { return cgroupLimit(os.DirFS("/")) }

// EnvLimit returns the memory limit the GOMEMLIMIT environment variable set:
// 0 when the variable is unset, math.MaxInt64 when it is off. Call it before
// a watcher applies a limit of its own.
func EnvLimit() int64 { return envLimit(os.Getenv("GOMEMLIMIT"), debug.SetMemoryLimit(-1)) }

// envLimit returns runtimeLimit, the limit the runtime parsed from
// GOMEMLIMIT, when value (the variable) is set, else 0.
func envLimit(value string, runtimeLimit int64) int64 {
	if value == "" {
		return 0
	}
	return runtimeLimit
}

// DescribeLimit returns the startup log line for a gc-memory-limit setting:
// the limit chosen and why, given maxmemory, the cgroup limit and
// GOMEMLIMIT's (see ResolveLimit), before any client connects.
func DescribeLimit(setting, maxmemory, cgroup, env int64) string {
	limit, source := ResolveLimit(setting, maxmemory, cgroup, env, 0)
	var capped string
	if ceiling := ceilingFor(cgroup); ceiling > 0 && limit > 0 {
		capped = fmt.Sprintf("; never above %d MB, %d%% of the cgroup memory limit", ceiling>>20, cgroupCeilingPercent)
	}
	switch source {
	case LimitOff:
		if env != 0 && env < math.MaxInt64 {
			return fmt.Sprintf("gc-memory-limit off (GOMEMLIMIT %d MB applies)", env>>20)
		}
		return "gc-memory-limit off (no memory limit)"
	case LimitSetting:
		return fmt.Sprintf("gc-memory-limit %d MB (set; raised above the heap when needed%s)", limit>>20, capped)
	case LimitGOMEMLIMIT:
		if env == math.MaxInt64 {
			return "gc-memory-limit auto: GOMEMLIMIT=off in the environment, no memory limit"
		}
		return fmt.Sprintf("gc-memory-limit auto: GOMEMLIMIT from the environment applies (%d MB)", env>>20)
	case LimitCgroup:
		return fmt.Sprintf("gc-memory-limit auto: %d MB, %d%% of the cgroup memory limit (%d MB)%s",
			limit>>20, cgroupLimitPercent, cgroup>>20, capped)
	case LimitMaxMemory:
		return fmt.Sprintf("gc-memory-limit auto: %d MB, maxmemory (%d MB) plus %d MB and %d KB per connection "+
			"for Go's own overhead%s", limit>>20, maxmemory>>20, (limit-maxmemory)>>20, headroomPerGoroutine>>10, capped)
	}
	return "gc-memory-limit auto: no limit (no cgroup memory limit and no maxmemory)"
}
