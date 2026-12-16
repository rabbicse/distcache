// Comparing runs: the metrics a summary row carries, their medians over
// repeats, and the cell-by-cell comparison of two runs with ratios both ways.
package run

import (
	"cmp"
	"math"
	"slices"
	"strconv"
)

// metric is one number a SummaryRow can carry. name is the metric as
// Medians and Compare key it, in the unit the record stores. csv is the
// test name in the summary CSV ("" leaves it out) and csvScale converts
// the stored value to the unit benchreport expects there: it reads a test
// ending in " ms" as microseconds.
type metric struct {
	name     string
	csv      string
	csvScale float64
	value    func(SummaryRow) float64
	// always records the metric even when it is zero (a measured recall
	// of 0 is a result, not a missing value).
	always func(SummaryRow) bool
}

// metrics returns the metrics of run r, in export order. k is the recall
// depth of a vector scenario. A metric's always marks the rows whose step
// measures it, so a 0 there counts in the medians as the result it is.
func metrics(r *Run) []metric {
	recall := "recall"
	if v := r.Scenario.Vector; v != nil && v.K > 0 {
		recall = "recall@" + strconv.Itoa(v.K)
	}
	// A search or KV row measured its ops even when it is 0 (every
	// request failed); a recall or search row its recall; a search row
	// its error count. KV rows have no error count (redis-benchmark does
	// not report one), so a 0 there is not shown as measured.
	speed := func(s SummaryRow) bool { k := rowKind(r, s); return k == RowSearch || k == RowKV }
	// Latency exists only for replies that succeeded: a repeat where every
	// request failed has none, so its p50 and p99 stay out of the medians
	// instead of counting as 0 µs.
	latency := func(s SummaryRow) bool { return speed(s) && s.Ops > 0 }
	hasRecall := func(s SummaryRow) bool { k := rowKind(r, s); return k == RowSearch || k == RowRecall }
	search := func(s SummaryRow) bool { return rowKind(r, s) == RowSearch }
	return []metric{
		{name: "ops", csv: "ops", csvScale: 1, value: func(s SummaryRow) float64 { return s.Ops }, always: speed},
		{name: "errors", csv: "errors", csvScale: 1, value: func(s SummaryRow) float64 { return float64(s.Errors) }, always: search},
		{name: "p50 us", csv: "p50 ms", csvScale: 1, value: func(s SummaryRow) float64 { return s.P50us }, always: latency},
		{name: "p99 us", csv: "p99 ms", csvScale: 1, value: func(s SummaryRow) float64 { return s.P99us }, always: latency},
		{name: recall, csv: recall, csvScale: 1, value: func(s SummaryRow) float64 { return s.Recall }, always: hasRecall},
		{name: "ingest s", csv: "ingest s", csvScale: 1, value: func(s SummaryRow) float64 { return s.IngestS }},
		{name: "catch-up ms", csv: "catch-up ms", csvScale: 1000, value: func(s SummaryRow) float64 { return s.CatchUpMs }},
		{name: "bytes/vector", csv: "bytes/vector", csvScale: 1, value: func(s SummaryRow) float64 { return s.BytesPerVector }},
		{name: "mem bytes", value: func(s SummaryRow) float64 { return float64(s.MemBytes) }},
		{name: "key mem bytes", value: func(s SummaryRow) float64 { return float64(s.KeyMemBytes) }},
		{name: "container mem bytes", value: func(s SummaryRow) float64 { return float64(s.ContainerMemBytes) }},
	}
}

// has reports whether row s carries metric m: a step fills only the
// fields it measures, so zero means not measured, except where m.always
// says the zero is a result.
func (m metric) has(s SummaryRow) bool {
	return m.value(s) != 0 || (m.always != nil && m.always(s))
}

// MetricNames returns the names of the metrics a summary row of r can
// carry, in export order, as Medians and Repeats key them: "ops", "errors", "p50 us",
// "p99 us", "recall@<k>" (or "recall"), "ingest s", "catch-up ms",
// "bytes/vector", "mem bytes", "key mem bytes", "container mem bytes".
func MetricNames(r *Run) []string {
	ms := metrics(r)
	names := make([]string, len(ms))
	for i, m := range ms {
		names[i] = m.name
	}
	return names
}

// Repeats returns, for every step, metric and target of r, the measured
// values in repeat order, keyed by [step, metric, target] as Medians is.
func Repeats(r *Run) map[[3]string][]float64 {
	rows := slices.Clone(r.Summary)
	slices.SortStableFunc(rows, func(x, y SummaryRow) int { return cmp.Compare(x.Repeat, y.Repeat) })
	vals := map[[3]string][]float64{}
	for _, m := range metrics(r) {
		for _, s := range rows {
			if m.has(s) {
				k := [3]string{s.Step, m.name, s.Target}
				vals[k] = append(vals[k], m.value(s))
			}
		}
	}
	return vals
}

// Medians returns, for every step, metric and target of r, the median of
// the values over the repeats, keyed by [step, metric, target]. With an
// even number of repeats it is the mean of the middle two.
func Medians(r *Run) map[[3]string]float64 {
	vals := Repeats(r)
	out := make(map[[3]string]float64, len(vals))
	for k, v := range vals {
		out[k] = median(v)
	}
	return out
}

// median returns the median of v (not empty); v is sorted in place.
func median(v []float64) float64 {
	slices.Sort(v)
	n := len(v)
	if n%2 == 1 {
		return v[n/2]
	}
	return (v[n/2-1] + v[n/2]) / 2
}

// Cell is one compared number: the medians of a step, metric and target
// in run A and run B. HasA or HasB is false when that run has no such cell.
type Cell struct {
	Step, Metric, Target string
	A, B                 float64
	HasA, HasB           bool
}

// Ratio returns B/A and A/B, computed from the unrounded medians. Both are
// NaN when either side is missing; a zero denominator gives an infinity
// (or NaN for 0/0), as float division does.
func (c Cell) Ratio() (bOverA, aOverB float64) {
	if !c.HasA || !c.HasB {
		return math.NaN(), math.NaN()
	}
	return c.B / c.A, c.A / c.B
}

// Compare lines up the medians of runs a and b, one Cell per step, metric
// and target found in either, sorted by step, metric, then target.
func Compare(a, b *Run) []Cell {
	ma, mb := Medians(a), Medians(b)
	cells := map[[3]string]*Cell{}
	get := func(k [3]string) *Cell {
		c, ok := cells[k]
		if !ok {
			c = &Cell{Step: k[0], Metric: k[1], Target: k[2]}
			cells[k] = c
		}
		return c
	}
	for k, v := range ma {
		c := get(k)
		c.A, c.HasA = v, true
	}
	for k, v := range mb {
		c := get(k)
		c.B, c.HasB = v, true
	}
	out := make([]Cell, 0, len(cells))
	for _, c := range cells {
		out = append(out, *c)
	}
	slices.SortFunc(out, func(x, y Cell) int {
		return cmp.Or(cmp.Compare(x.Step, y.Step), cmp.Compare(x.Metric, y.Metric), cmp.Compare(x.Target, y.Target))
	})
	return out
}
