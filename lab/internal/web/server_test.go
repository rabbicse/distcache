// Tests of the web UI against labtest.FakeDeployer and a real scheduler on
// a temporary store: login, the Runs page, starting runs, the live event
// stream, the chart and the static files. No Docker is needed.
package web

import (
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/lab/internal/auth"
	"github.com/rabbicse/distcache/lab/internal/config"
	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/labtest"
	"github.com/rabbicse/distcache/lab/internal/run"
)

// testHost is the Host header every test request carries, so the loopback
// guard accepts it.
const testHost = "127.0.0.1:7480"

// testConfig is the lab configuration the tests run with.
func testConfig() config.Config {
	return config.Config{Listen: testHost, RedisImage: "redis:8.4", ServerCPUs: "0-3", LoadCPUs: "4-7"}
}

// fixture is a web UI over a fake deployer.
type fixture struct {
	h     http.Handler
	fake  *labtest.FakeDeployer
	sched *run.Scheduler
	store *run.Store
}

// newFixture builds the UI with password ("" for none) on f; a nil f means
// Docker is unavailable with dockerErr.
func newFixture(t *testing.T, password string, f *labtest.FakeDeployer, dockerErr error) *fixture {
	t.Helper()
	st, err := run.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	var (
		d deploy.Deployer
		p deploy.Preparer
	)
	if f != nil {
		d, p = f, f
	}
	sched := run.NewScheduler(d, p, st, cfg, run.BuildInfo{Version: "test"}, nil)
	guard := &auth.Guard{Password: password, Sessions: auth.NewSessions(nil), Loopback: true}
	h := New(Deps{Guard: guard, Scheduler: sched, Store: st, Deployer: d, DockerErr: dockerErr, Config: cfg, Version: "test"})
	return &fixture{h: h, fake: f, sched: sched, store: st}
}

// do sends one request to the UI. A non-nil form is sent url-encoded.
func (fx *fixture) do(t *testing.T, method, path string, form url.Values, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	req.Host = testHost
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, vs := range header {
		req.Header[k] = vs
	}
	rec := httptest.NewRecorder()
	fx.h.ServeHTTP(rec, req)
	return rec
}

// defaultValues is the Runs form as first shown.
func defaultValues() url.Values {
	v := url.Values{}
	for _, t := range run.DefaultTargets(testConfig().RedisImage) {
		v.Add("target", t.Label)
	}
	f := defaultForm(run.DefaultTargets(testConfig().RedisImage))
	v.Set("shape", f.Shape)
	v.Set("scenario", f.Scenario)
	v.Set("dataset", f.Dataset)
	v.Set("n", f.N)
	v.Set("dims", f.Dims)
	v.Set("seed", f.Seed)
	v.Set("k", f.K)
	v.Set("quant", f.Quant)
	v.Set("m", f.M)
	v.Set("ef_build", f.EFBuild)
	v.Set("ef_search", f.EFSearch)
	v.Set("clients", f.Clients)
	v.Set("duration", f.Duration)
	v.Set("repeats", f.Repeats)
	return v
}

// smallVector is a quick synthetic vector run against one target.
func smallVector() run.Request {
	return run.Request{
		Shape:   deploy.ShapeSingle,
		Targets: run.DefaultTargets(testConfig().RedisImage)[:1],
		Repeats: 1,
		Vector: &run.VectorParams{Dataset: "synthetic", N: 10, Dims: 4, Seed: 1, K: 10, Quant: "Q8",
			M: 16, EFBuild: 200, Clients: []int{1}, DurationS: 3},
	}
}

// waitDone follows run id until its done event.
func waitDone(t *testing.T, s *run.Scheduler, id string) {
	t.Helper()
	_, live, cancel := s.Subscribe(id)
	defer cancel()
	if live == nil {
		t.Fatalf("run %s has no events", id)
	}
	timeout := time.After(10 * time.Second)
	for {
		select {
		case _, ok := <-live:
			if !ok {
				return
			}
		case <-timeout:
			t.Fatalf("run %s did not finish", id)
		}
	}
}

func TestLogin_Flow(t *testing.T) {
	fx := newFixture(t, "s3cret", labtest.NewFakeDeployer(), nil)
	rec := fx.do(t, "GET", "/runs", nil, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("GET /runs without a session: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = fx.do(t, "GET", "/login", nil, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `type="password"`) {
		t.Fatalf("GET /login: %d %s", rec.Code, rec.Body)
	}
	rec = fx.do(t, "POST", "/login", url.Values{"password": {"s3cret"}}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login: %d %s", rec.Code, rec.Body)
	}
	var session *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.CookieName {
			session = c
		}
	}
	if session == nil || session.Value == "" {
		t.Fatal("no session cookie after the right password")
	}
	rec = fx.do(t, "GET", "/runs", nil, http.Header{"Cookie": {session.Name + "=" + session.Value}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), ">Run</button>") {
		t.Fatalf("GET /runs with the cookie: %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `action="/logout"`) {
		t.Error("no Log out form with a password set")
	}
}

func TestRunsPage_DockerUnavailable(t *testing.T) {
	fx := newFixture(t, "", nil, errors.New("dial unix /var/run/docker.sock: connect: no such file or directory"))
	rec := fx.do(t, "GET", "/runs", nil, nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /runs: %d %s", rec.Code, body)
	}
	if !strings.Contains(body, "Docker unavailable") || !strings.Contains(body, "no such file or directory") {
		t.Errorf("page does not say Docker is unavailable: %s", body)
	}
	if !strings.Contains(body, `<button type="submit" disabled`) {
		t.Errorf("the Run button is not disabled: %s", body)
	}
	// Starting anyway is refused without touching anything.
	rec = fx.do(t, "POST", "/runs", defaultValues(), nil)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "Docker unavailable") {
		t.Errorf("POST /runs without Docker: %d", rec.Code)
	}
}

func TestRunsPage_Defaults(t *testing.T) {
	fx := newFixture(t, "", labtest.NewFakeDeployer(), nil)
	rec := fx.do(t, "GET", "/runs", nil, nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /runs: %d %s", rec.Code, body)
	}
	for _, want := range []string{
		"Redis 8.4 default", "Redis 8.4 --io-threads 4", "DistCache",
		"synthetic", `value="1,8,50"`, "4-7", "0-3",
		`value="100000"`, `value="128"`, `value="10s"`, `name="repeats" value="3"`,
		"Fake CPU, 8 CPUs", "P16 c500",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Runs page lacks %q", want)
		}
	}
	if strings.Contains(body, `<button type="submit" disabled`) || strings.Contains(body, "Docker unavailable") {
		t.Error("Run is disabled although Docker is available")
	}
	if got := strings.Count(body, `name="target"`); got != 3 {
		t.Errorf("%d target checkboxes, want 3", got)
	}
	for _, tg := range run.DefaultTargets(testConfig().RedisImage) {
		if !strings.Contains(body, `value="`+tg.Label+`" checked>`) {
			t.Errorf("target %q is not checked by default", tg.Label)
		}
	}
	for _, want := range []string{`value="single" checked>`, `value="vector" id="scenario-vector" checked>`, `<option value="synthetic" selected>`} {
		if !strings.Contains(body, want) {
			t.Errorf("default %q not chosen", want)
		}
	}
	rec = fx.do(t, "GET", "/", nil, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/runs" {
		t.Errorf("GET /: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestRunsPage_WarnsUnder8CPUs(t *testing.T) {
	f := labtest.NewFakeDeployer()
	f.Info.CPUs = 4
	fx := newFixture(t, "", f, nil)
	body := fx.do(t, "GET", "/runs", nil, nil).Body.String()
	if !strings.Contains(body, "4 CPUs, fewer than 8") {
		t.Errorf("no CPU warning: %s", body)
	}
}

func TestRunsStart_Redirects(t *testing.T) {
	fx := newFixture(t, "", labtest.NewFakeDeployer(), nil)
	form := defaultValues()
	form.Set("n", "10")
	form.Set("dims", "4")
	form.Set("clients", "1")
	form.Set("duration", "2s")
	form.Set("repeats", "1")
	rec := fx.do(t, "POST", "/runs", form, http.Header{"Hx-Request": {"true"}})
	loc := rec.Header().Get("HX-Redirect")
	if rec.Code != http.StatusOK || !strings.HasPrefix(loc, "/runs/") || !strings.HasSuffix(loc, "/live") {
		t.Fatalf("htmx POST /runs: %d HX-Redirect %q %s", rec.Code, loc, rec.Body)
	}
	id := strings.TrimSuffix(strings.TrimPrefix(loc, "/runs/"), "/live")
	waitDone(t, fx.sched, id)
	r, err := fx.store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	v := r.Scenario.Vector
	if len(r.Targets) != 3 || v == nil || v.N != 10 || v.Dims != 4 || v.Seed != 1 || v.K != 10 || v.M != 16 || v.EFBuild != 200 || v.DurationS != 2 || r.Load.Repeats != 1 {
		t.Errorf("stored run %+v, vector %+v", r, v)
	}
	// A finished run's live page goes to its result.
	rec = fx.do(t, "GET", "/runs/"+id+"/live", nil, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/results/"+id {
		t.Errorf("live page of a finished run: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = fx.do(t, "GET", "/runs/"+id+"/live", nil, http.Header{"Hx-Request": {"true"}})
	if rec.Header().Get("HX-Redirect") != "/results/"+id {
		t.Errorf("htmx live page of a finished run: HX-Redirect %q", rec.Header().Get("HX-Redirect"))
	}

	// Without htmx the answer is a 303.
	form.Set("scenario", "kv")
	rec = fx.do(t, "POST", "/runs", form, nil)
	if rec.Code != http.StatusSeeOther || !strings.HasSuffix(rec.Header().Get("Location"), "/live") {
		t.Fatalf("POST /runs: %d %q %s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	id = strings.TrimSuffix(strings.TrimPrefix(rec.Header().Get("Location"), "/runs/"), "/live")
	waitDone(t, fx.sched, id)
}

func TestRunsStart_Busy409(t *testing.T) {
	f := labtest.NewFakeDeployer()
	f.Block = true
	f.LoadStarted = make(chan struct{}, 1)
	fx := newFixture(t, "", f, nil)
	id, err := fx.sched.Start(smallVector())
	if err != nil {
		t.Fatal(err)
	}
	<-f.LoadStarted
	defer waitDone(t, fx.sched, id)
	defer fx.sched.Cancel(id)

	rec := fx.do(t, "POST", "/runs", defaultValues(), http.Header{"Hx-Request": {"true"}})
	body := rec.Body.String()
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST /runs while busy: %d %s", rec.Code, body)
	}
	if !strings.Contains(body, `href="/runs/`+id+`/live"`) {
		t.Errorf("409 body has no link to the active run %s: %s", id, body)
	}
	if strings.Contains(body, "<html") {
		t.Error("htmx got a whole page instead of the form")
	}

	// The live page of the running run streams it and offers Cancel.
	rec = fx.do(t, "GET", "/runs/"+id+"/live", nil, nil)
	body = rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `sse-connect="/runs/`+id+`/events"`) || !strings.Contains(body, "/runs/"+id+"/cancel") {
		t.Errorf("live page: %d %s", rec.Code, body)
	}
	rec = fx.do(t, "POST", "/runs/2026-01-01-0001/cancel", url.Values{}, nil)
	if rec.Code != http.StatusConflict {
		t.Errorf("cancel of a run not in progress: %d", rec.Code)
	}
}

func TestRunsStart_ValidationError422(t *testing.T) {
	f := labtest.NewFakeDeployer()
	fx := newFixture(t, "", f, nil)
	form := defaultValues()
	form.Del("target")
	rec := fx.do(t, "POST", "/runs", form, nil)
	body := rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("POST /runs without targets: %d %s", rec.Code, body)
	}
	if !strings.Contains(body, "pick at least one target") {
		t.Errorf("422 body lacks the scheduler's message: %s", body)
	}
	if !strings.Contains(body, `value="1,8,50"`) {
		t.Error("the form is not shown again with its values")
	}
	if calls := f.Filtered("up ", "load "); len(calls) != 0 {
		t.Errorf("servers or load started: %q", calls)
	}
	form = defaultValues()
	form.Set("k", "ten")
	if rec := fx.do(t, "POST", "/runs", form, nil); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "not a whole number") {
		t.Errorf("POST /runs with k=ten: %d", rec.Code)
	}
}

func TestRunsLive_LateSubscriberGetsHistory(t *testing.T) {
	f := labtest.NewFakeDeployer()
	f.VectorOutput = func(w io.Writer) { labtest.WriteVectorSamples(w, 3) }
	fx := newFixture(t, "", f, nil)
	id, err := fx.sched.Start(smallVector())
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, fx.sched, id)

	rec := fx.do(t, "GET", "/runs/"+id+"/events", nil, nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("GET events: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if n := strings.Count(body, "event: sample\n"); n != 3 {
		t.Errorf("%d sample events, want 3:\n%s", n, body)
	}
	done := strings.Index(body, "event: done\n")
	if done < 0 || strings.LastIndex(body, "event: sample\n") > done {
		t.Fatalf("no done event after the samples:\n%s", body)
	}
	if !strings.Contains(body[done:], `href="/results/`+id+`"`) {
		t.Errorf("done event has no link to the result:\n%s", body[done:])
	}
	if c := strings.Index(body, "event: chart\n"); c < 0 || c > done || !strings.Contains(body, "<polyline") {
		t.Errorf("no chart before done:\n%s", body)
	}
	if !strings.Contains(body, "<td class=\"num\">120</td>") {
		t.Errorf("third sample (120 ops) missing:\n%s", body)
	}

	// A reconnect after the last sample gets no row again, but the done
	// event.
	last := lastID(body, "sample")
	rec = fx.do(t, "GET", "/runs/"+id+"/events", nil, http.Header{"Last-Event-Id": {last}})
	body = rec.Body.String()
	if n := strings.Count(body, "event: sample\n"); n != 0 {
		t.Errorf("reconnect after id %s resent %d samples", last, n)
	}
	if !strings.Contains(body, "event: done\n") {
		t.Errorf("reconnect got no done event:\n%s", body)
	}
}

// lastID returns the id of the last event named name in an SSE body.
func lastID(body, name string) string {
	id := ""
	for block := range strings.SplitSeq(body, "\n\n") {
		if !strings.HasPrefix(block, "event: "+name+"\n") {
			continue
		}
		for line := range strings.SplitSeq(block, "\n") {
			if v, ok := strings.CutPrefix(line, "id: "); ok {
				id = v
			}
		}
	}
	return id
}

func TestEvents_UnknownRun404(t *testing.T) {
	fx := newFixture(t, "", labtest.NewFakeDeployer(), nil)
	if rec := fx.do(t, "GET", "/runs/2026-12-16-0099/events", nil, nil); rec.Code != http.StatusNotFound {
		t.Errorf("events of an unknown run: %d", rec.Code)
	}
	if rec := fx.do(t, "GET", "/runs/2026-12-16-0099/live", nil, nil); rec.Code != http.StatusNotFound {
		t.Errorf("live page of an unknown run: %d", rec.Code)
	}
	if rec := fx.do(t, "GET", "/runs/not-an-id/live", nil, nil); rec.Code != http.StatusNotFound {
		t.Errorf("live page of a bad id: %d", rec.Code)
	}
}

func TestChartSVG(t *testing.T) {
	out := string(ChartSVG(map[string][]float64{
		"Redis 8.4 default": {100, 120, 130},
		"DistCache <dc>":    {90, 140},
	}, 600, 240))
	if n := strings.Count(out, "<polyline"); n != 2 {
		t.Errorf("%d polylines, want 2", n)
	}
	for _, want := range []string{"Redis 8.4 default", "DistCache &lt;dc&gt;", ">140<", ">0<"} {
		if !strings.Contains(out, want) {
			t.Errorf("chart lacks %q:\n%s", want, out)
		}
	}
	// Palette order follows the sorted labels: DistCache first.
	if i, j := strings.Index(out, chartPalette[0]), strings.Index(out, chartPalette[1]); i < 0 || j < 0 {
		t.Errorf("palette colours missing")
	}
	d := xml.NewDecoder(strings.NewReader(out))
	for {
		_, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("chart is not well-formed XML: %v\n%s", err, out)
		}
	}
	if empty := string(ChartSVG(nil, 600, 240)); !strings.Contains(empty, "No samples yet") || strings.Contains(empty, "<polyline") {
		t.Errorf("empty chart: %s", empty)
	}
}

func TestStatic_Served(t *testing.T) {
	fx := newFixture(t, "s3cret", labtest.NewFakeDeployer(), nil)
	for _, p := range []string{"/static/htmx.min.js", "/static/htmx-ext-sse.js"} {
		rec := fx.do(t, "GET", p, nil, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/javascript") {
			t.Errorf("GET %s: %d %q", p, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	rec := fx.do(t, "GET", "/static/lab.css", nil, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/css") {
		t.Errorf("GET lab.css: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec := fx.do(t, "GET", "/static/", nil, nil); rec.Code != http.StatusNotFound {
		t.Errorf("GET /static/: %d, want 404", rec.Code)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("CSP %q", csp)
	}
}
