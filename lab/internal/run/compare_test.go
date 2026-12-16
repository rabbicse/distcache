// Tests of the medians when a step measured a real zero: a repeat whose
// searches all failed, a KV command at 0 ops/s, a recall of 0.
package run

import (
	"bytes"
	"strings"
	"testing"
)

func TestMedians_AllErrorRepeatCountsAsZero(t *testing.T) {
	r := fixture()
	r.Summary = []SummaryRow{
		{Target: "DistCache", Step: "search c50", Repeat: 1, Kind: RowSearch, Ops: 100, P50us: 200, P99us: 900},
		{Target: "DistCache", Step: "search c50", Repeat: 2, Kind: RowSearch, Errors: 40},
		{Target: "DistCache", Step: "search c50", Repeat: 3, Kind: RowSearch, Ops: 120, P50us: 210, P99us: 950},
	}
	m := Medians(r)
	for metric, want := range map[string]float64{"ops": 100, "p50 us": 205, "p99 us": 925, "errors": 0, "recall@10": 0} {
		got, ok := m[[3]string{"search c50", metric, "DistCache"}]
		if !ok || got != want {
			t.Errorf("median %s = %v (present %v), want %v", metric, got, ok, want)
		}
	}
	if got := Repeats(r)[[3]string{"search c50", "errors", "DistCache"}]; len(got) != 3 || got[1] != 40 {
		t.Errorf("errors per repeat = %v, want [0 40 0]", got)
	}
	if got := Repeats(r)[[3]string{"search c50", "p50 us", "DistCache"}]; len(got) != 2 {
		t.Errorf("p50 per repeat = %v, want the two repeats that had replies", got)
	}
}

func TestMedians_LegacyRowsWithoutKind(t *testing.T) {
	// Records written before rows carried a kind: the step name decides.
	r := fixture()
	r.Summary = []SummaryRow{
		{Target: "DistCache", Step: "search c50", Repeat: 1, Ops: 100},
		{Target: "DistCache", Step: "search c50", Repeat: 2},
		{Target: "DistCache", Step: "search c50", Repeat: 3, Ops: 120},
		{Target: "DistCache", Step: "ingest", Repeat: 1, IngestS: 2},
	}
	m := Medians(r)
	if got := m[[3]string{"search c50", "ops", "DistCache"}]; got != 100 {
		t.Errorf("median ops = %v, want 100", got)
	}
	if _, ok := m[[3]string{"ingest", "ops", "DistCache"}]; ok {
		t.Error("the ingest step carries ops")
	}
	if _, ok := m[[3]string{"ingest", "errors", "DistCache"}]; ok {
		t.Error("the ingest step carries errors")
	}
}

func TestMedians_KVZeroOpsAndNoErrors(t *testing.T) {
	r := fixture()
	r.Scenario = Scenario{Kind: ScenarioKV, KV: &KVParams{}}
	r.Summary = []SummaryRow{
		{Target: "DistCache", Step: "small SET", Repeat: 1, Ops: 50},
		{Target: "DistCache", Step: "small SET", Repeat: 2, Kind: RowKV},
		{Target: "DistCache", Step: "small SET", Repeat: 3, Kind: RowKV, Ops: 70},
	}
	m := Medians(r)
	if got := m[[3]string{"small SET", "ops", "DistCache"}]; got != 50 {
		t.Errorf("median ops = %v, want 50", got)
	}
	if _, ok := m[[3]string{"small SET", "errors", "DistCache"}]; ok {
		t.Error("a KV row reports errors redis-benchmark does not count")
	}
}

func TestMedians_ZeroRecallCounts(t *testing.T) {
	r := fixture()
	r.Summary = []SummaryRow{{Target: "DistCache", Step: "recall", Repeat: 1, Kind: RowRecall}}
	if _, ok := Medians(r)[[3]string{"recall", "recall@10", "DistCache"}]; !ok {
		t.Error("a recall of 0 is dropped")
	}
}

func TestWriteSummaryCSV_Errors(t *testing.T) {
	r := fixture()
	r.Summary = []SummaryRow{{Target: "DistCache", Step: "search c50", Repeat: 1, Kind: RowSearch, Errors: 9}}
	var buf bytes.Buffer
	if err := WriteSummaryCSV(&buf, r); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"search c50,ops,DistCache,0\n", "search c50,errors,DistCache,9\n"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("CSV lacks %q:\n%s", want, buf.String())
		}
	}
	// Nothing succeeded, so there is no latency to report.
	if strings.Contains(buf.String(), "p99 ms") {
		t.Errorf("CSV reports a latency for a repeat with no replies:\n%s", buf.String())
	}
}
