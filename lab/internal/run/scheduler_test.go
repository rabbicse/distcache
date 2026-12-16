// Tests of the scheduler against a fake Deployer and Preparer: no Docker is
// needed. The fake's RunLoad writes canned output (load protocol lines for
// the vector engine, a redis-benchmark CSV for KV) and every call is
// recorded, so the tests can check the order of Up, load and Down.
package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/lab/internal/config"
	"github.com/rabbicse/distcache/lab/internal/datasets"
	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/loadproto"
	"github.com/rabbicse/distcache/lab/internal/rbench"
)

// fakeDeployer is a scripted deploy.Deployer and deploy.Preparer.
type fakeDeployer struct {
	host deploy.HostInfo
	// loadErr, when set, is returned by RunLoad after its output.
	loadErr error
	// block makes RunLoad wait for its context to end.
	block bool
	// loadStarted, when set, gets a value each time RunLoad starts.
	loadStarted chan struct{}

	mu       sync.Mutex
	calls    []string
	loads    []deploy.LoadSpec
	usedMem  uint64
	cleanups int
}

// newFake returns a fake on an 8-CPU host.
func newFake() *fakeDeployer {
	return &fakeDeployer{host: deploy.HostInfo{Name: "fake", CPUModel: "Fake CPU", CPUs: 8}, usedMem: 1_000_000}
}

// record appends a call.
func (f *fakeDeployer) record(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}

// Calls returns the recorded calls.
func (f *fakeDeployer) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// filtered returns the recorded calls that start with one of prefixes.
func (f *fakeDeployer) filtered(prefixes ...string) []string {
	var out []string
	for _, c := range f.Calls() {
		for _, p := range prefixes {
			if strings.HasPrefix(c, p) {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

// Up, Down, Stats, Host, Exec, RunLoad and Cleanup implement
// deploy.Deployer; Prepare implements deploy.Preparer.

// Up returns one primary (and a replica for primary+replica) per call.
func (f *fakeDeployer) Up(ctx context.Context, t deploy.Topology) (deploy.Endpoints, error) {
	f.record("up %s", t.Target.Label)
	ep := deploy.Endpoints{
		Network:     deploy.NetworkName(t.RunID),
		Version:     "8.4.0",
		ImageDigest: "redis@sha256:fake",
	}
	roles := []string{"primary"}
	if t.Shape == deploy.ShapePrimaryReplica {
		roles = append(roles, "replica")
	}
	for _, role := range roles {
		name := deploy.ContainerName(t.RunID, t.Index, role)
		ep.Nodes = append(ep.Nodes, deploy.Node{Role: role, Host: "local", Name: name, ID: "id-" + name, Addr: name + ":6379", CPUs: t.ServerCPUs})
		ep.Commands = append(ep.Commands, "docker run --name "+name)
	}
	return ep, nil
}

func (f *fakeDeployer) Down(ctx context.Context, runID string) error {
	f.record("down")
	return nil
}

func (f *fakeDeployer) Stats(ctx context.Context, runID string) ([]deploy.NodeStats, error) {
	f.record("stats")
	return []deploy.NodeStats{{Node: deploy.ContainerName(runID, 1, "primary"), ContainerMemBytes: 7_000_000, UsedMemory: 1}}, nil
}

func (f *fakeDeployer) Host(ctx context.Context) (deploy.HostInfo, error) {
	f.record("host")
	return f.host, nil
}

// Exec answers INFO memory (used_memory grows by 4000 per call), MEMORY
// USAGE, INFO replication (equal offsets) and FLUSHALL.
func (f *fakeDeployer) Exec(ctx context.Context, n deploy.Node, cmd []string) (string, error) {
	line := strings.Join(cmd[3:], " ")
	f.record("exec %s %s", n.Role, line)
	switch line {
	case "INFO memory":
		f.mu.Lock()
		defer f.mu.Unlock()
		v := f.usedMem
		f.usedMem += 4000
		return fmt.Sprintf("# Memory\r\nused_memory:%d\r\n", v), nil
	case "MEMORY USAGE " + VectorKey:
		return "5000\n", nil
	case "INFO replication":
		return "# Replication\r\nmaster_repl_offset:1234\r\nslave_repl_offset:1234\r\n", nil
	case "FLUSHALL":
		return "OK\n", nil
	}
	return "", fmt.Errorf("fake: unexpected exec %q", line)
}

func (f *fakeDeployer) RunLoad(ctx context.Context, s deploy.LoadSpec, stdout io.Writer) (string, error) {
	f.record("load %s", s.Cmd[0])
	f.mu.Lock()
	f.loads = append(f.loads, s)
	f.mu.Unlock()
	if f.loadStarted != nil {
		f.loadStarted <- struct{}{}
	}
	if f.block {
		<-ctx.Done()
		return "docker run load", ctx.Err()
	}
	switch s.Cmd[0] {
	case "distcache-lab":
		writeVectorOutput(stdout)
	case "redis-benchmark":
		io.WriteString(stdout, kvCSV)
	}
	return "docker run load", f.loadErr
}

func (f *fakeDeployer) Cleanup(ctx context.Context) (int, error) {
	f.mu.Lock()
	f.cleanups++
	f.mu.Unlock()
	f.record("cleanup")
	return 3, nil
}

func (f *fakeDeployer) Prepare(ctx context.Context, ds datasets.Dataset, n int, progress func(string)) (datasets.Manifest, error) {
	f.record("prepare %s", ds.Name)
	progress("prepared")
	return datasets.Manifest{Name: ds.Name, Dims: 100, Base: 1000, SourceSHA256: "abc",
		Truth: []datasets.TruthFile{{File: datasets.TruthName(1000, deploy.TruthDepth), N: 1000, ShippedAgreement: 0.99}}}, nil
}

// writeVectorOutput writes the canned output of one vector load with one
// search client count, 1: ingest progress and result, recall, two samples
// and the search result.
func writeVectorOutput(w io.Writer) {
	for _, m := range []loadproto.Message{
		{Type: loadproto.TypeProgress, Phase: loadproto.PhaseIngest, Done: 5, Total: 10},
		{Type: loadproto.TypeResult, Phase: loadproto.PhaseIngest, IngestSeconds: 1.5, Total: 10},
		{Type: loadproto.TypeResult, Phase: loadproto.PhaseRecall, Recall: 0.95},
		{Type: loadproto.TypeSample, Phase: loadproto.PhaseSearch, Clients: 1, Second: 1, Ops: 100, P50us: 50, P99us: 90, P999us: 120},
		{Type: loadproto.TypeSample, Phase: loadproto.PhaseSearch, Clients: 1, Second: 2, Ops: 110, P50us: 51, P99us: 91, P999us: 121},
		{Type: loadproto.TypeResult, Phase: loadproto.PhaseSearch, Clients: 1, Ops: 210, QPS: 105, P50us: 50, P99us: 90, P999us: 120},
	} {
		_ = loadproto.Encode(w, m)
	}
}

// kvCSV is redis-benchmark --csv output for SET and GET.
const kvCSV = `"test","rps","avg_latency_ms","min_latency_ms","p50_latency_ms","p95_latency_ms","p99_latency_ms","max_latency_ms"
"SET","120000.00","0.400","0.100","0.383","0.700","0.951","2.000"
"GET","130000.00","0.380","0.090","0.375","0.650","0.900","1.900"
`

// testConfig is the configuration the tests run with.
func testConfig() config.Config {
	return config.Config{RedisImage: "redis:8.4", ServerCPUs: "0-3", LoadCPUs: "4-7"}
}

// newTestScheduler returns a scheduler on f with a store in a temporary
// directory.
func newTestScheduler(t *testing.T, f *fakeDeployer, cfg config.Config) (*Scheduler, *Store) {
	t.Helper()
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC) }
	return NewScheduler(f, f, st, cfg, BuildInfo{Version: "test", GitCommit: "abc123"}, now), st
}

// vectorRequest is a small synthetic vector run over targets.
func vectorRequest(repeats int, targets ...string) Request {
	req := Request{
		Shape:   deploy.ShapeSingle,
		Repeats: repeats,
		Vector: &VectorParams{
			Dataset: "synthetic", N: 10, Dims: 4, Seed: 1, K: 10, Quant: "Q8",
			M: 16, EFBuild: 200, Clients: []int{1}, DurationS: 2,
		},
	}
	for _, l := range targets {
		req.Targets = append(req.Targets, deploy.TargetSpec{Label: l, Kind: deploy.KindRedis})
	}
	return req
}

// kvRequest is a KV run with the first default cell against one target.
func kvRequest(shape deploy.Shape) Request {
	return Request{
		Shape:   shape,
		Targets: []deploy.TargetSpec{{Label: "DistCache", Kind: deploy.KindDistCache}},
		Repeats: 1,
		KV:      &KVParams{Tests: rbench.DefaultKV[:1]},
	}
}

// waitDone follows run id to its done event and returns the stored record
// and every event.
func waitDone(t *testing.T, s *Scheduler, st *Store, id string) (*Run, []Event) {
	t.Helper()
	history, live, cancel := s.Subscribe(id)
	defer cancel()
	if live == nil {
		t.Fatalf("Subscribe(%s): no events", id)
	}
	events := history
	timeout := time.After(10 * time.Second)
follow:
	for {
		select {
		case e, ok := <-live:
			if !ok {
				break follow
			}
			events = append(events, e)
		case <-timeout:
			t.Fatalf("run %s did not finish; events %+v", id, events)
		}
	}
	if len(events) == 0 || events[len(events)-1].Kind != EventDone {
		t.Fatalf("last event is not done: %+v", events)
	}
	r, err := st.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	return r, events
}

func TestScheduler_VectorRunOrder(t *testing.T) {
	f := newFake()
	s, st := newTestScheduler(t, f, testConfig())
	id, err := s.Start(vectorRequest(2, "T1", "T2"))
	if err != nil {
		t.Fatal(err)
	}
	r, events := waitDone(t, s, st, id)
	if r.Status != StatusDone {
		t.Fatalf("status %q, error %q", r.Status, r.Error)
	}

	want := []string{"up T1", "down", "up T2", "down", "up T1", "down", "up T2", "down"}
	if got := f.filtered("up ", "down"); !slices.Equal(got, want) {
		t.Errorf("up/down calls = %q, want %q", got, want)
	}
	// Each load runs between its Up and its Down.
	if got := f.filtered("up ", "load ", "down"); len(got) != 12 || got[1] != "load distcache-lab" {
		t.Errorf("up/load/down calls = %q", got)
	}

	if len(r.Summary) != 2*2*3 {
		t.Fatalf("%d summary rows, want 12: %+v", len(r.Summary), r.Summary)
	}
	if len(r.Samples) != 2*2*2 {
		t.Errorf("%d samples, want 8", len(r.Samples))
	}
	var steps []string
	for _, row := range r.Summary[:3] {
		steps = append(steps, row.Step)
	}
	if !slices.Equal(steps, []string{"ingest", "recall", "search c1"}) {
		t.Errorf("steps of the first target = %q", steps)
	}
	ingest, recall, search := r.Summary[0], r.Summary[1], r.Summary[2]
	if ingest.Target != "T1" || ingest.Repeat != 1 || ingest.IngestS != 1.5 {
		t.Errorf("ingest row %+v", ingest)
	}
	if ingest.KeyMemBytes != 5000 || ingest.MemBytes != 4000 || ingest.BytesPerVector != 400 {
		t.Errorf("ingest memory: key %d, mem %d, per vector %g; want 5000, 4000, 400", ingest.KeyMemBytes, ingest.MemBytes, ingest.BytesPerVector)
	}
	if ingest.ContainerMemBytes != 7_000_000 {
		t.Errorf("container memory %d, want 7000000", ingest.ContainerMemBytes)
	}
	if recall.Recall != 0.95 {
		t.Errorf("recall row %+v", recall)
	}
	if search.Ops != 105 || search.P50us != 50 || search.P99us != 90 {
		t.Errorf("search row %+v", search)
	}
	if last := r.Summary[11]; last.Target != "T2" || last.Repeat != 2 {
		t.Errorf("last row %+v, want T2 repeat 2", last)
	}
	if smp := r.Samples[0]; smp.Step != "search c1" || smp.Second != 1 || smp.Ops != 100 || smp.P999us != 120 || smp.Clients != 1 {
		t.Errorf("first sample %+v", smp)
	}

	if r.Targets[0].Version != "8.4.0" || len(r.Targets[0].Nodes) != 1 || r.Targets[0].ImageDigest == "" {
		t.Errorf("target metadata %+v", r.Targets[0])
	}
	if !slices.Contains(r.Targets[0].Flags, "--appendonly") {
		t.Errorf("target flags %q lack the common server flags", r.Targets[0].Flags)
	}
	// First repeat only: two server commands and two load commands.
	if len(r.Commands) != 4 {
		t.Errorf("commands %q, want 4", r.Commands)
	}
	if r.LabVersion != "test" || r.GitCommit != "abc123" || len(r.Hosts) != 1 || r.Load.Engine != EngineBuiltin {
		t.Errorf("record header %+v", r)
	}

	load := strings.Join(f.loads[0].Cmd, " ")
	for _, part := range []string{"load vector", "--dataset synthetic", "--n 10", "--dims 4", "--clients 1", "--duration 2s", "--recall-queries 1000"} {
		if !strings.Contains(load, part) {
			t.Errorf("load command %q lacks %q", load, part)
		}
	}
	if f.loads[0].DatasetMount {
		t.Error("synthetic load mounts the datasets volume")
	}

	kinds := map[string]int{}
	for _, e := range events {
		kinds[e.Kind]++
	}
	if kinds[EventSample] != 8 || kinds[EventSummary] != 12 || kinds[EventDone] != 1 || kinds[EventProgress] == 0 {
		t.Errorf("event counts %v", kinds)
	}
}

func TestScheduler_PreparedDataset(t *testing.T) {
	f := newFake()
	s, st := newTestScheduler(t, f, testConfig())
	req := vectorRequest(1, "T1")
	req.Vector.Dataset = "glove-100-angular"
	req.Vector.N = 0
	id, err := s.Start(req)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := waitDone(t, s, st, id)
	if r.Status != StatusDone {
		t.Fatalf("status %q, error %q", r.Status, r.Error)
	}
	v := r.Scenario.Vector
	if v.N != 1000 || v.Dims != 100 || v.DatasetSHA256 != "abc" || v.ShippedAgreement != 0.99 || v.Truth != TruthLabCosine {
		t.Errorf("vector params after prepare %+v", v)
	}
	load := strings.Join(f.loads[0].Cmd, " ")
	if !strings.Contains(load, "--dataset /data/glove-100-angular --n 1000") || !f.loads[0].DatasetMount {
		t.Errorf("load %q, dataset mount %v", load, f.loads[0].DatasetMount)
	}
	if got := f.filtered("prepare"); len(got) != 1 {
		t.Errorf("prepare calls %q", got)
	}
}

func TestScheduler_KVRun(t *testing.T) {
	f := newFake()
	s, st := newTestScheduler(t, f, testConfig())
	id, err := s.Start(kvRequest(deploy.ShapeSingle))
	if err != nil {
		t.Fatal(err)
	}
	r, _ := waitDone(t, s, st, id)
	if r.Status != StatusDone {
		t.Fatalf("status %q, error %q", r.Status, r.Error)
	}
	if len(r.Summary) != 2 {
		t.Fatalf("summary %+v", r.Summary)
	}
	set, get := r.Summary[0], r.Summary[1]
	if set.Step != "P1 c50 SET" || get.Step != "P1 c50 GET" {
		t.Errorf("steps %q, %q", set.Step, get.Step)
	}
	if set.Ops != 120000 || get.Ops != 130000 {
		t.Errorf("ops %g, %g", set.Ops, get.Ops)
	}
	if math.Abs(set.P99us-951) > 1e-6 || math.Abs(set.P50us-383) > 1e-6 {
		t.Errorf("SET p50 %g p99 %g, want 383 and 951", set.P50us, set.P99us)
	}
	if r.Load.Engine != EngineRedisBenchmark {
		t.Errorf("engine %q", r.Load.Engine)
	}
	got := f.filtered("exec primary FLUSHALL", "load ")
	if !slices.Equal(got, []string{"exec primary FLUSHALL", "load redis-benchmark"}) {
		t.Errorf("FLUSHALL/load calls %q", got)
	}
	cmd := f.loads[0].Cmd
	if !slices.Equal(cmd, rbench.Args(deploy.ContainerName(id, 1, "primary"), rbench.DefaultKV[0])) {
		t.Errorf("load command %q", cmd)
	}
}

func TestScheduler_ReplicaCatchUp(t *testing.T) {
	f := newFake()
	s, st := newTestScheduler(t, f, testConfig())
	id, err := s.Start(kvRequest(deploy.ShapePrimaryReplica))
	if err != nil {
		t.Fatal(err)
	}
	r, _ := waitDone(t, s, st, id)
	if r.Status != StatusDone {
		t.Fatalf("status %q, error %q", r.Status, r.Error)
	}
	if len(r.Summary) != 2 {
		t.Fatalf("summary %+v", r.Summary)
	}
	for _, row := range r.Summary {
		if row.CatchUpMs < 0 {
			t.Errorf("row %s: catch-up %g ms", row.Step, row.CatchUpMs)
		}
	}
	if len(f.filtered("exec replica INFO replication")) == 0 {
		t.Error("the replica's offset was never read")
	}
	if len(r.Targets[0].Nodes) != 2 || r.Targets[0].Nodes[1].Role != "replica" {
		t.Errorf("nodes %+v", r.Targets[0].Nodes)
	}
}

func TestScheduler_Busy(t *testing.T) {
	f := newFake()
	f.block = true
	f.loadStarted = make(chan struct{}, 1)
	s, st := newTestScheduler(t, f, testConfig())
	id, err := s.Start(vectorRequest(1, "T1"))
	if err != nil {
		t.Fatal(err)
	}
	<-f.loadStarted
	if active, ok := s.Active(); !ok || active != id {
		t.Errorf("Active() = %q, %v", active, ok)
	}
	if _, err := s.Start(vectorRequest(1, "T1")); !errors.Is(err, ErrBusy) {
		t.Errorf("second Start: %v, want ErrBusy", err)
	}
	if err := s.Cancel(id); err != nil {
		t.Fatal(err)
	}
	waitDone(t, s, st, id)
	if _, ok := s.Active(); ok {
		t.Error("a run is still active after done")
	}
}

func TestScheduler_Cancel(t *testing.T) {
	f := newFake()
	f.block = true
	f.loadStarted = make(chan struct{}, 1)
	s, st := newTestScheduler(t, f, testConfig())
	id, err := s.Start(vectorRequest(2, "T1", "T2"))
	if err != nil {
		t.Fatal(err)
	}
	<-f.loadStarted
	if err := s.Cancel("2026-12-16-9999"); !errors.Is(err, ErrNotActive) {
		t.Errorf("Cancel of another id: %v, want ErrNotActive", err)
	}
	if err := s.Cancel(id); err != nil {
		t.Fatal(err)
	}
	r, _ := waitDone(t, s, st, id)
	if r.Status != StatusCancelled {
		t.Errorf("status %q, error %q", r.Status, r.Error)
	}
	if got := f.filtered("up ", "down"); !slices.Equal(got, []string{"up T1", "down"}) {
		t.Errorf("up/down calls %q", got)
	}
	if r.Finished.IsZero() {
		t.Error("no finish time")
	}
}

func TestScheduler_DownOnFailure(t *testing.T) {
	f := newFake()
	f.loadErr = errors.New("load exited 1: boom")
	s, st := newTestScheduler(t, f, testConfig())
	id, err := s.Start(vectorRequest(2, "T1", "T2"))
	if err != nil {
		t.Fatal(err)
	}
	r, events := waitDone(t, s, st, id)
	if r.Status != StatusFailed || !strings.Contains(r.Error, "boom") || !strings.Contains(r.Error, "T1") {
		t.Errorf("status %q, error %q", r.Status, r.Error)
	}
	if got := f.filtered("up ", "down"); !slices.Equal(got, []string{"up T1", "down"}) {
		t.Errorf("up/down calls %q", got)
	}
	if last := events[len(events)-1]; last.Text != StatusFailed {
		t.Errorf("done event %+v", last)
	}
}

func TestScheduler_RejectsBadCPUSets(t *testing.T) {
	cases := []struct {
		name       string
		cpus       int
		server     string
		load       string
		wantSubstr string
	}{
		{"beyond the host", 4, "0-3", "4-7", "CPU 4"},
		{"overlap", 8, "0-3", "3-5", "CPU 3"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake()
			f.host.CPUs = c.cpus
			cfg := testConfig()
			cfg.ServerCPUs, cfg.LoadCPUs = c.server, c.load
			s, st := newTestScheduler(t, f, cfg)
			_, err := s.Start(vectorRequest(1, "T1"))
			if err == nil || !strings.Contains(err.Error(), c.wantSubstr) {
				t.Fatalf("Start: %v, want an error naming %s", err, c.wantSubstr)
			}
			if got := f.filtered("up "); len(got) != 0 {
				t.Errorf("Up was called: %q", got)
			}
			if runs, _ := st.List(); len(runs) != 0 {
				t.Errorf("%d runs stored", len(runs))
			}
			if _, ok := s.Active(); ok {
				t.Error("a run is active")
			}
		})
	}
}

func TestScheduler_WarnsUnder8CPUs(t *testing.T) {
	f := newFake()
	f.host.CPUs = 6
	cfg := testConfig()
	cfg.ServerCPUs, cfg.LoadCPUs = "0-2", "3-5"
	s, st := newTestScheduler(t, f, cfg)
	id, err := s.Start(vectorRequest(1, "T1"))
	if err != nil {
		t.Fatal(err)
	}
	r, events := waitDone(t, s, st, id)
	if r.Status != StatusDone {
		t.Fatalf("status %q, error %q", r.Status, r.Error)
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "6 CPUs") {
		t.Errorf("warnings %q", r.Warnings)
	}
	if !strings.Contains(events[0].Text, "6 CPUs") {
		t.Errorf("first event %+v does not carry the warning", events[0])
	}
}

func TestScheduler_SubscribeReplaysThenStreams(t *testing.T) {
	s, _ := newTestScheduler(t, newFake(), testConfig())
	const id = "2026-12-16-0001"
	s.mu.Lock()
	s.addLog(id)
	s.mu.Unlock()
	for i := range 3 {
		s.publish(id, Event{Kind: EventStatus, Text: fmt.Sprint("event ", i+1)})
	}

	history, live, cancel := s.Subscribe(id)
	defer cancel()
	if len(history) != 3 {
		t.Fatalf("history has %d events, want 3", len(history))
	}
	for i, e := range history {
		if e.Seq != i+1 {
			t.Errorf("history[%d].Seq = %d", i, e.Seq)
		}
	}
	s.publish(id, Event{Kind: EventSample, Sample: &Sample{Second: 1}})
	s.publish(id, Event{Kind: EventDone, Text: StatusDone})
	var got []Event
	for e := range live {
		got = append(got, e)
	}
	if len(got) != 2 || got[0].Seq != 4 || got[0].Kind != EventSample || got[1].Kind != EventDone {
		t.Errorf("live events %+v", got)
	}

	// A late subscriber of the finished run gets everything and a closed
	// channel.
	history, live, _ = s.Subscribe(id)
	if len(history) != 5 {
		t.Errorf("history after done has %d events, want 5", len(history))
	}
	if _, ok := <-live; ok {
		t.Error("live channel of a finished run is open")
	}
	if h, l, _ := s.Subscribe("2026-12-16-0002"); h != nil || l != nil {
		t.Error("unknown run has events")
	}
}

func TestScheduler_SlowSubscriberDropped(t *testing.T) {
	s, _ := newTestScheduler(t, newFake(), testConfig())
	const id = "2026-12-16-0001"
	s.mu.Lock()
	s.addLog(id)
	s.mu.Unlock()
	_, live, cancel := s.Subscribe(id)
	defer cancel()
	done := make(chan struct{})
	go func() {
		// Publishing must never block on the subscriber that does not read.
		for range liveBuffer + 10 {
			s.publish(id, Event{Kind: EventStatus})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("publish blocked on a slow subscriber")
	}
	n := 0
	for range live {
		n++
	}
	if n != liveBuffer {
		t.Errorf("slow subscriber got %d events before being dropped, want %d", n, liveBuffer)
	}
	history, _, _ := s.Subscribe(id)
	if len(history) != liveBuffer+10 {
		t.Errorf("history has %d events", len(history))
	}
}

func TestScheduler_RecoverMarksRunFailed(t *testing.T) {
	f := newFake()
	s, st := newTestScheduler(t, f, testConfig())
	running := fixture()
	running.ID = "2026-12-15-0003"
	running.Status = StatusRunning
	done := fixture()
	if err := st.Save(running); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(done); err != nil {
		t.Fatal(err)
	}
	if err := s.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	r, err := st.Load(running.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != StatusFailed || r.Error != "lab restarted" || r.Finished.IsZero() {
		t.Errorf("recovered run: status %q, error %q, finished %v", r.Status, r.Error, r.Finished)
	}
	if r2, _ := st.Load(done.ID); r2.Status != StatusDone {
		t.Errorf("finished run became %q", r2.Status)
	}
	if f.cleanups != 1 {
		t.Errorf("Cleanup called %d times, want 1", f.cleanups)
	}
	// A new run can start after recovery.
	id, err := s.Start(vectorRequest(1, "T1"))
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := waitDone(t, s, st, id); r.Status != StatusDone {
		t.Errorf("run after recovery: %q %q", r.Status, r.Error)
	}
}

func TestScheduler_ValidateRequest(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Request)
		want   string
	}{
		{"zero targets", func(r *Request) { r.Targets = nil }, "target"},
		{"duplicate labels", func(r *Request) { r.Targets = append(r.Targets, r.Targets[0]) }, "twice"},
		{"repeats 0", func(r *Request) { r.Repeats = 0 }, "repeats"},
		{"repeats 11", func(r *Request) { r.Repeats = 11 }, "repeats"},
		{"both scenarios", func(r *Request) { r.KV = &KVParams{Tests: rbench.DefaultKV[:1]} }, "not both"},
		{"no scenario", func(r *Request) { r.Vector = nil }, "pick a scenario"},
		{"unknown dataset", func(r *Request) { r.Vector.Dataset = "nope" }, "unknown dataset"},
		{"wrong engine", func(r *Request) { r.Engine = EngineRedisBenchmark }, "engine"},
		{"unknown shape", func(r *Request) { r.Shape = "ring" }, "topology"},
		{"bad quant", func(r *Request) { r.Vector.Quant = "Q4" }, "quant"},
		{"no clients", func(r *Request) { r.Vector.Clients = nil }, "client"},
		{"unknown kind", func(r *Request) { r.Targets[0].Kind = "memcached" }, "kind"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake()
			s, _ := newTestScheduler(t, f, testConfig())
			req := vectorRequest(1, "T1")
			c.mutate(&req)
			_, err := s.Start(req)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Start: %v, want an error containing %q", err, c.want)
			}
			if got := f.Calls(); len(got) != 0 {
				t.Errorf("deployer called: %q", got)
			}
		})
	}
}

func TestLineDecoder_SplitWrites(t *testing.T) {
	var buf bytes.Buffer
	writeVectorOutput(&buf)
	var got []loadproto.Message
	d := &lineDecoder{fn: func(m loadproto.Message) error {
		got = append(got, m)
		return nil
	}}
	b := buf.Bytes()
	for i := 0; i < len(b); i += 7 {
		d.Write(b[i:min(i+7, len(b))])
	}
	d.flush()
	if d.err != nil || len(got) != 6 {
		t.Fatalf("decoded %d messages, err %v", len(got), d.err)
	}
	d = &lineDecoder{fn: func(loadproto.Message) error { return nil }}
	d.Write([]byte("not json\n"))
	if d.err == nil {
		t.Error("a non-JSON line was accepted")
	}
}
