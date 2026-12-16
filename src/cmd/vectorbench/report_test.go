// Tests for INFO parsing, the CSV and JSON records, and percentiles.

package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestServerVersion(t *testing.T) {
	dc := parseInfo("# Server\r\nredis_version:8.4.0\r\ndistcache_version:2.1.0\r\nos:Linux\r\n")
	if got := serverVersion(dc); got != "DistCache 2.1.0 (redis_version 8.4.0)" {
		t.Fatal(got)
	}
	if got := serverVersion(parseInfo("# Server\r\nredis_version:8.4.0\r\n")); got != "Redis 8.4.0" {
		t.Fatal(got)
	}
	if got := serverVersion(parseInfo("")); got != "unknown" {
		t.Fatal(got)
	}
	if got := parseInfo("# Memory\r\nused_memory:123456\r\nx:a:b\r\n"); got["used_memory"] != "123456" || got["x"] != "a:b" {
		t.Fatalf("%v", got)
	}
}

// sampleRun is a filled-in result for the format tests.
func sampleRun() runResult {
	return runResult{
		Server: "Redis 8.4.0", Dataset: "glove-100-angular", N: 1183514, Dim: 100, Quant: "q8",
		M: 16, EFConstruction: 0, EF: 200, Count: 10, Keys: 1, Filter: ".cat == 3, x",
		MixedWritesPct: 5, Clients: 8, Searches: 10000, Writes: 500,
		WallS: 2.5, SearchesPerS: 4000, P50Ms: 1.23456, P99Ms: 4.5, Recall: 0.95123,
		GroundTruth: "file glove-gt.ivecs", IngestS: 321.5, BytesPerVector: 612.25,
	}
}

func TestCSV(t *testing.T) {
	var b bytes.Buffer
	if err := writeCSV(&b, []runResult{sampleRun()}, true); err != nil {
		t.Fatal(err)
	}
	recs, err := csv.NewReader(&b).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || !slices.Equal(recs[0], csvHeader) {
		t.Fatalf("records %v", recs)
	}
	want := []string{
		"Redis 8.4.0", "glove-100-angular", "1183514", "100", "q8", "16", "200", "8", "10000",
		"2.500", "4000.0", "1.235", "4.500", "0.9512", "321.500", "612.2",
		"default", "10", "1", ".cat == 3, x", "5", "500", "file glove-gt.ivecs", "false",
	}
	if !slices.Equal(recs[1], want) {
		t.Fatalf("row\n got %q\nwant %q", recs[1], want)
	}
	if got := strings.Join(csvHeader[:16], ","); got != "server_version,dataset,n,dim,quant,m,ef,clients,searches,wall_s,searches_per_s,p50_ms,p99_ms,recall,ingest_s,bytes_per_vector" {
		t.Fatalf("headline columns %s", got)
	}

	r := sampleRun()
	r.Recall = math.NaN()
	if rec := r.csvRecord(); rec[13] != "n/a" {
		t.Fatalf("NaN recall written as %q", rec[13])
	}
}

func TestAppendCSV(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.csv")
	for range 2 {
		err := appendFile(path, func(w io.Writer, empty bool) error { return writeCSV(w, []runResult{sampleRun()}, empty) })
		if err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(string(data), "\n"); lines != 3 {
		t.Fatalf("%d lines, want header plus two rows:\n%s", lines, data)
	}
}

func TestJSONLines(t *testing.T) {
	r := sampleRun()
	nan := r
	nan.Recall = math.NaN()
	var b bytes.Buffer
	if err := writeJSONLines(&b, []runResult{r, nan}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d lines", len(lines))
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
		t.Fatal(err)
	}
	if m["recall"] != 0.95123 || m["clients"] != float64(8) || m["server"] != "Redis 8.4.0" {
		t.Fatalf("%v", m)
	}
	if err := json.Unmarshal([]byte(lines[1]), &m); err != nil {
		t.Fatal(err)
	}
	if v, ok := m["recall"]; !ok || v != nil {
		t.Fatalf("NaN recall: %v", v)
	}
}

func TestPercentile(t *testing.T) {
	var lat []time.Duration
	for i := 1; i <= 100; i++ {
		lat = append(lat, time.Duration(i)*time.Millisecond)
	}
	if got := percentile(lat, 0.5); got != 50*time.Millisecond {
		t.Fatal(got)
	}
	if got := percentile(lat, 0.99); got != 99*time.Millisecond {
		t.Fatal(got)
	}
	if got := percentile(lat[:1], 0.99); got != time.Millisecond {
		t.Fatal(got)
	}
	if got := percentile(nil, 0.5); got != 0 {
		t.Fatal(got)
	}
}

func TestParseClients(t *testing.T) {
	got, err := parseClients("1, 8,50")
	if err != nil || !slices.Equal(got, []int{1, 8, 50}) {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"", "0", "1,x", "-2"} {
		if _, err := parseClients(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
