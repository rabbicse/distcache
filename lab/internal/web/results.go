// The Results pages: the history of stored runs, the detail of one run
// with its setup and the medians of every step, the comparison of two runs
// with ratios both ways, and the JSON and CSV exports. Numbers are shown as
// stored: display formatting never hides a digit that changes the meaning
// (each cell's title holds the exact value), no cell is coloured as better
// or worse, and every speed number of a vector run has its recall beside it.

package web

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/lab/internal/run"
)

// resultsData is what results.html renders.
type resultsData struct {
	Runs []resultRow
	// A and B are the runs checked for comparison at first: the second
	// newest and the newest.
	A, B string
}

// resultRow is one run in the history table.
type resultRow struct {
	ID       string
	Date     string
	Scenario string
	Topology string
	Targets  []string
	Status   string
	Running  bool
}

// handleResults shows the history of stored runs, newest first.
func (s *server) handleResults(w http.ResponseWriter, r *http.Request) {
	runs, err := s.d.Store.List()
	if err != nil {
		s.message(w, http.StatusInternalServerError, "Results", "The stored runs could not be read: "+err.Error())
		return
	}
	var d resultsData
	for _, rec := range runs {
		row := resultRow{
			ID:       rec.ID,
			Date:     rec.Created.Format("2006-01-02 15:04:05 MST"),
			Scenario: scenarioName(rec),
			Topology: string(rec.Topology),
			Status:   rec.Status,
			Running:  rec.Status == run.StatusRunning,
		}
		for _, t := range rec.Targets {
			row.Targets = append(row.Targets, t.Label)
		}
		d.Runs = append(d.Runs, row)
	}
	if len(d.Runs) > 0 {
		d.B = d.Runs[0].ID
	}
	if len(d.Runs) > 1 {
		d.A = d.Runs[1].ID
	}
	s.render(w, "results", http.StatusOK, s.newPage("Results", "results", d))
}

// scenarioName is the short name of a run's scenario: "vector <dataset>
// n=<n>" or "kv".
func scenarioName(r *run.Run) string {
	if v := r.Scenario.Vector; v != nil {
		n := "all"
		if v.N > 0 {
			n = strconv.Itoa(v.N)
		}
		return "vector " + v.Dataset + " n=" + n
	}
	if r.Scenario.Kind == "" {
		return "-"
	}
	return r.Scenario.Kind
}

// numCell is one displayed number: Text as formatted, Exact the stored
// value in the same unit (the cell's title), and for a median the values
// of the repeats it was taken over. Missing marks a cell with no value.
type numCell struct {
	Text    string
	Exact   string
	Repeats string
	Missing bool
	// Recall is the recall beside a speed number of a vector run, "" when
	// there is none; RecallName names it ("recall@10").
	Recall, RecallName string
}

// column is one metric column of a step table.
type column struct {
	Metric string // as run.Medians keys it
	Header string // as shown
}

// stepRow is one target in a step table.
type stepRow struct {
	Target string
	Cells  []numCell
}

// stepTable is the medians of one step: a row per target, a column per
// metric the step carries.
type stepTable struct {
	Step    string
	Columns []column
	Rows    []stepRow
}

// detailData is what detail.html renders.
type detailData struct {
	Run      *run.Run
	Scenario string
	// ServerCPUs is the server CPU sets of the targets, distinct, in order.
	ServerCPUs string
	Truth      string // vector only: the ground truth recall is measured against
	Agreement  string // vector only: agreement with the dataset's own truth
	Running    bool
	Steps      []stepTable
}

// handleDetail shows one run: its setup, a median table per step with the
// values of every repeat, the exports and the commands.
func (s *server) handleDetail(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.loadRun(w, r)
	if !ok {
		return
	}
	d := detailData{
		Run:        rec,
		Scenario:   scenarioName(rec),
		ServerCPUs: serverCPUs(rec),
		Running:    rec.Status == run.StatusRunning,
		Steps:      stepTables(rec),
	}
	if v := rec.Scenario.Vector; v != nil {
		d.Truth = v.Truth
		if d.Truth == "" {
			d.Truth = "not recorded"
		}
		d.Agreement = "not measured (the dataset ships no ground truth)"
		if v.ShippedAgreement != 0 {
			d.Agreement = formatMinDecimals(v.ShippedAgreement, 3)
		}
	}
	s.render(w, "detail", http.StatusOK, s.newPage("Run "+rec.ID, "results", d))
}

// serverCPUs returns the distinct server CPU sets of r's targets.
func serverCPUs(r *run.Run) string {
	var sets []string
	for _, t := range r.Targets {
		if t.ServerCPUs != "" && !slices.Contains(sets, t.ServerCPUs) {
			sets = append(sets, t.ServerCPUs)
		}
	}
	return strings.Join(sets, ", ")
}

// stepTables builds the median tables of r: steps in the order they were
// first measured, targets in the run's order (then any other label found
// in the summary), and per step only the metrics some target carries.
func stepTables(r *run.Run) []stepTable {
	medians, repeats := run.Medians(r), run.Repeats(r)
	var steps, targets []string
	for _, t := range r.Targets {
		targets = append(targets, t.Label)
	}
	for _, row := range r.Summary {
		if !slices.Contains(steps, row.Step) {
			steps = append(steps, row.Step)
		}
		if !slices.Contains(targets, row.Target) {
			targets = append(targets, row.Target)
		}
	}
	names := run.MetricNames(r)
	var tables []stepTable
	for _, step := range steps {
		st := stepTable{Step: step}
		for _, m := range names {
			for _, t := range targets {
				if _, ok := medians[[3]string{step, m, t}]; ok {
					st.Columns = append(st.Columns, column{Metric: m, Header: metricHeader(m)})
					break
				}
			}
		}
		for _, t := range targets {
			row := stepRow{Target: t}
			measured := false
			for _, c := range st.Columns {
				k := [3]string{step, c.Metric, t}
				v, ok := medians[k]
				if !ok {
					row.Cells = append(row.Cells, numCell{Text: "—", Missing: true})
					continue
				}
				measured = true
				cell := metricCell(c.Metric, v)
				if vals := repeats[k]; len(vals) > 1 {
					parts := make([]string, len(vals))
					for i, x := range vals {
						parts[i] = metricCell(c.Metric, x).Text
					}
					cell.Repeats = strings.Join(parts, " / ")
				}
				row.Cells = append(row.Cells, cell)
			}
			if measured {
				st.Rows = append(st.Rows, row)
			}
		}
		tables = append(tables, st)
	}
	return tables
}

// compareData is what compare.html renders.
type compareData struct {
	A, B  *run.Run
	Diffs []string
	Rows  []compareRow
}

// compareRow is one compared cell: the medians of A and B and the ratios
// both ways.
type compareRow struct {
	Step, Metric, Target string
	A, B                 numCell
	BOverA, AOverB       numCell
}

// handleCompare compares run a with run b: one row per step, metric and
// target in either, ratios both ways, and a note listing every way the two
// setups differ.
func (s *server) handleCompare(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ida, idb := q.Get("a"), q.Get("b")
	if ida == "" || idb == "" {
		s.message(w, http.StatusNotFound, "Compare", "Pick a run A and a run B on the Results page to compare them.")
		return
	}
	a, err := s.d.Store.Load(ida)
	if err != nil {
		s.message(w, http.StatusNotFound, "Not found", "There is no stored run "+ida+".")
		return
	}
	b, err := s.d.Store.Load(idb)
	if err != nil {
		s.message(w, http.StatusNotFound, "Not found", "There is no stored run "+idb+".")
		return
	}
	d := compareData{A: a, B: b, Diffs: differences(a, b)}
	ma, mb := run.Medians(a), run.Medians(b)
	recallA, recallB := recallName(a), recallName(b)
	for _, c := range run.Compare(a, b) {
		row := compareRow{Step: c.Step, Metric: metricHeader(c.Metric), Target: c.Target}
		row.A, row.B = numCell{Text: "—", Missing: true}, numCell{Text: "—", Missing: true}
		if c.HasA {
			row.A = metricCell(c.Metric, c.A)
			addRecall(&row.A, a, ma, recallA, c)
		}
		if c.HasB {
			row.B = metricCell(c.Metric, c.B)
			addRecall(&row.B, b, mb, recallB, c)
		}
		ba, ab := c.Ratio()
		row.BOverA, row.AOverB = ratioCell(ba), ratioCell(ab)
		d.Rows = append(d.Rows, row)
	}
	s.render(w, "compare", http.StatusOK, s.newPage("Compare "+a.ID+" with "+b.ID, "results", d))
}

// recallName returns the recall metric of a vector run ("recall@10"), ""
// for any other run.
func recallName(r *run.Run) string {
	if r.Scenario.Vector == nil {
		return ""
	}
	for _, m := range run.MetricNames(r) {
		if strings.HasPrefix(m, "recall") {
			return m
		}
	}
	return ""
}

// speedMetrics are the metrics that measure speed: in a vector run each is
// shown with the recall it was measured at.
var speedMetrics = []string{"ops", "p50 us", "p99 us"}

// addRecall puts the recall of c's step and target in run r beside a speed
// cell of a vector run.
func addRecall(cell *numCell, r *run.Run, medians map[[3]string]float64, name string, c run.Cell) {
	if name == "" || !slices.Contains(speedMetrics, c.Metric) {
		return
	}
	if v, ok := medians[[3]string{c.Step, name, c.Target}]; ok {
		cell.Recall, cell.RecallName = formatMinDecimals(v, 3), name
	}
}

// differences lists every way the setups of a and b differ in topology,
// scenario parameters, the lab build, the server builds (version, image
// digest, DistCache binaries) and flags of each target both runs have,
// CPU sets or host.
func differences(a, b *run.Run) []string {
	var out []string
	diff := func(what, x, y string) {
		if x != y {
			out = append(out, fmt.Sprintf("%s: A %s, B %s", what, orNone(x), orNone(y)))
		}
	}
	diff("topology differs", string(a.Topology), string(b.Topology))
	diff("scenario differs", a.Scenario.Kind, b.Scenario.Kind)
	if va, vb := a.Scenario.Vector, b.Scenario.Vector; va != nil && vb != nil {
		diff("dataset differs", va.Dataset, vb.Dataset)
		diff("dataset SHA-256 differs", va.DatasetSHA256, vb.DatasetSHA256)
		diff("vector count differs", itoa(va.N), itoa(vb.N))
		diff("dims differ", itoa(va.Dims), itoa(vb.Dims))
		diff("seed differs", strconv.FormatUint(va.Seed, 10), strconv.FormatUint(vb.Seed, 10))
		diff("metric differs", va.Metric, vb.Metric)
		diff("k differs", itoa(va.K), itoa(vb.K))
		diff("quantization differs", va.Quant, vb.Quant)
		diff("M differs", itoa(va.M), itoa(vb.M))
		diff("EF build differs", itoa(va.EFBuild), itoa(vb.EFBuild))
		diff("EF search differs", itoa(va.EFSearch), itoa(vb.EFSearch))
		diff("loaders differ", itoa(va.Loaders), itoa(vb.Loaders))
		diff("truth differs", va.Truth, vb.Truth)
		diff("truth queries differ", itoa(va.TruthQueries), itoa(vb.TruthQueries))
		diff("clients differ", joinInts(va.Clients), joinInts(vb.Clients))
		diff("duration per step differs", itoa(va.DurationS)+"s", itoa(vb.DurationS)+"s")
	}
	if ka, kb := a.Scenario.KV, b.Scenario.KV; ka != nil && kb != nil {
		diff("KV tests differ", kvTests(ka), kvTests(kb))
	}
	diff("repeats differ", itoa(a.Load.Repeats), itoa(b.Load.Repeats))
	diff("load engine differs", a.Load.Engine, b.Load.Engine)
	diff("targets differ", targetLabels(a), targetLabels(b))
	diff("lab version differs", a.LabVersion, b.LabVersion)
	diff("lab git commit differs", a.GitCommit, b.GitCommit)
	for _, ta := range a.Targets {
		i := slices.IndexFunc(b.Targets, func(t run.Target) bool { return t.Label == ta.Label })
		if i < 0 {
			continue
		}
		tb := b.Targets[i]
		diff(ta.Label+": server version differs", ta.Version, tb.Version)
		diff(ta.Label+": image differs", ta.Image, tb.Image)
		diff(ta.Label+": image digest differs", ta.ImageDigest, tb.ImageDigest)
		diff(ta.Label+": DistCache build differs", binBuild(ta), binBuild(tb))
		diff(ta.Label+": server flags differ", strings.Join(ta.Flags, " "), strings.Join(tb.Flags, " "))
	}
	diff("server CPUs differ", serverCPUs(a), serverCPUs(b))
	diff("load CPUs differ", a.Load.LoadCPUs, b.Load.LoadCPUs)
	var ha, hb struct{ name, model, cpus, kernel string }
	if len(a.Hosts) > 0 {
		h := a.Hosts[0]
		ha.name, ha.model, ha.cpus, ha.kernel = h.Name, h.CPUModel, itoa(h.CPUs), h.Kernel
	}
	if len(b.Hosts) > 0 {
		h := b.Hosts[0]
		hb.name, hb.model, hb.cpus, hb.kernel = h.Name, h.CPUModel, itoa(h.CPUs), h.Kernel
	}
	diff("host differs", ha.name, hb.name)
	diff("host CPU model differs", ha.model, hb.model)
	diff("host CPU count differs", ha.cpus, hb.cpus)
	diff("host kernel differs", ha.kernel, hb.kernel)
	return out
}

// binBuild names the DistCache build of t, "sha256:<hash>", or "" for a
// target that ran none.
func binBuild(t run.Target) string {
	if t.BinSHA256 == "" {
		return ""
	}
	return "sha256:" + t.BinSHA256
}

// orNone shows an empty value as "none".
func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// itoa formats n.
func itoa(n int) string { return strconv.Itoa(n) }

// kvTests names the KV tests of p.
func kvTests(p *run.KVParams) string {
	names := make([]string, len(p.Tests))
	for i, t := range p.Tests {
		names[i] = t.Name
	}
	return strings.Join(names, ", ")
}

// targetLabels joins the target labels of r.
func targetLabels(r *run.Run) string {
	labels := make([]string, len(r.Targets))
	for i, t := range r.Targets {
		labels[i] = t.Label
	}
	return strings.Join(labels, ", ")
}

// handleExportJSON sends the whole record as JSON.
func (s *server) handleExportJSON(w http.ResponseWriter, r *http.Request) {
	s.export(w, r, "application/json", ".json", run.WriteJSON)
}

// handleExportCSV sends the summary CSV (the BENCH_CSV format).
func (s *server) handleExportCSV(w http.ResponseWriter, r *http.Request) {
	s.export(w, r, "text/csv; charset=utf-8", ".csv", run.WriteSummaryCSV)
}

// handleSamplesCSV sends the per-second samples as CSV.
func (s *server) handleSamplesCSV(w http.ResponseWriter, r *http.Request) {
	s.export(w, r, "text/csv; charset=utf-8", "-samples.csv", run.WriteSamplesCSV)
}

// export writes the run of the request with write as an attachment named
// <id><suffix>. It writes into a buffer first, so a failure is a clean 500.
func (s *server) export(w http.ResponseWriter, r *http.Request, contentType, suffix string, write func(io.Writer, *run.Run) error) {
	rec, ok := s.loadRun(w, r)
	if !ok {
		return
	}
	var b bytes.Buffer
	if err := write(&b, rec); err != nil {
		http.Error(w, "export failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Disposition", `attachment; filename="`+rec.ID+suffix+`"`)
	w.Write(b.Bytes())
}

// metricHeader is the column heading of metric m: latencies are shown in
// milliseconds.
func metricHeader(m string) string {
	switch m {
	case "ops":
		return "ops/s"
	case "p50 us":
		return "p50 ms"
	case "p99 us":
		return "p99 ms"
	}
	return m
}

// metricCell formats a value of metric m: ops with thousands separators
// and no decimals, latencies (stored in microseconds) as milliseconds with
// at least 3 decimals, recall with at least 3, ingest seconds, catch-up
// milliseconds and bytes per vector with 2, everything else exactly.
// Exact holds the unrounded value in the shown unit.
func metricCell(m string, v float64) numCell {
	switch {
	case m == "ops":
		return numCell{Text: formatOps(v), Exact: formatFloat(v)}
	case m == "p50 us" || m == "p99 us":
		ms := v / 1000
		return numCell{Text: formatMinDecimals(ms, 3), Exact: formatFloat(ms) + " ms"}
	case strings.HasPrefix(m, "recall"):
		return numCell{Text: formatMinDecimals(v, 3), Exact: formatFloat(v)}
	case m == "ingest s" || m == "catch-up ms" || m == "bytes/vector":
		return numCell{Text: formatFixed(v, 2), Exact: formatFloat(v)}
	}
	return numCell{Text: formatMinDecimals(v, 0), Exact: formatFloat(v)}
}

// ratioCell formats a ratio with 2 decimals; a ratio that would show as
// 0.00 but is not zero gets two significant digits instead. A missing side
// (NaN) is "—" and a zero denominator "∞".
func ratioCell(v float64) numCell {
	switch {
	case math.IsNaN(v):
		return numCell{Text: "—", Missing: true}
	case math.IsInf(v, 0):
		return numCell{Text: "∞", Exact: "infinite: the other side is 0"}
	}
	text := strconv.FormatFloat(v, 'f', 2, 64)
	if text == "0.00" && v != 0 {
		text = strconv.FormatFloat(v, 'g', 2, 64)
	}
	return numCell{Text: text, Exact: formatFloat(v)}
}

// formatOps formats an ops count with thousands separators and no
// decimals. A value under 1 that is not zero is shown exactly, since
// rounding would turn it into 0.
func formatOps(v float64) string {
	if v != 0 && math.Abs(v) < 1 {
		return formatFloat(v)
	}
	return groupDigits(strconv.FormatFloat(math.Round(v), 'f', 0, 64))
}

// formatFixed formats v rounded to dec decimals, with thousands separators
// in the whole part. A value that is not zero but would show as zero is
// shown exactly instead.
func formatFixed(v float64, dec int) string {
	s := strconv.FormatFloat(v, 'f', dec, 64)
	if v != 0 && strings.Trim(s, "-0.") == "" {
		return formatFloat(v)
	}
	return groupDigits(s)
}

// formatMinDecimals formats v exactly (every digit it has) with at least
// minDec decimals and thousands separators in the whole part: 0.95 with 3
// is "0.950", 0.9876 stays "0.9876".
func formatMinDecimals(v float64, minDec int) string {
	s := strconv.FormatFloat(v, 'f', -1, 64)
	dec := 0
	if i := strings.IndexByte(s, '.'); i >= 0 {
		dec = len(s) - i - 1
	}
	if dec < minDec {
		s = strconv.FormatFloat(v, 'f', minDec, 64)
	}
	return groupDigits(s)
}

// groupDigits puts a comma between every three digits of the whole part
// of the decimal number s.
func groupDigits(s string) string {
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	whole, frac, hasFrac := strings.Cut(s, ".")
	if len(whole) <= 3 {
		return sign + s
	}
	var b strings.Builder
	b.WriteString(sign)
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if hasFrac {
		b.WriteByte('.')
		b.WriteString(frac)
	}
	return b.String()
}
