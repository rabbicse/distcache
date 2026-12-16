// This file builds the dashboard's view model from the sampler history: the
// headline tiles with their meters, the persistence and replication status
// strip, the live time-series charts (per-second rates of the server's
// counters and the values of its gauges) and the shard heatmap. Everything
// here is pure: it takes points and snapshots and returns strings and numbers
// for templates/tiles.html, so it is tested without a server.

package web

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
)

// Chart geometry, in viewBox units. The SVG stretches to its box
// (preserveAspectRatio none) and strokes do not scale, so only proportions
// matter; text is HTML laid over the plot, never SVG text.
const (
	tsW, tsH  = 300, 80
	tsPad     = 3   // headroom so the 2px stroke is not clipped at the edges
	maxPoints = 150 // most points drawn per series; longer windows are bucketed
)

// window is one history span the dashboard can show.
type window struct {
	Key   string // query value: 1m, 5m or 15m
	Secs  int
	Label string // for screen readers and the x axis, e.g. "5 minutes"
}

// windows are the spans offered by the window selector, shortest first.
var windows = []window{{"1m", 60, "1 minute"}, {"5m", 300, "5 minutes"}, {"15m", 900, "15 minutes"}}

// windowOf returns the window named key, or the five-minute default.
func windowOf(key string) window {
	for _, w := range windows {
		if w.Key == key {
			return w
		}
	}
	return windows[1]
}

// windowLink is one entry of the window selector.
type windowLink struct {
	Key, Short string
	Current    bool
}

// stat is a tile value; templates mark the "not available" dash for screen
// readers through Dash.
type stat string

// Dash reports whether the value is the not-available placeholder.
func (v stat) Dash() bool { return v == noValue }

// meterView is a horizontal percentage meter.
type meterView struct {
	Label     string // accessible name, e.g. "Memory used, percent of maxmemory"
	Pct       int    // 0..100
	W, Fill   int    // viewBox width and filled width
	Class     string // extra class on the fill: "" or "meter-warn"
	ValueText string
}

// newMeter builds a meter for frac (clamped to 0..1); at 90% and above the
// fill switches to the warning colour.
func newMeter(label string, frac float64) *meterView {
	frac = clamp(frac, 0, 1)
	m := &meterView{Label: label, Pct: int(math.Round(100 * frac)), W: meterW, Fill: int(frac * meterW)}
	if frac >= 0.9 {
		m.Class = "meter-warn"
	}
	return m
}

// kpi is one figure: a hero card (the four key figures) or an item of the
// compact stats strip. At most one of Gauge, Meter and Split is set.
type kpi struct {
	Label string
	Value stat
	Sub   string // one short muted line under the value; may be empty
	Peak  string // the window's peak, e.g. "peak 54k"; hero cards only
	Href  string // optional link
	Link  string
	Gauge *meterView // semicircle gauge beside the value
	Meter *meterView // thin bar under the value
	Split *splitView // reads vs writes bar under the value
	// At most one of these small figures, chosen per figure: a trend line
	// of the last minute, a bullet on a log scale, or a per-core meter.
	Mini   *miniView
	Bullet *bulletView
	Cores  *coresView
	Idle   bool // nothing to report yet; drawn muted so real activity stands out
}

// miniSecs is the span of a tile's trend line: the last minute, whatever the
// chart window, because the tile answers "what is it doing now".
const miniSecs = 60

// miniView is a tile's trend line: one or two series of the last minute in
// the chart viewBox, scaled from zero so a flat line means steady, not zero.
// It is a line with no wash beneath it: a filled box under a steady value
// read as an empty progress bar.
type miniView struct {
	W, H  int
	Lines []miniLine
	Label string // accessible summary
}

// miniLine is one series of a miniView; Area is always empty.
type miniLine struct{ Class, Path, Area string }

// newMini builds a trend line of fs over the last miniSecs of hist; nil until
// there are a few samples.
func newMini(label string, hist []point, fs ...pairRate) *miniView {
	if len(hist) < 3 {
		return nil
	}
	all := make([][]float64, len(fs))
	hi := 0.0
	for i, f := range fs {
		all[i] = series(hist, f, 1, miniSecs)
		for _, v := range all[i] {
			if !math.IsNaN(v) {
				hi = max(hi, v)
			}
		}
	}
	top := hi * 1.15
	if top <= 0 {
		top = 1
	}
	m := &miniView{W: tsW, H: tsH, Label: label}
	for i, vals := range all {
		line, area := linePath(vals, miniSecs, top, false)
		m.Lines = append(m.Lines, miniLine{Class: "s" + strconv.Itoa(i+1), Path: line, Area: area})
	}
	return m
}

// bulletView places a value on a log scale of microseconds, 1 µs to 10 ms:
// a band for the window's lowest to highest and a marker for now. Latency
// spans decades, so a linear bar would pin every normal value to the left.
type bulletView struct {
	W               int
	LoX, BandW, Now float64
	Label           string
}

const bulletW = 300

// bulletX maps us microseconds to x on the 1 µs to 10 ms log scale.
func bulletX(us float64) float64 {
	return round2(clamp(math.Log10(max(us, 1))/4, 0, 1) * bulletW)
}

// newBullet builds the latency bullet; nil without a current value.
func newBullet(hist []point, now float64) *bulletView {
	if math.IsNaN(now) {
		return nil
	}
	lo, hi := now, now
	for _, v := range rates(hist, latencyMicros) {
		if !math.IsNaN(v) {
			lo, hi = min(lo, v), max(hi, v)
		}
	}
	b := &bulletView{W: bulletW, LoX: bulletX(lo), Now: bulletX(now),
		Label: fmt.Sprintf("Latency now %s; lowest %s, highest %s in the window", fmtMicros(now), fmtMicros(lo), fmtMicros(hi))}
	b.BandW = max(2, bulletX(hi)-b.LoX)
	return b
}

// coresView draws one segment per core (or per group of cores past
// maxCoreCells), filled by the cores in use: user time, then system time.
type coresView struct {
	W     int
	Cells []coreCell
	Pct   int // all cores, 0..100, for the meter role
	Label string
}

// coreCell is one segment: its box and the user and system fills inside it.
type coreCell struct{ X, W, UserW, SysX, SysW float64 }

const maxCoreCells = 32

// newCores lays out cores segments for user and sys cores in use.
func newCores(cores int, user, sys float64) *coresView {
	cores = max(1, cores)
	per := (cores + maxCoreCells - 1) / maxCoreCells // cores per segment
	n := (cores + per - 1) / per
	const gap = 2.0
	w := (float64(meterW) - gap*float64(n-1)) / float64(n)
	u, s := user/float64(per), sys/float64(per)
	c := &coresView{W: meterW, Pct: int(math.Round(100 * clamp((user+sys)/float64(cores), 0, 1))),
		Label: fmt.Sprintf("%s of %d cores in use: user %s, system %s", trimZero(user+sys), cores, trimZero(user), trimZero(sys))}
	for i := range n {
		x := float64(i) * (w + gap)
		uf := clamp(u-float64(i), 0, 1)
		sf := clamp(u+s-float64(i), 0, 1) - uf
		c.Cells = append(c.Cells, coreCell{X: round2(x), W: round2(w), UserW: round2(uf * w), SysX: round2(x + uf*w), SysW: round2(sf * w)})
	}
	return c
}

// splitView is a two-part bar: reads and writes as shares of the last
// second's commands, with a 2px gap between the parts.
type splitView struct {
	W              int // viewBox width
	ReadW          int
	WriteX, WriteW int
	Label          string // accessible description
	Reads, Writes  string // formatted rates, shown as the bar's legend
}

// newSplit lays out reads r and writes w on a bar; nil when both are zero.
func newSplit(r, w float64) *splitView {
	if !(r+w > 0) {
		return nil
	}
	const width, gap = meterW, 2
	sp := &splitView{W: width, Reads: fmtCount(r), Writes: fmtCount(w),
		Label: fmt.Sprintf("%s reads and %s writes per second", fmtCount(r), fmtCount(w))}
	switch {
	case w == 0:
		sp.ReadW = width
	case r == 0:
		sp.WriteW = width
	default:
		sp.ReadW = max(1, int(math.Round(r/(r+w)*width))-gap/2)
		sp.WriteX = sp.ReadW + gap
		sp.WriteW = max(1, width-sp.WriteX)
	}
	return sp
}

// badge is one item of the status strip. Tone is "", "ok", "warn" or "bad";
// the text always says the state, so colour is never the only signal.
type badge struct {
	Text, Title, Tone string
}

// tsSeries is one line of a time-series chart.
type tsSeries struct {
	Name   string
	Class  string // s1 or s2: the series colour
	Path   string // SVG path; gaps (no value) break the line
	Area   string // filled wash under the line; single-series charts only
	Last   string // newest value, formatted
	Labels string // every drawn value, formatted, joined by "|" (hover readout)
}

// tsChart is one live time-series chart.
type tsChart struct {
	ID, Title string
	Note      string // muted line beside the title
	Series    []tsSeries
	YMax      string // value of the top gridline
	W, H      int
	Step      int // seconds per drawn point
	N         int // drawn points
	Slots     int // points the full window holds
	Span      string
	Window    string // the window key, for the x axis ("5m")
	Empty     string // shown instead of the plot when set
	Hint      string // shown over the plot when set, e.g. that the server is idle
	YMin      string // value of the bottom line on a log scale; empty on linear ones
	RefY      string // y of a reference line (maxmemory); empty for none
	RefLabel  string
	Summary   string // accessible description of the newest values
}

// Label returns the joined hover labels of series i, or "" past the end.
func (c tsChart) Label(i int) string {
	if i < len(c.Series) {
		return c.Series[i].Labels
	}
	return ""
}

// Names joins the series names for the hover readout.
func (c tsChart) Names() string {
	names := make([]string, len(c.Series))
	for i, s := range c.Series {
		names[i] = s.Name
	}
	return strings.Join(names, "|")
}

// tilesView is the data for tiles.html: everything inside the live region.
type tilesView struct {
	Window  window
	Windows []windowLink
	// Hero holds the four key figures (ops/s, latency, memory, hit rate);
	// Minor the compact strip (clients, keys, cpu, network).
	Hero, Minor []kpi
	Status      []badge
	// Main is the large throughput chart; Charts are the secondary ones.
	Main   tsChart
	Charts []tsChart
	Heat   heatView
	// Mix is the command mix beside the throughput chart.
	Mix mixView
}

// KPIs returns every figure, hero first.
func (t tilesView) KPIs() []kpi { return append(slices.Clone(t.Hero), t.Minor...) }

// buildTiles derives the dashboard from hist (oldest first, at most
// win.Secs+1 points) and the newest two snapshots. With no samples it
// returns placeholders.
func buildTiles(hist []point, cur, prev *server.StatsSnapshot, win window) tilesView {
	t := tilesView{Window: win}
	for _, w := range windows {
		t.Windows = append(t.Windows, windowLink{Key: w.Key, Short: w.Key, Current: w.Key == win.Key})
	}
	k := buildKPIs(hist, cur, win)
	t.Hero, t.Minor = k[:4], k[4:]
	charts := buildCharts(hist, cur, win)
	t.Main, t.Charts = charts[0], charts[1:]
	t.Mix = buildMix(cur, prev)
	if cur == nil {
		return t
	}
	t.Status = buildStatus(*cur, time.Now())
	t.Heat = buildHeat(*cur, prev)
	return t
}

// pairRate is a per-second value computed from two consecutive points; NaN
// means "no value" (for example a latency with no calls in the interval).
type pairRate func(a, b point) float64

// counterDelta is the increase of a monotonic counter between two samples.
// A counter that went down was reset (CONFIG RESETSTAT); it restarted from
// zero, so its current value is the increase since.
func counterDelta(prev, cur int64) int64 {
	if cur < prev {
		return cur
	}
	return cur - prev
}

// seconds is the time between two points, at least one second so a clock
// step never divides by zero or inflates a rate.
func seconds(a, b point) float64 {
	return max(1, b.T.Sub(a.T).Seconds())
}

// perSec turns a counter, read from a point, into a per-second rate.
func perSec(field func(point) int64) pairRate {
	return func(a, b point) float64 {
		return float64(counterDelta(field(a), field(b))) / seconds(a, b)
	}
}

// gauge plots a value of the newer point as it is.
func gauge(field func(point) int64) pairRate {
	return func(_, b point) float64 { return float64(field(b)) }
}

// readsPerSec is all commands that are not writes, per second.
func readsPerSec(a, b point) float64 {
	all, w := counterDelta(a.Commands, b.Commands), counterDelta(a.Writes, b.Writes)
	return float64(max(0, all-w)) / seconds(a, b)
}

// latencyMicros is the mean run time per command in the interval, in
// microseconds, or NaN when nothing ran.
func latencyMicros(a, b point) float64 {
	calls := counterDelta(a.CmdCalls, b.CmdCalls)
	if calls == 0 {
		return math.NaN()
	}
	return float64(counterDelta(a.CmdNanos, b.CmdNanos)) / float64(calls) / 1e3
}

// cpuPct turns a CPU-seconds field into percent of one core.
func cpuPct(field func(point) float64) pairRate {
	return func(a, b point) float64 {
		d := field(b) - field(a)
		if d < 0 {
			return math.NaN()
		}
		return 100 * d / seconds(a, b)
	}
}

// rates applies f to every consecutive pair of hist.
func rates(hist []point, f pairRate) []float64 {
	if len(hist) < 2 {
		return nil
	}
	out := make([]float64, len(hist)-1)
	for i := 1; i < len(hist); i++ {
		out[i-1] = f(hist[i-1], hist[i])
	}
	return out
}

// series turns hist into per-bucket values of f on the wall clock: bucket k
// holds the Unix seconds k*size to k*size+size-1, and each value is the
// highest f of the sample intervals that cover one of those seconds (so a
// one-second spike survives a long window). Buckets are fixed to the clock,
// not counted back from the newest sample, so a past moment keeps its value
// and its place as new samples arrive, and a late or missed sampler tick
// does not shift the history: an interval longer than a second covers every
// second it spans. The result ends at the newest sample's bucket and holds
// at most slots values, oldest first; NaN means no value.
func series(hist []point, f pairRate, size, slots int) []float64 {
	if len(hist) < 2 || slots < 1 {
		return nil
	}
	size = max(1, size)
	sz := int64(size)
	last := hist[len(hist)-1].T.Unix() / sz
	first := max(last-int64(slots)+1, (hist[0].T.Unix()+1)/sz)
	if first > last {
		return nil
	}
	out := make([]float64, last-first+1)
	for i := range out {
		out[i] = math.NaN()
	}
	for i := 1; i < len(hist); i++ {
		v := f(hist[i-1], hist[i])
		if math.IsNaN(v) {
			continue
		}
		s1 := hist[i].T.Unix()
		// Two samples in one second (a late tick, then a prompt one) share it.
		s0 := min(hist[i-1].T.Unix(), s1-1)
		s0 = max(s0, first*sz-1) // skip seconds before the window
		for sec := s0 + 1; sec <= s1; sec++ {
			j := sec/sz - first
			if j < 0 || j >= int64(len(out)) {
				continue
			}
			if math.IsNaN(out[j]) || v > out[j] {
				out[j] = v
			}
		}
	}
	return out
}

// niceCeil rounds v up to 1, 2 or 5 times a power of ten, so the top
// gridline reads as a clean number. Zero or less becomes 1.
func niceCeil(v float64) float64 {
	if !(v > 0) || !finite(v) {
		return 1
	}
	p := math.Pow(10, math.Floor(math.Log10(v)))
	for _, m := range []float64{1, 2, 5, 10} {
		if v <= m*p*(1+1e-9) {
			return m * p
		}
	}
	return 10 * p
}

// niceCeilBytes rounds a byte value up to a power of two times a power of
// 1024 (64 MiB, 1 GiB), so byte scales read as clean binary sizes.
func niceCeilBytes(v float64) float64 {
	if !(v > 0) || !finite(v) {
		return 1
	}
	return math.Pow(2, math.Ceil(math.Log2(v)-1e-9))
}

// seriesSpec describes one series to plot.
type seriesSpec struct {
	name string
	f    pairRate
}

// chartSpec describes one chart to build from the history.
type chartSpec struct {
	id, title, note string
	series          []seriesSpec
	format          func(float64) string
	bytes           bool    // scale to binary sizes (niceCeilBytes)
	top             float64 // fixed top of the scale (100 for a percentage); 0 picks one from the data
	logFloor        float64 // bottom of a log scale; 0 means linear from zero
	noArea          bool    // no wash under a single series (levels, not rates)
}

// ceil rounds the chart's highest value up to its top gridline.
func (s chartSpec) ceil(v float64) float64 {
	if s.top > 0 {
		return s.top
	}
	if s.logFloor > 0 {
		// A whole decade at the top, at least one above the floor.
		return math.Pow(10, math.Ceil(math.Log10(max(v, 10*s.logFloor))-1e-9))
	}
	if s.bytes {
		return niceCeilBytes(v)
	}
	return niceCeil(v)
}

// buildChart lays out one chart. slots is how many values the whole window
// holds; fewer values (a young server) fill the right-hand end, so "now" is
// always the right edge.
func buildChart(spec chartSpec, hist []point, win window) tsChart {
	c := tsChart{ID: spec.id, Title: spec.title, Note: spec.note, W: tsW, H: tsH, Span: "last " + win.Label, Window: win.Key}
	size := max(1, (win.Secs+maxPoints-1)/maxPoints)
	c.Step, c.Slots = size, (win.Secs+size-1)/size
	all := make([][]float64, len(spec.series))
	hi := 0.0
	for i, s := range spec.series {
		all[i] = series(hist, s.f, size, c.Slots)
		for _, v := range all[i] {
			if !math.IsNaN(v) {
				hi = max(hi, v)
			}
		}
	}
	top := spec.ceil(hi)
	c.YMax = spec.format(top)
	// plot maps a value onto the linear 0..ptop scale linePath draws. A log
	// scale keeps one slow command from pressing every normal value into the
	// baseline: latency spans decades.
	plot, ptop := func(v float64) float64 { return v }, top
	if spec.logFloor > 0 {
		lo := spec.logFloor
		plot = func(v float64) float64 { return math.Log10(max(v, lo) / lo) }
		ptop = plot(top)
		c.YMin = spec.format(lo)
	}
	if len(all) > 0 {
		c.N = len(all[0])
	}
	if c.N == 0 {
		c.Empty = "Collecting samples…"
	}
	var summary []string
	for i, s := range spec.series {
		vals := all[i]
		ts := tsSeries{Name: s.name, Class: "s" + strconv.Itoa(i+1), Last: noValue}
		labels := make([]string, len(vals))
		for j, v := range vals {
			labels[j] = noValue
			if !math.IsNaN(v) {
				labels[j] = spec.format(v)
			}
		}
		if len(vals) > 0 {
			ts.Last = labels[len(labels)-1]
		}
		ts.Labels = strings.Join(labels, "|")
		pv := make([]float64, len(vals))
		for j, v := range vals {
			pv[j] = v
			if !math.IsNaN(v) {
				pv[j] = plot(v)
			}
		}
		ts.Path, ts.Area = linePath(pv, c.Slots, ptop, len(spec.series) == 1 && !spec.noArea)
		c.Series = append(c.Series, ts)
		summary = append(summary, s.name+" "+ts.Last)
	}
	c.Summary = fmt.Sprintf("%s, %s: now %s; scale to %s", spec.title, c.Span, strings.Join(summary, ", "), c.YMax)
	return c
}

// xAt is the x of value j of n when the window holds slots values and the
// newest value sits on the right edge.
func xAt(j, n, slots int) float64 {
	if slots <= 1 {
		return tsW
	}
	return tsW - float64(n-1-j)*tsW/float64(slots-1)
}

// yAt is the y of v on a scale from 0 (bottom) to top.
func yAt(v, top float64) float64 {
	return tsH - tsPad - clamp(v/top, 0, 1)*(tsH-2*tsPad)
}

// linePath returns the SVG path of vals and, when area is set, the closed
// path of the wash beneath it. NaN breaks the line; a lone value between
// gaps is drawn as a dot (a zero-length segment with round caps).
func linePath(vals []float64, slots int, top float64, area bool) (line, fill string) {
	var lb, ab strings.Builder
	base := strconv.FormatFloat(tsH-tsPad, 'f', 1, 64)
	runStart, prevX := -1, ""
	closeRun := func() {
		if runStart >= 0 && area {
			fmt.Fprintf(&ab, "L%s %sZ", prevX, base)
		}
		runStart = -1
	}
	for j, v := range vals {
		if math.IsNaN(v) {
			closeRun()
			continue
		}
		x := strconv.FormatFloat(round2(xAt(j, len(vals), slots)), 'f', -1, 64)
		y := strconv.FormatFloat(round2(yAt(v, top)), 'f', -1, 64)
		if runStart < 0 {
			runStart = j
			fmt.Fprintf(&lb, "M%s %s", x, y)
			if j == len(vals)-1 || math.IsNaN(vals[j+1]) {
				lb.WriteString("h0.01")
			}
			if area {
				fmt.Fprintf(&ab, "M%s %sL%s %s", x, base, x, y)
			}
		} else {
			fmt.Fprintf(&lb, "L%s %s", x, y)
			if area {
				fmt.Fprintf(&ab, "L%s %s", x, y)
			}
		}
		prevX = x
	}
	closeRun()
	return lb.String(), ab.String()
}

// Value formatters shared by tiles and charts.

// fmtCount formats a count compactly: 999, 1.2k, 3.4M.
func fmtCount(v float64) string {
	switch a := math.Abs(v); {
	case a >= 1e9:
		return trimZero(v/1e9) + "G"
	case a >= 1e6:
		return trimZero(v/1e6) + "M"
	case a >= 1e3:
		return trimZero(v/1e3) + "k"
	case a > 0 && a < 10 && v != math.Trunc(v):
		return strconv.FormatFloat(v, 'f', 1, 64)
	}
	return strconv.FormatInt(int64(math.Round(v)), 10)
}

// trimZero formats v with one decimal, dropping a trailing ".0".
func trimZero(v float64) string {
	return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0")
}

// fmtBytes formats a byte count with binary units.
func fmtBytes(v float64) string { return humanBytes(int64(math.Round(v))) }

// fmtByteRate formats bytes per second.
func fmtByteRate(v float64) string { return fmtBytes(v) + "/s" }

// fmtPct formats a percentage with no decimals at or above 10%.
func fmtPct(v float64) string {
	if v < 10 && v != math.Trunc(v) {
		return strconv.FormatFloat(v, 'f', 1, 64) + "%"
	}
	return strconv.FormatFloat(v, 'f', 0, 64) + "%"
}

// fmtMicros formats a duration given in microseconds.
func fmtMicros(us float64) string {
	switch {
	case us >= 1e6:
		return trimZero(us/1e6) + " s"
	case us >= 1000:
		return trimZero(us/1000) + " ms"
	case us >= 10:
		return strconv.FormatFloat(us, 'f', 0, 64) + " µs"
	}
	return strconv.FormatFloat(us, 'f', 1, 64) + " µs"
}

// humanBytes formats n with binary units.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	f, suffix := float64(n), "KMGTPE"
	i := -1
	for ; f >= unit && i < len(suffix)-1; i++ {
		f /= unit
	}
	return fmt.Sprintf("%.1f %ciB", f, suffix[i])
}

// hitRate formats hits/(hits+misses), or a dash when nothing was looked up.
func hitRate(hits, misses int64) string {
	if hits+misses == 0 {
		return noValue
	}
	return fmt.Sprintf("%.1f%%", 100*float64(hits)/float64(hits+misses))
}

// fmtAge formats a duration in seconds as the largest whole unit: 45s,
// 12m, 3h, 2d.
func fmtAge(secs int64) string {
	switch {
	case secs < 0:
		return "0s"
	case secs < 60:
		return strconv.FormatInt(secs, 10) + "s"
	case secs < 3600:
		return strconv.FormatInt(secs/60, 10) + "m"
	case secs < 86400:
		return strconv.FormatInt(secs/3600, 10) + "h"
	}
	return strconv.FormatInt(secs/86400, 10) + "d"
}

// kpiSpan is how many seconds the headline numbers average over. A single
// one-second interval is empty whenever the server was idle for that second,
// which made latency, CPU and network flicker between a value and a dash.
const kpiSpan = 5

// lastRate applies f to the newest kpiSpan seconds of hist (fewer when the
// history is shorter), or returns NaN with fewer than two points. Rates over
// the span are totals divided by its length, so a quiet second inside a busy
// span no longer reads as zero.
func lastRate(hist []point, f pairRate) float64 {
	if len(hist) < 2 {
		return math.NaN()
	}
	first := max(0, len(hist)-1-kpiSpan)
	return f(hist[first], hist[len(hist)-1])
}

// statOf formats v, or the dash for NaN.
func statOf(v float64, format func(float64) string) stat {
	if math.IsNaN(v) {
		return noValue
	}
	return stat(format(v))
}

// cpuReported reports whether the OS gives the process CPU times; where it
// does not, both stay zero.
func cpuReported(s *server.StatsSnapshot) bool { return s != nil && s.CPUUser+s.CPUSys > 0 }

// peakOf is the highest value f takes over hist, or NaN.
func peakOf(hist []point, f pairRate) float64 {
	v := math.NaN()
	for _, x := range rates(hist, f) {
		if !math.IsNaN(x) && (math.IsNaN(v) || x > v) {
			v = x
		}
	}
	return v
}

// opsRate is all commands per second.
func opsRate(a, b point) float64 {
	return float64(counterDelta(a.Commands, b.Commands)) / seconds(a, b)
}

// minLookups is how many lookups the hit rate needs before the dashboard
// draws it as a gauge: one miss in two lookups is not a 50% hit rate worth a
// meter.
const minLookups = 100

// buildKPIs builds the figures: four hero cards, then the compact strip.
// Rates come from the newest two points, peaks from the window's history,
// totals and gauges from the newest snapshot.
func buildKPIs(hist []point, cur *server.StatsSnapshot, win window) []kpi {
	ops := kpi{Label: "ops/s", Value: noValue}
	lat := kpi{Label: "latency", Value: noValue, Sub: "mean per command"}
	mem := kpi{Label: "memory", Value: noValue}
	hit := kpi{Label: "hit rate", Value: noValue, Sub: "since start"}
	cli := kpi{Label: "clients", Value: noValue, Href: "/server/clients", Link: "Clients"}
	keys := kpi{Label: "keys", Value: noValue, Href: "/keyspace", Link: "Keyspace"}
	cpu := kpi{Label: "cpu", Value: noValue}
	net := kpi{Label: "network in", Value: noValue}
	if cur == nil {
		return []kpi{ops, lat, mem, hit, cli, keys, cpu, net}
	}
	peak := func(v float64, format func(float64) string) string {
		if math.IsNaN(v) {
			return ""
		}
		return "peak " + format(v) + " in " + win.Key
	}
	ops.Value = stat(strconv.FormatInt(cur.OpsPerSec, 10))
	if r, w := lastRate(hist, readsPerSec), lastRate(hist, perSec(func(p point) int64 { return p.Writes })); !math.IsNaN(r) && r+w > 0 {
		// The headline, the split and the throughput chart come from the same
		// span, so the numbers on the card add up.
		ops.Value = stat(fmtCount(r + w))
		ops.Sub = fmt.Sprintf("%s reads · %s writes", fmtCount(r), fmtCount(w))
		ops.Split = newSplit(r, w)
	}
	if ops.Split == nil && cur.OpsPerSec == 0 {
		// An idle server reads as zero everywhere; say so, and show what it
		// has done so the tile still carries information.
		ops.Sub = "idle · " + fmtCount(float64(cur.Commands)) + " commands since start"
		ops.Split = nil
		ops.Idle = true
	}
	ops.Peak = peak(peakOf(hist, opsRate), fmtCount)
	latNow := lastRate(hist, latencyMicros)
	lat.Value = statOf(latNow, fmtMicros)
	lat.Bullet = newBullet(hist, latNow)
	if lat.Value == noValue && len(hist) >= 2 {
		// Nothing ran in the last few seconds: show the mean over the whole
		// window instead of a dash, and say that is what it is.
		if v := latencyMicros(hist[0], hist[len(hist)-1]); !math.IsNaN(v) {
			lat.Value = stat(fmtMicros(v))
			lat.Sub = "mean in " + win.Key + " · idle now"
		}
	}
	lat.Peak = peak(peakOf(hist, latencyMicros), fmtMicros)
	mem.Value = stat(humanBytes(cur.UsedMemory))
	mem.Sub = "no maxmemory limit"
	mem.Idle = cur.UsedMemory == 0
	if cur.MaxMemory > 0 {
		frac := float64(cur.UsedMemory) / float64(cur.MaxMemory)
		mem.Gauge = newMeter("Memory used, percent of maxmemory", frac)
		mem.Sub = "of " + humanBytes(cur.MaxMemory)
	} else {
		mem.Mini = newMini("Memory used, last minute", hist, gauge(func(p point) int64 { return p.Used }))
	}
	hit.Value = stat(hitRate(cur.Hits, cur.Misses))
	hit.Idle = cur.Hits+cur.Misses == 0
	switch n := cur.Hits + cur.Misses; {
	case n >= minLookups:
		hit.Gauge = newMeter("Keyspace hit rate, percent", float64(cur.Hits)/float64(n))
		hit.Gauge.Class = "" // a high hit rate is good, not a warning
		hit.Sub = fmt.Sprintf("of %s lookups", fmtCount(float64(n)))
		if m := lastRate(hist, perSec(func(p point) int64 { return p.Misses })); m > 0 {
			hit.Sub += " · " + fmtCount(m) + " misses/s"
		}
	case n > 0:
		hit.Sub = fmt.Sprintf("only %d lookups so far", n)
	default:
		hit.Sub = "appears after the first lookup"
	}
	cli.Value = stat(strconv.FormatInt(cur.Clients, 10))
	cli.Sub = fmt.Sprintf("%d blocked", cur.Blocked)
	cli.Idle = cur.Clients == 0
	cli.Mini = newMini("Connected clients, last minute", hist, gauge(func(p point) int64 { return p.Clients }))
	var k int64
	for _, sh := range cur.Shards {
		k += sh.Keys
	}
	keys.Value = stat(fmtCount(float64(k)))
	keys.Sub = strconv.FormatInt(k, 10)
	keys.Idle = k == 0
	keys.Mini = newMini("Keys, last minute", hist, gauge(func(p point) int64 { return p.Keys }))
	if k == 0 {
		keys.Sub = "empty"
	} else {
		if cur.UsedMemory > 0 && cur.MaxMemory == 0 {
			mem.Sub = "about " + humanBytes(cur.UsedMemory/k) + " per key"
		}
		keys.Sub = fmtCount(float64(cur.Expired)) + " expired · " + fmtCount(float64(cur.Evicted)) + " evicted"
	}
	cores := max(1, cur.Cores)
	if cpuReported(cur) {
		one := lastRate(hist, func(a, b point) float64 {
			return cpuPct(func(p point) float64 { return p.CPUUser + p.CPUSys })(a, b)
		})
		if !math.IsNaN(one) {
			all := one / float64(cores)
			cpu.Value = stat(fmtPct(all))
			used := trimZero(one / 100)
			if one < 10 {
				used = strconv.FormatFloat(one/100, 'f', 2, 64) // 0.04, not 0
			}
			cpu.Sub = fmt.Sprintf("%s of %d cores", used, cores)
			cpu.Meter = newMeter("CPU used, percent of all cores", all/100)
			u := lastRate(hist, cpuPct(func(p point) float64 { return p.CPUUser }))
			sy := lastRate(hist, cpuPct(func(p point) float64 { return p.CPUSys }))
			if !math.IsNaN(u) && !math.IsNaN(sy) {
				cpu.Cores = newCores(cores, u/100, sy/100)
			}
		}
	} else {
		cpu.Sub = "not reported"
	}
	in, outB := lastRate(hist, perSec(func(p point) int64 { return p.NetIn })), lastRate(hist, perSec(func(p point) int64 { return p.NetOut }))
	if !math.IsNaN(in) {
		net.Value = stat(fmtByteRate(in))
		net.Sub = "out " + fmtByteRate(outB)
		net.Mini = newMini("Network in and out, last minute", hist,
			perSec(func(p point) int64 { return p.NetIn }), perSec(func(p point) int64 { return p.NetOut }))
	}
	return []kpi{ops, lat, mem, hit, cli, keys, cpu, net}
}

// buildCharts builds the time-series charts over win.
func buildCharts(hist []point, cur *server.StatsSnapshot, win window) []tsChart {
	cores := 1
	if cur != nil {
		cores = max(1, cur.Cores)
	}
	specs := []chartSpec{
		{id: "throughput", title: "Throughput", note: "commands/s", format: fmtCount, series: []seriesSpec{
			{"all commands", opsRate},
			{"writes", perSec(func(p point) int64 { return p.Writes })}}},
		{id: "latency", title: "Latency", note: "mean per command, log scale", format: fmtMicros, logFloor: 1, series: []seriesSpec{
			{"mean", latencyMicros}}},
		{id: "cpu", title: "CPU", note: fmt.Sprintf("%% of all %d cores", cores), format: fmtPct, top: 100, series: []seriesSpec{
			{"user", allCores(cores, cpuPct(func(p point) float64 { return p.CPUUser }))},
			{"system", allCores(cores, cpuPct(func(p point) float64 { return p.CPUSys }))}}},
		{id: "memory", title: "Memory", note: "used", format: fmtBytes, bytes: true, noArea: true, series: []seriesSpec{
			{"used", gauge(func(p point) int64 { return p.Used })}}},
		{id: "network", title: "Network", note: "bytes/s", format: fmtByteRate, bytes: true, series: []seriesSpec{
			{"in", perSec(func(p point) int64 { return p.NetIn })},
			{"out", perSec(func(p point) int64 { return p.NetOut })}}},
		{id: "lookups", title: "Lookups", note: "key lookups/s", format: fmtCount, series: []seriesSpec{
			{"hits", perSec(func(p point) int64 { return p.Hits })},
			{"misses", perSec(func(p point) int64 { return p.Misses })}}},
		{id: "churn", title: "Expiry & eviction", note: "keys removed/s", format: fmtCount, series: []seriesSpec{
			{"expired", perSec(func(p point) int64 { return p.Expired })},
			{"evicted", perSec(func(p point) int64 { return p.Evicted })}}},
	}
	charts := make([]tsChart, 0, len(specs))
	for _, sp := range specs {
		c := buildChart(sp, hist, win)
		switch sp.id {
		case "throughput":
			if c.Empty == "" && allZero(c.Series[0].Labels) {
				c.Hint = "Idle: no commands in the last " + win.Label + ". Run one in the Console or the Playground to see it here."
			}
		case "cpu":
			if cur != nil && !cpuReported(cur) {
				c.Empty = "CPU time is not reported on this OS."
			}
		case "memory":
			addMaxMemoryLine(&c, hist)
		case "churn":
			if cur != nil {
				c.Series[0].Name = "expired · " + fmtCount(float64(cur.Expired)) + " total"
				c.Series[1].Name = "evicted · " + fmtCount(float64(cur.Evicted)) + " total"
			}
		}
		charts = append(charts, c)
	}
	return charts
}

// allCores turns a percent-of-one-core rate into percent of all cores, the
// unit the CPU tile uses, so the tile and the chart agree.
func allCores(cores int, f pairRate) pairRate {
	return func(a, b point) float64 { return f(a, b) / float64(max(1, cores)) }
}

// allZero reports whether every value of a joined label list is zero or
// missing.
func allZero(labels string) bool {
	for _, l := range strings.Split(labels, "|") {
		if l != "0" && l != noValue {
			return false
		}
	}
	return true
}

// addMaxMemoryLine marks maxmemory on the memory chart when it is set and
// within twice the chart's scale; a far-away limit would flatten the line,
// and the memory tile's meter already shows it.
func addMaxMemoryLine(c *tsChart, hist []point) {
	if len(hist) == 0 {
		return
	}
	lim := hist[len(hist)-1].Max
	if lim <= 0 {
		return
	}
	hi := 0.0
	for _, p := range hist {
		hi = max(hi, float64(p.Used))
	}
	if float64(lim) > 2*niceCeilBytes(hi) {
		c.Note = "used; maxmemory " + humanBytes(lim)
		return
	}
	// Rescale so the limit is the top of the chart.
	top := niceCeilBytes(float64(lim))
	size := c.Step
	vals := series(hist, gauge(func(p point) int64 { return p.Used }), size, c.Slots)
	c.Series[0].Path, c.Series[0].Area = linePath(vals, c.Slots, top, false)
	c.YMax = fmtBytes(top)
	c.RefY = strconv.FormatFloat(round2(yAt(float64(lim), top)), 'f', -1, 64)
	c.RefLabel = "maxmemory " + humanBytes(lim)
	if float64(lim) == top {
		c.YMax = "" // the limit is the top line; its label says the value
	}
}

// buildStatus builds the persistence and replication strip from cur; now
// dates the "last save" age.
func buildStatus(cur server.StatsSnapshot, now time.Time) []badge {
	var out []badge
	if cur.Role == "replica" {
		b := badge{Text: "replica · link down", Tone: "bad", Title: "Not connected to its master"}
		if cur.MasterLinkUp {
			b = badge{Text: "replica · link up", Tone: "ok", Title: "Connected to its master"}
			if cur.MasterLastIO > 0 {
				b.Title = "Last I/O with the master " + fmtAge(now.Unix()-cur.MasterLastIO) + " ago"
			}
		}
		out = append(out, b)
	} else {
		out = append(out, badge{Text: "master", Title: "This server accepts writes"})
	}
	switch cur.Replicas {
	case 0:
		out = append(out, badge{Text: "no replicas"})
	case 1:
		out = append(out, badge{Text: "1 replica", Tone: "ok"})
	default:
		out = append(out, badge{Text: strconv.Itoa(cur.Replicas) + " replicas", Tone: "ok"})
	}
	aof := badge{Text: "AOF off", Title: "appendonly no: writes are not logged"}
	if cur.AOFEnabled {
		aof = badge{Text: "AOF on", Tone: "ok", Title: "appendonly yes"}
	}
	if cur.AOFRewriting {
		aof.Text += " · rewriting"
	}
	out = append(out, aof)
	save := badge{Text: "never saved"}
	if cur.LastSave > 0 {
		save = badge{Text: "saved " + fmtAge(now.Unix()-cur.LastSave) + " ago",
			Title: "Last successful save at " + time.Unix(cur.LastSave, 0).UTC().Format("2006-01-02 15:04:05 UTC")}
	}
	if cur.BgsaveRunning {
		save.Text += " · saving now"
	}
	if !cur.LastBgsaveOK {
		save.Text += " · last save failed"
		save.Tone = "bad"
	}
	out = append(out, save)
	out = append(out, badge{Text: "up " + fmtAge(int64(cur.Uptime.Seconds())), Title: "Time since the server started"})
	out = append(out, badge{Text: fmtCount(float64(cur.ChangesSinceSave)) + " changes since save",
		Title: strconv.FormatInt(cur.ChangesSinceSave, 10) + " writes not yet in a snapshot"})
	return out
}

// cell is one heatmap rectangle.
type cell struct {
	X, Y    int
	Opacity string
	Level   int  // 0 idle .. heatLevels-1 busiest; picks the cell's colour
	Waited  bool // the shard waited on its lock in the last interval
	Title   string
}

// topShard is one row of the busiest-shards table.
type topShard struct {
	Shard, Keys int
	Ops         int64
	Waited      bool
}

// heatView is the shard heatmap with its summary line.
type heatView struct {
	W, H, Size int
	Cells      []cell
	Top        []topShard // busiest shards first, for the text alternative
	// Total, Active and Waited count the shards, those that served an
	// operation in the last interval and those that waited on their lock.
	Total, Active, Waited int
	// Ops is the keyed operations of the last interval across shards.
	Ops int64
	// Max, Median and Min are the busiest, middle and quietest shard's ops
	// in the last interval: how evenly the load spreads across shards.
	Max, Median, Min int64
}

// heatLevels is the number of colour steps of the shard map.
const heatLevels = 6

// heatLevel maps a shard's ops per second to a colour step on an absolute
// scale of powers of ten: 1-9, 10-99, 100-999, 1k-9.9k and 10k or more. The
// same colour means the same load on every sample and every server, so a
// lightly used server looks cool and a busy one hot, however evenly the
// keys spread.
func heatLevel(ops int64) int {
	l := 0
	for ; ops > 0 && l < heatLevels-1; ops /= 10 {
		l++
	}
	return l
}

// buildHeat builds the shard grid. Intensity is the ops each shard served
// since the previous sample; the outline marks shards that spent time waiting
// for their lock in that interval (a cumulative total would stay lit forever).
func buildHeat(cur server.StatsSnapshot, prev *server.StatsSnapshot) heatView {
	n := len(cur.Shards)
	// A 4:1 grid (32 x 8 for 256 shards) fills the wide main card with large cells.
	cols := min(n, int(math.Ceil(math.Sqrt(float64(4*n)))))
	rows := 0
	if cols > 0 {
		rows = (n + cols - 1) / cols
	}
	step := heatCell + heatGap
	h := heatView{W: cols * step, H: rows * step, Size: heatCell, Total: n}
	ops := make([]int64, n)
	waited := make([]bool, n)
	var peak int64
	for i, sh := range cur.Shards {
		if prev != nil && i < len(prev.Shards) {
			ops[i] = max(0, sh.Ops-prev.Shards[i].Ops)
			waited[i] = sh.LockWait > prev.Shards[i].LockWait
		}
		peak = max(peak, ops[i])
		h.Ops += ops[i]
		if ops[i] > 0 {
			h.Active++
		}
		if waited[i] {
			h.Waited++
		}
	}
	if n > 0 {
		sorted := slices.Clone(ops)
		slices.Sort(sorted)
		h.Min, h.Median, h.Max = sorted[0], sorted[n/2], sorted[n-1]
	}
	for i := range n {
		op := idleOpacity // idle shards stay visible
		if peak > 0 {
			op += (1 - idleOpacity) * float64(ops[i]) / float64(peak)
		}
		c := cell{X: i % cols * step, Y: i / cols * step, Opacity: strconv.FormatFloat(op, 'f', 2, 64), Level: heatLevel(ops[i]),
			Title: fmt.Sprintf("Shard %d: %d ops, %d keys", i, ops[i], cur.Shards[i].Keys)}
		if waited[i] {
			c.Waited = true
			c.Title += ", waited on lock"
		}
		h.Cells = append(h.Cells, c)
		h.Top = append(h.Top, topShard{Shard: i, Keys: int(cur.Shards[i].Keys), Ops: ops[i], Waited: waited[i]})
	}
	slices.SortStableFunc(h.Top, func(a, b topShard) int { return cmp.Compare(b.Ops, a.Ops) })
	h.Top = h.Top[:min(len(h.Top), topShards)]
	return h
}

// sparkView is one sparkline: polyline points in a sparkW x sparkH box. It
// is rendered by the "spark" template (the Pub/Sub message rate).
type sparkView struct {
	Label  string
	Points string
	Max    string
	W, H   int
	// Span describes the time window for screen readers, e.g. "last 60 seconds".
	Span string
	// Chart, when set, becomes the SVG's data-chart attribute.
	Chart string
}

// sparkLine builds a sparkline over vals placed in slots evenly spaced
// columns (vals may fill only the first ones), scaled from zero to the max.
func sparkLine(label, span string, vals []float64, slots int, format func(float64) string) sparkView {
	hi := 0.0
	for _, v := range vals {
		hi = max(hi, v)
	}
	var b strings.Builder
	if len(vals) > 1 && slots > 1 {
		for i, v := range vals {
			x := float64(i) * sparkW / float64(slots-1)
			y := float64(sparkH - 2) // 2px headroom so the stroke is not clipped
			if hi > 0 {
				y = float64(sparkH-2) - v/hi*float64(sparkH-4)
			}
			fmt.Fprintf(&b, "%.1f,%.1f ", x, y)
		}
	}
	return sparkView{Label: label, Points: strings.TrimSpace(b.String()), Max: format(hi), W: sparkW, H: sparkH, Span: span}
}
