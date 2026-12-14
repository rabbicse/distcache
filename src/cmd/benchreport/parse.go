// Parsers for what the benchmark scripts print. One line-based pass reads
// every format, so a Markdown results file that pastes several outputs
// under headings (as bench/results/*.md do) gives one section per table.
//
// Formats, by the line that starts them:
//
//	cell  test | redis | ...         the table bench-compare.sh prints
//	cell,test,variant,value          the per-run CSV bench-compare.sh writes to BENCH_CSV
//	raw: setup,nodes,kind,test,...   the raw lines bench-cluster.sh prints last
//	| server | background | test |   the table bench-slow-command.sh prints
//	| test | DistCache ops/s | ...   a result file of bench.sh (make bench)

package main

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Report is everything read from the inputs.
type Report struct {
	Title    string
	Sections []*Section
}

// parseMode is the kind of table the parser is inside.
type parseMode int

const (
	modeNone parseMode = iota
	modeCompareTable
	modeCompareCSV
	modeCluster
	modeSlow
	modeMatrix
)

// parser reads one input.
type parser struct {
	report  *Report
	source  string
	mode    parseMode
	heading string // the last Markdown heading, the title of the next table
	command string // the last line that ran a bench script
	// meta collects setup lines until a table claims them.
	meta []string
	// csvMeta is the "# key=value" header of a BENCH_CSV file.
	csvMeta map[string]string
	section *Section
	// labels are the variant columns of the bench-compare table being read.
	labels []string
	// matrixGroup is the load of the bench.sh table being read ("P16 c50"),
	// and matrixRedis names its Redis column after the arguments Redis ran with.
	matrixGroup string
	matrixRedis string
	// clusterMedians holds the median lines bench-cluster.sh prints before
	// its raw lines. They are used only when no raw lines follow (results
	// files that kept just the medians), so no run is counted twice.
	clusterMedians [][]string
}

var (
	// headingLine is a Markdown heading.
	headingLine = regexp.MustCompile(`^(#{1,6})\s+(.+)$`)
	// metaLine is one "# key=value" line of a BENCH_CSV header.
	metaLine = regexp.MustCompile(`^#\s?([a-z][a-z0-9_]*)=(.*)$`)
	// setupLine is a line describing the machine: bench.sh's header, or the
	// CPU layout bench-cluster.sh prints on stderr.
	setupLine = regexp.MustCompile(`^(go|uname|cpus|cpu|mem|note|apply args|Redis|Redis arguments):\s+(.+)$`)
	// matrixHeading is bench.sh's heading of one load.
	matrixHeading = regexp.MustCompile(`^pipeline (\d+), clients (\d+)$`)
	// compareHeader starts the table of bench-compare.sh.
	compareHeader = regexp.MustCompile(`^cell\s+test\s*\|`)
	// cellPrefix is the number bench-compare.sh puts before a cell name to
	// order its table; the table strips it, and so does the CSV reader.
	cellPrefix = regexp.MustCompile(`^\d+ `)
	// clusterMedian is one median line of bench-cluster.sh: setup, nodes,
	// kind, test, median and "runs a/b/c".
	clusterMedian = regexp.MustCompile(`^(replicas|replicas-null|apply|sharded)\s+(\d+)\s+(\S+)\s+(.+?)\s+(\S+)\s+runs (\S+)$`)
)

// The header lines of the formats that are not matched by a pattern.
const (
	csvHeader     = "cell,test,variant,value"
	clusterHeader = "raw: setup,nodes,kind,test,rps,p50_ms,p99_ms"
	slowHeader    = "| server | background | test |"
	matrixHeader  = "| test | DistCache ops/s |"
)

// parse reads one input into the report. source names it in the report.
func (r *Report) parse(source string, in io.Reader) error {
	p := &parser{report: r, source: source, matrixRedis: "redis", csvMeta: map[string]string{}}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		p.line(strings.TrimRight(sc.Text(), "\r"))
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if p.mode == modeCompareCSV {
		p.finishCSV()
	}
	p.flushClusterMedians()
	return nil
}

// line handles one input line: a row of the table being read, or else a
// line that starts a table or describes the setup.
func (p *parser) line(raw string) {
	t := strings.TrimSpace(raw)
	if p.mode != modeNone && p.row(raw, t) {
		return
	}
	if p.mode == modeCompareCSV {
		p.finishCSV()
	}
	p.mode = modeNone

	switch {
	case t == "":
	case metaLine.MatchString(t):
		m := metaLine.FindStringSubmatch(t)
		p.csvMeta[m[1]] = m[2]
		p.meta = append(p.meta, m[1]+": "+m[2])
	case headingLine.MatchString(t):
		text := headingLine.FindStringSubmatch(t)[2]
		if m := matrixHeading.FindStringSubmatch(text); m != nil {
			p.matrixGroup = "P" + m[1] + " c" + m[2]
			return
		}
		p.flushClusterMedians()
		p.heading = text
		p.command = ""
	case compareHeader.MatchString(t):
		p.labels = p.labels[:0]
		for _, f := range strings.Split(t, "|")[1:] {
			p.labels = append(p.labels, strings.TrimSpace(f))
		}
		p.startSection("compare", p.titleOr("bench-compare.sh"))
		p.mode = modeCompareTable
	case t == csvHeader:
		title := p.heading
		if title == "" {
			title = csvTitle(p.csvMeta)
		}
		if c := p.csvMeta["command"]; c != "" {
			p.command = c
		}
		p.startSection("compare", title)
		p.mode = modeCompareCSV
	case t == clusterHeader:
		p.clusterMedians = nil // the raw lines that follow have every run
		p.section = nil        // each row finds the section of its setup
		p.mode = modeCluster
	case clusterMedian.MatchString(t):
		p.clusterMedians = append(p.clusterMedians, clusterMedian.FindStringSubmatch(t)[1:])
	case strings.HasPrefix(t, slowHeader):
		p.startSection("slow", p.titleOr("One slow command"))
		p.mode = modeSlow
	case strings.HasPrefix(t, matrixHeader):
		p.startSection("matrix", p.titleOr("bench.sh"))
		p.mode = modeMatrix
	case setupLine.MatchString(t):
		if strings.HasPrefix(t, "Redis arguments:") {
			p.matrixRedis = matrixRedisName(t)
		}
		p.meta = append(p.meta, t)
	case strings.Contains(t, "bench-compare.sh") || strings.Contains(t, "bench-cluster.sh") ||
		strings.Contains(t, "bench-slow-command.sh") || strings.Contains(t, "bench.sh"):
		p.command = strings.TrimPrefix(t, "$ ")
	}
}

// row parses t as a row of the current table and reports whether it was one.
func (p *parser) row(raw, t string) bool {
	switch p.mode {
	case modeCompareTable:
		return p.compareRow(raw)
	case modeCompareCSV:
		return p.csvRow(t)
	case modeCluster:
		return p.clusterRow(t)
	case modeSlow:
		return isSeparator(t) || p.slowRow(t)
	case modeMatrix:
		return isSeparator(t) || p.matrixRow(t)
	}
	return false
}

// titleOr is the title of a table found now: the heading above it, else the
// command that produced it, else fallback.
func (p *parser) titleOr(fallback string) string {
	switch {
	case p.heading != "":
		return p.heading
	case p.command != "":
		return p.command
	}
	return fallback
}

// startSection makes the section the next rows go to (see Report.section).
func (p *parser) startSection(kind, title string) {
	p.section = p.report.section(kind, title, p.command, p.source)
	p.section.addMeta(p.meta)
	p.meta = nil
}

// section returns the section for a table of that kind and title produced by
// command, creating it. A section with the same kind and title, from this
// input or an earlier one, is reused unless both name different commands,
// so several runs of one script pool their runs while the different
// commands under one heading (bench/results files do this) stay apart. A
// second section under one title is titled with its command too.
func (r *Report) section(kind, title, command, source string) *Section {
	taken := false
	for _, s := range r.Sections {
		if s.Kind != kind || s.baseTitle != title {
			continue
		}
		taken = true
		if s.Command != "" && command != "" && s.Command != command {
			continue
		}
		if s.Command == "" {
			s.Command = command
		}
		if !slices.Contains(s.Sources, source) {
			s.Sources = append(s.Sources, source)
		}
		return s
	}
	display := title
	if taken {
		display = title + ": " + command
	}
	s := &Section{Kind: kind, Title: display, baseTitle: title, Command: command, Sources: []string{source}}
	r.Sections = append(r.Sections, s)
	return s
}

// isSeparator reports whether t is the line under a Markdown table header.
func isSeparator(t string) bool {
	return strings.HasPrefix(t, "|-") || strings.HasPrefix(t, "|:") || strings.HasPrefix(t, "| -")
}

// markdownCells splits a Markdown table row into its trimmed cells.
func markdownCells(t string) []string {
	t = strings.TrimSuffix(strings.TrimPrefix(t, "|"), "|")
	cells := strings.Split(t, "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}

// unitOf returns the unit of a bench-compare row from its cell and test.
func unitOf(group, test string) Unit {
	switch {
	case strings.HasSuffix(test, " ms"):
		return unitMs
	case group == "peak memory" || test == "MB":
		return unitMB
	}
	return unitKOps
}

// compareRow parses one line of the bench-compare.sh table:
//
//	P16 c50            get   |  1036 1.00x (1031/1036/1043) |  1642 1.59x (...)
//
// The first column is the cell name padded to 18 characters and the test
// padded to 9; each variant column is the median in thousands, the ratio to
// the first variant and every run.
func (p *parser) compareRow(raw string) bool {
	parts := strings.Split(raw, "|")
	if len(parts) != len(p.labels)+1 || p.section == nil {
		return false
	}
	group, test := splitCellTest(parts[0])
	if group == "" || test == "" {
		return false
	}
	u := unitOf(group, test)
	seen := false
	for i, label := range p.labels {
		runs, ok := parseCompareCell(parts[i+1])
		if !ok {
			continue
		}
		for _, v := range runs {
			p.section.add(group, test, label, u, v, "")
		}
		seen = true
	}
	return seen
}

// splitCellTest splits the first column of a bench-compare row. The script
// pads the cell name to 18 characters; a longer name pushes the test right,
// and then the test is taken to be the last word.
func splitCellTest(col string) (group, test string) {
	if len(col) > 18 && col[18] == ' ' {
		return strings.TrimSpace(col[:18]), strings.TrimSpace(col[18:])
	}
	f := strings.Fields(col)
	if len(f) < 2 {
		return "", ""
	}
	return strings.Join(f[:len(f)-1], " "), f[len(f)-1]
}

// parseCompareCell reads "1036 1.59x (1031/1036/1043)" into its runs. A cell
// without runs (an older script) gives its median as the one run; a variant
// that did not run the row ("0 0.00x ()") is not ok.
func parseCompareCell(cell string) ([]float64, bool) {
	cell = strings.TrimSpace(cell)
	medianText, rest, _ := strings.Cut(cell, " ")
	median, err := strconv.ParseFloat(medianText, 64)
	if err != nil {
		return nil, false
	}
	var runs []float64
	if open := strings.IndexByte(rest, '('); open >= 0 {
		inner := strings.TrimSuffix(strings.TrimSpace(rest[open+1:]), ")")
		for _, f := range strings.Split(inner, "/") {
			if v, err := strconv.ParseFloat(strings.TrimSpace(f), 64); err == nil {
				runs = append(runs, v)
			}
		}
	}
	if len(runs) == 0 {
		if median == 0 {
			return nil, false
		}
		runs = []float64{median}
	}
	return runs, true
}

// csvRow parses one run of the BENCH_CSV file: the numbered cell, the test,
// the variant and the raw value (operations per second, microseconds for a
// "p99 ms" row, kilobytes for the memory row). Like the script's table it
// divides by 1000.
func (p *parser) csvRow(t string) bool {
	f := strings.Split(t, ",")
	if len(f) != 4 {
		return false
	}
	v, err := strconv.ParseFloat(f[3], 64)
	if err != nil {
		return false
	}
	group := cellPrefix.ReplaceAllString(f[0], "")
	p.section.add(group, f[1], f[2], unitOf(group, f[1]), v/1000, f[0])
	return true
}

// finishCSV orders the rows of a CSV section as the script's table does:
// the CSV is in run order, the table sorted by numbered cell, then test.
func (p *parser) finishCSV() {
	if p.section == nil {
		return
	}
	slices.SortStableFunc(p.section.Rows, func(a, b *Row) int {
		if a.sortKey == "" || b.sortKey == "" {
			return 0
		}
		if c := strings.Compare(a.sortKey, b.sortKey); c != 0 {
			return c
		}
		return strings.Compare(a.Test, b.Test)
	})
}

// csvTitle names a BENCH_CSV section after the loads it ran.
func csvTitle(meta map[string]string) string {
	load := "Default loads"
	switch {
	case meta["conns"] != "":
		load = meta["conns"] + " clients"
	case meta["ops"] != "":
		load = "PING, INCR and list commands"
	case meta["cmds"] != "":
		load = "Other commands"
	case meta["sizes"] != "":
		load = "Larger values"
	}
	if a := meta["aof"]; a != "" && a != "off" {
		return load + ", append-only file (appendfsync " + a + ")"
	}
	return load + ", persistence off"
}

// clusterRow parses one raw line of bench-cluster.sh:
//
//	setup,nodes,kind,test,rps,p50_ms,p99_ms
//
// Each setup (replicas, replicas-null, apply, sharded) gets a section of its
// own. In the sharded setup the node count is part of the variant (Redis
// Cluster with 3 or 5 masters); elsewhere it is the load.
func (p *parser) clusterRow(t string) bool {
	f := strings.Split(t, ",")
	if len(f) != 7 {
		return false
	}
	setup, kind, test := f[0], f[2], f[3]
	nodes, err := strconv.Atoi(f[1])
	if err != nil {
		return false
	}
	title := clusterTitle(setup)
	if p.heading != "" {
		title = p.heading + ": " + title
	}
	sec := p.report.section("cluster", title, p.command, p.source)
	sec.addMeta(p.meta)

	group, series := fmt.Sprintf("%d nodes", nodes), kind
	if nodes == 1 {
		group = "1 node"
	}
	switch setup {
	case "sharded":
		group = ""
		if nodes > 1 {
			series = fmt.Sprintf("%s %d", kind, nodes)
		}
	case "apply":
		group = ""
	}
	// A catch-up that timed out reads "timeout": the row exists, the run
	// has no number.
	if v, err := strconv.ParseFloat(f[4], 64); err == nil {
		if test == "catch-up ms" {
			sec.add(group, test, series, unitMs, v, "")
		} else {
			sec.add(group, test, series, unitKOps, v/1000, "")
		}
	}
	if v, err := strconv.ParseFloat(f[6], 64); err == nil {
		sec.add(group, test+" p99 ms", series, unitMs, v, "")
	}
	return true
}

// flushClusterMedians records the median lines of bench-cluster.sh that no
// raw lines replaced, each run of their "runs" list as one raw line.
func (p *parser) flushClusterMedians() {
	pending := p.clusterMedians
	p.clusterMedians = nil
	for _, m := range pending {
		setup, nodes, kind, test, runs := m[0], m[1], m[2], m[3], m[5]
		for _, v := range strings.Split(runs, "/") {
			p.clusterRow(strings.Join([]string{setup, nodes, kind, test, v, "", ""}, ","))
		}
	}
}

// clusterTitle describes one setup of bench-cluster.sh.
func clusterTitle(setup string) string {
	switch setup {
	case "replicas":
		return "One master with replicas"
	case "replicas-null":
		return "One master feeding null replicas"
	case "apply":
		return "Replica applying a streamed SET load"
	case "sharded":
		return "One node against Redis Cluster"
	}
	return setup
}

// slowRow parses one row of bench-slow-command.sh:
//
//	| DistCache | slow command loop | get | 185772 | 230 | 410 |
//
// Throughput becomes thousands per second and the latencies milliseconds.
func (p *parser) slowRow(t string) bool {
	c := markdownCells(t)
	if len(c) != 6 {
		return false
	}
	ops, err1 := strconv.ParseFloat(c[3], 64)
	p50, err2 := strconv.ParseFloat(c[4], 64)
	p99, err3 := strconv.ParseFloat(c[5], 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return false
	}
	server, background, test := c[0], c[1], c[2]
	p.section.add(background, test, server, unitKOps, ops/1000, "")
	p.section.add(background, test+" p50 ms", server, unitMs, p50/1000, "")
	p.section.add(background, test+" p99 ms", server, unitMs, p99/1000, "")
	return true
}

// matrixRow parses one row of a bench.sh result file:
//
//	| set | 203000 | 158000 | 1.28 | 220 | 900 |
//
// Only throughput is kept: the latency columns are DistCache's alone.
func (p *parser) matrixRow(t string) bool {
	c := markdownCells(t)
	if len(c) != 6 {
		return false
	}
	dc, err := strconv.ParseFloat(c[1], 64)
	if err != nil {
		return false
	}
	p.section.add(p.matrixGroup, c[0], "DistCache", unitKOps, dc/1000, "")
	if rd, err := strconv.ParseFloat(c[2], 64); err == nil {
		p.section.add(p.matrixGroup, c[0], p.matrixRedis, unitKOps, rd/1000, "")
	}
	return true
}

// matrixRedisName names the Redis column of a bench.sh file after the
// "Redis arguments:" line: redis-io for --io-threads 4, the arguments
// themselves for anything else unusual.
func matrixRedisName(line string) string {
	args := strings.TrimSpace(strings.TrimPrefix(line, "Redis arguments:"))
	args = strings.TrimSpace(strings.TrimPrefix(args, `--save "" --appendonly no`))
	switch {
	case args == "":
		return "redis"
	case args == "--io-threads 4":
		return "redis-io"
	}
	return "redis " + args
}
