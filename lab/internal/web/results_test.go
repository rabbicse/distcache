// Tests of the Results pages over a temporary store holding fixture runs:
// the history, the run detail, the exports and the comparison. No Docker
// is needed.
package web

import (
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/labtest"
	"github.com/rabbicse/distcache/lab/internal/run"
)

// fixtureRun is a finished vector run with id: one target pinned to
// serverCPUs, the search step measured over repeats with the given ops
// (recall 0.95, p99 900 us), and an ingest step.
func fixtureRun(id, serverCPUs string, ops ...float64) *run.Run {
	r := &run.Run{
		ID:         id,
		Status:     run.StatusDone,
		Created:    time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC),
		Finished:   time.Date(2026, 12, 16, 10, 5, 0, 0, time.UTC),
		LabVersion: "test",
		GitCommit:  "abc1234",
		Hosts:      []deploy.HostInfo{{Name: "lab-host", CPUModel: "Test CPU", CPUs: 8, Kernel: "6.8.0"}},
		Topology:   deploy.ShapeSingle,
		Targets: []run.Target{{
			Label: "DistCache", Kind: deploy.KindDistCache, Version: "2.1.0", Image: "redis:8.4",
			ImageDigest: "sha256:feedface0123", Flags: []string{"--port", "6379"}, ServerCPUs: serverCPUs,
		}},
		Load: run.Load{Engine: "builtin", LoadCPUs: "4-7", Repeats: len(ops)},
		Scenario: run.Scenario{Kind: run.ScenarioVector, Vector: &run.VectorParams{
			Dataset: "synthetic", N: 1000, Dims: 4, K: 10, Quant: "Q8", M: 16, EFBuild: 200,
			Truth: run.TruthLabCosine, Clients: []int{50}, DurationS: 10,
		}},
		Warnings: []string{"fixture warning"},
		Commands: []string{"docker run --name fixture redis:8.4"},
	}
	for i, o := range ops {
		r.Summary = append(r.Summary,
			run.SummaryRow{Target: "DistCache", Step: "ingest", Repeat: i + 1, IngestS: 1.5},
			run.SummaryRow{Target: "DistCache", Step: "search c50", Repeat: i + 1, Ops: o, P50us: 200, P99us: 900, Recall: 0.95})
	}
	r.Samples = []run.Sample{{Target: "DistCache", Step: "search c50", Repeat: 1, Second: 1, Clients: 50, Ops: 10, P50us: 200, P99us: 900, P999us: 1500}}
	return r
}

// resultsFixture is a UI over a store holding runs.
func resultsFixture(t *testing.T, runs ...*run.Run) *fixture {
	t.Helper()
	fx := newFixture(t, "", labtest.NewFakeDeployer(), nil)
	for _, r := range runs {
		if err := fx.store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	return fx
}

func TestResults_ListsNewestFirst(t *testing.T) {
	fx := resultsFixture(t, fixtureRun("2026-12-16-0001", "0-3", 10), fixtureRun("2026-12-16-0002", "0-3", 20))
	rec := fx.do(t, "GET", "/results", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	first, second := strings.Index(body, `href="/results/2026-12-16-0002"`), strings.Index(body, `href="/results/2026-12-16-0001"`)
	if first < 0 || second < 0 || first > second {
		t.Errorf("runs not listed newest first (0002 at %d, 0001 at %d)", first, second)
	}
	for _, want := range []string{"vector synthetic n=1000", `action="/results/compare"`, `name="a"`, `name="b"`, "DistCache", "done"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
}

func TestDetail_ShowsSetupAndMedians(t *testing.T) {
	fx := resultsFixture(t, fixtureRun("2026-12-16-0001", "0-3", 10, 30, 20))
	rec := fx.do(t, "GET", "/results/2026-12-16-0001", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"sha256:feedface0123", "0-3", "recall@10", ">20<", "10 / 30 / 20", "0.950", "0.900",
		"fixture warning", "lab-cosine", "abc1234", "Test CPU",
		"/results/2026-12-16-0001/export.json", "/results/2026-12-16-0001/export.csv", "/results/2026-12-16-0001/samples.csv",
		"<details", "docker run --name fixture redis:8.4",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
}

func TestExport_JSON(t *testing.T) {
	fx := resultsFixture(t, fixtureRun("2026-12-16-0001", "0-3", 10, 30, 20))
	rec := fx.do(t, "GET", "/results/2026-12-16-0001/export.json", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename="2026-12-16-0001.json"` {
		t.Errorf("Content-Disposition %q", cd)
	}
	var got run.Run
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want, err := fx.store.Load("2026-12-16-0001")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(&got, want) {
		t.Errorf("exported run differs from the stored one:\n got %+v\nwant %+v", got, *want)
	}
}

func TestExport_CSV(t *testing.T) {
	fx := resultsFixture(t, fixtureRun("2026-12-16-0001", "0-3", 10))
	rec := fx.do(t, "GET", "/results/2026-12-16-0001/export.csv", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Errorf("Content-Type %q", ct)
	}
	if first, _, _ := strings.Cut(rec.Body.String(), "\n"); first != "# tool=distcache-lab" {
		t.Errorf("first line %q", first)
	}

	rec = fx.do(t, "GET", "/results/2026-12-16-0001/samples.csv", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("samples status %d", rec.Code)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename="2026-12-16-0001-samples.csv"` {
		t.Errorf("samples Content-Disposition %q", cd)
	}
	if first, _, _ := strings.Cut(rec.Body.String(), "\n"); first != "target,step,repeat,second,clients,ops,p50_us,p99_us,p999_us,errors" {
		t.Errorf("samples first line %q", first)
	}
}

func TestCompare_ShowsRatiosBothWays(t *testing.T) {
	fx := resultsFixture(t, fixtureRun("2026-12-16-0001", "0-3", 10, 30, 20), fixtureRun("2026-12-16-0002", "0-3", 30, 30, 30))
	rec := fx.do(t, "GET", "/results/compare?a=2026-12-16-0001&b=2026-12-16-0002", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"1.50", "0.67", "B/A", "A/B", "recall@10 0.950"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	if strings.Contains(body, "not measured the same way") {
		t.Error("runs with the same setup are reported as different")
	}
}

func TestCompare_ListsDifferences(t *testing.T) {
	fx := resultsFixture(t, fixtureRun("2026-12-16-0001", "0-3", 10), fixtureRun("2026-12-16-0002", "0-1", 10))
	rec := fx.do(t, "GET", "/results/compare?a=2026-12-16-0001&b=2026-12-16-0002", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, "server CPUs differ: A 0-3, B 0-1") {
		t.Errorf("body lacks the CPU difference:\n%s", body)
	}
}

func TestCompare_MissingSide(t *testing.T) {
	a := fixtureRun("2026-12-16-0001", "0-3", 10)
	b := fixtureRun("2026-12-16-0002", "0-3", 10)
	b.Summary = b.Summary[:1] // ingest only
	fx := resultsFixture(t, a, b)
	rec := fx.do(t, "GET", "/results/compare?a=2026-12-16-0001&b=2026-12-16-0002", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "—") {
		t.Error("a missing side is not shown as —")
	}
}

func TestResults_BadID404(t *testing.T) {
	fx := resultsFixture(t, fixtureRun("2026-12-16-0001", "0-3", 10))
	for _, path := range []string{
		"/results/..%2Fx", "/results/2026-12-16-9999",
		"/results/2026-12-16-9999/export.json", "/results/..%2Fx/export.csv", "/results/2026-12-16-9999/samples.csv",
		"/results/compare?a=2026-12-16-0001&b=2026-12-16-9999", "/results/compare?a=..%2Fx&b=2026-12-16-0001",
	} {
		if rec := fx.do(t, "GET", path, nil, nil); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", path, rec.Code)
		}
	}
}

func TestFormatNumbers(t *testing.T) {
	cases := []struct {
		metric string
		v      float64
		want   string
	}{
		{"ops", 1234567.6, "1,234,568"},
		{"ops", 0.25, "0.25"},
		{"p99 us", 383, "0.383"},
		{"p99 us", 383.5, "0.3835"},
		{"p50 us", 1200000, "1,200.000"},
		{"recall@10", 0.95, "0.950"},
		{"recall@10", 0.9995, "0.9995"},
		{"recall@10", 0, "0.000"},
		{"mem bytes", 123456789, "123,456,789"},
		{"bytes/vector", 512.25, "512.25"},
		{"bytes/vector", 888.09416, "888.09"},
		{"ingest s", 49.746559473, "49.75"},
		{"ingest s", 1234.5, "1,234.50"},
		{"ingest s", 0.0004, "0.0004"},
		{"catch-up ms", 12, "12.00"},
	}
	for _, c := range cases {
		if got := metricCell(c.metric, c.v).Text; got != c.want {
			t.Errorf("%s %v: %q, want %q", c.metric, c.v, got, c.want)
		}
	}
	for v, want := range map[float64]string{1.5: "1.50", 2.0 / 3: "0.67", 0.001: "0.001"} {
		if got := ratioCell(v).Text; got != want {
			t.Errorf("ratio %v: %q, want %q", v, got, want)
		}
	}
}

// errorRun is fixtureRun with repeats measuring 10, 0 and 30 ops/s, the
// second repeat's searches all failing with 7 error replies.
func errorRun(id string) *run.Run {
	r := fixtureRun(id, "0-3", 10, 0, 30)
	for i := range r.Summary {
		s := &r.Summary[i]
		if s.Step == "search c50" {
			s.Kind = run.RowSearch
			if s.Repeat == 2 {
				s.Errors, s.P50us, s.P99us = 7, 0, 0
			}
		}
	}
	return r
}

func TestDetail_ShowsErrorsAndAllErrorRepeat(t *testing.T) {
	fx := resultsFixture(t, errorRun("2026-12-16-0001"))
	rec := fx.do(t, "GET", "/results/2026-12-16-0001", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	// The all-error repeat counts as 0 ops/s (median of 10, 0, 30 is 10)
	// but has no latency, so p99 lists only the other two repeats.
	for _, want := range []string{">errors<", "10 / 0 / 30", "0 / 7 / 0", "0.900 / 0.900"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	if !strings.Contains(body, `title="10">10<`) {
		t.Errorf("the ops median is not 10 (the all-error repeat must count as 0)")
	}
}

func TestCompare_ShowsErrors(t *testing.T) {
	fx := resultsFixture(t, errorRun("2026-12-16-0001"), fixtureRun("2026-12-16-0002", "0-3", 30, 30, 30))
	rec := fx.do(t, "GET", "/results/compare?a=2026-12-16-0001&b=2026-12-16-0002", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "<td>errors</td>") {
		t.Errorf("the comparison has no errors row:\n%s", body)
	}
}

func TestExport_CSVErrors(t *testing.T) {
	fx := resultsFixture(t, errorRun("2026-12-16-0001"))
	rec := fx.do(t, "GET", "/results/2026-12-16-0001/export.csv", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"search c50,errors,DistCache,7\n", "search c50,ops,DistCache,0\n"} {
		if !strings.Contains(body, want) {
			t.Errorf("CSV lacks %q:\n%s", want, body)
		}
	}
}

func TestLiveSummary_ShowsZeroRecallAndErrors(t *testing.T) {
	var b strings.Builder
	row := run.SummaryRow{Target: "DistCache", Step: "search c1", Repeat: 1, Kind: run.RowSearch, Errors: 5}
	if err := parsePages()["live"].ExecuteTemplate(&b, "ev-summary", row); err != nil {
		t.Fatal(err)
	}
	cells := strings.Split(b.String(), `<td class="num">`)
	// cells[0] holds target and step; then repeat, ops, errors, p50, p99,
	// recall, ingest, catch-up, bytes/vector.
	if len(cells) != 10 {
		t.Fatalf("%d cells in %s", len(cells), b.String())
	}
	tags := regexp.MustCompile(`<[^>]*>`)
	for i, want := range map[int]string{2: "0", 3: "5", 6: "0", 7: ""} {
		if got := tags.ReplaceAllString(cells[i], ""); got != want {
			t.Errorf("cell %d = %q, want text %q", i, cells[i], want)
		}
	}
}

func TestCompare_ListsBuildDifferences(t *testing.T) {
	a := fixtureRun("2026-12-16-0001", "0-3", 10)
	b := fixtureRun("2026-12-16-0002", "0-3", 10)
	a.Targets[0].BinSHA256 = "aaaa"
	b.Targets[0].BinSHA256 = "bbbb"
	b.Targets[0].Version = "2.2.0"
	b.Targets[0].ImageDigest = "sha256:other"
	b.Targets[0].Flags = []string{"--port", "6379", "--io-threads", "4"}
	b.LabVersion, b.GitCommit = "test2", "def5678"
	fx := resultsFixture(t, a, b)
	rec := fx.do(t, "GET", "/results/compare?a=2026-12-16-0001&b=2026-12-16-0002", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"lab version differs: A test, B test2",
		"lab git commit differs: A abc1234, B def5678",
		"DistCache: server version differs: A 2.1.0, B 2.2.0",
		"DistCache: image digest differs: A sha256:feedface0123, B sha256:other",
		"DistCache: DistCache build differs: A sha256:aaaa, B sha256:bbbb",
		"DistCache: server flags differ: A --port 6379, B --port 6379 --io-threads 4",
		"Medians are taken per metric",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
}

func TestDetail_ShowsDistCacheBuild(t *testing.T) {
	r := fixtureRun("2026-12-16-0001", "0-3", 10)
	r.Targets[0].BinVolume, r.Targets[0].BinSHA256 = "distcache-lab-bin-0123456789ab", "0123456789abcdef"
	fx := resultsFixture(t, r)
	rec := fx.do(t, "GET", "/results/2026-12-16-0001", nil, nil)
	if body := rec.Body.String(); !strings.Contains(body, "sha256:0123456789abcdef") || !strings.Contains(body, "distcache-lab-bin-0123456789ab") {
		t.Errorf("detail lacks the DistCache build")
	}
}
