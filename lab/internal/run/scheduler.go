// The scheduler: it runs one benchmark run at a time, repeats outermost and
// targets taking turns inside each repeat, each target on fresh servers. It
// keeps every event of a run in memory, so a page that subscribes late or
// reconnects first gets the whole history, then the live events. On start
// the lab calls Recover, which removes what a run left behind when the lab
// died and marks that run failed.

package run

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rabbicse/distcache/lab/internal/config"
	"github.com/rabbicse/distcache/lab/internal/datasets"
	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/rbench"
)

// Load engines.
const (
	// EngineBuiltin is the lab's own load engine (distcache-lab load).
	EngineBuiltin = "builtin"
	// EngineRedisBenchmark is redis-benchmark from the Redis image.
	EngineRedisBenchmark = "redis-benchmark"
)

// Scheduler limits and timeouts.
const (
	// MaxRepeats is the most repeats one run may ask for.
	MaxRepeats = 10
	// MaxVectors is the most vectors a vector run may load.
	MaxVectors = 50_000_000
	// MaxDims is the most dimensions of a synthetic dataset.
	MaxDims = 4096
	// MaxClients is the most search clients of one search step.
	MaxClients = 1000
	// MaxClientSteps is the most search client counts one run may list.
	MaxClientSteps = 16
	// MaxDurationS is the longest search step, in seconds (one hour).
	MaxDurationS = 3600
	// MaxLoaders is the most connections a vector ingest may use.
	MaxLoaders = 64
	// VectorKey is the vector set key the vector workload loads into.
	VectorKey = "lab-vectors"
	// RecommendedCPUs is the host CPU count below which a run carries a
	// warning: the default split puts the servers on 0-3 and the load on 4-7.
	RecommendedCPUs = 8

	// downTimeout bounds removing a target's servers, on a fresh context
	// so it also runs after a cancel.
	downTimeout = 30 * time.Second
	// hostTimeout bounds reading the host description in Start; it may
	// pull the Redis image the first time.
	hostTimeout = 5 * time.Minute
	// liveBuffer is how many events a subscriber may fall behind before it
	// is dropped.
	liveBuffer = 256
	// keptLogs is how many finished runs keep their events in memory.
	keptLogs = 16
	// defaultLoaders is the number of load connections when a vector
	// request leaves it 0.
	defaultLoaders = 8
)

// Event kinds.
const (
	// EventStatus is a human-readable line about the run's progress; Done
	// and Total count target steps (one target in one repeat).
	EventStatus = "status"
	// EventProgress is progress inside a step (preparing a dataset,
	// ingesting); Done and Total are that step's counts.
	EventProgress = "progress"
	// EventSample is one per-second sample; Sample is set.
	EventSample = "sample"
	// EventSummary is one summary row; Summary is set.
	EventSummary = "summary"
	// EventDone is the last event of a run; Text is its final status.
	EventDone = "done"
)

// ErrBusy is returned by Start while another run is active.
var ErrBusy = errors.New("run: another run is active")

// ErrNotActive is returned by Cancel for a run that is not the active one.
var ErrNotActive = errors.New("run: not the active run")

// ErrShutdown is returned by Start once Shutdown has been called.
var ErrShutdown = errors.New("run: the lab is shutting down")

// Request is what a run measures. Exactly one of Vector and KV is set;
// Engine is EngineBuiltin for vector and EngineRedisBenchmark for KV in this
// slice (empty picks the one that fits). Repeats is 1 to MaxRepeats.
type Request struct {
	Shape   deploy.Shape
	Targets []deploy.TargetSpec
	Engine  string
	Repeats int
	Vector  *VectorParams
	KV      *KVParams
}

// DefaultTargets returns the three targets the lab offers: the Redis that
// redisImage runs with its defaults, the same with --io-threads 4, and
// DistCache. The Redis labels name the image's version (see RedisName).
func DefaultTargets(redisImage string) []deploy.TargetSpec {
	redis := RedisName(redisImage)
	return []deploy.TargetSpec{
		{Label: redis + " default", Kind: deploy.KindRedis},
		{Label: redis + " --io-threads 4", Kind: deploy.KindRedis, Flags: []string{"--io-threads", "4"}},
		{Label: "DistCache", Kind: deploy.KindDistCache},
	}
}

// RedisName names the Redis that redisImage runs, from the image's tag:
// "Redis 8.12.2" for redis:8.12.2. An image without a tag, or tagged latest,
// gives plain "Redis", since its version is not known from the name.
func RedisName(redisImage string) string {
	ref := redisImage
	if i := strings.IndexByte(ref, '@'); i >= 0 {
		ref = ref[:i]
	}
	tag := ""
	if i := strings.LastIndexByte(ref, ':'); i > strings.LastIndexByte(ref, '/') {
		tag = ref[i+1:]
	}
	if tag == "" || tag == "latest" {
		return "Redis"
	}
	return "Redis " + tag
}

// Event is one thing that happened in a run. Seq numbers a run's events
// from 1. Kind is one of the Event* constants; Target and Step name where
// it happened, when it happened in a step.
type Event struct {
	Seq     int
	Kind    string
	Target  string
	Step    string
	Text    string
	Sample  *Sample
	Summary *SummaryRow
	Done    int
	Total   int
}

// BuildInfo identifies the lab build; it is copied into Run.LabVersion and
// Run.GitCommit.
type BuildInfo struct {
	Version   string
	GitCommit string
}

// Scheduler runs one benchmark run at a time. It is safe for concurrent use.
type Scheduler struct {
	d     deploy.Deployer
	p     deploy.Preparer
	st    *Store
	cfg   config.Config
	build BuildInfo
	now   func() time.Time

	mu       sync.Mutex
	closed   bool               // Shutdown was called; Start refuses
	runs     sync.WaitGroup     // a Start in progress or a run executing
	starting bool               // Start is checking the host
	active   string             // id of the running run, "" when idle
	cancel   context.CancelFunc // cancels the active run
	logs     map[string]*eventLog
	order    []string // ids in logs, oldest first
}

// eventLog is the events of one run and the channels of its live
// subscribers.
type eventLog struct {
	events []Event
	subs   map[chan Event]struct{}
	done   bool
}

// NewScheduler returns a scheduler that deploys with d, prepares datasets
// with p, stores runs in st, takes the images and CPU sets from cfg and the
// time from now (time.Now when nil).
func NewScheduler(d deploy.Deployer, p deploy.Preparer, st *Store, cfg config.Config, b BuildInfo, now func() time.Time) *Scheduler {
	if now == nil {
		now = time.Now
	}
	return &Scheduler{d: d, p: p, st: st, cfg: cfg, build: b, now: now, logs: map[string]*eventLog{}}
}

// Start checks req and the host's CPUs against the configured CPU sets,
// stores a new run record with status running and runs it in the
// background. It returns the run id, or ErrBusy while another run is
// active, or an error describing what is wrong with the request or the CPU
// sets; nothing is deployed then.
func (s *Scheduler) Start(req Request) (string, error) {
	if s.d == nil {
		return "", errors.New("run: Docker is unavailable")
	}
	req, err := checkRequest(req)
	if err != nil {
		return "", err
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return "", ErrShutdown
	}
	if s.active != "" || s.starting {
		s.mu.Unlock()
		return "", ErrBusy
	}
	s.starting = true
	s.runs.Add(1)
	s.mu.Unlock()
	started := false
	defer func() {
		if !started {
			s.mu.Lock()
			s.starting = false
			s.mu.Unlock()
			s.runs.Done()
		}
	}()

	hctx, cancel := context.WithTimeout(context.Background(), hostTimeout)
	host, err := s.d.Host(hctx)
	cancel()
	if err != nil {
		return "", fmt.Errorf("run: describing the host: %w", err)
	}
	warnings, err := checkCPUs(s.cfg, host)
	if err != nil {
		return "", err
	}

	r, err := s.newRecord(req, host, warnings)
	if err != nil {
		return "", err
	}
	ctx, cancelRun := context.WithCancel(context.Background())
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cancelRun()
		r.Status, r.Error, r.Finished = StatusCancelled, "the lab shut down before the run started", s.now()
		_ = s.st.Save(r)
		return "", ErrShutdown
	}
	s.starting = false
	s.active = r.ID
	s.cancel = cancelRun
	s.addLog(r.ID)
	s.mu.Unlock()
	started = true

	go s.execute(ctx, cancelRun, r, req)
	return r.ID, nil
}

// Cancel cancels the active run id. The run removes its servers and ends
// with status cancelled.
func (s *Scheduler) Cancel(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" || id != s.active {
		return fmt.Errorf("%w: %q", ErrNotActive, id)
	}
	s.cancel()
	return nil
}

// Shutdown stops the scheduler for good: Start refuses from now on, the
// active run (if any) is cancelled, and Shutdown waits until it has removed
// its servers and stored its final state, or until ctx ends, whose error it
// then returns. The lab calls it on SIGTERM so a stopped lab leaves no
// containers running.
func (s *Scheduler) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		s.runs.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Active returns the id of the run in progress; ok is false when none is.
func (s *Scheduler) Active() (id string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active, s.active != ""
}

// Subscribe returns every event of run id so far and a channel of the
// events after them. live is closed after the done event, and at once for a
// run that has finished. A subscriber that falls more than 256 events
// behind is dropped: its channel is closed without a done event, and it
// subscribes again to get the history. cancel ends the subscription.
//
// For a run the scheduler holds no events of (never started in this
// process, or finished long ago) history and live are both nil.
func (s *Scheduler) Subscribe(id string) (history []Event, live <-chan Event, cancel func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.logs[id]
	if l == nil {
		return nil, nil, func() {}
	}
	history = slices.Clone(l.events)
	ch := make(chan Event, liveBuffer)
	if l.done {
		close(ch)
		return history, ch, func() {}
	}
	l.subs[ch] = struct{}{}
	return history, ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, ok := l.subs[ch]; ok {
			delete(l.subs, ch)
			close(ch)
		}
	}
}

// Recover removes every run-scoped container and network the lab left
// behind (Deployer.Cleanup), then marks every stored run with status
// running, other than the active one, failed with the error "lab
// restarted". It marks the runs even when the cleanup fails, and returns
// every error it met.
func (s *Scheduler) Recover(ctx context.Context) error {
	var errs []error
	if s.d != nil {
		if _, err := s.d.Cleanup(ctx); err != nil {
			errs = append(errs, fmt.Errorf("run: removing leftovers: %w", err))
		}
	}
	runs, err := s.st.List()
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	active, _ := s.Active()
	for _, r := range runs {
		if r.Status != StatusRunning || r.ID == active {
			continue
		}
		r.Status = StatusFailed
		r.Error = "lab restarted"
		r.Finished = s.now()
		if err := s.st.Save(r); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// addLog makes the event log of a new run, forgetting the oldest finished
// logs beyond keptLogs. The caller holds s.mu.
func (s *Scheduler) addLog(id string) {
	s.logs[id] = &eventLog{subs: map[chan Event]struct{}{}}
	s.order = append(s.order, id)
	for len(s.order) > keptLogs {
		old := s.order[0]
		if l := s.logs[old]; l != nil && !l.done {
			break
		}
		delete(s.logs, old)
		s.order = s.order[1:]
	}
}

// publish appends e to the log of run id and sends it to every live
// subscriber, dropping one whose buffer is full. A done event closes every
// subscriber's channel.
func (s *Scheduler) publish(id string, e Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publishLocked(id, e)
}

// publishLocked is publish with s.mu held.
func (s *Scheduler) publishLocked(id string, e Event) {
	l := s.logs[id]
	if l == nil || l.done {
		return
	}
	e.Seq = len(l.events) + 1
	l.events = append(l.events, e)
	for ch := range l.subs {
		select {
		case ch <- e:
		default:
			delete(l.subs, ch)
			close(ch)
		}
	}
	if e.Kind == EventDone {
		for ch := range l.subs {
			close(ch)
		}
		l.subs = nil
		l.done = true
	}
}

// checkCPUs checks the configured CPU sets against the host: every CPU must
// exist on the host and the sets must not share one. A host with fewer
// than RecommendedCPUs CPUs gives a warning.
func checkCPUs(cfg config.Config, host deploy.HostInfo) (warnings []string, err error) {
	sets := []struct{ name, spec string }{{"server", cfg.ServerCPUs}, {"load", cfg.LoadCPUs}}
	var parsed [2][]int
	for i, set := range sets {
		cpus, err := config.ParseCPUSet(set.spec)
		if err != nil {
			return nil, fmt.Errorf("run: %s CPUs: %w", set.name, err)
		}
		for _, cpu := range cpus {
			if host.CPUs > 0 && cpu >= host.CPUs {
				return nil, fmt.Errorf("run: %s CPUs %q: CPU %d does not exist, the host has %d CPUs (0-%d)",
					set.name, set.spec, cpu, host.CPUs, host.CPUs-1)
			}
		}
		parsed[i] = cpus
	}
	for _, cpu := range parsed[0] {
		if slices.Contains(parsed[1], cpu) {
			return nil, fmt.Errorf("run: server CPUs %q and load CPUs %q share CPU %d", cfg.ServerCPUs, cfg.LoadCPUs, cpu)
		}
	}
	if host.CPUs < RecommendedCPUs {
		warnings = append(warnings, fmt.Sprintf("the host has %d CPUs, fewer than %d: the servers and the load get fewer CPUs than the default split (servers 0-3, load 4-7)",
			host.CPUs, RecommendedCPUs))
	}
	return warnings, nil
}

// commandName is what a redis-benchmark -t test name looks like.
var commandName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// checkRequest validates req and returns a copy with the defaults filled
// in and no slice shared with the caller.
func checkRequest(req Request) (Request, error) {
	switch req.Shape {
	case deploy.ShapeSingle, deploy.ShapePrimaryReplica:
	case deploy.ShapeCluster3:
		return req, errors.New("run: the cluster3 topology is not available yet")
	default:
		return req, fmt.Errorf("run: unknown topology %q", req.Shape)
	}
	if len(req.Targets) == 0 {
		return req, errors.New("run: pick at least one target")
	}
	targets := make([]deploy.TargetSpec, len(req.Targets))
	seen := map[string]bool{}
	for i, t := range req.Targets {
		if t.Label == "" {
			return req, fmt.Errorf("run: target %d has no label", i+1)
		}
		if seen[t.Label] {
			return req, fmt.Errorf("run: target %q is listed twice", t.Label)
		}
		seen[t.Label] = true
		if t.Kind != deploy.KindRedis && t.Kind != deploy.KindDistCache {
			return req, fmt.Errorf("run: target %q has unknown kind %q", t.Label, t.Kind)
		}
		t.Flags = slices.Clone(t.Flags)
		targets[i] = t
	}
	req.Targets = targets
	if req.Repeats < 1 || req.Repeats > MaxRepeats {
		return req, fmt.Errorf("run: repeats must be 1 to %d, got %d", MaxRepeats, req.Repeats)
	}

	switch {
	case req.Vector != nil && req.KV != nil:
		return req, errors.New("run: pick one scenario, vector or KV, not both")
	case req.Vector != nil:
		if req.Engine == "" {
			req.Engine = EngineBuiltin
		}
		if req.Engine != EngineBuiltin {
			return req, fmt.Errorf("run: the vector scenario runs on the %s engine, not %q", EngineBuiltin, req.Engine)
		}
		v, err := checkVector(*req.Vector)
		if err != nil {
			return req, err
		}
		req.Vector = &v
	case req.KV != nil:
		if req.Engine == "" {
			req.Engine = EngineRedisBenchmark
		}
		if req.Engine != EngineRedisBenchmark {
			return req, fmt.Errorf("run: the KV scenario runs on the %s engine, not %q", EngineRedisBenchmark, req.Engine)
		}
		kv, err := checkKV(*req.KV)
		if err != nil {
			return req, err
		}
		req.KV = &kv
	default:
		return req, errors.New("run: pick a scenario, vector or KV")
	}
	return req, nil
}

// checkVector validates the vector parameters, within the Max* limits,
// and fills in the defaults: the lab's own truth over 1000 queries and 8
// loaders.
func checkVector(v VectorParams) (VectorParams, error) {
	ds, ok := datasets.Lookup(v.Dataset)
	if !ok {
		return v, fmt.Errorf("run: unknown dataset %q", v.Dataset)
	}
	synthetic := ds.Metric == "synthetic"
	switch {
	case v.N < 0:
		return v, fmt.Errorf("run: the vector count must not be negative, got %d", v.N)
	case v.N > MaxVectors:
		return v, fmt.Errorf("run: the vector count must be at most %d, got %d", MaxVectors, v.N)
	case synthetic && v.Dims > MaxDims:
		return v, fmt.Errorf("run: the synthetic dataset may have at most %d dimensions, got %d", MaxDims, v.Dims)
	case v.Loaders > MaxLoaders:
		return v, fmt.Errorf("run: loaders must be at most %d, got %d", MaxLoaders, v.Loaders)
	case len(v.Clients) > MaxClientSteps:
		return v, fmt.Errorf("run: give at most %d search client counts, got %d", MaxClientSteps, len(v.Clients))
	case v.DurationS > MaxDurationS:
		return v, fmt.Errorf("run: the search duration must be at most %ds, got %ds", MaxDurationS, v.DurationS)
	case synthetic && v.N < 1:
		return v, errors.New("run: the synthetic dataset needs a vector count of at least 1")
	case synthetic && v.Dims < 1:
		return v, errors.New("run: the synthetic dataset needs at least 1 dimension")
	case v.K < 1 || v.K > deploy.TruthDepth:
		return v, fmt.Errorf("run: k must be 1 to %d, got %d", deploy.TruthDepth, v.K)
	case v.M < 0 || v.EFBuild < 0 || v.EFSearch < 0:
		return v, errors.New("run: M, EF build and EF search must not be negative")
	case v.Loaders < 0:
		return v, fmt.Errorf("run: loaders must not be negative, got %d", v.Loaders)
	case v.TruthQueries < 0:
		return v, fmt.Errorf("run: truth queries must not be negative, got %d", v.TruthQueries)
	case len(v.Clients) == 0:
		return v, errors.New("run: give at least one search client count")
	case v.DurationS < 1:
		return v, fmt.Errorf("run: the search duration must be at least 1s, got %ds", v.DurationS)
	}
	switch v.Quant {
	case "Q8", "BIN", "NOQUANT":
	default:
		return v, fmt.Errorf("run: quant must be Q8, BIN or NOQUANT, got %q", v.Quant)
	}
	for _, c := range v.Clients {
		if c < 1 || c > MaxClients {
			return v, fmt.Errorf("run: search client counts must be 1 to %d, got %d", MaxClients, c)
		}
	}
	v.Clients = slices.Clone(v.Clients)
	v.Metric = ds.Metric
	v.Truth = TruthLabCosine
	if v.TruthQueries == 0 {
		v.TruthQueries = deploy.TruthQueries
	}
	if v.Loaders == 0 {
		v.Loaders = defaultLoaders
	}
	if !synthetic {
		// Set from the manifest once the dataset is prepared.
		v.Dims, v.Seed, v.DatasetSHA256, v.ShippedAgreement = 0, 0, "", 0
	}
	return v, nil
}

// checkKV validates the redis-benchmark cells.
func checkKV(kv KVParams) (KVParams, error) {
	if len(kv.Tests) == 0 {
		return kv, errors.New("run: give at least one KV test")
	}
	tests := make([]rbench.KVTest, len(kv.Tests))
	names := map[string]bool{}
	for i, t := range kv.Tests {
		switch {
		case t.Name == "":
			return kv, fmt.Errorf("run: KV test %d has no name", i+1)
		case names[t.Name]:
			return kv, fmt.Errorf("run: KV test %q is listed twice", t.Name)
		case t.Clients < 1 || t.Pipeline < 1 || t.Requests < 1 || t.Keyspace < 1:
			return kv, fmt.Errorf("run: KV test %q: clients, pipeline, requests and keyspace must be at least 1", t.Name)
		case t.ValueSize < 0:
			return kv, fmt.Errorf("run: KV test %q: the value size must not be negative", t.Name)
		case len(t.Commands) == 0:
			return kv, fmt.Errorf("run: KV test %q has no commands", t.Name)
		}
		for _, c := range t.Commands {
			if !commandName.MatchString(c) {
				return kv, fmt.Errorf("run: KV test %q: bad command name %q", t.Name, c)
			}
		}
		names[t.Name] = true
		t.Commands = slices.Clone(t.Commands)
		tests[i] = t
	}
	return KVParams{Tests: tests}, nil
}

// newRecord stores the record of a new run with status running and
// returns it.
func (s *Scheduler) newRecord(req Request, host deploy.HostInfo, warnings []string) (*Run, error) {
	now := s.now()
	id, err := s.st.NextID(now)
	if err != nil {
		return nil, err
	}
	r := &Run{
		ID:         id,
		Status:     StatusRunning,
		Created:    now,
		LabVersion: s.build.Version,
		GitCommit:  s.build.GitCommit,
		Hosts:      []deploy.HostInfo{host},
		Topology:   req.Shape,
		Load:       Load{Engine: req.Engine, LoadCPUs: s.cfg.LoadCPUs, Host: "local", Repeats: req.Repeats},
		Warnings:   warnings,
	}
	for _, t := range req.Targets {
		r.Targets = append(r.Targets, Target{
			Label:      t.Label,
			Kind:       t.Kind,
			Image:      s.cfg.RedisImage,
			Flags:      deploy.ServerFlags(t),
			ServerCPUs: s.cfg.ServerCPUs,
		})
	}
	if req.Vector != nil {
		v := *req.Vector
		r.Scenario = Scenario{Kind: ScenarioVector, Vector: &v}
	} else {
		r.Scenario = Scenario{Kind: ScenarioKV, KV: req.KV}
	}
	if err := s.st.Save(r); err != nil {
		return nil, err
	}
	return r, nil
}

// execute runs r to the end, stores its final state, publishes the done
// event and frees the scheduler for the next run. A run cancelled by
// Shutdown records why.
func (s *Scheduler) execute(ctx context.Context, cancel context.CancelFunc, r *Run, req Request) {
	defer s.runs.Done()
	defer cancel()
	x := &execution{s: s, r: r, req: req}
	err := x.run(ctx)
	switch {
	case err == nil:
		r.Status = StatusDone
	case ctx.Err() != nil:
		r.Status = StatusCancelled
		s.mu.Lock()
		if s.closed {
			r.Error = "cancelled: the lab shut down"
		}
		s.mu.Unlock()
	default:
		r.Status = StatusFailed
		r.Error = err.Error()
	}
	r.Finished = s.now()
	saveErr := s.st.Save(r)

	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Status == StatusFailed {
		s.publishLocked(r.ID, Event{Kind: EventStatus, Text: "failed: " + r.Error})
	}
	if saveErr != nil {
		s.publishLocked(r.ID, Event{Kind: EventStatus, Text: "storing the result failed: " + saveErr.Error()})
	}
	s.publishLocked(r.ID, Event{Kind: EventDone, Text: r.Status})
	s.active = ""
	s.cancel = nil
}
