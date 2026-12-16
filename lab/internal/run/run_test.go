// Tests for the run store, exports, medians and compare.
package run

import (
	"bytes"
	"errors"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/lab/internal/deploy"
)

// fixture returns a small vector run with one summary row.
func fixture() *Run {
	return &Run{
		ID:         "2026-12-16-0001",
		Status:     StatusDone,
		Created:    time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC),
		LabVersion: "dev",
		Hosts:      []deploy.HostInfo{{Name: "local", CPUModel: "Test CPU", Kernel: "Linux 6.1", CPUs: 8}},
		Topology:   deploy.ShapeSingle,
		Targets: []Target{{
			Label: "DistCache", Kind: deploy.KindDistCache, Version: "2.1.0", Image: "redis:8.4",
			Flags: []string{"--port", "6379"}, ServerCPUs: "0-3",
		}},
		Load:     Load{Engine: "builtin", LoadCPUs: "4-7", Repeats: 1},
		Scenario: Scenario{Kind: ScenarioVector, Vector: &VectorParams{Dataset: "synthetic", K: 10, Truth: TruthLabCosine}},
		Summary: []SummaryRow{
			{Target: "DistCache", Step: "search c50", Repeat: 1, Ops: 1234.5, P50us: 200, P99us: 900, Recall: 0.97},
		},
		Samples: []Sample{
			{Target: "DistCache", Step: "search c50", Repeat: 1, Second: 1, Clients: 50, Ops: 1200, P50us: 199, P99us: 880, P999us: 1500},
			{Target: "DistCache", Step: "search c50", Repeat: 1, Second: 2, Clients: 50, Ops: 1269, P50us: 201, P99us: 920, P999us: 1600, Errors: 1},
		},
	}
}

func TestStore_RoundTripAndList(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	day1 := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	var ids []string
	for _, now := range []time.Time{day1, day1, day2} {
		id, err := s.NextID(now)
		if err != nil {
			t.Fatal(err)
		}
		r := fixture()
		r.ID = id
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	want := []string{"2026-12-16-0001", "2026-12-16-0002", "2026-12-17-0001"}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("ids = %v, want %v", ids, want)
		}
	}
	got, err := s.Load("2026-12-16-0002")
	if err != nil {
		t.Fatal(err)
	}
	if got.Summary[0].Ops != 1234.5 || got.Targets[0].Version != "2.1.0" || got.Hosts[0].CPUModel != "Test CPU" {
		t.Fatalf("loaded run = %+v", got)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].ID != want[2] || list[1].ID != want[1] || list[2].ID != want[0] {
		t.Fatalf("List order wrong: %d runs", len(list))
	}
	if _, err := s.Load("../etc"); !errors.Is(err, ErrBadID) {
		t.Fatalf("Load(../etc) err = %v, want ErrBadID", err)
	}
}

func TestStore_AtomicSave(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	r := fixture()
	if err := s.Save(r); err != nil {
		t.Fatal(err)
	}
	r.Status = StatusFailed
	if err := s.Save(r); err != nil {
		t.Fatal(err)
	}
	tmps, err := filepath.Glob(filepath.Join(dir, "runs", "*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(tmps) != 0 {
		t.Fatalf("temp files left: %v", tmps)
	}
	if _, err := os.Stat(filepath.Join(dir, "runs", r.ID+".json")); err != nil {
		t.Fatal(err)
	}
}

func TestWriteSummaryCSV(t *testing.T) {
	var buf bytes.Buffer
	r := fixture()
	r.Targets[0].BinSHA256 = "feed"
	if err := WriteSummaryCSV(&buf, r); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"# tool=distcache-lab\n",
		"# cpu=Test CPU\n",
		"# server_cpus=0-3\n",
		"# client_cpus=4-7\n",
		"# build=DistCache=2.1.0 (redis:8.4) binaries sha256:feed\n",
		"\ncell,test,variant,value\n",
		"search c50,ops,DistCache,1234.5\n",
		"search c50,p99 ms,DistCache,900\n",
		"search c50,recall@10,DistCache,0.97\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary CSV lacks %q:\n%s", want, out)
		}
	}
}

func TestWriteSamplesCSV(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteSamplesCSV(&buf, fixture()); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if lines[0] != "target,step,repeat,second,clients,ops,p50_us,p99_us,p999_us,errors" {
		t.Fatalf("header = %q", lines[0])
	}
	if len(lines) != 3 {
		t.Fatalf("lines = %d, want 3", len(lines))
	}
	if lines[2] != "DistCache,search c50,1,2,50,1269,201,920,1600,1" {
		t.Fatalf("line 2 = %q", lines[2])
	}
}

func TestMedians(t *testing.T) {
	r := fixture()
	r.Summary = nil
	for i, ops := range []float64{10, 30, 20} {
		r.Summary = append(r.Summary, SummaryRow{Target: "DistCache", Step: "search c50", Repeat: i + 1, Ops: ops})
	}
	m := Medians(r)
	if got := m[[3]string{"search c50", "ops", "DistCache"}]; got != 20 {
		t.Fatalf("median ops = %v, want 20", got)
	}
}

func TestCompare_BothWays(t *testing.T) {
	a, b := fixture(), fixture()
	a.Summary = []SummaryRow{{Target: "DistCache", Step: "search c50", Repeat: 1, Ops: 100}}
	b.Summary = []SummaryRow{{Target: "DistCache", Step: "search c50", Repeat: 1, Ops: 150, IngestS: 3}}
	cells := Compare(a, b)
	var ops, ingest *Cell
	for i := range cells {
		switch cells[i].Metric {
		case "ops":
			ops = &cells[i]
		case "ingest s":
			ingest = &cells[i]
		}
	}
	if ops == nil || !ops.HasA || !ops.HasB {
		t.Fatalf("ops cell = %+v", ops)
	}
	bOverA, aOverB := ops.Ratio()
	if bOverA != 1.5 || math.Abs(aOverB-2.0/3.0) > 1e-12 {
		t.Fatalf("Ratio = %v, %v, want 1.5, 0.666…", bOverA, aOverB)
	}
	if ingest == nil || ingest.HasA || !ingest.HasB {
		t.Fatalf("ingest cell = %+v, want only in B", ingest)
	}
	if x, y := ingest.Ratio(); !math.IsNaN(x) || !math.IsNaN(y) {
		t.Fatalf("one-sided Ratio = %v, %v, want NaN", x, y)
	}
}

func TestStore_ListSkipsBadFiles(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	s.SetLogger(log.New(&logged, "", 0))
	good := fixture()
	if err := s.Save(good); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(dir, "runs", "2026-12-16-0002.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].ID != good.ID {
		t.Fatalf("List = %d runs, want only %s", len(list), good.ID)
	}
	if !strings.Contains(logged.String(), "skipping 2026-12-16-0002") {
		t.Errorf("log %q does not name the bad file", logged.String())
	}
}
