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
// leaves out (Go's object and map overhead), the smaller when both are known.
// GOMEMLIMIT in the environment is left to the runtime. Physical RAM alone
// sets no limit, as other processes share the machine.
//
// A limit at or below the live heap would make the collector run nearly all
// the time (the runtime caps it at about half the CPU). After every
// collection the watcher therefore raises the limit it applies above a live
// heap that comes near it, and returns to the target as the heap shrinks.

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
	// MinLimitOverhead is the least room Auto leaves above maxmemory for the
	// memory used_memory does not count. A limit at maxmemory itself would
	// keep the collector running once the data fills maxmemory.
	MinLimitOverhead = 64 << 20
	// lowerDriftShare: a raised limit is lowered only by more than
	// 1/lowerDriftShare of it at a time (or straight to the target), so the
	// limit does not follow every small change of the live heap.
	lowerDriftShare = 20
	// warnInterval is the least time between two warnings about a raise.
	warnInterval = time.Minute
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
// unset), the cgroup memory limit (0 when none) and the limit GOMEMLIMIT set
// (0 when the variable is unset, see EnvLimit). A result of 0 means the
// watcher sets no limit of its own.
func ResolveLimit(setting, maxmemory, cgroup, env int64) (int64, LimitSource) {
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
	fromMaxMemory := maxMemoryLimit(maxmemory)
	switch {
	case fromCgroup > 0 && (fromMaxMemory == 0 || fromCgroup <= fromMaxMemory):
		return fromCgroup, LimitCgroup
	case fromMaxMemory > 0:
		return fromMaxMemory, LimitMaxMemory
	}
	return 0, LimitNone
}

// maxMemoryLimit returns the limit Auto derives from maxmemory: maxmemory
// plus the larger of half of it and MinLimitOverhead, or 0 when maxmemory is
// unset or so large that the sum overflows.
func maxMemoryLimit(maxmemory int64) int64 {
	if maxmemory <= 0 {
		return 0
	}
	overhead := max(maxmemory/2, MinLimitOverhead)
	if maxmemory > math.MaxInt64-overhead {
		return 0
	}
	return maxmemory + overhead
}

// nearLimit returns live plus 10%: a limit below it is too close to the live
// heap.
func nearLimit(live int64) int64 { return live + live/10 }

// raisedLimit returns live plus 25%, the limit applied when the target is too
// close to the live heap.
func raisedLimit(live int64) int64 { return live + live/4 }

// guard returns the limit to apply for a target (0: none), given the limit
// applied now (0: none) and the live heap. Near the live heap the limit is
// raised to raisedLimit(live); once the heap shrinks it goes back toward the
// target, in steps of more than 1/lowerDriftShare.
func guard(target, current, live int64) int64 {
	if target <= 0 {
		return 0
	}
	current = max(current, target)
	if nearLimit(live) > current {
		return raisedLimit(live)
	}
	if current == target {
		return target
	}
	lower := max(target, raisedLimit(live))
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
// collection: the one the watcher applied (raised above the live heap when
// needed), else GOMEMLIMIT's; 0 when there is none or no watcher runs (the
// process is not the server).
func EffectiveLimit() int64 { return appliedLimit.Load() }

// running is the watcher StartPolicy started last; nil when none runs.
var running atomic.Pointer[watcher]

// Reapply runs the running watcher's pass now rather than after the next
// collection, so a CONFIG SET of gc-memory-limit takes effect at once. It
// does nothing when no watcher runs.
func Reapply() {
	w := running.Load()
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.stopped {
		w.apply()
	}
}

// applyLimit sets the runtime's memory limit for the setting, maxmemory and
// the live heap; the caller holds w.mu. It does nothing when the policy has
// no MemoryLimit, and calls the setter only when the limit changes.
func (w *watcher) applyLimit(live, maxmemory int64) {
	if w.policy.MemoryLimit == nil {
		return
	}
	target, _ := ResolveLimit(w.policy.MemoryLimit(), maxmemory, w.policy.Cgroup, w.policy.EnvLimit)
	next := guard(target, w.limit, live)
	if next > target && next > w.limit {
		w.warnRaised(next, target, live)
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
}

// warnRaised logs that the limit was raised above the target, at most once
// per warnInterval; the caller holds w.mu.
func (w *watcher) warnRaised(limit, target, live int64) {
	if w.policy.Warn == nil {
		return
	}
	now := w.now()
	if !w.warned.IsZero() && now.Sub(w.warned) < warnInterval {
		return
	}
	w.warned = now
	w.policy.Warn(fmt.Sprintf("gc-memory-limit raised to %d MB above its target of %d MB: the live heap is %d MB, "+
		"so the target would keep the garbage collector running; lower maxmemory, give the server more memory "+
		"or raise gc-memory-limit", limit>>20, target>>20, live>>20))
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
// GOMEMLIMIT's (see ResolveLimit).
func DescribeLimit(setting, maxmemory, cgroup, env int64) string {
	limit, source := ResolveLimit(setting, maxmemory, cgroup, env)
	switch source {
	case LimitOff:
		if env != 0 && env < math.MaxInt64 {
			return fmt.Sprintf("gc-memory-limit off (GOMEMLIMIT %d MB applies)", env>>20)
		}
		return "gc-memory-limit off (no memory limit)"
	case LimitSetting:
		return fmt.Sprintf("gc-memory-limit %d MB (set; raised above the live heap when needed)", limit>>20)
	case LimitGOMEMLIMIT:
		if env == math.MaxInt64 {
			return "gc-memory-limit auto: GOMEMLIMIT=off in the environment, no memory limit"
		}
		return fmt.Sprintf("gc-memory-limit auto: GOMEMLIMIT from the environment applies (%d MB)", env>>20)
	case LimitCgroup:
		return fmt.Sprintf("gc-memory-limit auto: %d MB, %d%% of the cgroup memory limit (%d MB)",
			limit>>20, cgroupLimitPercent, cgroup>>20)
	case LimitMaxMemory:
		return fmt.Sprintf("gc-memory-limit auto: %d MB, maxmemory (%d MB) plus %d MB for Go's own overhead",
			limit>>20, maxmemory>>20, (limit-maxmemory)>>20)
	}
	return "gc-memory-limit auto: no limit (no cgroup memory limit and no maxmemory)"
}
