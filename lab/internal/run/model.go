// Package run holds the lab's run record and what is done with it: the
// JSON store (one file per run), the JSON and CSV exports, and the
// comparison of two runs. Numbers are kept exactly as measured; every
// record carries the server versions, flags, CPU sets and host CPU model
// the numbers were measured with.
package run

import (
	"strings"
	"time"

	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/rbench"
)

// Run statuses.
const (
	StatusRunning   = "running"
	StatusDone      = "done"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
)

// Scenario kinds.
const (
	ScenarioVector = "vector"
	ScenarioKV     = "kv"
)

// TruthLabCosine names the lab's own exact cosine ground truth.
const TruthLabCosine = "lab-cosine"

// Run is one stored benchmark run: its setup, the per-second samples and
// one summary row per target, step and repeat. ID has the form
// YYYY-MM-DD-NNNN. Commands are the equivalent docker and load command
// lines, for reproduction.
type Run struct {
	ID         string            `json:"id"`
	Status     string            `json:"status"`
	Error      string            `json:"error"`
	Created    time.Time         `json:"created"`
	Finished   time.Time         `json:"finished"`
	LabVersion string            `json:"lab_version"`
	GitCommit  string            `json:"git_commit"`
	Hosts      []deploy.HostInfo `json:"hosts"`
	Link       *Link             `json:"link"`
	Topology   deploy.Shape      `json:"topology"`
	Targets    []Target          `json:"targets"`
	Load       Load              `json:"load"`
	Scenario   Scenario          `json:"scenario"`
	Warnings   []string          `json:"warnings"`
	Samples    []Sample          `json:"samples"`
	Summary    []SummaryRow      `json:"summary"`
	Commands   []string          `json:"commands"`
}

// Link is a measured network link between two hosts. The first slice runs
// on one host and leaves Run.Link nil.
type Link struct {
	Tool       string    `json:"tool"`
	MbitS      float64   `json:"mbit_s"`
	MeasuredAt time.Time `json:"measured_at"`
}

// Target is one server under test: its label as shown in the UI, the
// version from INFO server, the image and its digest, for a DistCache
// target the binary volume and the sha256 of the binaries it ran (the
// DistCache build; the Redis image only hosts it), the server flags it ran
// with, the CPUs it was pinned to and its nodes.
type Target struct {
	Label       string      `json:"label"`
	Kind        deploy.Kind `json:"kind"`
	Version     string      `json:"version"`
	Image       string      `json:"image"`
	ImageDigest string      `json:"image_digest"`
	BinVolume   string      `json:"bin_volume,omitempty"`
	BinSHA256   string      `json:"bin_sha256,omitempty"`
	Flags       []string    `json:"flags"`
	ServerCPUs  string      `json:"server_cpus"`
	Nodes       []NodeRef   `json:"nodes"`
}

// NodeRef is one server node of a target: primary or replica, the host it
// ran on and its container.
type NodeRef struct {
	Role        string `json:"role"`
	Host        string `json:"host"`
	ContainerID string `json:"container_id"`
}

// Load describes the load generator: the engine (builtin or
// redis-benchmark), the CPUs it was pinned to, its host and the number of
// repeats.
type Load struct {
	Engine   string `json:"engine"`
	LoadCPUs string `json:"load_cpus"`
	Host     string `json:"host"`
	Repeats  int    `json:"repeats"`
}

// Scenario is what was measured: Kind is ScenarioVector or ScenarioKV and
// the matching parameter field is set.
type Scenario struct {
	Kind   string        `json:"kind"`
	Vector *VectorParams `json:"vector,omitempty"`
	KV     *KVParams     `json:"kv,omitempty"`
}

// VectorParams are the parameters of a vector scenario. Truth names the
// ground truth recall is measured against (TruthLabCosine); ShippedAgreement
// is how well the lab's truth agrees with the dataset's own, when it has one.
// Seed and Dims choose the synthetic dataset; for a prepared dataset Dims
// comes from its manifest. N 0 means every base vector of a prepared
// dataset and is replaced by the count once the dataset is prepared.
type VectorParams struct {
	Dataset          string  `json:"dataset"`
	Seed             uint64  `json:"seed,omitempty"`
	DatasetSHA256    string  `json:"dataset_sha256"`
	Metric           string  `json:"metric"`
	Quant            string  `json:"quant"`
	Truth            string  `json:"truth"`
	Dims             int     `json:"dims"`
	N                int     `json:"n"`
	K                int     `json:"k"`
	M                int     `json:"m"`
	EFBuild          int     `json:"ef_build"`
	EFSearch         int     `json:"ef_search"`
	Loaders          int     `json:"loaders"`
	TruthQueries     int     `json:"truth_queries"`
	Clients          []int   `json:"clients"`
	DurationS        int     `json:"duration_s"`
	ShippedAgreement float64 `json:"shipped_agreement"`
}

// KVParams are the redis-benchmark cells of a key-value scenario.
type KVParams struct {
	Tests []rbench.KVTest `json:"tests"`
}

// Sample is one second of one step of one target in one repeat, as the
// load engine measured it.
type Sample struct {
	Target  string `json:"target"`
	Step    string `json:"step"`
	Repeat  int    `json:"repeat"`
	Second  int    `json:"second"`
	Clients int    `json:"clients"`
	Ops     int64  `json:"ops"`
	P50us   int64  `json:"p50_us"`
	P99us   int64  `json:"p99_us"`
	P999us  int64  `json:"p999_us"`
	Errors  int64  `json:"errors"`
}

// Kinds of summary row: what a step measured.
const (
	// RowIngest is the ingest of a vector run: ingest time, catch-up and
	// memory.
	RowIngest = "ingest"
	// RowRecall is the recall measured before the searches.
	RowRecall = "recall"
	// RowSearch is one timed search at one client count: ops/s,
	// latencies, errors and the recall it ran at.
	RowSearch = "search"
	// RowKV is one redis-benchmark command of one KV cell.
	RowKV = "kv"
)

// SummaryRow is the result of one step of one target in one repeat. A step
// fills only the fields it measures and leaves the others zero; Kind says
// which fields those are, so a measured zero (a search where every request
// failed) is told apart from a field the step does not measure. Medians
// over repeats are computed when shown or compared, never stored.
//
// Errors counts the requests of a search step that got an error reply; Ops
// counts only the successful ones. redis-benchmark reports no error count,
// so KV rows leave it 0.
type SummaryRow struct {
	Target            string  `json:"target"`
	Step              string  `json:"step"`
	Repeat            int     `json:"repeat"`
	Kind              string  `json:"kind,omitempty"`
	Ops               float64 `json:"ops"`
	Errors            int64   `json:"errors"`
	P50us             float64 `json:"p50_us"`
	P99us             float64 `json:"p99_us"`
	Recall            float64 `json:"recall"`
	IngestS           float64 `json:"ingest_s"`
	CatchUpMs         float64 `json:"catch_up_ms"`
	MemBytes          uint64  `json:"mem_bytes"`
	KeyMemBytes       uint64  `json:"key_mem_bytes"`
	ContainerMemBytes uint64  `json:"container_mem_bytes"`
	BytesPerVector    float64 `json:"bytes_per_vector"`
}

// MeasuresSpeed reports whether s is a step that measures ops/s and
// latencies (a vector search or a KV command), so a zero there is a result.
func (s SummaryRow) MeasuresSpeed() bool {
	return s.Kind == RowSearch || s.Kind == RowKV
}

// MeasuresRecall reports whether s is a vector step that carries a recall
// (the recall step and every search), so a recall of 0 is a result.
func (s SummaryRow) MeasuresRecall() bool {
	return s.Kind == RowRecall || s.Kind == RowSearch
}

// rowKind returns the kind of row s of run r. Records written before rows
// carried a kind are classified by scenario and step name: in a vector run
// "ingest", "recall" and "search c<n>", every row of a KV run a command.
func rowKind(r *Run, s SummaryRow) string {
	if s.Kind != "" {
		return s.Kind
	}
	switch {
	case r.Scenario.Kind == ScenarioKV:
		return RowKV
	case s.Step == RowIngest, s.Step == RowRecall:
		return s.Step
	case strings.HasPrefix(s.Step, "search"):
		return RowSearch
	}
	return ""
}
