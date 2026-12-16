// Exports of a run: the whole record as JSON, the summary as the per-run
// CSV src/cmd/benchreport reads (the BENCH_CSV format of
// scripts/bench-compare.sh) and the per-second samples as CSV. Values are
// written in full precision, exactly as stored.
package run

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

// WriteJSON writes r as indented JSON.
func WriteJSON(w io.Writer, r *Run) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// formatValue writes v in full precision without an exponent, so the
// exported number is the stored one.
func formatValue(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// oneLine keeps a header value on one line.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// distinct returns the non-empty values of v without repeats, in order.
func distinct(v []string) []string {
	var out []string
	for _, s := range v {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// WriteSummaryCSV writes the summary of r in the BENCH_CSV format: "#
// key=value" lines describing the setup (tool, run, date, topology, reps,
// CPU sets, image, host CPU model, CPU count and kernel, one build line
// (with the binaries' hash for DistCache) and one flags line per target,
// warnings), then "cell,test,variant,value" with
// one line per summary row and metric: cell is the step, test the metric,
// variant the target label. As benchreport expects, a test ending in " ms"
// carries microseconds. A step, target or metric containing a comma is an
// error, since the format has no quoting.
func WriteSummaryCSV(w io.Writer, r *Run) error {
	bw := bufio.NewWriter(w)
	meta := func(k, v string) { _, _ = fmt.Fprintf(bw, "# %s=%s\n", k, oneLine(v)) }

	meta("tool", "distcache-lab")
	meta("run", r.ID)
	meta("date", r.Created.UTC().Format(time.RFC3339))
	meta("lab_version", r.LabVersion)
	meta("git_commit", r.GitCommit)
	meta("status", r.Status)
	meta("scenario", r.Scenario.Kind)
	meta("topology", string(r.Topology))
	meta("reps", strconv.Itoa(r.Load.Repeats))
	var serverCPUs, images []string
	for _, t := range r.Targets {
		serverCPUs = append(serverCPUs, t.ServerCPUs)
		images = append(images, t.Image)
	}
	meta("server_cpus", strings.Join(distinct(serverCPUs), " "))
	meta("client_cpus", r.Load.LoadCPUs)
	meta("load_engine", r.Load.Engine)
	meta("image", strings.Join(distinct(images), " "))
	for _, h := range r.Hosts {
		if len(r.Hosts) > 1 {
			meta("host", h.Name)
		}
		meta("cpu", h.CPUModel)
		meta("cpus", strconv.Itoa(h.CPUs))
		meta("kernel", h.Kernel)
	}
	for _, t := range r.Targets {
		build := t.Label + "=" + t.Version
		if t.Image != "" {
			build += " (" + t.Image
			if t.ImageDigest != "" {
				build += "@" + t.ImageDigest
			}
			build += ")"
		}
		if t.BinSHA256 != "" {
			build += " binaries sha256:" + t.BinSHA256
		}
		meta("build", build)
		meta("flags", t.Label+": "+strings.Join(t.Flags, " "))
	}
	for _, warn := range r.Warnings {
		meta("warning", warn)
	}

	_, _ = bw.WriteString("cell,test,variant,value\n")
	ms := metrics(r)
	for _, s := range r.Summary {
		for _, m := range ms {
			if m.csv == "" || !m.has(s) {
				continue
			}
			for _, f := range []string{s.Step, m.csv, s.Target} {
				if strings.ContainsAny(f, ",\r\n") {
					return fmt.Errorf("run: summary CSV: %q contains a comma or line break", f)
				}
			}
			_, _ = fmt.Fprintf(bw, "%s,%s,%s,%s\n", s.Step, m.csv, s.Target, formatValue(m.value(s)*m.csvScale))
		}
	}
	return bw.Flush()
}

// samplesHeader is the header of the samples CSV.
var samplesHeader = []string{"target", "step", "repeat", "second", "clients", "ops", "p50_us", "p99_us", "p999_us", "errors"}

// WriteSamplesCSV writes the per-second samples of r, one line each, under
// the header target,step,repeat,second,clients,ops,p50_us,p99_us,p999_us,errors.
func WriteSamplesCSV(w io.Writer, r *Run) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(samplesHeader); err != nil {
		return err
	}
	i64 := func(v int64) string { return strconv.FormatInt(v, 10) }
	for _, s := range r.Samples {
		rec := []string{
			s.Target, s.Step, strconv.Itoa(s.Repeat), strconv.Itoa(s.Second), strconv.Itoa(s.Clients),
			i64(s.Ops), i64(s.P50us), i64(s.P99us), i64(s.P999us), i64(s.Errors),
		}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}
