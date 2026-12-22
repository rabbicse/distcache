// Package test holds the lab's end-to-end tests: the whole serve wiring
// (internal/app) runs in-process on 127.0.0.1 against the real Docker
// engine, with freshly built Linux binaries, CPU sets 0 (servers) and 1
// (load) and the password "test". The tests log in over HTTP, start runs,
// follow them through the Results export and check what the lab leaves
// behind. They need LAB_DOCKER=1 (make test-lab LAB_PKG=./test/).
//
// The tests share one lab and its two runs: each test starts the runs it
// needs if no earlier test did, so any one of them can run alone. The
// Results routes they read (/results/{id}/export.json, /export.csv,
// /results/compare) are the ones of the Results pages.
package test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/lab/internal/app"
	"github.com/rabbicse/distcache/lab/internal/config"
	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/docker"
	"github.com/rabbicse/distcache/lab/internal/labtest"
	"github.com/rabbicse/distcache/lab/internal/rbench"
	"github.com/rabbicse/distcache/lab/internal/run"
)

// Test settings.
const (
	// password is the lab's login password in these tests.
	password = "test"
	// image is the image of targets, load containers and the foreign
	// container.
	image = "redis:8.12.2"
	// runTimeout bounds one run, from start to a final status.
	runTimeout = 10 * time.Minute
	// pollEvery is how often a running run's record is read.
	pollEvery = 2 * time.Second
)

// lab is the in-process lab every test shares.
type lab struct {
	base    string         // http://127.0.0.1:<port>
	hc      *http.Client   // logged in, follows no redirects
	app     *app.App       // the wiring serve uses
	srv     *http.Server   // serving app.Handler
	docker  *docker.Client // negotiated client of the same socket
	dataDir string
	foreign string // ID of the unlabelled container started before the runs

	runMu    sync.Mutex
	vectorID string
	kvID     string
	finished map[string]*run.Run // final records by run id
}

// Shared lab state, guarded by labMu. A failed start leaves shared nil, so
// the next test tries again.
var (
	labMu  sync.Mutex
	shared *lab
)

// TestMain runs the tests, then stops the shared lab and removes the
// foreign container and the data directory.
func TestMain(m *testing.M) {
	code := m.Run()
	labMu.Lock()
	if l := shared; l != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		l.srv.Shutdown(ctx)
		if l.foreign != "" {
			rawDocker(ctx, http.MethodDelete, "/containers/"+l.foreign+"?force=1", nil)
		}
		cancel()
		os.RemoveAll(l.dataDir)
	}
	labMu.Unlock()
	os.Exit(code)
}

// socketPath is the Docker socket: DISTCACHE_LAB_DOCKER_SOCKET, else the
// default.
func socketPath() string {
	if s := os.Getenv("DISTCACHE_LAB_DOCKER_SOCKET"); s != "" {
		return s
	}
	return config.DefaultDockerSocket
}

// startLab returns the shared lab, starting it on first use: binaries,
// the foreign container, the serve wiring on 127.0.0.1:0 and a login.
func startLab(t *testing.T) *lab {
	t.Helper()
	labtest.NeedDocker(t)
	labMu.Lock()
	defer labMu.Unlock()
	if shared != nil {
		return shared
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	bins := labtest.BuildBinaries(t)
	socket := socketPath()
	dc := docker.New(socket)
	if _, err := dc.Negotiate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := dc.ImageInspect(ctx, image); err != nil {
		if err := dc.Pull(ctx, image); err != nil {
			t.Fatal(err)
		}
	}

	// A container the lab did not make, started before the runs: the lab
	// must leave it running.
	foreign := "lab-e2e-foreign-" + randomHex()
	status, body := rawDocker(ctx, http.MethodPost, "/containers/create?name="+foreign,
		map[string]any{"Image": image, "Cmd": []string{"sleep", "600"}})
	if status != http.StatusCreated {
		t.Fatalf("creating the foreign container: %d %s", status, body)
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}
	l := &lab{docker: dc, foreign: created.ID, finished: map[string]*run.Run{}}
	ok := false
	defer func() {
		if !ok {
			rawDocker(context.Background(), http.MethodDelete, "/containers/"+created.ID+"?force=1", nil)
			if l.dataDir != "" {
				os.RemoveAll(l.dataDir)
			}
		}
	}()
	if status, body := rawDocker(ctx, http.MethodPost, "/containers/"+created.ID+"/start", nil); status != http.StatusNoContent {
		t.Fatalf("starting the foreign container: %d %s", status, body)
	}

	dir, err := os.MkdirTemp("", "distcache-lab-e2e")
	if err != nil {
		t.Fatal(err)
	}
	l.dataDir = dir
	env := map[string]string{"DISTCACHE_LAB_PASSWORD": password}
	cfg, err := config.Parse([]string{
		"--listen", "127.0.0.1:0",
		"--data", dir,
		"--docker-socket", socket,
		"--bin-dir", bins,
		"--redis-image", image,
		"--server-cpus", "0",
		"--load-cpus", "1",
	}, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.New(cfg, run.BuildInfo{Version: "e2e"}, log.New(os.Stderr, "distcache-lab e2e: ", log.LstdFlags))
	if err != nil {
		t.Fatal(err)
	}
	if a.DockerErr != nil {
		t.Fatalf("the lab sees Docker as unavailable: %v", a.DockerErr)
	}
	l.app = a
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		t.Fatal(err)
	}
	l.srv = &http.Server{Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go l.srv.Serve(ln)
	l.base = "http://" + ln.Addr().String()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	l.hc = &http.Client{
		Jar:           jar,
		Timeout:       time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp := l.post(t, "/login", url.Values{"password": {password}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/runs" {
		t.Fatalf("login: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if code, body := l.get(t, "/runs"); code != http.StatusOK {
		t.Fatalf("GET /runs after login: %d %s", code, body)
	}
	ok = true
	shared = l
	return l
}

// randomHex returns 8 random hex digits.
func randomHex() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// rawDocker sends one request to the Engine API without the lab's client,
// so nothing is labelled or guarded. It returns 0 and the error text when
// the request fails.
func rawDocker(ctx context.Context, method, path string, in any) (int, []byte) {
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath())
		},
	}}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, []byte(err.Error())
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, body)
	if err != nil {
		return 0, []byte(err.Error())
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

// post sends form to the lab as a browser form submission.
func (l *lab) post(t *testing.T, path string, form url.Values) *http.Response {
	t.Helper()
	resp, err := l.hc.PostForm(l.base+path, form)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp
}

// get reads path and returns the status and body.
func (l *lab) get(t *testing.T, path string) (int, []byte) {
	t.Helper()
	resp, err := l.hc.Get(l.base + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, b
}

// vectorRun returns the finished vector run, starting it through POST
// /runs if no test has: the three default targets, single, a synthetic
// set of 2000 vectors of 32 dimensions, clients 1 and 4, 2s, one repeat.
func (l *lab) vectorRun(t *testing.T) *run.Run {
	t.Helper()
	l.runMu.Lock()
	defer l.runMu.Unlock()
	if l.vectorID == "" {
		form := url.Values{
			"shape":     {string(deploy.ShapeSingle)},
			"scenario":  {run.ScenarioVector},
			"dataset":   {"synthetic"},
			"n":         {"2000"},
			"dims":      {"32"},
			"seed":      {"1"},
			"k":         {"10"},
			"quant":     {"Q8"},
			"m":         {"16"},
			"ef_build":  {"200"},
			"ef_search": {""},
			"clients":   {"1,4"},
			"duration":  {"2s"},
			"repeats":   {"1"},
		}
		for _, tg := range run.DefaultTargets(image) {
			form.Add("target", tg.Label)
		}
		resp := l.post(t, "/runs", form)
		loc := resp.Header.Get("Location")
		if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/runs/") || !strings.HasSuffix(loc, "/live") {
			t.Fatalf("POST /runs (vector): %d %q", resp.StatusCode, loc)
		}
		l.vectorID = strings.TrimSuffix(strings.TrimPrefix(loc, "/runs/"), "/live")
	}
	return l.wait(t, l.vectorID)
}

// kvTest is the one redis-benchmark cell of the KV run.
var kvTest = rbench.KVTest{Name: "P1 c10", Clients: 10, Pipeline: 1, Requests: 20000, Keyspace: 1000, Commands: []string{"set", "get"}}

// kvRun returns the finished KV run, starting it if no test has: the
// three default targets as primary+replica, kvTest, one repeat. The UI
// offers only rbench.DefaultKV, which takes minutes, so the run is started
// on the lab's scheduler with the one short cell.
func (l *lab) kvRun(t *testing.T) *run.Run {
	t.Helper()
	l.runMu.Lock()
	defer l.runMu.Unlock()
	if l.kvID == "" {
		id, err := l.app.Scheduler.Start(run.Request{
			Shape:   deploy.ShapePrimaryReplica,
			Targets: run.DefaultTargets(image),
			Repeats: 1,
			KV:      &run.KVParams{Tests: []rbench.KVTest{kvTest}},
		})
		if err != nil {
			t.Fatalf("starting the KV run: %v", err)
		}
		l.kvID = id
	}
	return l.wait(t, l.kvID)
}

// wait polls /results/<id>/export.json until the run is no longer running
// and returns the final record. The caller holds l.runMu.
func (l *lab) wait(t *testing.T, id string) *run.Run {
	t.Helper()
	if r := l.finished[id]; r != nil {
		return r
	}
	deadline := time.Now().Add(runTimeout)
	for {
		code, body := l.get(t, "/results/"+id+"/export.json")
		if code != http.StatusOK {
			t.Fatalf("GET /results/%s/export.json: %d %.300s", id, code, body)
		}
		var r run.Run
		if err := json.Unmarshal(body, &r); err != nil {
			t.Fatalf("export.json of %s: %v", id, err)
		}
		if r.Status != run.StatusRunning {
			l.finished[id] = &r
			return &r
		}
		if time.Now().After(deadline) {
			l.app.Scheduler.Cancel(id)
			t.Fatalf("run %s still running after %s", id, runTimeout)
		}
		time.Sleep(pollEvery)
	}
}

// requireDone fails t unless r finished with status done.
func requireDone(t *testing.T, r *run.Run) {
	t.Helper()
	if r.Status != run.StatusDone {
		t.Fatalf("run %s: status %q, error %q, warnings %q", r.ID, r.Status, r.Error, r.Warnings)
	}
}

// rowsOf returns r's summary rows of target label.
func rowsOf(r *run.Run, label string) []run.SummaryRow {
	var rows []run.SummaryRow
	for _, row := range r.Summary {
		if row.Target == label {
			rows = append(rows, row)
		}
	}
	return rows
}

func TestE2E_VectorSingle(t *testing.T) {
	l := startLab(t)
	r := l.vectorRun(t)
	requireDone(t, r)
	if r.Topology != deploy.ShapeSingle {
		t.Errorf("topology %q", r.Topology)
	}
	if len(r.Targets) != 3 {
		t.Fatalf("%d targets, want 3", len(r.Targets))
	}
	for _, tg := range r.Targets {
		if tg.ImageDigest == "" {
			t.Errorf("%s: no image digest", tg.Label)
		}
		if (tg.Kind == deploy.KindDistCache) != (tg.BinSHA256 != "") {
			t.Errorf("%s (%s): DistCache build %q", tg.Label, tg.Kind, tg.BinSHA256)
		}
		var ingest, recall, searches int
		for _, row := range rowsOf(r, tg.Label) {
			switch {
			case row.Step == "ingest":
				ingest++
				if row.IngestS <= 0 || row.BytesPerVector <= 0 {
					t.Errorf("%s ingest: ingest %gs, %g bytes/vector", tg.Label, row.IngestS, row.BytesPerVector)
				}
			case row.Step == "recall":
				recall++
				if row.Recall < 0.9 {
					t.Errorf("%s recall %g, want >= 0.9", tg.Label, row.Recall)
				}
			case strings.HasPrefix(row.Step, "search "):
				searches++
				if row.Ops <= 0 {
					t.Errorf("%s %s: ops %g", tg.Label, row.Step, row.Ops)
				}
			}
		}
		if ingest != 1 || recall != 1 || searches != 2 {
			t.Errorf("%s: %d ingest, %d recall, %d search rows; want 1, 1, 2", tg.Label, ingest, recall, searches)
		}
	}
	// Three servers and three load containers at least.
	if len(r.Commands) < 6 {
		t.Errorf("%d commands, want >= 6: %q", len(r.Commands), r.Commands)
	}
}

func TestE2E_KVPrimaryReplica(t *testing.T) {
	l := startLab(t)
	r := l.kvRun(t)
	requireDone(t, r)
	if r.Topology != deploy.ShapePrimaryReplica {
		t.Errorf("topology %q", r.Topology)
	}
	if r.Scenario.KV == nil || len(r.Scenario.KV.Tests) != 1 || r.Scenario.KV.Tests[0].Name != kvTest.Name {
		t.Errorf("stored KV scenario %+v", r.Scenario.KV)
	}
	for _, tg := range run.DefaultTargets(image) {
		if len(rowsOf(r, tg.Label)) == 0 {
			t.Errorf("%s: no rows", tg.Label)
		}
	}
	// The catch-up is measured by "distcache-lab load kv" over RESP; with a
	// replica it is always above 0 and far under the 60s timeout.
	for _, row := range r.Summary {
		if row.Ops <= 0 || row.CatchUpMs <= 0 || row.CatchUpMs >= 60000 {
			t.Errorf("%s %s: ops %g, catch-up %gms", row.Target, row.Step, row.Ops, row.CatchUpMs)
		}
	}
	if !slices.ContainsFunc(r.Commands, func(c string) bool { return strings.Contains(c, "load kv --primary") }) {
		t.Errorf("no load kv command among %q", r.Commands)
	}
}

func TestE2E_CompareAndExport(t *testing.T) {
	l := startLab(t)
	a, b := l.vectorRun(t), l.kvRun(t)
	code, body := l.get(t, "/results/compare?a="+url.QueryEscape(a.ID)+"&b="+url.QueryEscape(b.ID))
	if code != http.StatusOK {
		t.Errorf("compare %s %s: %d %.300s", a.ID, b.ID, code, body)
	}
	for _, id := range []string{a.ID, b.ID} {
		code, body := l.get(t, "/results/"+id+"/export.csv")
		if code != http.StatusOK || !bytes.HasPrefix(body, []byte("# tool=distcache-lab")) {
			t.Errorf("export.csv of %s: %d %.200q", id, code, body)
		}
	}
}

func TestE2E_LeavesNothingBehind(t *testing.T) {
	l := startLab(t)
	ids := []string{l.vectorRun(t).ID, l.kvRun(t).ID}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	status, body := rawDocker(ctx, http.MethodGet, "/containers/"+l.foreign+"/json", nil)
	if status != http.StatusOK {
		t.Fatalf("the foreign container is gone: %d %s", status, body)
	}
	var info struct{ State struct{ Running bool } }
	if err := json.Unmarshal(body, &info); err != nil {
		t.Fatal(err)
	}
	if !info.State.Running {
		t.Error("the foreign container is no longer running")
	}

	cs, err := l.docker.List(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	nets, err := l.docker.ListNetworks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for kind, objs := range map[string][]docker.Object{"container": cs, "network": nets} {
		for _, o := range objs {
			if slices.Contains(ids, o.Labels[docker.LabelRun]) {
				t.Errorf("%s %s of run %s remains", kind, o.Name, o.Labels[docker.LabelRun])
			}
		}
	}
}
