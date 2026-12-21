// Tests for gc-memory-limit: how auto picks the limit, the guard that keeps
// the limit above the live heap, and the watcher applying both. The tests
// inject the limit setter, so the test process's own memory limit is never
// changed.
package gcfloor

import (
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Sizes used by the memory limit tests.
const (
	mib = int64(1) << 20
	gib = int64(1) << 30
)

// TestResolveLimit checks every branch of the setting: off, an explicit size,
// GOMEMLIMIT in the environment, the cgroup and maxmemory ceilings, the
// smaller of the two, and no ceiling at all.
func TestResolveLimit(t *testing.T) {
	cases := []struct {
		name                            string
		setting, maxmemory, cgroup, env int64
		want                            int64
		source                          LimitSource
	}{
		{"off", 0, 1 * gib, 1000 * mib, 0, 0, LimitOff},
		{"off with GOMEMLIMIT", 0, 0, 0, 512 * mib, 0, LimitOff},
		{"explicit size", 2 * gib, 1 * gib, 1000 * mib, 0, 2 * gib, LimitSetting},
		{"explicit size wins over GOMEMLIMIT", 2 * gib, 0, 0, 512 * mib, 2 * gib, LimitSetting},
		{"GOMEMLIMIT is left to the runtime", Auto, 1 * gib, 1000 * mib, 512 * mib, 0, LimitGOMEMLIMIT},
		{"GOMEMLIMIT=off is left to the runtime", Auto, 1 * gib, 0, math.MaxInt64, 0, LimitGOMEMLIMIT},
		{"90% of the cgroup limit", Auto, 0, 1000 * mib, 0, 900 * mib, LimitCgroup},
		{"maxmemory plus half", Auto, 1 * gib, 0, 0, 1536 * mib, LimitMaxMemory},
		{"maxmemory plus at least 64 MB", Auto, 100 * mib, 0, 0, 164 * mib, LimitMaxMemory},
		{"maxmemory 128 MB plus exactly 64 MB", Auto, 128 * mib, 0, 0, 192 * mib, LimitMaxMemory},
		{"cgroup smaller than maxmemory's", Auto, 1500 * mib, 1000 * mib, 0, 900 * mib, LimitCgroup},
		{"maxmemory's smaller than the cgroup", Auto, 1 * gib, 8000 * mib, 0, 1536 * mib, LimitMaxMemory},
		{"no ceiling known", Auto, 0, 0, 0, 0, LimitNone},
		{"maxmemory too large to add to", Auto, math.MaxInt64 - 1, 0, 0, 0, LimitNone},
		{"maxmemory too large falls back to the cgroup", Auto, math.MaxInt64 - 1, 1000 * mib, 0, 900 * mib, LimitCgroup},
	}
	for _, tc := range cases {
		got, source := ResolveLimit(tc.setting, tc.maxmemory, tc.cgroup, tc.env)
		if got != tc.want || source != tc.source {
			t.Errorf("%s: ResolveLimit(%d, %d, %d, %d) = %d (%s), want %d (%s)",
				tc.name, tc.setting, tc.maxmemory, tc.cgroup, tc.env, got, source, tc.want, tc.source)
		}
	}
}

// TestGuard checks that the limit is raised above a live heap that nears it,
// kept while the heap stays near it, and returned toward the target as the
// heap shrinks.
func TestGuard(t *testing.T) {
	const target = 1000 * mib
	cases := []struct {
		name                  string
		target, current, live int64
		want                  int64
	}{
		{"no limit", 0, 0, 900 * mib, 0},
		{"no limit after a raise", 0, 2 * gib, 900 * mib, 0},
		{"far below the target", target, 0, 100 * mib, target},
		{"just below the near mark", target, target, 900 * mib, target},
		{"near the target raises", target, target, 920 * mib, 1150 * mib},
		{"first pass already near", target, 0, 920 * mib, 1150 * mib},
		{"live above the target", target, target, 2000 * mib, 2500 * mib},
		{"raised, the heap still fits", target, 1150 * mib, 1000 * mib, 1150 * mib},
		{"raised, the heap grows near again", target, 1150 * mib, 1100 * mib, 1375 * mib},
		{"raised, the heap shrinks a little", target, 1250 * mib, 900 * mib, 1125 * mib},
		{"raised, the heap shrinks less than 5%", target, 1250 * mib, 980 * mib, 1250 * mib},
		{"raised, the heap is small again", target, 2500 * mib, 100 * mib, target},
		{"raised, the target moved above it", 3 * gib, 2500 * mib, 100 * mib, 3 * gib},
		{"raised, the target moved up near it", 1200 * mib, 1250 * mib, 900 * mib, 1200 * mib},
	}
	for _, tc := range cases {
		if got := guard(tc.target, tc.current, tc.live); got != tc.want {
			t.Errorf("%s: guard(%d MB, %d MB, %d MB) = %d MB, want %d MB",
				tc.name, tc.target>>20, tc.current>>20, tc.live>>20, got>>20, tc.want>>20)
		}
	}
}

// limitRecorder stands in for debug.SetMemoryLimit and the warning log.
type limitRecorder struct {
	// limit is the runtime's limit as the fake holds it.
	limit int64
	// sets lists every limit set, in order.
	sets []int64
	// warnings lists the warnings logged.
	warnings []string
	// clock is the time the fake clock returns.
	clock time.Time
}

// setLimit records l and returns the previous limit; a negative l only reads.
func (r *limitRecorder) setLimit(l int64) int64 {
	previous := r.limit
	if l >= 0 {
		r.limit = l
		r.sets = append(r.sets, l)
	}
	return previous
}

// warn records a warning.
func (r *limitRecorder) warn(msg string) { r.warnings = append(r.warnings, msg) }

// now returns the fake clock.
func (r *limitRecorder) now() time.Time { return r.clock }

// newLimitWatcher returns a watcher that manages only the memory limit, with
// the setter, the warning log and the clock replaced by r, and the runtime's
// limit at start being start.
func newLimitWatcher(r *limitRecorder, start int64, p Policy) *watcher {
	r.limit = start
	r.clock = time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	p.Warn = r.warn
	return &watcher{policy: p, percent: defaultPercent, setLimit: r.setLimit, now: r.now, startLimit: start}
}

// TestApplyLimitAuto follows auto with maxmemory 1 GB through a growing and a
// shrinking heap: the target is set once, raised with one warning a minute
// at most, and returned to when the heap is small again.
func TestApplyLimitAuto(t *testing.T) {
	var r limitRecorder
	setting := int64(Auto)
	w := newLimitWatcher(&r, math.MaxInt64, Policy{MemoryLimit: func() int64 { return setting }})
	maxmemory := 1 * gib
	target := 1536 * mib

	w.applyLimit(100*mib, maxmemory)
	if r.limit != target || len(r.sets) != 1 || EffectiveLimit() != target {
		t.Fatalf("first pass: limit %d MB after %d sets, effective %d MB, want %d MB once",
			r.limit>>20, len(r.sets), EffectiveLimit()>>20, target>>20)
	}
	w.applyLimit(120*mib, maxmemory)
	if len(r.sets) != 1 {
		t.Fatalf("an unchanged target was set again: %v", r.sets)
	}
	if len(r.warnings) != 0 {
		t.Fatalf("warnings below the target: %v", r.warnings)
	}

	w.applyLimit(1400*mib, maxmemory)
	if r.limit != 1750*mib || EffectiveLimit() != 1750*mib {
		t.Fatalf("near the target: limit %d MB, effective %d MB, want 1750 MB", r.limit>>20, EffectiveLimit()>>20)
	}
	if len(r.warnings) != 1 || !strings.Contains(r.warnings[0], "gc-memory-limit") {
		t.Fatalf("raise warnings = %q, want one naming gc-memory-limit", r.warnings)
	}
	r.clock = r.clock.Add(30 * time.Second)
	w.applyLimit(1600*mib, maxmemory)
	if r.limit != 2000*mib {
		t.Fatalf("second raise: limit %d MB, want 2000 MB", r.limit>>20)
	}
	if len(r.warnings) != 1 {
		t.Fatalf("a second warning within a minute: %q", r.warnings)
	}
	r.clock = r.clock.Add(31 * time.Second)
	w.applyLimit(1840*mib, maxmemory)
	if r.limit != 2300*mib || len(r.warnings) != 2 {
		t.Fatalf("raise after a minute: limit %d MB with %d warnings, want 2300 MB and 2", r.limit>>20, len(r.warnings))
	}

	w.applyLimit(100*mib, maxmemory)
	if r.limit != target || EffectiveLimit() != target {
		t.Fatalf("small heap again: limit %d MB, want the target %d MB", r.limit>>20, target>>20)
	}

	setting = 0
	w.applyLimit(100*mib, maxmemory)
	if r.limit != math.MaxInt64 || EffectiveLimit() != 0 {
		t.Fatalf("off: limit %d, effective %d, want the start limit back and 0", r.limit, EffectiveLimit())
	}
	setting = 3 * gib
	w.applyLimit(100*mib, maxmemory)
	if r.limit != 3*gib || EffectiveLimit() != 3*gib {
		t.Fatalf("explicit 3 GB: limit %d MB, effective %d MB", r.limit>>20, EffectiveLimit()>>20)
	}
}

// TestApplyLimitFollowsMaxMemory checks that a new maxmemory moves the target
// at the next pass.
func TestApplyLimitFollowsMaxMemory(t *testing.T) {
	var r limitRecorder
	w := newLimitWatcher(&r, math.MaxInt64, Policy{MemoryLimit: func() int64 { return Auto }})
	w.applyLimit(10*mib, 1*gib)
	w.applyLimit(10*mib, 2*gib)
	if r.limit != 3*gib {
		t.Fatalf("maxmemory 2 GB: limit %d MB, want 3072 MB", r.limit>>20)
	}
	w.applyLimit(10*mib, 0)
	if r.limit != math.MaxInt64 || EffectiveLimit() != 0 {
		t.Fatalf("maxmemory 0: limit %d, effective %d, want none", r.limit, EffectiveLimit())
	}
}

// TestApplyLimitLeavesGOMEMLIMIT checks that auto never sets a limit when
// GOMEMLIMIT is in the environment, and reports the runtime's.
func TestApplyLimitLeavesGOMEMLIMIT(t *testing.T) {
	var r limitRecorder
	w := newLimitWatcher(&r, 512*mib, Policy{
		MemoryLimit: func() int64 { return Auto }, Cgroup: 1000 * mib, EnvLimit: 512 * mib,
	})
	w.applyLimit(600*mib, 1*gib)
	if len(r.sets) != 0 {
		t.Fatalf("auto under GOMEMLIMIT set the limit: %v", r.sets)
	}
	if EffectiveLimit() != 512*mib {
		t.Fatalf("effective = %d MB, want GOMEMLIMIT's 512 MB", EffectiveLimit()>>20)
	}
}

// TestApplyLimitUnmanaged checks that a watcher without a MemoryLimit setting
// never touches the runtime's limit.
func TestApplyLimitUnmanaged(t *testing.T) {
	var r limitRecorder
	w := newLimitWatcher(&r, math.MaxInt64, Policy{})
	w.applyLimit(2*gib, 1*gib)
	if len(r.sets) != 0 {
		t.Fatalf("an unmanaged limit was set: %v", r.sets)
	}
}

// TestStartLimitOnlyAndReapply starts a watcher that manages only the memory
// limit (no floor, so GOGC is never set), checks that Reapply applies a new
// setting at once, and that stopping restores the runtime's limit.
func TestStartLimitOnlyAndReapply(t *testing.T) {
	var r limitRecorder
	var setting atomic.Int64 // read by the watcher after collections too
	setting.Store(2 * gib)
	w := newLimitWatcher(&r, math.MaxInt64, Policy{MemoryLimit: setting.Load})
	w.setPercent = func(p int) int {
		t.Errorf("GOGC set to %d without a floor", p)
		return defaultPercent
	}
	stop := w.start()
	defer stop()
	if r.limit != 2*gib {
		t.Fatalf("after start: limit %d MB, want 2048 MB", r.limit>>20)
	}
	setting.Store(4 * gib)
	Reapply()
	if r.limit != 4*gib {
		t.Fatalf("after Reapply: limit %d MB, want 4096 MB", r.limit>>20)
	}
	stop()
	if r.limit != math.MaxInt64 || EffectiveLimit() != 0 {
		t.Fatalf("after stop: limit %d, effective %d, want the start limit back and 0", r.limit, EffectiveLimit())
	}
	setting.Store(1 * gib)
	Reapply()
	if r.limit != math.MaxInt64 {
		t.Fatalf("Reapply after stop changed the limit to %d", r.limit)
	}
}

// TestEnvLimit checks how the GOMEMLIMIT variable is read.
func TestEnvLimit(t *testing.T) {
	cases := []struct {
		value         string
		runtime, want int64
	}{
		{"", math.MaxInt64, 0},
		{"1GiB", 1 * gib, 1 * gib},
		{"off", math.MaxInt64, math.MaxInt64},
	}
	for _, tc := range cases {
		if got := envLimit(tc.value, tc.runtime); got != tc.want {
			t.Errorf("envLimit(%q, %d) = %d, want %d", tc.value, tc.runtime, got, tc.want)
		}
	}
}

// TestDescribeLimit checks that the startup line says what auto chose and
// why.
func TestDescribeLimit(t *testing.T) {
	cases := []struct {
		setting, maxmemory, cgroup, env int64
		want                            []string
	}{
		{Auto, 0, 1000 * mib, 0, []string{"auto", "900 MB", "cgroup", "1000 MB"}},
		{Auto, 1 * gib, 0, 0, []string{"auto", "1536 MB", "maxmemory", "1024 MB", "512 MB"}},
		{Auto, 0, 0, 0, []string{"auto", "no limit"}},
		{Auto, 0, 0, 512 * mib, []string{"auto", "GOMEMLIMIT", "512 MB"}},
		{Auto, 0, 0, math.MaxInt64, []string{"auto", "GOMEMLIMIT", "off"}},
		{0, 0, 0, 0, []string{"off"}},
		{2 * gib, 0, 0, 0, []string{"2048 MB"}},
	}
	for _, tc := range cases {
		got := DescribeLimit(tc.setting, tc.maxmemory, tc.cgroup, tc.env)
		if !strings.HasPrefix(got, "gc-memory-limit ") {
			t.Errorf("DescribeLimit(%d, %d, %d, %d) = %q, want it to start with the setting's name",
				tc.setting, tc.maxmemory, tc.cgroup, tc.env, got)
		}
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("DescribeLimit(%d, %d, %d, %d) = %q, want it to mention %q",
					tc.setting, tc.maxmemory, tc.cgroup, tc.env, got, w)
			}
		}
	}
}

// BenchmarkApplyLimit measures one memory limit pass with an unchanged
// target. It runs once per collection, not on the request path.
func BenchmarkApplyLimit(b *testing.B) {
	var r limitRecorder
	w := newLimitWatcher(&r, math.MaxInt64, Policy{MemoryLimit: func() int64 { return Auto }, Cgroup: 8 * gib})
	for b.Loop() {
		w.applyLimit(100*mib, 1*gib)
	}
}
