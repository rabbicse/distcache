// Tests for the parsers, the statistics and the rendered output, on
// excerpts of real script output.

package main

import (
	"encoding/xml"
	"errors"
	"io"
	"math"
	"slices"
	"strings"
	"testing"
)

// parseString parses one input and returns the report.
func parseString(t *testing.T, input string) *Report {
	t.Helper()
	r := &Report{Title: "test"}
	if err := r.parse("input.txt", strings.NewReader(input)); err != nil {
		t.Fatalf("parse: %v", err)
	}
	return r
}

// findRow returns the row (group, test) of the section, failing the test
// when it is missing.
func findRow(t *testing.T, s *Section, group, test string) *Row {
	t.Helper()
	for _, r := range s.Rows {
		if r.Group == group && r.Test == test {
			return r
		}
	}
	t.Fatalf("section %q has no row %q / %q", s.Title, group, test)
	return nil
}

// near reports whether a and b are equal to within a rounding error.
func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

const compareOutput = `## One node, persistence off

` + "```" + `
scripts/bench-compare.sh redis redis-io distcache=c285d5b
built distcache (WORKTREE)
cell               test  | redis                      | redis-io                   | distcache
P1 c50             get   |   155 1.00x (151/155/156)  |   259 1.67x (235/259/265)  |   237 1.53x (229/237/237)
P16 c50 one key    sadd  |   807 1.00x (806/807/827)  |  1150 1.43x (1145/1150/1187) |   993 1.23x (990/993/1007)
P1 c10000          get p99 ms |   164 1.00x (156/164/175)  |   124 0.76x (118/124/127)  |    82 0.50x (70/82/83)
peak memory        MB    |   110 1.00x (106/110/111)  |   184 1.67x (161/184/198)  |   498 4.51x (485/498/506)
` + "```" + `
`

func TestParseCompareTable(t *testing.T) {
	r := parseString(t, compareOutput)
	if len(r.Sections) != 1 {
		t.Fatalf("got %d sections, want 1", len(r.Sections))
	}
	s := r.Sections[0]
	if s.Title != "One node, persistence off" {
		t.Errorf("title %q", s.Title)
	}
	if s.Command != "scripts/bench-compare.sh redis redis-io distcache=c285d5b" {
		t.Errorf("command %q", s.Command)
	}
	if want := []string{"redis", "redis-io", "distcache"}; !slices.Equal(s.Series, want) {
		t.Errorf("series %v, want %v", s.Series, want)
	}
	if len(s.Rows) != 4 {
		t.Fatalf("got %d rows, want 4", len(s.Rows))
	}

	get := findRow(t, s, "P1 c50", "get")
	if got := get.Cell("redis-io").Runs; !slices.Equal(got, []float64{235, 259, 265}) {
		t.Errorf("redis-io runs %v", got)
	}
	if get.Unit != unitKOps {
		t.Errorf("get unit %v", get.Unit)
	}
	if m := get.Cell("distcache").Median(); m != 237 {
		t.Errorf("distcache median %v, want 237", m)
	}

	findRow(t, s, "P16 c50 one key", "sadd")
	p99 := findRow(t, s, "P1 c10000", "get p99 ms")
	if p99.Unit != unitMs || !p99.Unit.LowerBetter {
		t.Errorf("p99 unit %v", p99.Unit)
	}
	mem := findRow(t, s, "peak memory", "MB")
	if mem.Unit != unitMB {
		t.Errorf("memory unit %v", mem.Unit)
	}
	if m := mem.Cell("distcache").Median(); m != 498 {
		t.Errorf("memory median %v, want 498", m)
	}
}

func TestParseCompareCell(t *testing.T) {
	cases := []struct {
		in   string
		runs []float64
		ok   bool
	}{
		{"  1036 1.00x (1031/1036/1043) ", []float64{1031, 1036, 1043}, true},
		{" 155 1.00x", []float64{155}, true}, // no runs: the median stands for one
		{"     0 0.00x ()", nil, false},      // the variant did not run the row
		{" n/a", nil, false},
	}
	for _, c := range cases {
		runs, ok := parseCompareCell(c.in)
		if ok != c.ok || !slices.Equal(runs, c.runs) {
			t.Errorf("parseCompareCell(%q) = %v, %v; want %v, %v", c.in, runs, ok, c.runs, c.ok)
		}
	}
}

func TestSplitCellTest(t *testing.T) {
	cases := []struct{ in, group, test string }{
		{"P1 c50             get   ", "P1 c50", "get"},
		{"P1 c10000          get p99 ms ", "P1 c10000", "get p99 ms"},
		{"P16 c50 one key    zadd  ", "P16 c50 one key", "zadd"},
		// Longer than 18 characters, with no space at index 18: the test
		// is then the last word.
		{"P16 c50 one hot keyset get ", "P16 c50 one hot keyset", "get"},
	}
	for _, c := range cases {
		g, tt := splitCellTest(c.in)
		if g != c.group || tt != c.test {
			t.Errorf("splitCellTest(%q) = %q, %q; want %q, %q", c.in, g, tt, c.group, c.test)
		}
	}
}

const csvOutput = `# tool=bench-compare
# command=scripts/bench-compare.sh redis distcache=WORKTREE
# reps=2
# aof=everysec
# cpu=Intel(R) Core(TM) i7-4790 CPU @ 3.60GHz
cell,test,variant,value
2 P16 c50,set,redis,881000
1 P1 c50,set,redis,146000
1 P1 c50,set,distcache,223000
1 P1 c10000,get p99 ms,distcache,82000
3 peak memory,MB,distcache,498000
2 P16 c50,set,distcache,1466000
1 P1 c50,set,redis,150000
1 P1 c50,set,distcache,219000
`

func TestParseCSV(t *testing.T) {
	r := parseString(t, csvOutput)
	if len(r.Sections) != 1 {
		t.Fatalf("got %d sections, want 1", len(r.Sections))
	}
	s := r.Sections[0]
	if want := "Default loads, append-only file (appendfsync everysec)"; s.Title != want {
		t.Errorf("title %q, want %q", s.Title, want)
	}
	if s.Command != "scripts/bench-compare.sh redis distcache=WORKTREE" {
		t.Errorf("command %q", s.Command)
	}
	if !slices.Contains(s.Meta, "cpu: Intel(R) Core(TM) i7-4790 CPU @ 3.60GHz") {
		t.Errorf("meta %v lacks the cpu", s.Meta)
	}
	// Rows are ordered by the numbered cell, as the script's table is.
	var order []string
	for _, row := range s.Rows {
		order = append(order, row.Label())
	}
	want := []string{"P1 c10000 · get p99 ms", "P1 c50 · set", "P16 c50 · set", "peak memory · MB"}
	if !slices.Equal(order, want) {
		t.Errorf("row order %q, want %q", order, want)
	}
	set := findRow(t, s, "P1 c50", "set")
	if got := set.Cell("distcache").Runs; !slices.Equal(got, []float64{223, 219}) {
		t.Errorf("runs %v, want [223 219] (divided by 1000)", got)
	}
	// Two runs: the lower middle, as the script takes it.
	if m := set.Cell("redis").Median(); m != 146 {
		t.Errorf("median %v, want 146", m)
	}
	if v := findRow(t, s, "P1 c10000", "get p99 ms").Cell("distcache").Median(); v != 82 {
		t.Errorf("p99 %v ms, want 82 (from microseconds)", v)
	}
	if v := findRow(t, s, "peak memory", "MB").Cell("distcache").Median(); v != 498 {
		t.Errorf("memory %v MB, want 498 (from kB)", v)
	}
}

const clusterOutput = `cpus: master/servers 0,1,4,5, replicas 0,1,4,5, client 2,3,6,7, apply 0
replicas  1      distcache      SET P16                      888889   runs 888889/888889/888889
round 1 done
raw: setup,nodes,kind,test,rps,p50_ms,p99_ms
replicas,1,distcache,SET P16,1000000,0.631,3.135
replicas,3,distcache,SET P16,421000,1.2,11.967
replicas,3,redis,SET P16,500000,1.0,6.1
replicas,3,distcache,catch-up ms,6,,
replicas,3,redis,catch-up ms,timeout,,
sharded,1,distcache,GET P16,1333000,0.5,1.1
sharded,3,redis-cluster,GET P16,1712000,0.4,0.9
apply,1,redis,replica-apply SET,1492000,,
`

func TestParseClusterRaw(t *testing.T) {
	r := parseString(t, clusterOutput)
	titles := map[string]*Section{}
	for _, s := range r.Sections {
		titles[s.Title] = s
	}
	rep := titles["One master with replicas"]
	if rep == nil {
		t.Fatalf("no replicas section in %v", r.Sections)
	}
	if !slices.Contains(rep.Meta, "cpus: master/servers 0,1,4,5, replicas 0,1,4,5, client 2,3,6,7, apply 0") {
		t.Errorf("meta %v", rep.Meta)
	}
	// The raw lines replace the median line printed before them.
	one := findRow(t, rep, "1 node", "SET P16")
	if got := one.Cell("distcache").Runs; !slices.Equal(got, []float64{1000}) {
		t.Errorf("runs %v, want only the raw line's [1000]", got)
	}
	if v := findRow(t, rep, "1 node", "SET P16 p99 ms").Cell("distcache").Median(); v != 3.135 {
		t.Errorf("p99 %v", v)
	}
	catch := findRow(t, rep, "3 nodes", "catch-up ms")
	if catch.Unit != unitMs || catch.Cell("distcache").Median() != 6 {
		t.Errorf("catch-up row %+v", catch)
	}
	if catch.Cell("redis") != nil {
		t.Errorf("a timed-out catch-up must have no run")
	}

	sharded := titles["One node against Redis Cluster"]
	if sharded == nil {
		t.Fatal("no sharded section")
	}
	if want := []string{"distcache", "redis-cluster 3"}; !slices.Equal(sharded.Series, want) {
		t.Errorf("sharded series %v, want %v", sharded.Series, want)
	}
	if titles["Replica applying a streamed SET load"] == nil {
		t.Error("no apply section")
	}
}

func TestParseClusterMediansOnly(t *testing.T) {
	r := parseString(t, `# Multi-node
replicas  3      distcache      SET P16                      228467   runs 228337/228467/235100
replicas  3      redis          catch-up ms                       6   runs 6/6/8
sharded   5      redis-cluster  GET P16 c500                1993356   runs 1992032/1993356/1994681
`)
	if len(r.Sections) != 2 {
		t.Fatalf("got %d sections, want 2", len(r.Sections))
	}
	s := r.Sections[0]
	if s.Title != "Multi-node: One master with replicas" {
		t.Errorf("title %q", s.Title)
	}
	set := findRow(t, s, "3 nodes", "SET P16")
	if m := set.Cell("distcache").Median(); !near(m, 228.467) {
		t.Errorf("median %v, want 228.467", m)
	}
	if got := findRow(t, s, "3 nodes", "catch-up ms").Cell("redis").Runs; !slices.Equal(got, []float64{6, 6, 8}) {
		t.Errorf("catch-up runs %v", got)
	}
	if r.Sections[1].Series[0] != "redis-cluster 5" {
		t.Errorf("sharded series %v", r.Sections[1].Series)
	}
}

const slowOutput = `| server | background | test | ops/s | p50 us | p99 us |
|---|---|---|---:|---:|---:|
| DistCache | none | set | 205345 | 200 | 410 |
| DistCache | slow command loop | get | 186684 | 220 | 900 |
| Redis | slow command loop | get | 712 | 69600 | 80000 |
`

func TestParseSlowCommandPooled(t *testing.T) {
	// Two runs of the script in one input pool into one section.
	r := parseString(t, slowOutput+"\n"+slowOutput)
	if len(r.Sections) != 1 {
		t.Fatalf("got %d sections, want 1", len(r.Sections))
	}
	s := r.Sections[0]
	get := findRow(t, s, "slow command loop", "get")
	if got := get.Cell("Redis").Runs; !slices.Equal(got, []float64{0.712, 0.712}) {
		t.Errorf("runs %v", got)
	}
	if v := findRow(t, s, "slow command loop", "get p50 ms").Cell("Redis").Median(); !near(v, 69.6) {
		t.Errorf("p50 %v ms, want 69.6", v)
	}
	if primarySeries(s.Series) != "DistCache" || baselineSeries(s.Series, "", "DistCache") != "Redis" {
		t.Errorf("primary or baseline wrong for %v", s.Series)
	}
}

const matrixOutput = `# DistCache benchmark 2026-11-23

` + "```" + `
cpus: 8
cpu:  Apple M1
` + "```" + `

Redis arguments: --save "" --appendonly no --io-threads 4

## pipeline 1, clients 50

| test | DistCache ops/s | Redis ops/s | ratio | DistCache p50 us | p99 us |
|---|---:|---:|---:|---:|---:|
| set | 203000 | 158000 | 1.28 | 220 | 900 |
| get | 182000 | n/a | n/a | 230 | 950 |

## pipeline 16, clients 500

| test | DistCache ops/s | Redis ops/s | ratio | DistCache p50 us | p99 us |
|---|---:|---:|---:|---:|---:|
| set | 800000 | 922000 | 0.87 | 9000 | 30000 |
`

func TestParseMatrix(t *testing.T) {
	r := parseString(t, matrixOutput)
	if len(r.Sections) != 1 {
		t.Fatalf("got %d sections, want 1", len(r.Sections))
	}
	s := r.Sections[0]
	if s.Title != "DistCache benchmark 2026-11-23" {
		t.Errorf("title %q", s.Title)
	}
	if want := []string{"DistCache", "redis-io"}; !slices.Equal(s.Series, want) {
		t.Errorf("series %v, want %v", s.Series, want)
	}
	if !slices.Contains(s.Meta, "cpu:  Apple M1") {
		t.Errorf("meta %v", s.Meta)
	}
	if v := findRow(t, s, "P1 c50", "set").Cell("redis-io").Median(); v != 158 {
		t.Errorf("redis set %v", v)
	}
	if findRow(t, s, "P1 c50", "get").Cell("redis-io") != nil {
		t.Error("n/a must not become a run")
	}
	findRow(t, s, "P16 c500", "set")
}

func TestSectionsUnderOneHeadingKeepTheirCommands(t *testing.T) {
	table := "cell               test  | redis                      | distcache                 \n" +
		"P1 c50             get   |   155 1.00x (151/155/156)  |   237 1.53x (229/237/237) \n"
	r := parseString(t, "## Full run\n\nscripts/bench-compare.sh redis distcache=HEAD\n"+table+
		"\nOPS=1 scripts/bench-compare.sh redis distcache=HEAD\n"+table)
	if len(r.Sections) != 2 {
		t.Fatalf("got %d sections, want 2", len(r.Sections))
	}
	if r.Sections[0].Title != "Full run" || r.Sections[1].Title != "Full run: OPS=1 scripts/bench-compare.sh redis distcache=HEAD" {
		t.Errorf("titles %q and %q", r.Sections[0].Title, r.Sections[1].Title)
	}
}

func TestMedianAndSpread(t *testing.T) {
	c := &Cell{Runs: []float64{110, 100, 90}}
	if c.Median() != 100 {
		t.Errorf("median %v, want 100", c.Median())
	}
	if !near(c.Spread(), 0.2) {
		t.Errorf("spread %v, want 0.2", c.Spread())
	}
	even := &Cell{Runs: []float64{4, 1, 3, 2}}
	if even.Median() != 2 {
		t.Errorf("even median %v, want the lower middle 2", even.Median())
	}
	if (&Cell{Runs: []float64{5}}).Spread() != 0 {
		t.Error("one run has no spread")
	}
	var none *Cell
	if none.Median() != 0 || none.Spread() != 0 {
		t.Error("a nil cell must read as zero")
	}
}

func TestCompareVerdicts(t *testing.T) {
	row := func(u Unit, dc, base []float64) *Row {
		return &Row{Unit: u, cells: map[string]*Cell{"dc": {Runs: dc}, "redis": {Runs: base}}}
	}
	cases := []struct {
		name string
		row  *Row
		want Verdict
	}{
		{"clearly ahead", row(unitKOps, []float64{120, 121, 122}, []float64{100, 100, 101}), VerdictAhead},
		{"within 2%", row(unitKOps, []float64{101, 101, 101}, []float64{100, 100, 100}), VerdictLevel},
		{"within the spread", row(unitKOps, []float64{90, 110, 108}, []float64{100, 100, 100}), VerdictLevel},
		{"clearly behind", row(unitKOps, []float64{80, 80, 80}, []float64{100, 100, 100}), VerdictBehind},
		{"lower latency is ahead", row(unitMs, []float64{50, 50, 50}, []float64{100, 100, 100}), VerdictAhead},
		{"more memory is behind", row(unitMB, []float64{400}, []float64{100}), VerdictBehind},
	}
	for _, c := range cases {
		if _, v := compare(c.row, "dc", "redis", 0.02); v != c.want {
			t.Errorf("%s: got %v, want %v", c.name, v, c.want)
		}
	}
	missing := &Row{Unit: unitKOps, cells: map[string]*Cell{"dc": {Runs: []float64{1}}}}
	if _, v := compare(missing, "dc", "redis", 0.02); v != VerdictNone {
		t.Errorf("missing baseline: got %v", v)
	}
}

func TestSeriesRoles(t *testing.T) {
	series := []string{"redis", "redis-io", "old", "new"}
	if p := primarySeries(series); p != "new" {
		t.Errorf("primary %q, want the last build", p)
	}
	if b := baselineSeries(series, "", "new"); b != "redis-io" {
		t.Errorf("baseline %q, want redis-io", b)
	}
	if b := baselineSeries(series, "old", "new"); b != "old" {
		t.Errorf("baseline %q, want the one asked for", b)
	}
	if b := baselineSeries([]string{"before", "after"}, "", "after"); b != "before" {
		t.Errorf("baseline %q, want before", b)
	}
	classes := seriesClasses(series)
	want := map[string]string{"redis": "rd", "redis-io": "rdio", "new": "dc1", "old": "dc2"}
	for s, c := range want {
		if classes[s] != c {
			t.Errorf("class of %s is %q, want %q", s, classes[s], c)
		}
	}
}

func TestFormatValue(t *testing.T) {
	cases := map[float64]string{1459: "1,459", 237: "237", 99.975: "100", 82: "82", 12.34: "12.3", 3.14159: "3.14", 0.712: "0.71", 1234567: "1,234,567"}
	for in, want := range cases {
		if got := formatValue(in); got != want {
			t.Errorf("formatValue(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestRenderIsWellFormed(t *testing.T) {
	r := parseString(t, compareOutput+"\n"+slowOutput)
	md, charts := r.render(renderOptions{Level: 0.02, Noisy: 0.05, Inputs: []string{"input.txt"}})
	text := string(md)
	for _, want := range []string{"## Summary", "## One node, persistence off", "| Load | Test |", "<details><summary>Every run</summary>", "chart-01-kops.svg"} {
		if !strings.Contains(text, want) {
			t.Errorf("report lacks %q", want)
		}
	}
	if len(charts) == 0 {
		t.Fatal("no charts")
	}
	for _, c := range charts {
		if !strings.Contains(text, "("+c.Name+")") {
			t.Errorf("report does not link %s", c.Name)
		}
		dec := xml.NewDecoder(strings.NewReader(string(c.SVG)))
		for {
			_, err := dec.Token()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("%s is not well-formed XML: %v", c.Name, err)
			}
		}
		if !strings.Contains(string(c.SVG), "prefers-color-scheme:dark") {
			t.Errorf("%s has no dark-mode colors", c.Name)
		}
	}
}

func TestRunNeedsInput(t *testing.T) {
	var out, errOut strings.Builder
	if err := run(nil, strings.NewReader(""), &out, &errOut); err == nil {
		t.Error("run without inputs must fail")
	}
	dir := t.TempDir()
	if err := run([]string{"-o", dir, "-"}, strings.NewReader("nothing to see\n"), &out, &errOut); err == nil {
		t.Error("run on input without tables must fail")
	}
	if err := run([]string{"-o", dir, "-"}, strings.NewReader(compareOutput), &out, &errOut); err != nil {
		t.Errorf("run: %v", err)
	}
}
