// Tests of the scheduler against labtest.FakeDeployer, a fake Deployer and
// Preparer: no Docker is needed. The fake's RunLoad writes canned output
// (load protocol lines for the vector engine, a redis-benchmark CSV for KV)
// and every call is recorded, so the tests can check the order of Up, load
// and Down.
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
	"testing"
	"time"

	"github.com/rabbicse/distcache/lab/internal/config"
	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/labtest"
	"github.com/rabbicse/distcache/lab/internal/loadproto"
	"github.com/rabbicse/distcache/lab/internal/rbench"
)

// testConfig is the configuration the tests run with.
func testConfig() config.Config {
	return config.Config{RedisImage: "redis:8.4", ServerCPUs: "0-3", LoadCPUs: "4-7"}
}

// newTestScheduler returns a scheduler on f with a store in a temporary
// directory.
func newTestScheduler(t *testing.T, f *labtest.FakeDeployer, cfg config.Config) (*Scheduler, *Store) {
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
	f := labtest.NewFakeDeployer()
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
	if got := f.Filtered("up ", "down"); !slices.Equal(got, want) {
		t.Errorf("up/down calls = %q, want %q", got, want)
	}
	// Each load runs between its Up and its Down.
	if got := f.Filtered("up ", "load ", "down"); len(got) != 12 || got[1] != "load distcache-lab" {
		t.Errorf("up/load/down calls = %q", got)
	}

	for _, tg := range r.Targets {
		if tg.BinSHA256 != "" {
			t.Errorf("Redis target %s records a DistCache build %q", tg.Label, tg.BinSHA256)
		}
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
	if search.Ops != 105 || search.P50us != 50 || search.P99us != 90 || search.Recall != 0.95 {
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

	load := strings.Join(f.Loads()[0].Cmd, " ")
	for _, part := range []string{"load vector", "--dataset synthetic", "--n 10", "--dims 4", "--clients 1", "--duration 2s", "--recall-queries 1000"} {
		if !strings.Contains(load, part) {
			t.Errorf("load command %q lacks %q", load, part)
		}
	}
	if f.Loads()[0].DatasetMount {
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
	f := labtest.NewFakeDeployer()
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
	load := strings.Join(f.Loads()[0].Cmd, " ")
	if !strings.Contains(load, "--dataset /data/glove-100-angular --n 1000") || !f.Loads()[0].DatasetMount {
		t.Errorf("load %q, dataset mount %v", load, f.Loads()[0].DatasetMount)
	}
	if got := f.Filtered("prepare"); len(got) != 1 {
		t.Errorf("prepare calls %q", got)
	}
}

func TestScheduler_KVRun(t *testing.T) {
	f := labtest.NewFakeDeployer()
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
	if tg := r.Targets[0]; tg.BinSHA256 != labtest.FakeBinSHA256 || tg.BinVolume == "" {
		t.Errorf("DistCache target build %q in %q, want the deployed binaries", tg.BinSHA256, tg.BinVolume)
	}
	got := f.Filtered("exec primary FLUSHALL", "load ")
	if !slices.Equal(got, []string{"exec primary FLUSHALL", "load redis-benchmark"}) {
		t.Errorf("FLUSHALL/load calls %q", got)
	}
	cmd := f.Loads()[0].Cmd
	if !slices.Equal(cmd, rbench.Args(deploy.ContainerName(id, 1, "primary"), rbench.DefaultKV[0])) {
		t.Errorf("load command %q", cmd)
	}
}

func TestScheduler_ReplicaCatchUp(t *testing.T) {
	f := labtest.NewFakeDeployer()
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
		if row.CatchUpMs != labtest.FakeCatchUpMs {
			t.Errorf("row %s: catch-up %g ms, want the load's %g", row.Step, row.CatchUpMs, labtest.FakeCatchUpMs)
		}
	}
	// The catch-up is measured inside the load container, over RESP, not
	// through docker exec.
	if got := f.Filtered("exec replica INFO replication", "exec primary INFO replication"); len(got) != 0 {
		t.Errorf("catch-up read through exec: %q", got)
	}
	cmd := f.Loads()[0].Cmd
	primary, replica := deploy.ContainerName(id, 1, "primary"), deploy.ContainerName(id, 1, "replica")
	want := rbench.WrapArgs(primary+":6379", []string{replica + ":6379"}, rbench.Args(primary, rbench.DefaultKV[0]))
	if !slices.Equal(cmd, want) {
		t.Errorf("load command %q, want %q", cmd, want)
	}
	if len(r.Targets[0].Nodes) != 2 || r.Targets[0].Nodes[1].Role != "replica" {
		t.Errorf("nodes %+v", r.Targets[0].Nodes)
	}
}

func TestScheduler_VectorReplicaCatchUp(t *testing.T) {
	f := labtest.NewFakeDeployer()
	s, st := newTestScheduler(t, f, testConfig())
	req := vectorRequest(1, "T1")
	req.Shape = deploy.ShapePrimaryReplica
	id, err := s.Start(req)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := waitDone(t, s, st, id)
	if r.Status != StatusDone {
		t.Fatalf("status %q, error %q", r.Status, r.Error)
	}
	cmd := f.Loads()[0].Cmd
	i := slices.Index(cmd, "--replicas")
	if i < 0 || cmd[i+1] != deploy.ContainerName(id, 1, "replica")+":6379" {
		t.Errorf("load command %q lacks --replicas <replica>:6379", cmd)
	}
	for _, row := range r.Summary {
		want := 0.0
		if row.Step == "ingest" {
			want = labtest.FakeCatchUpMs
		}
		if row.CatchUpMs != want {
			t.Errorf("row %s: catch-up %g ms, want %g", row.Step, row.CatchUpMs, want)
		}
	}
	if got := f.Filtered("exec replica INFO replication"); len(got) != 0 {
		t.Errorf("catch-up read through exec: %q", got)
	}
}

func TestScheduler_ReplicaNeedsCatchUp(t *testing.T) {
	f := labtest.NewFakeDeployer()
	f.NoCatchUp = true
	s, st := newTestScheduler(t, f, testConfig())
	req := vectorRequest(1, "T1")
	req.Shape = deploy.ShapePrimaryReplica
	id, err := s.Start(req)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := waitDone(t, s, st, id)
	if r.Status != StatusFailed || !strings.Contains(r.Error, "no catch-up result") {
		t.Errorf("status %q, error %q; want a failure naming the missing catch-up", r.Status, r.Error)
	}
}

func TestScheduler_Busy(t *testing.T) {
	f := labtest.NewFakeDeployer()
	f.Block = true
	f.LoadStarted = make(chan struct{}, 1)
	s, st := newTestScheduler(t, f, testConfig())
	id, err := s.Start(vectorRequest(1, "T1"))
	if err != nil {
		t.Fatal(err)
	}
	<-f.LoadStarted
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
	f := labtest.NewFakeDeployer()
	f.Block = true
	f.LoadStarted = make(chan struct{}, 1)
	s, st := newTestScheduler(t, f, testConfig())
	id, err := s.Start(vectorRequest(2, "T1", "T2"))
	if err != nil {
		t.Fatal(err)
	}
	<-f.LoadStarted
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
	if got := f.Filtered("up ", "down"); !slices.Equal(got, []string{"up T1", "down"}) {
		t.Errorf("up/down calls %q", got)
	}
	if r.Finished.IsZero() {
		t.Error("no finish time")
	}
}

func TestScheduler_DownOnFailure(t *testing.T) {
	f := labtest.NewFakeDeployer()
	f.LoadErr = errors.New("load exited 1: boom")
	s, st := newTestScheduler(t, f, testConfig())
	id, err := s.Start(vectorRequest(2, "T1", "T2"))
	if err != nil {
		t.Fatal(err)
	}
	r, events := waitDone(t, s, st, id)
	if r.Status != StatusFailed || !strings.Contains(r.Error, "boom") || !strings.Contains(r.Error, "T1") {
		t.Errorf("status %q, error %q", r.Status, r.Error)
	}
	if got := f.Filtered("up ", "down"); !slices.Equal(got, []string{"up T1", "down"}) {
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
			f := labtest.NewFakeDeployer()
			f.Info.CPUs = c.cpus
			cfg := testConfig()
			cfg.ServerCPUs, cfg.LoadCPUs = c.server, c.load
			s, st := newTestScheduler(t, f, cfg)
			_, err := s.Start(vectorRequest(1, "T1"))
			if err == nil || !strings.Contains(err.Error(), c.wantSubstr) {
				t.Fatalf("Start: %v, want an error naming %s", err, c.wantSubstr)
			}
			if got := f.Filtered("up "); len(got) != 0 {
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
	f := labtest.NewFakeDeployer()
	f.Info.CPUs = 6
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
	s, _ := newTestScheduler(t, labtest.NewFakeDeployer(), testConfig())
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
	s, _ := newTestScheduler(t, labtest.NewFakeDeployer(), testConfig())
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
	f := labtest.NewFakeDeployer()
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
	if f.Cleanups() != 1 {
		t.Errorf("Cleanup called %d times, want 1", f.Cleanups())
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
	// The limits themselves are accepted.
	if _, err := checkVector(VectorParams{Dataset: "synthetic", N: MaxVectors, Dims: MaxDims, K: 10, Quant: "Q8",
		Loaders: MaxLoaders, Clients: []int{MaxClients}, DurationS: MaxDurationS}); err != nil {
		t.Errorf("checkVector at the limits: %v", err)
	}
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
		{"too many vectors", func(r *Request) { r.Vector.N = MaxVectors + 1 }, "at most 50000000"},
		{"too many dims", func(r *Request) { r.Vector.Dims = MaxDims + 1 }, "at most 4096 dimensions"},
		{"too many clients", func(r *Request) { r.Vector.Clients = []int{1, MaxClients + 1} }, "1 to 1000"},
		{"too many client counts", func(r *Request) { r.Vector.Clients = make([]int, MaxClientSteps+1) }, "at most 16 search client counts"},
		{"too long", func(r *Request) { r.Vector.DurationS = MaxDurationS + 1 }, "at most 3600s"},
		{"too many loaders", func(r *Request) { r.Vector.Loaders = MaxLoaders + 1 }, "at most 64"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := labtest.NewFakeDeployer()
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
	labtest.WriteVectorOutput(&buf)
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

func TestScheduler_SearchErrorsRecorded(t *testing.T) {
	f := labtest.NewFakeDeployer()
	f.VectorOutput = func(w io.Writer) {
		for _, m := range []loadproto.Message{
			{Type: loadproto.TypeResult, Phase: loadproto.PhaseIngest, IngestSeconds: 1, Total: 10},
			{Type: loadproto.TypeResult, Phase: loadproto.PhaseRecall},
			{Type: loadproto.TypeResult, Phase: loadproto.PhaseSearch, Clients: 1, Errors: 42},
		} {
			_ = loadproto.Encode(w, m)
		}
	}
	s, st := newTestScheduler(t, f, testConfig())
	id, err := s.Start(vectorRequest(1, "T1"))
	if err != nil {
		t.Fatal(err)
	}
	r, _ := waitDone(t, s, st, id)
	if r.Status != StatusDone {
		t.Fatalf("status %q, error %q", r.Status, r.Error)
	}
	var search *SummaryRow
	for i := range r.Summary {
		if r.Summary[i].Step == "search c1" {
			search = &r.Summary[i]
		}
	}
	if search == nil || search.Errors != 42 || search.Kind != RowSearch {
		t.Fatalf("search row %+v, want 42 errors and kind search", search)
	}
	if !slices.ContainsFunc(r.Warnings, func(w string) bool { return strings.Contains(w, "42 requests got an error reply") }) {
		t.Errorf("warnings %q lack the errors", r.Warnings)
	}
	m := Medians(r)
	if v, ok := m[[3]string{"search c1", "ops", "T1"}]; !ok || v != 0 {
		t.Errorf("ops median %v (present %v), want a measured 0", v, ok)
	}
	if v, ok := m[[3]string{"recall", "recall@10", "T1"}]; !ok || v != 0 {
		t.Errorf("recall median %v (present %v), want a measured 0", v, ok)
	}
}

func TestScheduler_ShutdownCancelsAndWaits(t *testing.T) {
	f := labtest.NewFakeDeployer()
	f.Block = true
	f.LoadStarted = make(chan struct{}, 1)
	s, st := newTestScheduler(t, f, testConfig())
	id, err := s.Start(vectorRequest(2, "T1", "T2"))
	if err != nil {
		t.Fatal(err)
	}
	<-f.LoadStarted
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	// Shutdown returned only after the run removed its servers and
	// stored its final state.
	if got := f.Filtered("up ", "down"); !slices.Equal(got, []string{"up T1", "down"}) {
		t.Errorf("up/down calls %q, want the servers removed before Shutdown returns", got)
	}
	r, err := st.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != StatusCancelled || !strings.Contains(r.Error, "shut down") {
		t.Errorf("status %q, error %q; want cancelled by the shutdown", r.Status, r.Error)
	}
	if _, ok := s.Active(); ok {
		t.Error("a run is still active after Shutdown")
	}
	if _, err := s.Start(vectorRequest(1, "T1")); !errors.Is(err, ErrShutdown) {
		t.Errorf("Start after Shutdown: %v, want ErrShutdown", err)
	}
}

func TestScheduler_ShutdownIdle(t *testing.T) {
	s, _ := newTestScheduler(t, labtest.NewFakeDeployer(), testConfig())
	if err := s.Shutdown(context.Background()); err != nil {
		t.Errorf("Shutdown of an idle scheduler: %v", err)
	}
}
