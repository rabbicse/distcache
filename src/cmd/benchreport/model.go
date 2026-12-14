// The data a report is built from: sections of rows, each row holding the
// runs every variant (series) measured, and the statistics read off them.

package main

import (
	"slices"
	"strings"
)

// Unit is what a row measures, and which direction is better.
type Unit struct {
	Name        string // short name, used in chart file names
	Label       string // what the numbers are, for titles and captions
	LowerBetter bool   // latency and memory: smaller numbers win
}

// The units the bench scripts report. Every script's table divides by 1000,
// and so does benchreport: operations per second become thousands, the
// microseconds of a p99 become milliseconds and the kilobytes of a peak RSS
// become (decimal) megabytes.
var (
	unitKOps = Unit{Name: "kops", Label: "thousands of operations per second"}
	unitMs   = Unit{Name: "ms", Label: "milliseconds", LowerBetter: true}
	unitMB   = Unit{Name: "mb", Label: "MB of peak server memory", LowerBetter: true}
)

// Cell holds every run one variant measured for one row.
type Cell struct {
	Runs []float64
}

// Median returns the median run. With an even count it takes the lower of
// the two middle runs, as bench-compare.sh and bench-cluster.sh do, so a
// report and the script's own table agree.
func (c *Cell) Median() float64 {
	if c == nil || len(c.Runs) == 0 {
		return 0
	}
	v := slices.Clone(c.Runs)
	slices.Sort(v)
	return v[(len(v)-1)/2]
}

// Spread returns the distance between the slowest and the fastest run as a
// fraction of the median: 0.05 means the runs lie within 5% of it. It is 0
// with fewer than two runs, which says nothing about noise.
func (c *Cell) Spread() float64 {
	if c == nil || len(c.Runs) < 2 {
		return 0
	}
	m := c.Median()
	if m == 0 {
		return 0
	}
	return (slices.Max(c.Runs) - slices.Min(c.Runs)) / m
}

// Row is one load (Group, for example "P16 c50") and test (for example
// "get"), with the cell of every series that measured it.
type Row struct {
	Group string
	Test  string
	Unit  Unit
	// sortKey orders rows read from the per-run CSV the way the script's
	// table orders them (by the numbered cell name, then the test).
	sortKey string
	cells   map[string]*Cell
}

// Cell returns the series' cell, or nil when the series did not run this row.
func (r *Row) Cell(series string) *Cell { return r.cells[series] }

// Label is the row's name in charts: the load and the test.
func (r *Row) Label() string {
	switch {
	case r.Group == "":
		return r.Test
	case r.Test == "":
		return r.Group
	}
	return r.Group + " · " + r.Test
}

// Section is one table of results: one script run, or several runs of the
// same table pooled together.
type Section struct {
	Kind  string // which parser produced it: compare, cluster, slow, matrix
	Title string
	// baseTitle is the heading the section was found under; Title adds the
	// command when two sections share one heading.
	baseTitle string
	Command   string   // the command line that produced it, when the input shows it
	Meta      []string // setup lines ("cpu: ...", "reps: 3"), in input order
	Sources   []string // input files
	Series    []string // variants in the order they first appeared
	Rows      []*Row
	index     map[string]*Row
}

// add records one run of series on the row (group, test), creating both as
// needed.
func (s *Section) add(group, test, series string, u Unit, value float64, sortKey string) {
	if s.index == nil {
		s.index = map[string]*Row{}
	}
	key := group + "\x00" + test
	row := s.index[key]
	if row == nil {
		row = &Row{Group: group, Test: test, Unit: u, sortKey: sortKey, cells: map[string]*Cell{}}
		s.index[key] = row
		s.Rows = append(s.Rows, row)
	}
	cell := row.cells[series]
	if cell == nil {
		cell = &Cell{}
		row.cells[series] = cell
	}
	cell.Runs = append(cell.Runs, value)
	if !slices.Contains(s.Series, series) {
		s.Series = append(s.Series, series)
	}
}

// addMeta appends setup lines that the section does not have yet.
func (s *Section) addMeta(lines []string) {
	for _, l := range lines {
		if !slices.Contains(s.Meta, l) {
			s.Meta = append(s.Meta, l)
		}
	}
}

// units returns the units of the section's rows in order of first use.
func (s *Section) units() []Unit {
	var out []Unit
	for _, r := range s.Rows {
		if !slices.Contains(out, r.Unit) {
			out = append(out, r.Unit)
		}
	}
	return out
}

// maxRuns returns the most runs any cell of the section has.
func (s *Section) maxRuns() int {
	n := 0
	for _, r := range s.Rows {
		for _, c := range r.cells {
			n = max(n, len(c.Runs))
		}
	}
	return n
}

// isRedis reports whether a series is a Redis variant rather than a DistCache
// build. The scripts name Redis variants redis, redis-io and redis-cluster.
func isRedis(series string) bool {
	return strings.HasPrefix(strings.ToLower(series), "redis")
}

// displayName turns a script's variant label into the name a reader expects.
// DistCache builds keep the label they were given (old, new, a commit).
func displayName(series string) string {
	lower := strings.ToLower(series)
	switch lower {
	case "redis":
		return "Redis"
	case "redis-io":
		return "Redis io-threads 4"
	case "distcache":
		return "DistCache"
	}
	if n, ok := strings.CutPrefix(lower, "redis-cluster "); ok {
		return "Redis Cluster, " + n + " masters"
	}
	return series
}

// primarySeries is the DistCache build the report is about: the last
// non-Redis series, because bench-compare.sh is run as "old=... new=..."
// with the build under test last. With no DistCache series it is "".
func primarySeries(series []string) string {
	for i := len(series) - 1; i >= 0; i-- {
		if !isRedis(series[i]) {
			return series[i]
		}
	}
	return ""
}

// baselineSeries is the series ratios and verdicts compare against: the one
// asked for when the section has it, else Redis with I/O threads (the
// strongest Redis setup the scripts run), else default Redis, else the
// first series that is not the primary one.
func baselineSeries(series []string, want, primary string) string {
	for _, cand := range []string{want, "redis-io", "redis"} {
		for _, s := range series {
			if cand != "" && strings.EqualFold(s, cand) && s != primary {
				return s
			}
		}
	}
	for _, s := range series {
		if s != primary {
			return s
		}
	}
	return ""
}

// Verdict says how the primary series did against the baseline on one row.
type Verdict int

// The verdicts. Level means the difference is within the level band or
// within the run-to-run spread of either cell, so the data cannot tell the
// two apart.
const (
	VerdictNone Verdict = iota // a cell is missing
	VerdictAhead
	VerdictLevel
	VerdictBehind
)

// String returns the word the report prints for v.
func (v Verdict) String() string {
	switch v {
	case VerdictAhead:
		return "ahead"
	case VerdictLevel:
		return "level"
	case VerdictBehind:
		return "behind"
	}
	return ""
}

// compare returns the ratio of primary to baseline on the row and the
// verdict. For lower-is-better rows a ratio below 1 is ahead. level is the
// smallest difference (a fraction) that counts; a larger run spread widens
// it, so noise is never reported as a win or a loss.
func compare(row *Row, primary, baseline string, level float64) (ratio float64, v Verdict) {
	p, b := row.Cell(primary), row.Cell(baseline)
	if p == nil || b == nil || b.Median() == 0 || p.Median() == 0 {
		return 0, VerdictNone
	}
	ratio = p.Median() / b.Median()
	gain := ratio - 1
	if row.Unit.LowerBetter {
		gain = 1/ratio - 1
	}
	band := max(level, p.Spread(), b.Spread())
	switch {
	case gain > band:
		return ratio, VerdictAhead
	case gain < -band:
		return ratio, VerdictBehind
	}
	return ratio, VerdictLevel
}
