// Tests for the redis-benchmark command line and CSV parser.
package rbench

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestArgs(t *testing.T) {
	got := Args("t", DefaultKV[1])
	want := []string{"redis-benchmark", "-h", "t", "-p", "6379", "-c", "50", "-P", "16", "-n", "3000000", "-t", "set,get", "-r", "100000", "--csv"}
	if !slices.Equal(got, want) {
		t.Fatalf("Args = %q, want %q", got, want)
	}
	kv := DefaultKV[0]
	kv.ValueSize = 512
	got = Args("h", kv)
	if i := slices.Index(got, "-d"); i < 0 || got[i+1] != "512" || got[len(got)-1] != "--csv" {
		t.Fatalf("Args with value size = %q", got)
	}
}

func TestParseCSV(t *testing.T) {
	in := `"test","rps","avg_latency_ms","min_latency_ms","p50_latency_ms","p95_latency_ms","p99_latency_ms","max_latency_ms"
"SET","123456.79","0.215","0.056","0.199","0.311","0.479","2.143"
`
	rows, err := ParseCSV(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	r := rows[0]
	if r.Test != "SET" || r.RPS != 123456.79 || r.P99Ms != 0.479 || r.MaxMs != 2.143 || r.P50Ms != 0.199 {
		t.Fatalf("row = %+v", r)
	}

	_, err = ParseCSV(strings.NewReader(`"SET","123456.79","0.215","0.056","0.199","0.311","0.479","2.143"` + "\n"))
	if !errors.Is(err, ErrNoHeader) {
		t.Fatalf("without header: err = %v, want ErrNoHeader", err)
	}
}
