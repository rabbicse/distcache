// This file formats vectorbench's results: the server line from INFO, the
// human table, and the -csv and -json files (one record per run).

package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// parseInfo turns an INFO reply into its field map.
func parseInfo(s string) map[string]string {
	out := map[string]string{}
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			out[k] = v
		}
	}
	return out
}

// serverVersion names the server from its INFO server fields: DistCache
// reports distcache_version next to the redis_version it is compatible with.
func serverVersion(info map[string]string) string {
	if v, ok := info["distcache_version"]; ok {
		return fmt.Sprintf("DistCache %s (redis_version %s)", v, info["redis_version"])
	}
	if v, ok := info["valkey_version"]; ok {
		return "Valkey " + v
	}
	if v, ok := info["redis_version"]; ok {
		return "Redis " + v
	}
	return "unknown"
}

// runResult is one timed search run: one client count of one benchmark.
type runResult struct {
	Server         string  `json:"server"`
	Dataset        string  `json:"dataset"`
	N              int     `json:"n"`
	Dim            int     `json:"dim"`
	Quant          string  `json:"quant"`
	M              int     `json:"m"`               // 0: server default
	EFConstruction int     `json:"ef_construction"` // 0: server default
	EF             int     `json:"ef"`              // 0: server default
	Count          int     `json:"count"`
	Keys           int     `json:"keys"`
	Filter         string  `json:"filter"`
	Truth          bool    `json:"truth"` // VSIM ... TRUTH was sent
	MixedWritesPct int     `json:"mixed_writes_pct"`
	Clients        int     `json:"clients"`
	Searches       int     `json:"searches"`
	Writes         int     `json:"writes"`
	WallS          float64 `json:"wall_s"`
	SearchesPerS   float64 `json:"searches_per_s"`
	P50Ms          float64 `json:"p50_ms"`
	P99Ms          float64 `json:"p99_ms"`
	Recall         float64 `json:"recall"` // NaN when not measured
	GroundTruth    string  `json:"ground_truth"`
	IngestS        float64 `json:"ingest_s"`
	BytesPerVector float64 `json:"bytes_per_vector"`
}

// csvHeader is the -csv column list: the first sixteen are the headline
// numbers, the rest describe the run.
var csvHeader = []string{
	"server_version", "dataset", "n", "dim", "quant", "m", "ef", "clients", "searches",
	"wall_s", "searches_per_s", "p50_ms", "p99_ms", "recall", "ingest_s", "bytes_per_vector",
	"ef_construction", "count", "keys", "filter", "mixed_writes_pct", "writes", "ground_truth", "truth",
}

// optInt formats a VADD/VSIM option value, where 0 means the option was not
// sent and the server default applies.
func optInt(v int) string {
	if v == 0 {
		return "default"
	}
	return strconv.Itoa(v)
}

// fmtFloat formats f with prec decimals, or "n/a" for NaN.
func fmtFloat(f float64, prec int) string {
	if math.IsNaN(f) {
		return "n/a"
	}
	return strconv.FormatFloat(f, 'f', prec, 64)
}

// csvRecord returns r as a row matching csvHeader.
func (r runResult) csvRecord() []string {
	return []string{
		r.Server, r.Dataset, strconv.Itoa(r.N), strconv.Itoa(r.Dim), r.Quant, optInt(r.M), optInt(r.EF),
		strconv.Itoa(r.Clients), strconv.Itoa(r.Searches),
		fmtFloat(r.WallS, 3), fmtFloat(r.SearchesPerS, 1), fmtFloat(r.P50Ms, 3), fmtFloat(r.P99Ms, 3),
		fmtFloat(r.Recall, 4), fmtFloat(r.IngestS, 3), fmtFloat(r.BytesPerVector, 1),
		optInt(r.EFConstruction), strconv.Itoa(r.Count), strconv.Itoa(r.Keys), r.Filter,
		strconv.Itoa(r.MixedWritesPct), strconv.Itoa(r.Writes), r.GroundTruth,
		strconv.FormatBool(r.Truth),
	}
}

// writeCSV writes rows to w, preceded by the header when header is true.
func writeCSV(w io.Writer, rows []runResult, header bool) error {
	cw := csv.NewWriter(w)
	if header {
		if err := cw.Write(csvHeader); err != nil {
			return err
		}
	}
	for _, r := range rows {
		if err := cw.Write(r.csvRecord()); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// appendFile opens path for appending and calls write with whether the
// file was empty, so successive benchmarks build one table.
func appendFile(path string, write func(w io.Writer, empty bool) error) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err == nil {
		err = write(f, st.Size() == 0)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// writeJSONLines writes rows to w as one JSON object per line. NaN, which
// JSON cannot hold, becomes null.
func writeJSONLines(w io.Writer, rows []runResult) error {
	enc := json.NewEncoder(w)
	for _, r := range rows {
		// The outer Recall shadows the embedded one.
		err := enc.Encode(struct {
			runResult
			Recall *float64 `json:"recall"`
		}{runResult: r, Recall: nanToNil(r.Recall)})
		if err != nil {
			return err
		}
	}
	return nil
}

// nanToNil returns nil for NaN, else a pointer to f.
func nanToNil(f float64) *float64 {
	if math.IsNaN(f) {
		return nil
	}
	return &f
}

// percentile returns the p-th quantile (0 < p <= 1) of sorted latencies,
// using the nearest-rank method, or 0 when there are none.
func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Ceil(p*float64(len(sorted)))) - 1
	return sorted[max(0, min(i, len(sorted)-1))]
}

// ms converts d to milliseconds.
func ms(d time.Duration) float64 { return d.Seconds() * 1000 }

// printRunHeader prints the column titles of the search table.
func printRunHeader(w io.Writer, mixed bool) {
	_, _ = fmt.Fprintf(w, "%-8s %10s %8s %12s %9s %9s %6s", "clients", "searches", "wall_s", "searches/s", "p50_ms", "p99_ms", "truth")
	if mixed {
		_, _ = fmt.Fprintf(w, " %8s %10s", "writes", "w_p99_ms")
	}
	_, _ = fmt.Fprintln(w)
}

// printRun prints one row of the search table.
func printRun(w io.Writer, r runResult, mixed bool, writeP99 time.Duration) {
	_, _ = fmt.Fprintf(w, "%-8d %10d %8.2f %12.0f %9.3f %9.3f %6t",
		r.Clients, r.Searches, r.WallS, r.SearchesPerS, r.P50Ms, r.P99Ms, r.Truth)
	if mixed {
		_, _ = fmt.Fprintf(w, " %8d %10.3f", r.Writes, ms(writeP99))
	}
	_, _ = fmt.Fprintln(w)
}

// parseClients parses the -clients list.
func parseClients(s string) ([]int, error) {
	var out []int
	for f := range strings.SplitSeq(s, ",") {
		c, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil || c < 1 {
			return nil, fmt.Errorf("bad client count %q", f)
		}
		out = append(out, c)
	}
	return out, nil
}

// sortedCopy returns a sorted copy of lat.
func sortedCopy(lat []time.Duration) []time.Duration {
	s := slices.Clone(lat)
	slices.Sort(s)
	return s
}
