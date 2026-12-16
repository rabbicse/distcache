// Tests for the dashboard view builders: rates from counters (including
// resets), bucketing, chart layout with empty, single and gapped series, the
// headline tiles (no reads, unlimited maxmemory, CPU not reported), the
// status strip and the value formatters.

package web

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
)

// at returns a point i seconds after a fixed base time.
func at(i int, p point) point {
	p.T = time.Unix(1_700_000_000, 0).Add(time.Duration(i) * time.Second)
	return p
}

func TestDashView_CounterDeltaReset(t *testing.T) {
	if got := counterDelta(100, 150); got != 50 {
		t.Fatalf("got %d, want 50", got)
	}
	// RESETSTAT zeroed the counter, which then counted 7: the increase is 7.
	if got := counterDelta(100, 7); got != 7 {
		t.Fatalf("after reset: got %d, want 7", got)
	}
}

func TestDashView_RatesPerSecond(t *testing.T) {
	hist := []point{at(0, point{Commands: 0, Writes: 0}), at(1, point{Commands: 100, Writes: 30}), at(3, point{Commands: 300, Writes: 30})}
	got := rates(hist, readsPerSec)
	if len(got) != 2 || got[0] != 70 || got[1] != 100 {
		t.Fatalf("got %v, want [70 100] (second interval spans 2s)", got)
	}
	if got := rates(hist[:1], readsPerSec); got != nil {
		t.Fatalf("single sample: got %v, want no rates", got)
	}
	if got := rates(nil, readsPerSec); got != nil {
		t.Fatalf("no samples: got %v, want no rates", got)
	}
}

func TestDashView_RateClockStep(t *testing.T) {
	// Two samples with the same time (a clock step) count as one second.
	a, b := at(5, point{NetIn: 0}), at(5, point{NetIn: 500})
	if got := perSec(func(p point) int64 { return p.NetIn })(a, b); got != 500 {
		t.Fatalf("got %v, want 500", got)
	}
}

func TestDashView_LatencyNoCalls(t *testing.T) {
	a, b := at(0, point{CmdCalls: 10, CmdNanos: 1000}), at(1, point{CmdCalls: 10, CmdNanos: 1000})
	if got := latencyMicros(a, b); !math.IsNaN(got) {
		t.Fatalf("no calls: got %v, want NaN", got)
	}
	b = at(1, point{CmdCalls: 14, CmdNanos: 9000})
	if got := latencyMicros(a, b); got != 2 {
		t.Fatalf("got %v µs, want 2", got)
	}
}

func TestDashView_CPUPct(t *testing.T) {
	f := cpuPct(func(p point) float64 { return p.CPUUser })
	if got := f(at(0, point{CPUUser: 1}), at(2, point{CPUUser: 2})); got != 50 {
		t.Fatalf("got %v, want 50%%", got)
	}
	if got := f(at(0, point{CPUUser: 2}), at(1, point{CPUUser: 1})); !math.IsNaN(got) {
		t.Fatalf("CPU time went down: got %v, want NaN", got)
	}
}

// gaugeHist is samples at the given seconds whose Used gauge is vals.
func gaugeHist(secs []int, vals []int64) []point {
	h := make([]point, len(secs))
	for i := range secs {
		h[i] = at(secs[i], point{Used: vals[i]})
	}
	return h
}

var usedGauge = gauge(func(p point) int64 { return p.Used })

func TestDashView_SeriesMissedTick(t *testing.T) {
	// The tick at second 2 was missed: the interval 1..3 covers seconds 2
	// and 3, so the line has no gap and second 3 stays at its own place.
	got := series(gaugeHist([]int{0, 1, 3}, []int64{0, 10, 30}), usedGauge, 1, 60)
	if len(got) != 3 || got[0] != 10 || got[1] != 30 || got[2] != 30 {
		t.Fatalf("got %v, want [10 30 30]", got)
	}
}

func TestDashView_SeriesStableAsSamplesArrive(t *testing.T) {
	// Buckets of two seconds are fixed to the clock: adding a sample must not
	// change any bucket it does not fall in.
	secs := []int{0, 1, 2, 3, 4, 5, 6, 7}
	vals := []int64{0, 9, 1, 8, 2, 7, 3, 6}
	h := gaugeHist(secs, vals)
	for n := 3; n < len(h); n++ {
		a, b := series(h[:n], usedGauge, 2, 150), series(h[:n+1], usedGauge, 2, 150)
		// a's newest bucket may still be filling; every older one must match.
		for i := 0; i < len(a)-1; i++ {
			if a[i] != b[i] {
				t.Fatalf("n=%d: bucket %d changed from %v to %v (a=%v b=%v)", n, i, a[i], b[i], a, b)
			}
		}
	}
}

func TestDashView_SeriesWindowAndNaN(t *testing.T) {
	h := gaugeHist([]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, []int64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9})
	if got := series(h, usedGauge, 1, 3); len(got) != 3 || got[0] != 7 || got[2] != 9 {
		t.Fatalf("got %v, want the newest three [7 8 9]", got)
	}
	nan := func(a, b point) float64 { return math.NaN() }
	if got := series(h[:3], nan, 1, 60); len(got) != 2 || !math.IsNaN(got[0]) || !math.IsNaN(got[1]) {
		t.Fatalf("no values: got %v, want [NaN NaN]", got)
	}
	if got := series(h[:1], usedGauge, 1, 60); got != nil {
		t.Fatalf("one sample: got %v, want nil", got)
	}
	// Two samples in the same second share it.
	same := []point{at(0, point{Used: 1}), at(1, point{Used: 2}), {T: at(1, point{}).T.Add(500 * time.Millisecond), Used: 5}}
	if got := series(same, usedGauge, 1, 60); len(got) != 1 || got[0] != 5 {
		t.Fatalf("same second: got %v, want [5]", got)
	}
}

func TestDashView_NiceCeil(t *testing.T) {
	for in, want := range map[float64]float64{0: 1, -3: 1, 0.3: 0.5, 1: 1, 1.2: 2, 3: 5, 7: 10, 20: 20, 2100: 5000} {
		if got := niceCeil(in); math.Abs(got-want) > 1e-9 {
			t.Errorf("niceCeil(%v) = %v, want %v", in, got, want)
		}
	}
	if got := niceCeil(math.Inf(1)); got != 1 {
		t.Errorf("niceCeil(+Inf) = %v, want 1", got)
	}
}

func TestDashView_NiceCeilBytes(t *testing.T) {
	for in, want := range map[float64]float64{0: 1, 1: 1, 3: 4, 1000: 1024, 64 << 20: 64 << 20, 65<<20 + 1: 128 << 20} {
		if got := niceCeilBytes(in); got != want {
			t.Errorf("niceCeilBytes(%v) = %v, want %v", in, got, want)
		}
	}
}

func TestDashView_LinePath(t *testing.T) {
	nan := math.NaN()
	line, area := linePath([]float64{1, 2, nan, 3}, 4, 4, true)
	if strings.Count(line, "M") != 2 {
		t.Fatalf("gap must break the line into two runs: %q", line)
	}
	if !strings.HasSuffix(line, "h0.01") {
		t.Fatalf("a lone value must be drawn as a dot: %q", line)
	}
	if strings.Count(area, "Z") != 2 {
		t.Fatalf("each run gets its own closed wash: %q", area)
	}
	if line, area := linePath(nil, 10, 1, true); line != "" || area != "" {
		t.Fatalf("empty series: got %q %q", line, area)
	}
	if strings.Contains(line, "NaN") || strings.Contains(area, "NaN") {
		t.Fatal("path contains NaN")
	}
	// The newest value sits on the right edge even when the window is not full.
	line, _ = linePath([]float64{1}, 60, 1, false)
	if !strings.HasPrefix(line, "M300 ") {
		t.Fatalf("single value: got %q, want it at x=300", line)
	}
}

func TestDashView_ChartEmptyAndSingle(t *testing.T) {
	spec := chartSpec{id: "x", title: "X", format: fmtCount, series: []seriesSpec{{"a", readsPerSec}}}
	c := buildChart(spec, nil, windowOf("1m"))
	if c.Empty == "" || c.N != 0 {
		t.Fatalf("no samples: got %+v, want an empty chart", c)
	}
	c = buildChart(spec, []point{at(0, point{})}, windowOf("1m"))
	if c.Empty == "" {
		t.Fatal("one sample gives no rate; the chart must say it is collecting")
	}
	c = buildChart(spec, []point{at(0, point{}), at(1, point{Commands: 40})}, windowOf("1m"))
	if c.Empty != "" || c.N != 1 || c.Series[0].Last != "40" || c.YMax != "50" {
		t.Fatalf("got %+v, want one point of 40 on a 50 scale", c)
	}
	if c.Series[0].Area == "" {
		t.Fatal("a single-series chart gets a wash")
	}
}

func TestDashView_ChartWindowBucketing(t *testing.T) {
	hist := make([]point, 901)
	for i := range hist {
		hist[i] = at(i, point{Commands: int64(i * 10)})
	}
	spec := chartSpec{id: "x", title: "X", format: fmtCount, series: []seriesSpec{{"a", readsPerSec}, {"b", perSec(func(p point) int64 { return p.Writes })}}}
	c := buildChart(spec, hist, windowOf("15m"))
	if c.Step != 6 || c.N != 150 || c.Slots != 150 {
		t.Fatalf("15m: got step %d, n %d, slots %d; want 6, 150, 150", c.Step, c.N, c.Slots)
	}
	if got := strings.Count(c.Series[0].Labels, "|"); got != 149 {
		t.Fatalf("got %d separators, want 149", got)
	}
	if c.Series[1].Area != "" {
		t.Fatal("two-series charts get no wash")
	}
	if c.Label(1) == "" || c.Label(2) != "" {
		t.Fatal("Label must return series labels and empty past the end")
	}
	if c.Names() != "a|b" {
		t.Fatalf("got names %q", c.Names())
	}
}

func TestDashView_TilesNoSamples(t *testing.T) {
	v := buildTiles(nil, nil, nil, windowOf("5m"))
	if len(v.Hero) != 4 || len(v.Minor) != 4 || len(v.KPIs()) != 8 {
		t.Fatalf("got %d hero and %d strip figures, want 4 and 4", len(v.Hero), len(v.Minor))
	}
	if v.Main.ID != "throughput" || len(v.Charts) != 6 {
		t.Fatalf("got main %q and %d secondary charts, want throughput and 6", v.Main.ID, len(v.Charts))
	}
	for _, k := range v.KPIs() {
		if !k.Value.Dash() {
			t.Errorf("%s: got %q, want the dash", k.Label, k.Value)
		}
	}
	if v.Main.Empty == "" || v.Charts[0].Empty == "" {
		t.Fatal("charts must show their empty state")
	}
	if len(v.Windows) != 3 || !v.Windows[1].Current {
		t.Fatalf("got windows %+v, want 5m current", v.Windows)
	}
}

// kpiByLabel finds a tile.
func kpiByLabel(t *testing.T, v tilesView, label string) kpi {
	t.Helper()
	for _, k := range v.KPIs() {
		if k.Label == label {
			return k
		}
	}
	t.Fatalf("no %q tile", label)
	return kpi{}
}

func TestDashView_TilesNoReadsUnlimitedMemory(t *testing.T) {
	cur := &server.StatsSnapshot{UsedMemory: 2048, Clients: 3, Blocked: 1, Cores: 4, Shards: []server.ShardStat{{Keys: 5}, {Keys: 7}}}
	hist := []point{at(0, pointOf(*cur)), at(1, pointOf(*cur))}
	v := buildTiles(hist, cur, cur, windowOf("1m"))
	hit := kpiByLabel(t, v, "hit rate")
	if !hit.Value.Dash() || hit.Gauge != nil {
		t.Fatalf("no reads: got %q with gauge %v, want the dash and no gauge", hit.Value, hit.Gauge)
	}
	mem := kpiByLabel(t, v, "memory")
	if mem.Gauge != nil || mem.Sub != "about 170 B per key" {
		t.Fatalf("unlimited: got %+v", mem)
	}
	if k := kpiByLabel(t, v, "keys"); k.Value != "12" {
		t.Fatalf("got keys %q, want 12", k.Value)
	}
	if c := kpiByLabel(t, v, "clients"); c.Sub != "1 blocked" {
		t.Fatalf("got %q, want 1 blocked", c.Sub)
	}
	if l := kpiByLabel(t, v, "latency"); !l.Value.Dash() {
		t.Fatalf("no calls: got latency %q, want the dash", l.Value)
	}
	cpu := kpiByLabel(t, v, "cpu")
	if !cpu.Value.Dash() || !strings.Contains(cpu.Sub, "not reported") {
		t.Fatalf("CPU not reported: got %+v", cpu)
	}
	if o := kpiByLabel(t, v, "ops/s"); o.Split != nil {
		t.Fatal("no commands: the reads/writes bar must be left out")
	}
	for _, c := range v.Charts {
		if c.ID == "cpu" && c.Empty == "" {
			t.Fatal("CPU chart must say CPU time is not reported")
		}
	}
}

func TestDashView_TilesMeters(t *testing.T) {
	prev := &server.StatsSnapshot{Hits: 0, Misses: 0, CPUUser: 1, Commands: 0, CmdCalls: 0}
	cur := &server.StatsSnapshot{UsedMemory: 95, MaxMemory: 100, Hits: 300, Misses: 100, CPUUser: 1.5, Cores: 2, Commands: 10, Writes: 4, CmdCalls: 10, CmdNanos: 50_000}
	hist := []point{at(0, pointOf(*prev)), at(1, pointOf(*cur))}
	v := buildTiles(hist, cur, prev, windowOf("1m"))
	mem := kpiByLabel(t, v, "memory")
	if mem.Gauge == nil || mem.Gauge.Pct != 95 || mem.Gauge.Class != "meter-warn" {
		t.Fatalf("got gauge %+v, want 95%% in warning colour", mem.Gauge)
	}
	hit := kpiByLabel(t, v, "hit rate")
	if hit.Value != "75.0%" || hit.Gauge == nil || hit.Gauge.Pct != 75 || hit.Sub != "of 400 lookups · 100 misses/s" {
		t.Fatalf("got %q %q %+v, want 75%% of 400 lookups", hit.Value, hit.Sub, hit.Gauge)
	}
	if l := kpiByLabel(t, v, "latency"); l.Value != "5.0 µs" {
		t.Fatalf("got latency %q, want 5.0 µs", l.Value)
	}
	if c := kpiByLabel(t, v, "cpu"); c.Value != "25%" || c.Sub != "0.5 of 2 cores" || c.Meter == nil || c.Meter.Pct != 25 {
		t.Fatalf("got cpu %+v, want 25%% of all cores, 0.5 of 2 cores", c)
	}
	o := kpiByLabel(t, v, "ops/s")
	if o.Value != "10" || o.Sub != "6 reads · 4 writes" || o.Split == nil || o.Peak != "peak 10 in 1m" {
		t.Fatalf("got %+v", o)
	}
	if l := kpiByLabel(t, v, "latency"); l.Peak != "peak 5.0 µs in 1m" {
		t.Fatalf("got latency peak %q", l.Peak)
	}
}

func TestDashView_MaxMemoryLine(t *testing.T) {
	near := []point{at(0, point{Used: 40, Max: 100}), at(1, point{Used: 60, Max: 100})}
	c := buildCharts(near, &server.StatsSnapshot{CPUUser: 1}, windowOf("1m"))[3]
	if c.ID != "memory" || c.RefY == "" || !strings.Contains(c.RefLabel, "maxmemory") {
		t.Fatalf("limit near usage: got %+v, want a maxmemory line", c)
	}
	far := []point{at(0, point{Used: 40, Max: 1 << 30}), at(1, point{Used: 60, Max: 1 << 30})}
	c = buildCharts(far, &server.StatsSnapshot{CPUUser: 1}, windowOf("1m"))[3]
	if c.RefY != "" || !strings.Contains(c.Note, "maxmemory 1.0 GiB") {
		t.Fatalf("limit far above usage: got %+v, want it named in the note only", c)
	}
	none := []point{at(0, point{Used: 40}), at(1, point{Used: 60})}
	if c := buildCharts(none, nil, windowOf("1m"))[3]; c.RefY != "" {
		t.Fatal("unlimited maxmemory must draw no line")
	}
}

func TestDashView_Status(t *testing.T) {
	now := time.Unix(1_700_000_600, 0)
	st := buildStatus(server.StatsSnapshot{Role: "master", AOFEnabled: true, AOFRewriting: true, LastSave: 1_700_000_000, LastBgsaveOK: true, ChangesSinceSave: 1500, Replicas: 2}, now)
	got := make([]string, len(st))
	for i, b := range st {
		got[i] = b.Text
	}
	joined := strings.Join(got, ",")
	for _, want := range []string{"master", "2 replicas", "AOF on · rewriting", "saved 10m ago", "1.5k changes since save"} {
		if !strings.Contains(joined, want) {
			t.Errorf("status %q lacks %q", joined, want)
		}
	}
	st = buildStatus(server.StatsSnapshot{Role: "replica", LastBgsaveOK: false, BgsaveRunning: true}, now)
	if st[0].Text != "replica · link down" || st[0].Tone != "bad" {
		t.Errorf("got %+v, want link down", st[0])
	}
	var save badge
	for _, b := range st {
		if strings.Contains(b.Text, "save") && !strings.Contains(b.Text, "changes") {
			save = b
		}
	}
	if save.Text != "never saved · saving now · last save failed" || save.Tone != "bad" {
		t.Errorf("got %+v", save)
	}
}

func TestDashView_Split(t *testing.T) {
	if newSplit(0, 0) != nil {
		t.Fatal("no commands: want no bar")
	}
	if sp := newSplit(5, 0); sp.ReadW != sp.W || sp.WriteW != 0 {
		t.Fatalf("reads only: got %+v", sp)
	}
	if sp := newSplit(0, 5); sp.WriteW != sp.W || sp.ReadW != 0 {
		t.Fatalf("writes only: got %+v", sp)
	}
	sp := newSplit(3, 1)
	if sp.ReadW != 119 || sp.WriteX != 121 || sp.WriteX+sp.WriteW != sp.W {
		t.Fatalf("3:1: got %+v, want reads 119, a 2px gap, writes to the end", sp)
	}
	if !strings.Contains(sp.Label, "3 reads") {
		t.Fatalf("label: %q", sp.Label)
	}
}

func TestDashView_HitRateZeroDivision(t *testing.T) {
	if got := hitRate(0, 0); got != "—" {
		t.Fatalf("got %q, want em dash", got)
	}
	if got := hitRate(3, 1); got != "75.0%" {
		t.Fatalf("got %q, want 75.0%%", got)
	}
}

func TestDashView_Formatters(t *testing.T) {
	cases := []struct{ got, want string }{
		{fmtCount(0), "0"}, {fmtCount(999), "999"}, {fmtCount(1200), "1.2k"}, {fmtCount(2000), "2k"},
		{fmtCount(3_400_000), "3.4M"}, {fmtCount(2.5), "2.5"}, {fmtCount(5e9), "5G"},
		{fmtPct(5.25), "5.2%"}, {fmtPct(42.4), "42%"}, {fmtPct(0), "0%"},
		{fmtMicros(1.25), "1.2 µs"}, {fmtMicros(42.6), "43 µs"}, {fmtMicros(1500), "1.5 ms"}, {fmtMicros(2e6), "2 s"},
		{fmtByteRate(2048), "2.0 KiB/s"}, {fmtBytes(10), "10 B"},
		{fmtAge(-5), "0s"}, {fmtAge(45), "45s"}, {fmtAge(600), "10m"}, {fmtAge(7200), "2h"}, {fmtAge(200000), "2d"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func TestDashView_WindowOf(t *testing.T) {
	if windowOf("1m").Secs != 60 || windowOf("15m").Secs != 900 || windowOf("").Key != "5m" || windowOf("x").Key != "5m" {
		t.Fatal("windowOf mapping is wrong")
	}
}

func TestDashView_HeatSummary(t *testing.T) {
	prev := server.StatsSnapshot{Shards: make([]server.ShardStat, 4)}
	cur := server.StatsSnapshot{Shards: []server.ShardStat{{Ops: 5}, {Ops: 0}, {Ops: 3, LockWait: time.Millisecond}, {}}}
	h := buildHeat(cur, &prev)
	if h.Total != 4 || h.Active != 2 || h.Waited != 1 || h.Ops != 8 {
		t.Fatalf("got total %d active %d waited %d ops %d", h.Total, h.Active, h.Waited, h.Ops)
	}
	if h := buildHeat(cur, nil); h.Active != 0 || h.Ops != 0 {
		t.Fatal("without a previous sample there is no interval to count")
	}
}

// A quiet last second must not blank the headline latency: the figure
// averages the newest kpiSpan seconds, and only a span with no commands at
// all reads as no value.
func TestDashView_LastRateAveragesOverSpan(t *testing.T) {
	hist := []point{
		at(0, point{CmdCalls: 0, CmdNanos: 0}),
		at(1, point{CmdCalls: 100, CmdNanos: 2_000_000}),
		at(2, point{CmdCalls: 100, CmdNanos: 2_000_000}), // idle second
	}
	if got := lastRate(hist, latencyMicros); math.IsNaN(got) || math.Abs(got-20) > 1e-6 {
		t.Fatalf("latency over the span = %v, want 20", got)
	}
	idle := []point{at(0, point{CmdCalls: 5}), at(1, point{CmdCalls: 5})}
	if got := lastRate(idle, latencyMicros); !math.IsNaN(got) {
		t.Fatalf("idle span latency = %v, want NaN", got)
	}
	// Seven seconds of history: only the newest kpiSpan seconds count.
	long := make([]point, 8)
	for i := range long {
		long[i] = at(i, point{NetIn: int64(i) * 100})
	}
	long[7].NetIn = 700
	if got := lastRate(long, perSec(func(p point) int64 { return p.NetIn })); math.Abs(got-100) > 1e-6 {
		t.Fatalf("rate over the span = %v, want 100", got)
	}
}

// An idle server keeps showing what it knows: the window's mean latency
// instead of a dash, and the commands served so far.
func TestDashView_IdleTilesStayInformative(t *testing.T) {
	win := windows[1]
	hist := []point{
		at(0, point{CmdCalls: 0, CmdNanos: 0}),
		at(1, point{CmdCalls: 100, CmdNanos: 2_000_000}),
	}
	for i := 2; i < 12; i++ {
		hist = append(hist, at(i, point{CmdCalls: 100, CmdNanos: 2_000_000}))
	}
	cur := &server.StatsSnapshot{Commands: 1234}
	k := buildKPIs(hist, cur, win)
	if k[1].Value == noValue || !strings.Contains(k[1].Sub, "idle now") {
		t.Fatalf("latency tile = %q / %q, want the window mean", k[1].Value, k[1].Sub)
	}
	if !strings.HasPrefix(k[0].Sub, "idle") {
		t.Fatalf("ops sub = %q, want idle", k[0].Sub)
	}
}

func TestDashView_HeatLevel(t *testing.T) {
	for _, c := range []struct {
		ops  int64
		want int
	}{{0, 0}, {-3, 0}, {1, 1}, {9, 1}, {10, 2}, {99, 2}, {100, 3}, {999, 3}, {1000, 4}, {9999, 4}, {10000, 5}, {5_000_000, 5}} {
		if got := heatLevel(c.ops); got != c.want {
			t.Errorf("heatLevel(%d) = %d, want %d", c.ops, got, c.want)
		}
	}
}

func TestDashView_HeatBalance(t *testing.T) {
	prev := server.StatsSnapshot{Shards: make([]server.ShardStat, 4)}
	cur := server.StatsSnapshot{Shards: make([]server.ShardStat, 4)}
	for i, o := range []int64{40, 10, 30, 20} {
		cur.Shards[i].Ops = o
	}
	h := buildHeat(cur, &prev)
	if h.Max != 40 || h.Median != 30 || h.Min != 10 {
		t.Fatalf("balance = %d/%d/%d, want 40/30/10", h.Max, h.Median, h.Min)
	}
}

func TestDashView_Mini(t *testing.T) {
	if newMini("x", make([]point, 2), gauge(func(p point) int64 { return p.Keys })) != nil {
		t.Fatal("a trend line from two samples, want nil")
	}
	hist := make([]point, 100)
	for i := range hist {
		hist[i] = point{T: time.Unix(int64(i), 0), Keys: int64(i)}
	}
	m := newMini("keys", hist, gauge(func(p point) int64 { return p.Keys }))
	if m == nil || len(m.Lines) != 1 || m.Lines[0].Area != "" || !strings.HasPrefix(m.Lines[0].Path, "M") {
		t.Fatalf("got %+v, want one line without a wash", m)
	}
	two := newMini("net", hist, gauge(func(p point) int64 { return p.Keys }), gauge(func(p point) int64 { return 1 }))
	if len(two.Lines) != 2 || two.Lines[0].Area != "" || two.Lines[1].Class != "s2" {
		t.Fatalf("got %+v, want two lines without areas", two)
	}
}

func TestDashView_Bullet(t *testing.T) {
	if newBullet(nil, math.NaN()) != nil {
		t.Fatal("a bullet without a value, want nil")
	}
	for us, want := range map[float64]float64{0.5: 0, 1: 0, 10: 75, 100: 150, 1000: 225, 10000: 300, 1e6: 300} {
		if got := bulletX(us); got != want {
			t.Errorf("bulletX(%v) = %v, want %v", us, got, want)
		}
	}
	b := newBullet(nil, 100)
	if b.Now != 150 || b.LoX != 150 || b.BandW != 2 {
		t.Fatalf("got %+v, want the marker at 150 and a minimal band", b)
	}
}

func TestDashView_Cores(t *testing.T) {
	c := newCores(4, 1.5, 0.5) // two of four cores busy
	if len(c.Cells) != 4 || c.Pct != 50 {
		t.Fatalf("got %d cells at %d%%, want 4 at 50%%", len(c.Cells), c.Pct)
	}
	w := c.Cells[0].W
	if c.Cells[0].UserW != w || c.Cells[1].UserW != round2(w/2) || c.Cells[1].SysW != round2(w/2) || c.Cells[2].UserW+c.Cells[2].SysW != 0 {
		t.Fatalf("fills %+v, want core 1 user, core 2 half user half system, cores 3-4 empty", c.Cells)
	}
	if big := newCores(128, 64, 0); len(big.Cells) != maxCoreCells || big.Pct != 50 {
		t.Fatalf("128 cores: %d cells at %d%%, want %d at 50%%", len(big.Cells), big.Pct, maxCoreCells)
	}
}

func TestDashView_HitRateNeedsLookups(t *testing.T) {
	cur := &server.StatsSnapshot{Hits: 1, Misses: 1}
	hist := []point{at(0, pointOf(*cur)), at(1, pointOf(*cur))}
	hit := kpiByLabel(t, buildTiles(hist, cur, cur, windowOf("1m")), "hit rate")
	if hit.Value != "50.0%" || hit.Gauge != nil || hit.Sub != "only 2 lookups so far" {
		t.Fatalf("two lookups: got %q %q gauge %v, want the rate, no gauge and a note", hit.Value, hit.Sub, hit.Gauge)
	}
}

func TestDashView_ChartUnits(t *testing.T) {
	// Two cores, 1.5 CPU-seconds in one second: 75% of all cores, on a
	// fixed 0-100% scale, the same unit as the CPU tile.
	hist := []point{at(0, point{CPUUser: 1}), at(1, point{CPUUser: 2.5, Commands: 10, CmdCalls: 10, CmdNanos: 5_000_000})}
	cur := &server.StatsSnapshot{CPUUser: 2.5, Cores: 2}
	var cpu, lat, tp tsChart
	for _, c := range buildCharts(hist, cur, windowOf("1m")) {
		switch c.ID {
		case "cpu":
			cpu = c
		case "latency":
			lat = c
		case "throughput":
			tp = c
		}
	}
	if cpu.Series[0].Last != "75%" || cpu.YMax != "100%" || !strings.Contains(cpu.Note, "all 2 cores") {
		t.Fatalf("cpu: got last %q, top %q, note %q", cpu.Series[0].Last, cpu.YMax, cpu.Note)
	}
	if lat.YMin != "1.0 µs" || lat.YMax != "1 ms" || lat.Series[0].Last != "500 µs" {
		t.Fatalf("latency: got min %q max %q last %q, want a log scale from 1 µs", lat.YMin, lat.YMax, lat.Series[0].Last)
	}
	if tp.Series[0].Name != "all commands" || tp.Series[0].Last != "10" || tp.Hint != "" {
		t.Fatalf("throughput: got %+v", tp.Series[0])
	}
}

func TestDashView_IdleHint(t *testing.T) {
	hist := []point{at(0, point{}), at(1, point{}), at(2, point{})}
	c := buildCharts(hist, &server.StatsSnapshot{}, windowOf("1m"))[0]
	if !strings.HasPrefix(c.Hint, "Idle: no commands in the last 1 minute") {
		t.Fatalf("got hint %q", c.Hint)
	}
}

func TestDashView_MemoryLimitSummary(t *testing.T) {
	for in, want := range map[string]string{"0": "unlimited", "536870912": "512.0 MiB", "odd": "odd"} {
		if got := (memoryView{MaxMemory: in}).Limit(); got != want {
			t.Errorf("Limit(%q) = %q, want %q", in, got, want)
		}
	}
}
