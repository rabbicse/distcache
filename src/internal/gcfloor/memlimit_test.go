// Tests for gc-memory-limit: how auto picks the limit, the guard that keeps
// the limit above what the runtime uses, the cap below a container's limit,
// and the watcher applying all three. The tests inject the limit setter and
// the heap readings, so the test process's own memory limit is never
// changed, and they reset the package's applied limit when they end.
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
// GOMEMLIMIT in the environment, the cgroup and maxmemory ceilings with the
// room per connection, the smaller of the two, and no ceiling at all.
func TestResolveLimit(t *testing.T) {
	const perConn = headroomPerGoroutine
	cases := []struct {
		name                                        string
		setting, maxmemory, cgroup, env, goroutines int64
		want                                        int64
		source                                      LimitSource
	}{
		{"off", 0, 1 * gib, 1000 * mib, 0, 0, 0, LimitOff},
		{"off with GOMEMLIMIT", 0, 0, 0, 512 * mib, 0, 0, LimitOff},
		{"explicit size", 2 * gib, 1 * gib, 1000 * mib, 0, 0, 2 * gib, LimitSetting},
		{"explicit size wins over GOMEMLIMIT", 2 * gib, 0, 0, 512 * mib, 0, 2 * gib, LimitSetting},
		{"GOMEMLIMIT is left to the runtime", Auto, 1 * gib, 1000 * mib, 512 * mib, 0, 0, LimitGOMEMLIMIT},
		{"GOMEMLIMIT=off is left to the runtime", Auto, 1 * gib, 0, math.MaxInt64, 0, 0, LimitGOMEMLIMIT},
		{"90% of the cgroup limit", Auto, 0, 1000 * mib, 0, 0, 900 * mib, LimitCgroup},
		{"the cgroup share has no room per connection", Auto, 0, 1000 * mib, 0, 5000, 900 * mib, LimitCgroup},
		{"maxmemory plus half", Auto, 1 * gib, 0, 0, 0, 1536 * mib, LimitMaxMemory},
		{"maxmemory plus room per connection", Auto, 1 * gib, 0, 0, 1000, 1536*mib + 1000*perConn, LimitMaxMemory},
		{"maxmemory plus at least 64 MB", Auto, 100 * mib, 0, 0, 0, 164 * mib, LimitMaxMemory},
		{"maxmemory 128 MB plus exactly 64 MB", Auto, 128 * mib, 0, 0, 0, 192 * mib, LimitMaxMemory},
		{"cgroup smaller than maxmemory's", Auto, 1500 * mib, 1000 * mib, 0, 0, 900 * mib, LimitCgroup},
		{"connections make maxmemory's the larger", Auto, 500 * mib, 1000 * mib, 0, 10000, 900 * mib, LimitCgroup},
		{"maxmemory's smaller than the cgroup", Auto, 1 * gib, 8000 * mib, 0, 0, 1536 * mib, LimitMaxMemory},
		{"no ceiling known", Auto, 0, 0, 0, 100, 0, LimitNone},
		{"maxmemory too large to add to", Auto, math.MaxInt64 - 1, 0, 0, 0, 0, LimitNone},
		{"maxmemory too large falls back to the cgroup", Auto, math.MaxInt64 - 1, 1000 * mib, 0, 0, 900 * mib, LimitCgroup},
	}
	for _, tc := range cases {
		got, source := ResolveLimit(tc.setting, tc.maxmemory, tc.cgroup, tc.env, tc.goroutines)
		if got != tc.want || source != tc.source {
			t.Errorf("%s: ResolveLimit(%d, %d, %d, %d, %d) = %d (%s), want %d (%s)",
				tc.name, tc.setting, tc.maxmemory, tc.cgroup, tc.env, tc.goroutines, got, source, tc.want, tc.source)
		}
	}
}

// TestGuard checks that the limit is raised above memory in use that nears
// it, kept while that stays near it or the CPU limiter was on, and returned
// toward the target as it shrinks.
func TestGuard(t *testing.T) {
	const target = 1000 * mib
	cases := []struct {
		name                   string
		target, current, inUse int64
		limiter                bool
		want                   int64
	}{
		{"no limit", 0, 0, 900 * mib, false, 0},
		{"no limit after a raise", 0, 2 * gib, 900 * mib, true, 0},
		{"far below the target", target, 0, 100 * mib, false, target},
		{"just below the near mark", target, target, 900 * mib, false, target},
		{"near the target raises", target, target, 920 * mib, false, 1150 * mib},
		{"first pass already near", target, 0, 920 * mib, false, 1150 * mib},
		{"in use above the target", target, target, 2000 * mib, false, 2500 * mib},
		{"raised, still fits", target, 1150 * mib, 1000 * mib, false, 1150 * mib},
		{"raised, grows near again", target, 1150 * mib, 1100 * mib, false, 1375 * mib},
		{"raised, shrinks a little", target, 1250 * mib, 900 * mib, false, 1125 * mib},
		{"raised, shrinks less than 5%", target, 1250 * mib, 980 * mib, false, 1250 * mib},
		{"raised, small again", target, 2500 * mib, 100 * mib, false, target},
		{"raised, small again but the limiter was on", target, 2500 * mib, 100 * mib, true, 2500 * mib},
		{"the limiter alone does not raise", target, target, 100 * mib, true, target},
		{"raised, the target moved above it", 3 * gib, 2500 * mib, 100 * mib, false, 3 * gib},
		{"raised, the target moved up near it", 1200 * mib, 1250 * mib, 900 * mib, false, 1200 * mib},
	}
	for _, tc := range cases {
		if got := guard(tc.target, tc.current, tc.inUse, tc.limiter); got != tc.want {
			t.Errorf("%s: guard(%d MB, %d MB, %d MB, %v) = %d MB, want %d MB",
				tc.name, tc.target>>20, tc.current>>20, tc.inUse>>20, tc.limiter, got>>20, tc.want>>20)
		}
	}
}

// TestInUseFrom checks the memory the guard compares with the limit: the live
// heap plus what the runtime counts besides heap objects and free pages.
func TestInUseFrom(t *testing.T) {
	cases := []struct {
		name                                 string
		live, total, released, objects, free int64
		want                                 int64
	}{
		{"overhead added", 100, 300, 50, 150, 20, 180},
		{"nothing besides the heap", 100, 150, 0, 150, 0, 100},
		{"inconsistent readings never go below live", 100, 100, 50, 150, 20, 100},
	}
	for _, tc := range cases {
		if got := inUseFrom(tc.live, tc.total, tc.released, tc.objects, tc.free); got != tc.want {
			t.Errorf("%s: inUseFrom = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestLimiterOn checks the reading of the GC CPU limiter metrics.
func TestLimiterOn(t *testing.T) {
	cases := []struct {
		lastEnabled, cycles uint64
		want                bool
	}{
		{0, 0, false},
		{0, 7, false},
		{6, 7, false},
		{7, 7, true},
		{8, 7, true},
	}
	for _, tc := range cases {
		if got := limiterOn(tc.lastEnabled, tc.cycles); got != tc.want {
			t.Errorf("limiterOn(%d, %d) = %v, want %v", tc.lastEnabled, tc.cycles, got, tc.want)
		}
	}
}

// limitRecorder stands in for debug.SetMemoryLimit, the log and the clock.
type limitRecorder struct {
	// limit is the runtime's limit as the fake holds it.
	limit int64
	// sets lists every limit set, in order.
	sets []int64
	// infos and warnings list the lines logged at each level.
	infos, warnings []string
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

// info records an info line.
func (r *limitRecorder) info(msg string) { r.infos = append(r.infos, msg) }

// warn records a warning.
func (r *limitRecorder) warn(msg string) { r.warnings = append(r.warnings, msg) }

// now returns the fake clock.
func (r *limitRecorder) now() time.Time { return r.clock }

// advance moves the fake clock on by d.
func (r *limitRecorder) advance(d time.Duration) { r.clock = r.clock.Add(d) }

// newLimitWatcher returns a watcher that manages only the memory limit, with
// the setter, the log and the clock replaced by r, and the runtime's limit at
// start being start. The package's applied limit is reset when t ends.
func newLimitWatcher(t *testing.T, r *limitRecorder, start int64, p Policy) *watcher {
	t.Cleanup(func() { appliedLimit.Store(0) })
	r.limit = start
	r.clock = time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	p.Info, p.Warn = r.info, r.warn
	return &watcher{policy: p, percent: defaultPercent, setLimit: r.setLimit, now: r.now, startLimit: start}
}

// inUse returns a heap reading with n bytes in use, all of it live heap.
func inUse(n int64) heapState { return heapState{live: n, inUse: n} }

// step applies one pass of w for h and maxmemory and logs what it noted, as
// pass does after unlocking.
func step(w *watcher, h heapState, maxmemory int64) {
	w.emit(w.applyLimit(h, maxmemory))
}

// TestApplyLimitAuto follows auto with maxmemory 1 GB through growing and
// shrinking memory: the target is set once; a first raise is logged at info
// level, a repeated one within ten minutes as a warning, at most one line a
// minute; and the target is returned to once memory is small again.
func TestApplyLimitAuto(t *testing.T) {
	var r limitRecorder
	setting := int64(Auto)
	w := newLimitWatcher(t, &r, math.MaxInt64, Policy{MemoryLimit: func() int64 { return setting }})
	maxmemory := 1 * gib
	target := 1536 * mib

	step(w, inUse(100*mib), maxmemory)
	if r.limit != target || len(r.sets) != 1 || EffectiveLimit() != target {
		t.Fatalf("first pass: limit %d MB after %d sets, effective %d MB, want %d MB once",
			r.limit>>20, len(r.sets), EffectiveLimit()>>20, target>>20)
	}
	step(w, inUse(120*mib), maxmemory)
	if len(r.sets) != 1 {
		t.Fatalf("an unchanged target was set again: %v", r.sets)
	}
	if len(r.infos)+len(r.warnings) != 0 {
		t.Fatalf("lines logged below the target: %q %q", r.infos, r.warnings)
	}

	step(w, inUse(1400*mib), maxmemory)
	if r.limit != 1750*mib || EffectiveLimit() != 1750*mib {
		t.Fatalf("near the target: limit %d MB, effective %d MB, want 1750 MB", r.limit>>20, EffectiveLimit()>>20)
	}
	if len(r.infos) != 1 || len(r.warnings) != 0 || !strings.Contains(r.infos[0], "gc-memory-limit") {
		t.Fatalf("first raise: infos %q, warnings %q, want one info line naming gc-memory-limit", r.infos, r.warnings)
	}
	r.advance(30 * time.Second)
	step(w, inUse(1600*mib), maxmemory)
	if r.limit != 2000*mib {
		t.Fatalf("second raise: limit %d MB, want 2000 MB", r.limit>>20)
	}
	if len(r.infos)+len(r.warnings) != 1 {
		t.Fatalf("a second line within a minute: %q %q", r.infos, r.warnings)
	}
	r.advance(31 * time.Second)
	step(w, inUse(1840*mib), maxmemory)
	if r.limit != 2300*mib || len(r.warnings) != 1 || len(r.infos) != 1 {
		t.Fatalf("repeated raise: limit %d MB, %d infos, %d warnings, want 2300 MB, 1 and 1",
			r.limit>>20, len(r.infos), len(r.warnings))
	}
	r.advance(11 * time.Minute)
	step(w, inUse(2100*mib), maxmemory)
	if r.limit != 2625*mib || len(r.infos) != 2 || len(r.warnings) != 1 {
		t.Fatalf("raise after a quiet ten minutes: limit %d MB, %d infos, %d warnings, want 2625 MB, 2 and 1",
			r.limit>>20, len(r.infos), len(r.warnings))
	}

	step(w, inUse(100*mib), maxmemory)
	if r.limit != target || EffectiveLimit() != target {
		t.Fatalf("small again: limit %d MB, want the target %d MB", r.limit>>20, target>>20)
	}

	setting = 0
	step(w, inUse(100*mib), maxmemory)
	if r.limit != math.MaxInt64 || EffectiveLimit() != 0 {
		t.Fatalf("off: limit %d, effective %d, want the start limit back and 0", r.limit, EffectiveLimit())
	}
	setting = 3 * gib
	step(w, inUse(100*mib), maxmemory)
	if r.limit != 3*gib || EffectiveLimit() != 3*gib {
		t.Fatalf("explicit 3 GB: limit %d MB, effective %d MB", r.limit>>20, EffectiveLimit()>>20)
	}
}

// TestApplyLimitCountsRuntimeMemory checks that the guard compares the limit
// with what the runtime counts, not the live heap alone.
func TestApplyLimitCountsRuntimeMemory(t *testing.T) {
	var r limitRecorder
	w := newLimitWatcher(t, &r, math.MaxInt64, Policy{MemoryLimit: func() int64 { return 1000 * mib }})
	step(w, heapState{live: 850 * mib, inUse: 850 * mib}, 0)
	if r.limit != 1000*mib {
		t.Fatalf("live 850 MB alone: limit %d MB, want 1000 MB", r.limit>>20)
	}
	step(w, heapState{live: 850 * mib, inUse: 920 * mib}, 0)
	if r.limit != 1150*mib {
		t.Fatalf("live 850 MB with 70 MB of runtime overhead: limit %d MB, want 1150 MB", r.limit>>20)
	}
}

// TestApplyLimitCgroupCap checks that the limit is never raised above 98% of
// the cgroup limit, whatever the setting, and that holding it there logs its
// own warning at most once a minute instead of the raise line.
func TestApplyLimitCgroupCap(t *testing.T) {
	var r limitRecorder
	setting := int64(Auto)
	w := newLimitWatcher(t, &r, math.MaxInt64, Policy{MemoryLimit: func() int64 { return setting }, Cgroup: 1000 * mib})
	const target, ceiling = 900 * mib, 980 * mib

	step(w, inUse(100*mib), 0)
	if r.limit != target {
		t.Fatalf("first pass: limit %d MB, want 900 MB", r.limit>>20)
	}
	step(w, inUse(850*mib), 0)
	if r.limit != ceiling || EffectiveLimit() != ceiling {
		t.Fatalf("near the target: limit %d MB, effective %d MB, want the 980 MB cap", r.limit>>20, EffectiveLimit()>>20)
	}
	if len(r.warnings) != 1 || !strings.Contains(r.warnings[0], "container") || len(r.infos) != 0 {
		t.Fatalf("at the cap: warnings %q, infos %q, want one container warning and no raise line", r.warnings, r.infos)
	}
	r.advance(30 * time.Second)
	step(w, inUse(900*mib), 0)
	if r.limit != ceiling || len(r.warnings) != 1 {
		t.Fatalf("still at the cap within a minute: limit %d MB, %d warnings, want 980 MB and 1", r.limit>>20, len(r.warnings))
	}
	r.advance(31 * time.Second)
	step(w, inUse(2000*mib), 0)
	if r.limit != ceiling || len(r.warnings) != 2 {
		t.Fatalf("at the cap after a minute: limit %d MB, %d warnings, want 980 MB and 2", r.limit>>20, len(r.warnings))
	}
	step(w, inUse(100*mib), 0)
	if r.limit != target {
		t.Fatalf("small again: limit %d MB, want 900 MB", r.limit>>20)
	}

	r.advance(time.Minute)
	setting = 2 * gib
	step(w, inUse(100*mib), 0)
	if r.limit != ceiling || len(r.warnings) != 3 {
		t.Fatalf("explicit 2 GB in a 1000 MB container: limit %d MB, %d warnings, want 980 MB and 3", r.limit>>20, len(r.warnings))
	}
	setting = 950 * mib
	step(w, inUse(100*mib), 512*mib)
	if r.limit != 950*mib {
		t.Fatalf("explicit 950 MB is below the cap: limit %d MB, want 950 MB", r.limit>>20)
	}
}

// TestApplyLimitFollowsMaxMemory checks that a new maxmemory moves the target
// at the next pass.
func TestApplyLimitFollowsMaxMemory(t *testing.T) {
	var r limitRecorder
	w := newLimitWatcher(t, &r, math.MaxInt64, Policy{MemoryLimit: func() int64 { return Auto }})
	step(w, inUse(10*mib), 1*gib)
	step(w, inUse(10*mib), 2*gib)
	if r.limit != 3*gib {
		t.Fatalf("maxmemory 2 GB: limit %d MB, want 3072 MB", r.limit>>20)
	}
	step(w, heapState{live: 10 * mib, inUse: 10 * mib, goroutines: 1000}, 2*gib)
	if want := 3*gib + 1000*headroomPerGoroutine; r.limit != want {
		t.Fatalf("maxmemory 2 GB with 1000 goroutines: limit %d, want %d", r.limit, want)
	}
	step(w, inUse(10*mib), 0)
	if r.limit != math.MaxInt64 || EffectiveLimit() != 0 {
		t.Fatalf("maxmemory 0: limit %d, effective %d, want none", r.limit, EffectiveLimit())
	}
}

// TestApplyLimitLeavesGOMEMLIMIT checks that auto never sets a limit when
// GOMEMLIMIT is in the environment, and reports the runtime's.
func TestApplyLimitLeavesGOMEMLIMIT(t *testing.T) {
	var r limitRecorder
	w := newLimitWatcher(t, &r, 512*mib, Policy{
		MemoryLimit: func() int64 { return Auto }, Cgroup: 1000 * mib, EnvLimit: 512 * mib,
	})
	step(w, inUse(600*mib), 1*gib)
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
	w := newLimitWatcher(t, &r, math.MaxInt64, Policy{})
	step(w, inUse(2*gib), 1*gib)
	if len(r.sets) != 0 {
		t.Fatalf("an unmanaged limit was set: %v", r.sets)
	}
}

// TestPassLogsOutsideTheLock checks that a pass logs after releasing the
// watcher's mutex, so a slow log never holds up a collection's cleanups or
// a CONFIG SET.
func TestPassLogsOutsideTheLock(t *testing.T) {
	var r limitRecorder
	w := newLimitWatcher(t, &r, math.MaxInt64, Policy{MemoryLimit: func() int64 { return 1000 * mib }})
	logged := 0
	w.policy.Info = func(string) {
		logged++
		if !w.mu.TryLock() {
			t.Error("logged while holding the watcher's mutex")
			return
		}
		w.mu.Unlock()
	}
	if !w.pass(inUse(950 * mib)) {
		t.Fatal("pass reports a stopped watcher")
	}
	if logged != 1 || r.limit != 1187*mib+512*1024 {
		t.Fatalf("pass: %d lines, limit %d, want 1 line and 1187.5 MB", logged, r.limit)
	}
}

// TestStartLimitOnlyAndReapply starts a watcher that manages only the memory
// limit (no floor, so GOGC is never set), checks that Reapply applies a new
// setting at once, and that stopping restores the runtime's limit.
func TestStartLimitOnlyAndReapply(t *testing.T) {
	var r limitRecorder
	var setting atomic.Int64 // read by the watcher after collections too
	setting.Store(2 * gib)
	w := newLimitWatcher(t, &r, math.MaxInt64, Policy{MemoryLimit: setting.Load})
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

// TestHeapGoal checks that the runtime's heap goal is read.
func TestHeapGoal(t *testing.T) {
	if got := HeapGoal(); got <= 0 {
		t.Fatalf("HeapGoal() = %d, want above 0", got)
	}
}

// TestDescribeLimit checks that the startup line says what auto chose and
// why.
func TestDescribeLimit(t *testing.T) {
	cases := []struct {
		setting, maxmemory, cgroup, env int64
		want                            []string
	}{
		{Auto, 0, 1000 * mib, 0, []string{"auto", "900 MB", "cgroup", "1000 MB", "980 MB"}},
		{Auto, 1 * gib, 0, 0, []string{"auto", "1536 MB", "maxmemory", "1024 MB", "512 MB", "per connection"}},
		{Auto, 0, 0, 0, []string{"auto", "no limit"}},
		{Auto, 0, 0, 512 * mib, []string{"auto", "GOMEMLIMIT", "512 MB"}},
		{Auto, 0, 0, math.MaxInt64, []string{"auto", "GOMEMLIMIT", "off"}},
		{0, 0, 0, 0, []string{"off"}},
		{2 * gib, 0, 0, 0, []string{"2048 MB"}},
		{2 * gib, 0, 1000 * mib, 0, []string{"2048 MB", "980 MB"}},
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
	w := &watcher{policy: Policy{MemoryLimit: func() int64 { return Auto }, Cgroup: 8 * gib},
		setLimit: r.setLimit, now: r.now, startLimit: math.MaxInt64}
	b.Cleanup(func() { appliedLimit.Store(0) })
	h := inUse(100 * mib)
	for b.Loop() {
		w.applyLimit(h, 1*gib)
	}
}

// BenchmarkReadHeapState measures the metrics read of one watcher pass.
func BenchmarkReadHeapState(b *testing.B) {
	for b.Loop() {
		_ = readHeapState()
	}
}
