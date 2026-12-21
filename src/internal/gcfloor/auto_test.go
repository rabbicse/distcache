// Tests for the automatic heap floor: its size from maxmemory and the
// machine's memory, the memory limit read from cgroups, and the watcher
// applying it.
package gcfloor

import (
	"math"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"testing"
	"testing/fstest"
)

// TestAutoBase checks the headroom auto leaves for each source of size and
// the bounds that keep a small machine safe.
func TestAutoBase(t *testing.T) {
	const (
		mb = int64(1) << 20
		gb = int64(1) << 30
	)
	cases := []struct {
		name             string
		maxmemory, limit int64
		want             int64
	}{
		{"nothing known keeps the old default", 0, 0, AutoMinBase},
		{"a share of the machine", 0, 16 * gb, 1 * gb},
		{"a large machine is capped", 0, 256 * gb, AutoMaxBase},
		{"half of maxmemory", 1 * gb, 64 * gb, 512 * mb},
		{"maxmemory without a known limit", 1 * gb, 0, 512 * mb},
		{"huge maxmemory is capped", 64 * gb, 0, AutoMaxBase},
		{"maxmemory above the machine's share", 8 * gb, 4 * gb, 512 * mb},
		{"small maxmemory keeps the old default", 16 * mb, 64 * gb, AutoMinBase},
		{"1 GB container keeps the old default", 0, 1 * gb, AutoMinBase},
		{"tiny container gets less than the old default", 0, 256 * mb, 32 * mb},
		{"tiny container with maxmemory", 64 * mb, 256 * mb, 32 * mb},
	}
	for _, tc := range cases {
		if got := AutoBase(tc.maxmemory, tc.limit); got != tc.want {
			t.Errorf("%s: AutoBase(%d, %d) = %d MB, want %d MB", tc.name, tc.maxmemory, tc.limit, got>>20, tc.want>>20)
		}
	}
}

// TestResolve checks that auto keeps a constant headroom above the live heap,
// so the floor rises with the keyspace, while an explicit setting is used as
// it is, 0 included.
func TestResolve(t *testing.T) {
	const (
		mb = int64(1) << 20
		gb = int64(1) << 30
	)
	cases := []struct {
		name                         string
		setting, live, maxmem, limit int64
		want                         int64
	}{
		{"explicit", 2 * gb, 100 * mb, 0, 16 * gb, 2 * gb},
		{"off", 0, 100 * mb, 0, 16 * gb, 0},
		{"auto on an empty heap", Auto, 0, 0, 16 * gb, 1 * gb},
		{"auto follows the heap", Auto, 470 * mb, 0, 16 * gb, 470*mb + 1*gb},
		{"auto with maxmemory", Auto, 100 * mb, 1 * gb, 16 * gb, 100*mb + 512*mb},
	}
	for _, tc := range cases {
		if got := resolve(tc.setting, tc.live, tc.maxmem, tc.limit); got != tc.want {
			t.Errorf("%s: resolve = %d MB, want %d MB", tc.name, got>>20, tc.want>>20)
		}
	}
	// Past the base the floor no longer raises GOGC: the default goal of
	// twice the live heap is already larger.
	if p := Percent(resolve(Auto, 2*gb, 0, 16*gb), 2*gb, 0); p != defaultPercent {
		t.Errorf("auto on a heap above its base: GOGC %d, want %d", p, defaultPercent)
	}
}

// TestCgroupLimit reads memory limits from cgroup v2 and v1 trees, taking the
// smallest along the path and treating "max" and v1's huge values as none.
func TestCgroupLimit(t *testing.T) {
	const gb = int64(1) << 30
	cases := []struct {
		name string
		fsys fstest.MapFS
		want int64
	}{
		{"no cgroup files", fstest.MapFS{}, 0},
		{"v2 container root", fstest.MapFS{
			"proc/self/cgroup":         {Data: []byte("0::/\n")},
			"sys/fs/cgroup/memory.max": {Data: []byte("2147483648\n")},
		}, 2 * gb},
		{"v2 unlimited", fstest.MapFS{
			"proc/self/cgroup":         {Data: []byte("0::/\n")},
			"sys/fs/cgroup/memory.max": {Data: []byte("max\n")},
		}, 0},
		{"v2 nested takes the smallest", fstest.MapFS{
			"proc/self/cgroup": {Data: []byte("0::/system.slice/distcache.service\n")},
			"sys/fs/cgroup/system.slice/distcache.service/memory.max": {Data: []byte("max\n")},
			"sys/fs/cgroup/system.slice/memory.max":                   {Data: []byte("4294967296\n")},
		}, 4 * gb},
		{"v2 path not mounted falls back to the root", fstest.MapFS{
			"proc/self/cgroup":         {Data: []byte("0::/docker/abc\n")},
			"sys/fs/cgroup/memory.max": {Data: []byte("1073741824\n")},
		}, 1 * gb},
		{"v1 memory controller", fstest.MapFS{
			"proc/self/cgroup":                           {Data: []byte("12:cpu,cpuacct:/\n4:memory:/\n")},
			"sys/fs/cgroup/memory/memory.limit_in_bytes": {Data: []byte("3221225472\n")},
		}, 3 * gb},
		{"v1 unlimited", fstest.MapFS{
			"proc/self/cgroup":                           {Data: []byte("4:memory:/\n")},
			"sys/fs/cgroup/memory/memory.limit_in_bytes": {Data: []byte("9223372036854771712\n")},
		}, 0},
		{"overflowing number is ignored", fstest.MapFS{
			"proc/self/cgroup":         {Data: []byte("0::/\n")},
			"sys/fs/cgroup/memory.max": {Data: []byte("99999999999999999999\n")},
		}, 0},
		{"2^62 means no limit", fstest.MapFS{
			"proc/self/cgroup":                           {Data: []byte("4:memory:/\n")},
			"sys/fs/cgroup/memory/memory.limit_in_bytes": {Data: []byte("4611686018427387904\n")},
		}, 0},
		{"just under 2^62 is a limit", fstest.MapFS{
			"proc/self/cgroup":                           {Data: []byte("4:memory:/\n")},
			"sys/fs/cgroup/memory/memory.limit_in_bytes": {Data: []byte("4611686018427387903\n")},
		}, 1<<62 - 1},
		{"dot-dot path stays under the cgroup root", fstest.MapFS{
			"proc/self/cgroup":         {Data: []byte("0::/../../x\n")},
			"sys/fs/cgroup/memory.max": {Data: []byte("1073741824\n")},
		}, 1 * gb},
		{"dot-dot and trailing space are cleaned", fstest.MapFS{
			"proc/self/cgroup":           {Data: []byte("0::/a/../b \n")},
			"sys/fs/cgroup/b/memory.max": {Data: []byte("2147483648\n")},
		}, 2 * gb},
		{"garbage is ignored", fstest.MapFS{
			"proc/self/cgroup":         {Data: []byte("0::/\n")},
			"sys/fs/cgroup/memory.max": {Data: []byte("lots\n")},
		}, 0},
	}
	for _, tc := range cases {
		if got := cgroupLimit(tc.fsys); got != tc.want {
			t.Errorf("%s: cgroupLimit = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestSmallestLimit checks that unknown (0) and unset (MaxInt64) limits are
// skipped.
func TestSmallestLimit(t *testing.T) {
	if got := smallestLimit(0, 8<<30, math.MaxInt64, 2<<30); got != 2<<30 {
		t.Errorf("smallestLimit = %d, want %d", got, int64(2<<30))
	}
	if got := smallestLimit(0, math.MaxInt64); got != 0 {
		t.Errorf("smallestLimit of nothing = %d, want 0", got)
	}
}

// TestMemoryLimitRespectsGOMEMLIMIT checks that a Go memory limit lower than
// the machine's memory bounds the result.
func TestMemoryLimitRespectsGOMEMLIMIT(t *testing.T) {
	previous := debug.SetMemoryLimit(512 << 20)
	defer debug.SetMemoryLimit(previous)
	// A smaller cgroup limit or machine may bound it further.
	if got := MemoryLimit(); got <= 0 || got > 512<<20 {
		t.Errorf("MemoryLimit with GOMEMLIMIT 512 MB = %d, want above 0 and at most %d", got, 512<<20)
	}
}

// TestSystemMemory checks that the machine's memory is known on the systems
// the server ships for.
func TestSystemMemory(t *testing.T) {
	got := systemMemory()
	switch runtime.GOOS {
	case "linux", "darwin":
		if got < 64<<20 {
			t.Fatalf("systemMemory() = %d on %s, want the machine's RAM", got, runtime.GOOS)
		}
	}
}

// TestStartPolicyAuto checks that the watcher applies the automatic floor,
// reports it through Applied, and follows a change to an explicit value.
func TestStartPolicyAuto(t *testing.T) {
	var floor atomic.Int64
	floor.Store(Auto)
	stop := StartPolicy(Policy{Floor: floor.Load, Limit: 4 << 30})
	defer stop()
	if got := Applied(); got < 256<<20 {
		t.Fatalf("Applied() = %d MB with auto on 4 GB, want at least 256 MB", got>>20)
	}
	if gogc() <= 100 {
		t.Fatalf("GOGC = %d with auto on a small heap, want above 100", gogc())
	}
	floor.Store(0)
	waitFor(t, "default GOGC with the floor off", func() bool { return gogc() == 100 && Applied() == 0 })
	stop()
	if got := Applied(); got != 0 {
		t.Fatalf("Applied() = %d after stop, want 0", got)
	}
}

// TestUpdateHysteresis checks that a small drift of the target GOGC leaves
// the setting alone, while larger changes and changes to or from the default
// or the cap are applied.
func TestUpdateHysteresis(t *testing.T) {
	var calls []int
	w := &watcher{percent: 1000, setPercent: func(p int) int { calls = append(calls, p); return 0 }}
	steps := []struct {
		from, to int
		set      bool
	}{
		{1000, 1000, false},
		{1000, 1030, false}, // 3%
		{1000, 970, false},
		{1000, 1050, false}, // exactly 5%
		{1000, 1100, true},  // 10%
		{1000, 800, true},
		{104, defaultPercent, true}, // to the default: floor no longer in effect
		{defaultPercent, 104, true}, // from the default
		{99_000, maxPercent, true},  // to the cap
		{maxPercent, 99_000, true},  // from the cap
	}
	for _, s := range steps {
		w.percent, calls = s.from, nil
		w.update(s.to)
		if got := len(calls) == 1; got != s.set {
			t.Errorf("update %d -> %d: set %v, want %v", s.from, s.to, got, s.set)
		}
		want := s.from
		if s.set {
			want = s.to
		}
		if w.percent != want {
			t.Errorf("update %d -> %d: percent %d, want %d", s.from, s.to, w.percent, want)
		}
	}
}

// TestStartPolicyFollowsMaxMemory checks that under Auto the floor follows
// maxmemory when it changes between collections.
func TestStartPolicyFollowsMaxMemory(t *testing.T) {
	const (
		mb = int64(1) << 20
		gb = int64(1) << 30
	)
	var floor, maxmemory atomic.Int64
	floor.Store(Auto)
	maxmemory.Store(1 * gb)
	stop := StartPolicy(Policy{Floor: floor.Load, MaxMemory: maxmemory.Load})
	defer stop()
	if got := Applied(); got < 512*mb || got >= 2*gb {
		t.Fatalf("Applied() = %d MB with maxmemory 1 GB, want from 512 MB to below 2 GB", got>>20)
	}
	maxmemory.Store(4 * gb)
	waitFor(t, "a 2 GB headroom with maxmemory 4 GB", func() bool { return Applied() >= 2*gb })
	maxmemory.Store(0)
	waitFor(t, "the minimum headroom with maxmemory unset", func() bool { return Applied() < 512*mb })
}

// BenchmarkAdjust measures one watcher pass with its metrics read, run after
// every collection.
func BenchmarkAdjust(b *testing.B) {
	defer debug.SetGCPercent(debug.SetGCPercent(defaultPercent))
	w := &watcher{policy: Policy{Floor: func() int64 { return Auto }, Limit: 16 << 30}, percent: defaultPercent, setPercent: debug.SetGCPercent}
	for b.Loop() {
		w.apply(readHeapState())
	}
}
