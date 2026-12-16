// The body of a run: preparing the dataset, then for each repeat and each
// target deploying the servers, running the vector or KV step against them
// and removing them again, turning the load engine's output into samples,
// summary rows and events.

package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/lab/internal/datasets"
	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/loadproto"
	"github.com/rabbicse/distcache/lab/internal/rbench"
)

// execution is one run in progress. Only the run's goroutine touches it.
type execution struct {
	s   *Scheduler
	r   *Run
	req Request

	// done and total count target steps for status events.
	done, total int
}

// publish sends e as an event of this run.
func (x *execution) publish(e Event) { x.s.publish(x.r.ID, e) }

// status publishes a status line.
func (x *execution) status(target, text string) {
	x.publish(Event{Kind: EventStatus, Target: target, Text: text, Done: x.done, Total: x.total})
}

// run prepares the dataset and runs every target in every repeat, repeats
// outermost. It returns the first error; the record is saved after each
// target step.
func (x *execution) run(ctx context.Context) error {
	for _, w := range x.r.Warnings {
		x.status("", "warning: "+w)
	}
	if x.req.Vector != nil {
		if err := x.prepare(ctx); err != nil {
			return err
		}
	}
	x.total = x.req.Repeats * len(x.req.Targets)
	for rep := 1; rep <= x.req.Repeats; rep++ {
		for i, spec := range x.req.Targets {
			if err := ctx.Err(); err != nil {
				return err
			}
			err := x.target(ctx, rep, i, spec)
			x.done++
			saveErr := x.s.st.Save(x.r)
			if err != nil {
				return fmt.Errorf("%s, repeat %d: %w", spec.Label, rep, err)
			}
			if saveErr != nil {
				return saveErr
			}
		}
	}
	x.status("", "finished")
	return nil
}

// prepare makes the dataset ready and records what the manifest says about
// it: the vector count when the request asked for every vector, the
// dimensions, the source hash and the agreement with the shipped truth.
func (x *execution) prepare(ctx context.Context) error {
	v := x.r.Scenario.Vector
	ds, _ := datasets.Lookup(v.Dataset)
	if ds.Metric == "synthetic" {
		return nil
	}
	if x.s.p == nil {
		return errors.New("no dataset preparer")
	}
	x.status("", "preparing dataset "+ds.Name)
	m, err := x.s.p.Prepare(ctx, ds, v.N, func(line string) {
		x.publish(Event{Kind: EventProgress, Step: "prepare", Text: line})
	})
	if err != nil {
		return fmt.Errorf("preparing dataset %s: %w", ds.Name, err)
	}
	if v.N == 0 {
		v.N = m.Base
	}
	v.Dims = m.Dims
	v.DatasetSHA256 = m.SourceSHA256
	name := datasets.TruthName(v.N, deploy.TruthDepth)
	for _, t := range m.Truth {
		if t.File == name {
			v.ShippedAgreement = t.ShippedAgreement
		}
	}
	// The request's copy drives the load command.
	*x.req.Vector = *v
	return x.s.st.Save(x.r)
}

// target deploys spec, runs the step body against it and always removes
// it again, on a fresh context so a cancelled run cleans up too.
func (x *execution) target(ctx context.Context, rep, i int, spec deploy.TargetSpec) (err error) {
	x.status(spec.Label, fmt.Sprintf("repeat %d/%d: %s: starting the servers", rep, x.req.Repeats, spec.Label))
	topo := deploy.Topology{
		RunID:      x.r.ID,
		Index:      (rep-1)*len(x.req.Targets) + i + 1,
		Shape:      x.req.Shape,
		Target:     spec,
		Image:      x.s.cfg.RedisImage,
		ServerCPUs: x.s.cfg.ServerCPUs,
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.Background(), downTimeout)
		defer cancel()
		if derr := x.s.d.Down(dctx, x.r.ID); derr != nil && err == nil {
			err = fmt.Errorf("removing the servers: %w", derr)
		}
	}()
	ep, err := x.s.d.Up(ctx, topo)
	if err != nil {
		return err
	}
	if len(ep.Nodes) == 0 {
		return errors.New("the deployment has no nodes")
	}
	if rep == 1 {
		t := &x.r.Targets[i]
		t.Version = ep.Version
		t.ImageDigest = ep.ImageDigest
		if spec.Kind == deploy.KindDistCache {
			t.BinVolume, t.BinSHA256 = ep.BinVolume, ep.BinSHA256
		}
		t.Nodes = nil
		for _, n := range ep.Nodes {
			t.Nodes = append(t.Nodes, NodeRef{Role: n.Role, Host: n.Host, ContainerID: n.ID})
		}
		x.r.Commands = append(x.r.Commands, ep.Commands...)
	}
	x.status(spec.Label, fmt.Sprintf("repeat %d/%d: %s: running", rep, x.req.Repeats, labelWithVersion(spec.Label, ep.Version)))
	if x.req.Vector != nil {
		return x.vector(ctx, rep, spec.Label, ep)
	}
	return x.kv(ctx, rep, spec.Label, ep)
}

// vector runs the vector workload against ep: used_memory before, the load
// container with its output decoded as it arrives (with replicas, the load
// engine measures their catch-up right after the ingest), then the
// container memory, MEMORY USAGE of the key and used_memory after. It adds
// one summary row per result; the memory figures and the catch-up time go
// on the ingest row, and each search row carries the recall.
func (x *execution) vector(ctx context.Context, rep int, label string, ep deploy.Endpoints) error {
	v := x.req.Vector
	primary := ep.Nodes[0]
	before, err := usedMemory(ctx, x.s.d, primary)
	if err != nil {
		return err
	}

	var rows []SummaryRow
	var loadErr string
	var catchUp float64
	gotCatchUp := false
	// recall is the recall measured before the searches; every search row
	// carries it, so a speed number is never shown without its recall.
	var recall float64
	dec := &lineDecoder{fn: func(m loadproto.Message) error {
		switch m.Type {
		case loadproto.TypeProgress:
			x.publish(Event{Kind: EventProgress, Target: label, Step: m.Phase, Done: int(m.Done), Total: int(m.Total)})
		case loadproto.TypeSample:
			sm := Sample{
				Target: label, Step: vectorStep(m), Repeat: rep, Second: m.Second, Clients: m.Clients,
				Ops: m.Ops, P50us: m.P50us, P99us: m.P99us, P999us: m.P999us, Errors: m.Errors,
			}
			x.r.Samples = append(x.r.Samples, sm)
			x.publish(Event{Kind: EventSample, Target: label, Step: sm.Step, Sample: &sm})
		case loadproto.TypeResult:
			if m.Phase == loadproto.PhaseCatchUp {
				catchUp, gotCatchUp = m.CatchUpMs, true
				return nil
			}
			row := SummaryRow{Target: label, Step: vectorStep(m), Repeat: rep}
			switch m.Phase {
			case loadproto.PhaseIngest:
				row.Kind = RowIngest
				row.IngestS = m.IngestSeconds
			case loadproto.PhaseRecall:
				row.Kind = RowRecall
				row.Recall = m.Recall
				recall = m.Recall
			case loadproto.PhaseSearch:
				row.Kind = RowSearch
				row.Ops, row.P50us, row.P99us = m.QPS, float64(m.P50us), float64(m.P99us)
				row.Errors = m.Errors
				row.Recall = recall
			}
			rows = append(rows, row)
		case loadproto.TypeError:
			loadErr = m.Err
		}
		return nil
	}}
	cmdLine, err := x.s.d.RunLoad(ctx, deploy.LoadSpec{
		RunID:        x.r.ID,
		Network:      ep.Network,
		LoadCPUs:     x.s.cfg.LoadCPUs,
		Cmd:          vectorCmd(primary.Addr, replicaAddrs(ep), v),
		DatasetMount: v.Metric != "synthetic",
	}, dec)
	dec.flush()
	if rep == 1 && cmdLine != "" {
		x.r.Commands = append(x.r.Commands, cmdLine)
	}
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case loadErr != "":
		return fmt.Errorf("load: %s", loadErr)
	case err != nil:
		return err
	case dec.err != nil:
		return fmt.Errorf("reading the load output: %w", dec.err)
	}
	ingest := -1
	for i, row := range rows {
		if row.Step == loadproto.PhaseIngest {
			ingest = i
		}
	}
	if ingest < 0 {
		return errors.New("the load gave no ingest result")
	}
	if len(replicaAddrs(ep)) > 0 && !gotCatchUp {
		return errors.New("the load gave no catch-up result for the replicas")
	}
	stats, err := x.s.d.Stats(ctx, x.r.ID)
	if err != nil {
		return fmt.Errorf("container stats: %w", err)
	}
	keyMem, err := memoryUsage(ctx, x.s.d, primary, VectorKey)
	if err != nil {
		return err
	}
	after, err := usedMemory(ctx, x.s.d, primary)
	if err != nil {
		return err
	}
	row := &rows[ingest]
	row.CatchUpMs = catchUp
	row.KeyMemBytes = keyMem
	for _, st := range stats {
		if st.Node == primary.Name {
			row.ContainerMemBytes = st.ContainerMemBytes
		}
	}
	delta := float64(after) - float64(before)
	if after > before {
		row.MemBytes = after - before
	}
	if v.N > 0 {
		row.BytesPerVector = delta / float64(v.N)
	}
	x.addRows(rows)
	return nil
}

// vectorStep names the step of a vector message: the phase, or
// "search c<clients>" for a search.
func vectorStep(m loadproto.Message) string {
	if m.Phase == loadproto.PhaseSearch {
		return "search c" + strconv.Itoa(m.Clients)
	}
	return m.Phase
}

// replicaAddrs returns the host:port of every replica of ep.
func replicaAddrs(ep deploy.Endpoints) []string {
	var out []string
	for _, n := range ep.Nodes {
		if n.Role == "replica" {
			out = append(out, n.Addr)
		}
	}
	return out
}

// vectorCmd is the load container's command for v against addr, measuring
// the catch-up of replicas (none for a single node).
func vectorCmd(addr string, replicas []string, v *VectorParams) []string {
	cmd := []string{"distcache-lab", "load", "vector", "--addr", addr, "--key", VectorKey}
	if len(replicas) > 0 {
		cmd = append(cmd, "--replicas", strings.Join(replicas, ","))
	}
	if v.Metric == "synthetic" {
		cmd = append(cmd, "--dataset", "synthetic",
			"--n", strconv.Itoa(v.N),
			"--dims", strconv.Itoa(v.Dims),
			"--seed", strconv.FormatUint(v.Seed, 10))
	} else {
		cmd = append(cmd, "--dataset", deploy.DatasetsMount+"/"+v.Dataset, "--n", strconv.Itoa(v.N))
	}
	clients := make([]string, len(v.Clients))
	for i, c := range v.Clients {
		clients[i] = strconv.Itoa(c)
	}
	return append(cmd,
		"--k", strconv.Itoa(v.K),
		"--quant", v.Quant,
		"--m", strconv.Itoa(v.M),
		"--ef-build", strconv.Itoa(v.EFBuild),
		"--ef-search", strconv.Itoa(v.EFSearch),
		"--loaders", strconv.Itoa(v.Loaders),
		"--clients", strings.Join(clients, ","),
		"--duration", (time.Duration(v.DurationS) * time.Second).String(),
		"--recall-queries", strconv.Itoa(v.TruthQueries),
	)
}

// kv runs every redis-benchmark cell against ep: FLUSHALL on the primary,
// then the load container and its CSV. With replicas the container runs
// redis-benchmark under "distcache-lab load kv", which measures the
// replicas' catch-up over RESP the moment redis-benchmark exits and reports
// it after the CSV. Each CSV row becomes a summary row named "<cell>
// <command>" carrying the cell's catch-up time.
func (x *execution) kv(ctx context.Context, rep int, label string, ep deploy.Endpoints) error {
	primary := ep.Nodes[0]
	replicas := replicaAddrs(ep)
	for _, t := range x.req.KV.Tests {
		x.publish(Event{Kind: EventProgress, Target: label, Step: t.Name, Text: "redis-benchmark " + t.Name})
		if _, err := x.s.d.Exec(ctx, primary, []string{"redis-cli", "-p", deploy.ServerPort, "FLUSHALL"}); err != nil {
			return fmt.Errorf("FLUSHALL before %s: %w", t.Name, err)
		}
		cmd := rbench.Args(primary.Name, t)
		if len(replicas) > 0 {
			cmd = rbench.WrapArgs(primary.Addr, replicas, cmd)
		}
		var out bytes.Buffer
		cmdLine, err := x.s.d.RunLoad(ctx, deploy.LoadSpec{
			RunID:    x.r.ID,
			Network:  ep.Network,
			LoadCPUs: x.s.cfg.LoadCPUs,
			Cmd:      cmd,
		}, &out)
		if rep == 1 && cmdLine != "" {
			x.r.Commands = append(x.r.Commands, cmdLine)
		}
		var catchUp float64
		var gotCatchUp bool
		var loadErr string
		csv, perr := rbench.SplitOutput(out.String(), func(m loadproto.Message) error {
			switch {
			case m.Type == loadproto.TypeError:
				loadErr = m.Err
			case m.Type == loadproto.TypeResult && m.Phase == loadproto.PhaseCatchUp:
				catchUp, gotCatchUp = m.CatchUpMs, true
			}
			return nil
		})
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case loadErr != "":
			return fmt.Errorf("%s: load: %s", t.Name, loadErr)
		case err != nil:
			return fmt.Errorf("%s: %w", t.Name, err)
		case perr != nil:
			return fmt.Errorf("%s: reading the load output: %w", t.Name, perr)
		case len(replicas) > 0 && !gotCatchUp:
			return fmt.Errorf("%s: the load gave no catch-up result for the replicas", t.Name)
		}
		results, err := rbench.ParseCSV(strings.NewReader(csv))
		if err != nil {
			return fmt.Errorf("%s: %w", t.Name, err)
		}
		rows := make([]SummaryRow, 0, len(results))
		for _, res := range results {
			rows = append(rows, SummaryRow{
				Target:    label,
				Step:      t.Name + " " + res.Test,
				Repeat:    rep,
				Kind:      RowKV,
				Ops:       res.RPS,
				P50us:     res.P50Ms * 1000,
				P99us:     res.P99Ms * 1000,
				CatchUpMs: catchUp,
			})
		}
		x.addRows(rows)
	}
	return nil
}

// addRows adds rows to the record and publishes them. A row whose requests
// got error replies also adds a warning to the run, so the errors show at
// the top of the run's page as well as in its tables.
func (x *execution) addRows(rows []SummaryRow) {
	for _, row := range rows {
		x.r.Summary = append(x.r.Summary, row)
		x.publish(Event{Kind: EventSummary, Target: row.Target, Step: row.Step, Summary: &row})
		if row.Errors > 0 {
			x.warn(fmt.Sprintf("%s, repeat %d, %s: %d requests got an error reply; ops/s counts only the requests that succeeded",
				row.Target, row.Repeat, row.Step, row.Errors))
		}
	}
}

// warn adds w to the run's warnings and publishes it as a status line.
func (x *execution) warn(w string) {
	x.r.Warnings = append(x.r.Warnings, w)
	x.status("", "warning: "+w)
}

// usedMemory reads used_memory from INFO memory on n.
func usedMemory(ctx context.Context, d deploy.Deployer, n deploy.Node) (uint64, error) {
	out, err := d.Exec(ctx, n, []string{"redis-cli", "-p", deploy.ServerPort, "INFO", "memory"})
	if err != nil {
		return 0, fmt.Errorf("INFO memory: %w", err)
	}
	v, err := strconv.ParseUint(deploy.InfoField(out, "used_memory"), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("INFO memory of %s: used_memory: %w", n.Name, err)
	}
	return v, nil
}

// memoryUsage reads MEMORY USAGE key on n.
func memoryUsage(ctx context.Context, d deploy.Deployer, n deploy.Node, key string) (uint64, error) {
	out, err := d.Exec(ctx, n, []string{"redis-cli", "-p", deploy.ServerPort, "MEMORY", "USAGE", key})
	if err != nil {
		return 0, fmt.Errorf("MEMORY USAGE: %w", err)
	}
	v, err := strconv.ParseUint(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("MEMORY USAGE %s on %s: %q is not a byte count", key, n.Name, strings.TrimSpace(out))
	}
	return v, nil
}

// maxPendingLine bounds the unterminated output lineDecoder keeps; a
// protocol line is far smaller.
const maxPendingLine = 1 << 20

// lineDecoder decodes the load protocol from the load container's output
// as it is written, calling fn for each message. It never fails a write, so
// the container's output is always drained; the first decoding error is
// kept in err and later lines are skipped.
type lineDecoder struct {
	fn  func(loadproto.Message) error
	buf []byte
	err error
}

// Write implements io.Writer.
func (d *lineDecoder) Write(p []byte) (int, error) {
	d.buf = append(d.buf, p...)
	for {
		i := bytes.IndexByte(d.buf, '\n')
		if i < 0 {
			break
		}
		d.line(d.buf[:i+1])
		d.buf = d.buf[i+1:]
	}
	if len(d.buf) > maxPendingLine && d.err == nil {
		d.err = fmt.Errorf("a load output line is longer than %d bytes", maxPendingLine)
		d.buf = nil
	}
	if len(d.buf) == 0 {
		d.buf = nil
	}
	return len(p), nil
}

// flush decodes a last line that had no newline.
func (d *lineDecoder) flush() {
	if len(d.buf) > 0 {
		d.line(d.buf)
		d.buf = nil
	}
}

// line decodes one line unless an earlier line failed.
func (d *lineDecoder) line(b []byte) {
	if d.err != nil {
		return
	}
	d.err = loadproto.Decode(bytes.NewReader(b), d.fn)
}

// labelWithVersion names a target for the status line: its label, then the
// version the server reported unless the label already carries it (the
// default Redis labels name the image tag).
func labelWithVersion(label, version string) string {
	if version == "" || strings.Contains(label, version) {
		return label
	}
	return label + " " + version
}
