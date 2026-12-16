// FakeDeployer: a scripted deploy.Deployer and deploy.Preparer for tests of
// the scheduler and the web UI, so they run without Docker.

package labtest

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/rabbicse/distcache/lab/internal/datasets"
	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/loadproto"
)

// FakeTruthDepth is the truth depth the fake's prepared manifests use; it
// matches deploy.TruthDepth.
const FakeTruthDepth = deploy.TruthDepth

// FakeDeployer is a scripted deploy.Deployer and deploy.Preparer. Its
// RunLoad writes canned output (load protocol lines for the vector engine,
// KVCSV for redis-benchmark) and every call is recorded, so a test can check
// the order of Up, load and Down. Set the exported fields before the first
// call.
type FakeDeployer struct {
	// Info is what Host returns.
	Info deploy.HostInfo
	// LoadErr, when set, is returned by RunLoad after its output.
	LoadErr error
	// Block makes RunLoad wait for its context to end.
	Block bool
	// LoadStarted, when set, gets a value each time RunLoad starts.
	LoadStarted chan struct{}
	// VectorOutput, when set, replaces WriteVectorOutput as the output of
	// a vector load.
	VectorOutput func(w io.Writer)
	// NoCatchUp leaves the catch-up result out of a load with replicas.
	NoCatchUp bool

	mu       sync.Mutex
	calls    []string
	loads    []deploy.LoadSpec
	usedMem  uint64
	cleanups int
}

// NewFakeDeployer returns a fake on an 8-CPU host.
func NewFakeDeployer() *FakeDeployer {
	return &FakeDeployer{Info: deploy.HostInfo{Name: "fake", CPUModel: "Fake CPU", CPUs: 8}, usedMem: 1_000_000}
}

// Implements deploy.Deployer and deploy.Preparer.
var (
	_ deploy.Deployer = (*FakeDeployer)(nil)
	_ deploy.Preparer = (*FakeDeployer)(nil)
)

// record appends a call.
func (f *FakeDeployer) record(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}

// Calls returns the recorded calls.
func (f *FakeDeployer) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// Filtered returns the recorded calls that start with one of prefixes.
func (f *FakeDeployer) Filtered(prefixes ...string) []string {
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

// Loads returns the load specs RunLoad was called with, in order.
func (f *FakeDeployer) Loads() []deploy.LoadSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.loads)
}

// Cleanups returns how many times Cleanup was called.
func (f *FakeDeployer) Cleanups() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cleanups
}

// Up returns one primary (and a replica for primary+replica) per call.
func (f *FakeDeployer) Up(ctx context.Context, t deploy.Topology) (deploy.Endpoints, error) {
	f.record("up %s", t.Target.Label)
	ep := deploy.Endpoints{
		Network:     deploy.NetworkName(t.RunID),
		Version:     "8.4.0",
		ImageDigest: "redis@sha256:fake",
		BinVolume:   "distcache-lab-bin-" + FakeBinSHA256[:12],
		BinSHA256:   FakeBinSHA256,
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

// Down records the call.
func (f *FakeDeployer) Down(ctx context.Context, runID string) error {
	f.record("down")
	return nil
}

// Stats returns one node using 7 MB.
func (f *FakeDeployer) Stats(ctx context.Context, runID string) ([]deploy.NodeStats, error) {
	f.record("stats")
	return []deploy.NodeStats{{Node: deploy.ContainerName(runID, 1, "primary"), ContainerMemBytes: 7_000_000}}, nil
}

// Host returns f.Info.
func (f *FakeDeployer) Host(ctx context.Context) (deploy.HostInfo, error) {
	f.record("host")
	return f.Info, nil
}

// Exec answers INFO memory (used_memory grows by 4000 per call), MEMORY
// USAGE of any key (5000), INFO replication (equal offsets; Up's link check
// in the real deployer reads it) and FLUSHALL.
func (f *FakeDeployer) Exec(ctx context.Context, n deploy.Node, cmd []string) (string, error) {
	line := strings.Join(cmd[3:], " ")
	f.record("exec %s %s", n.Role, line)
	switch {
	case line == "INFO memory":
		f.mu.Lock()
		defer f.mu.Unlock()
		v := f.usedMem
		f.usedMem += 4000
		return fmt.Sprintf("# Memory\r\nused_memory:%d\r\n", v), nil
	case strings.HasPrefix(line, "MEMORY USAGE "):
		return "5000\n", nil
	case line == "INFO replication":
		return "# Replication\r\nmaster_repl_offset:1234\r\nslave_repl_offset:1234\r\n", nil
	case line == "FLUSHALL":
		return "OK\n", nil
	}
	return "", fmt.Errorf("fake: unexpected exec %q", line)
}

// RunLoad records the load and writes its canned output.
func (f *FakeDeployer) RunLoad(ctx context.Context, s deploy.LoadSpec, stdout io.Writer) (string, error) {
	f.record("load %s", s.Cmd[0])
	f.mu.Lock()
	f.loads = append(f.loads, s)
	f.mu.Unlock()
	if f.LoadStarted != nil {
		f.LoadStarted <- struct{}{}
	}
	if f.Block {
		<-ctx.Done()
		return "docker run load", ctx.Err()
	}
	switch {
	case slices.Equal(s.Cmd[:min(3, len(s.Cmd))], []string{"distcache-lab", "load", "kv"}):
		io.WriteString(stdout, KVCSV)
		if !f.NoCatchUp {
			_ = loadproto.Encode(stdout, loadproto.Message{Type: loadproto.TypeResult, Phase: loadproto.PhaseCatchUp, CatchUpMs: FakeCatchUpMs})
		}
	case s.Cmd[0] == "distcache-lab":
		if f.VectorOutput != nil {
			f.VectorOutput(stdout)
		} else {
			WriteVectorOutput(stdout)
		}
		if slices.Contains(s.Cmd, "--replicas") && !f.NoCatchUp {
			_ = loadproto.Encode(stdout, loadproto.Message{Type: loadproto.TypeResult, Phase: loadproto.PhaseCatchUp, CatchUpMs: FakeCatchUpMs})
		}
	case s.Cmd[0] == "redis-benchmark":
		io.WriteString(stdout, KVCSV)
	}
	return "docker run load", f.LoadErr
}

// FakeBinSHA256 is the binaries' hash the fake's Up reports.
const FakeBinSHA256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// FakeCatchUpMs is the catch-up time the fake's load reports with replicas:
// after the KV CSV for "distcache-lab load kv", and after the vector output
// when the vector command has --replicas.
const FakeCatchUpMs = 2.5

// Cleanup counts the call and reports 3 removed objects.
func (f *FakeDeployer) Cleanup(ctx context.Context) (int, error) {
	f.mu.Lock()
	f.cleanups++
	f.mu.Unlock()
	f.record("cleanup")
	return 3, nil
}

// Prepare reports one progress line and returns a manifest of 1000 base
// vectors of 100 dimensions with the lab's truth over all of them.
func (f *FakeDeployer) Prepare(ctx context.Context, ds datasets.Dataset, n int, progress func(string)) (datasets.Manifest, error) {
	f.record("prepare %s", ds.Name)
	progress("prepared")
	return datasets.Manifest{Name: ds.Name, Dims: 100, Base: 1000, SourceSHA256: "abc",
		Truth: []datasets.TruthFile{{File: datasets.TruthName(1000, FakeTruthDepth), N: 1000, ShippedAgreement: 0.99}}}, nil
}

// WriteVectorOutput writes the canned output of one vector load with one
// search client count, 1: ingest progress and result, recall, two samples
// and the search result.
func WriteVectorOutput(w io.Writer) {
	WriteVectorSamples(w, 2)
}

// WriteVectorSamples writes the output of one vector load with one search
// client count, 1, and n per-second search samples (second i has 100+10(i-1)
// ops).
func WriteVectorSamples(w io.Writer, n int) {
	msgs := []loadproto.Message{
		{Type: loadproto.TypeProgress, Phase: loadproto.PhaseIngest, Done: 5, Total: 10},
		{Type: loadproto.TypeResult, Phase: loadproto.PhaseIngest, IngestSeconds: 1.5, Total: 10},
		{Type: loadproto.TypeResult, Phase: loadproto.PhaseRecall, Recall: 0.95},
	}
	for i := range n {
		m := loadproto.Message{Type: loadproto.TypeSample, Phase: loadproto.PhaseSearch, Clients: 1, Second: i + 1,
			Ops: int64(100 + 10*i), P50us: int64(50 + i), P99us: int64(90 + i), P999us: int64(120 + i)}
		msgs = append(msgs, m)
	}
	msgs = append(msgs, loadproto.Message{Type: loadproto.TypeResult, Phase: loadproto.PhaseSearch, Clients: 1, Ops: 210, QPS: 105, P50us: 50, P99us: 90, P999us: 120})
	for _, m := range msgs {
		_ = loadproto.Encode(w, m)
	}
}

// KVCSV is redis-benchmark --csv output for SET and GET.
const KVCSV = `"test","rps","avg_latency_ms","min_latency_ms","p50_latency_ms","p95_latency_ms","p99_latency_ms","max_latency_ms"
"SET","120000.00","0.400","0.100","0.383","0.700","0.951","2.000"
"GET","130000.00","0.380","0.090","0.375","0.650","0.900","1.900"
`
