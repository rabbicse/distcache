// Package rbench drives redis-benchmark for the lab's key-value scenario:
// it builds the command line for one load cell and parses the CSV summary
// redis-benchmark prints with --csv. The default cells are the first three
// of scripts/bench-compare.sh, so lab results line up with that script's.
package rbench

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

// KVTest is one redis-benchmark load cell: Clients connections, each
// pipelining Pipeline requests, Requests in total over Keyspace random keys,
// running each of Commands (redis-benchmark -t names) in turn. ValueSize is
// the value size in bytes; 0 keeps redis-benchmark's default.
type KVTest struct {
	Name      string   `json:"name"`
	Clients   int      `json:"clients"`
	Pipeline  int      `json:"pipeline"`
	Requests  int      `json:"requests"`
	Keyspace  int      `json:"keyspace"`
	ValueSize int      `json:"value_size"`
	Commands  []string `json:"commands"`
}

// DefaultKV is the lab's SET/GET load: the first three cells of
// scripts/bench-compare.sh.
var DefaultKV = []KVTest{
	{Name: "P1 c50", Clients: 50, Pipeline: 1, Requests: 600000, Keyspace: 100000, ValueSize: 0, Commands: []string{"set", "get"}},
	{Name: "P16 c50", Clients: 50, Pipeline: 16, Requests: 3000000, Keyspace: 100000, ValueSize: 0, Commands: []string{"set", "get"}},
	{Name: "P16 c500", Clients: 500, Pipeline: 16, Requests: 3000000, Keyspace: 100000, ValueSize: 0, Commands: []string{"set", "get"}},
}

// Args returns the redis-benchmark command line, program name first, that
// runs t against host on port 6379 and prints a CSV summary.
func Args(host string, t KVTest) []string {
	args := []string{
		"redis-benchmark",
		"-h", host,
		"-p", "6379",
		"-c", strconv.Itoa(t.Clients),
		"-P", strconv.Itoa(t.Pipeline),
		"-n", strconv.Itoa(t.Requests),
		"-t", strings.Join(t.Commands, ","),
		"-r", strconv.Itoa(t.Keyspace),
	}
	if t.ValueSize > 0 {
		args = append(args, "-d", strconv.Itoa(t.ValueSize))
	}
	return append(args, "--csv")
}

// Row is one line of redis-benchmark's CSV summary: the test (command)
// name, requests per second and the latency figures in milliseconds, all
// exactly as redis-benchmark printed them.
type Row struct {
	Test  string
	RPS   float64
	AvgMs float64
	MinMs float64
	P50Ms float64
	P95Ms float64
	P99Ms float64
	MaxMs float64
}

// csvHeader is the header line redis-benchmark --csv prints first.
var csvHeader = []string{"test", "rps", "avg_latency_ms", "min_latency_ms", "p50_latency_ms", "p95_latency_ms", "p99_latency_ms", "max_latency_ms"}

// ErrNoHeader is returned by ParseCSV when the input has no redis-benchmark
// CSV header.
var ErrNoHeader = errors.New("rbench: no redis-benchmark CSV header in the output")

// ParseCSV reads redis-benchmark --csv output. Lines before the header (a
// warning, say) are skipped; every record after it must be a full row. A
// missing header is ErrNoHeader.
func ParseCSV(r io.Reader) ([]Row, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	cr.TrimLeadingSpace = true
	var rows []Row
	header := false
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("rbench: %w", err)
		}
		if !header {
			header = slices.Equal(rec, csvHeader)
			continue
		}
		row, err := parseRow(rec)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	if !header {
		return nil, ErrNoHeader
	}
	return rows, nil
}

// parseRow turns one CSV record into a Row.
func parseRow(rec []string) (Row, error) {
	if len(rec) != len(csvHeader) {
		return Row{}, fmt.Errorf("rbench: row %q has %d fields, want %d", strings.Join(rec, ","), len(rec), len(csvHeader))
	}
	row := Row{Test: rec[0]}
	dst := []*float64{&row.RPS, &row.AvgMs, &row.MinMs, &row.P50Ms, &row.P95Ms, &row.P99Ms, &row.MaxMs}
	for i, p := range dst {
		v, err := strconv.ParseFloat(rec[i+1], 64)
		if err != nil {
			return Row{}, fmt.Errorf("rbench: row %q, %s: %w", rec[0], csvHeader[i+1], err)
		}
		*p = v
	}
	return row, nil
}
