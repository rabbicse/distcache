// Package web is the Bench Lab user interface: server-rendered pages with
// htmx, behind the auth guard. This file holds the routes, the page
// templates and the Runs pages: the form that starts a run and the live
// page that follows it over server-sent events (sse.go). The Results pages
// are in results.go.
package web

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rabbicse/distcache/lab/internal/auth"
	"github.com/rabbicse/distcache/lab/internal/config"
	"github.com/rabbicse/distcache/lab/internal/datasets"
	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/rbench"
	"github.com/rabbicse/distcache/lab/internal/run"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// contentSecurityPolicy allows only the lab's own scripts, styles and
// images, as the DistCache console does: no inline script or style.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; frame-ancestors 'none'"

// hostWait is how long a page waits for the host description before it
// renders without it; the description keeps loading in the background.
const hostWait = 2 * time.Second

// hostTimeout bounds one attempt to describe the host; the first one may
// pull the Redis image.
const hostTimeout = 5 * time.Minute

// Deps is what the web UI is built from.
type Deps struct {
	// Guard checks logins, sessions and origins. New sets its Render to
	// the lab's login page when it has none. Nil means no login and only
	// the origin checks of a loopback guard.
	Guard *auth.Guard
	// Scheduler starts, follows and cancels runs.
	Scheduler *run.Scheduler
	// Store holds the run records.
	Store *run.Store
	// Deployer describes the host on the Runs page; nil when Docker is
	// unavailable.
	Deployer deploy.Deployer
	// DockerErr is why Docker is unavailable; nil when it is available.
	// Every page then says so and the Run button is disabled.
	DockerErr error
	// Config is the lab's configuration (CPU sets, image).
	Config config.Config
	// Version is the lab's version, shown in the footer.
	Version string
}

// server holds the parsed templates and the cached host description.
type server struct {
	d     Deps
	pages map[string]*template.Template

	hostMu      sync.Mutex
	host        *deploy.HostInfo
	hostErr     error
	hostLoading chan struct{} // closed when the running description ends; nil when none runs
}

// pageNames are the templates that are parsed together with layout.html,
// one set each: templates/<name>.html defines "content" and may define
// fragments. Later pages are added here.
var pageNames = []string{"runs", "live", "results", "detail", "compare"}

// New returns the web UI's handler: every route behind d.Guard, with the
// lab's security headers.
func New(d Deps) http.Handler {
	s := &server{d: d, pages: parsePages()}
	if d.Guard == nil {
		s.d.Guard = &auth.Guard{Loopback: d.Config.Loopback(), Sessions: auth.NewSessions(nil)}
	}
	if s.d.Guard.Render == nil {
		s.d.Guard.Render = s.renderLogin
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /login", s.d.Guard.LoginHandler)
	mux.HandleFunc("POST /logout", s.d.Guard.LogoutHandler)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/runs", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /runs", s.handleRuns)
	mux.HandleFunc("POST /runs", s.handleStart)
	mux.HandleFunc("GET /runs/{id}/live", s.handleLive)
	mux.HandleFunc("GET /runs/{id}/events", s.handleEvents)
	mux.HandleFunc("POST /runs/{id}/cancel", s.handleCancel)
	mux.HandleFunc("GET /results", s.handleResults)
	mux.HandleFunc("GET /results/compare", s.handleCompare)
	mux.HandleFunc("GET /results/{id}", s.handleDetail)
	mux.HandleFunc("GET /results/{id}/export.json", s.handleExportJSON)
	mux.HandleFunc("GET /results/{id}/export.csv", s.handleExportCSV)
	mux.HandleFunc("GET /results/{id}/samples.csv", s.handleSamplesCSV)
	mux.Handle("GET /static/", staticHandler())
	return securityHeaders(s.d.Guard.Wrap(mux))
}

// parsePages parses layout.html with each page and login.html on its own.
// The templates are embedded, so a parse error is a build mistake and
// panics.
func parsePages() map[string]*template.Template {
	funcs := template.FuncMap{
		"ms":    usToMs,
		"float": formatFloat,
		"join":  strings.Join,
		"ints":  joinInts,
		"ops":   formatOps,
		"fixed": formatFixed,
	}
	base := template.Must(template.New("layout.html").Funcs(funcs).ParseFS(templateFS, "templates/layout.html"))
	pages := map[string]*template.Template{
		"layout": base,
		"login":  template.Must(template.New("login.html").Funcs(funcs).ParseFS(templateFS, "templates/login.html")),
	}
	for _, name := range pageNames {
		t := template.Must(base.Clone())
		pages[name] = template.Must(t.ParseFS(templateFS, "templates/"+name+".html"))
	}
	return pages
}

// securityHeaders sets the headers every response carries. Pages are never
// cached; static assets are revalidated.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		if strings.HasPrefix(r.URL.Path, "/static/") {
			h.Set("Cache-Control", "no-cache")
		} else {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// staticHandler serves the embedded static files; directories are 404.
func staticHandler() http.Handler {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	files := http.StripPrefix("/static/", http.FileServerFS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		files.ServeHTTP(w, r)
	})
}

// page is what layout.html renders: the frame around every page, and Data
// for the page's own content.
type page struct {
	Title     string
	Active    string // nav entry to mark current: "runs" or "results"
	Version   string
	Logout    bool   // a password is set, so offer Log out
	DockerErr string // why Docker is unavailable, "" when it is not
	Message   string // body of a page without a content template
	Data      any
}

// newPage returns the frame of a page titled title under nav entry active.
func (s *server) newPage(title, active string, data any) page {
	p := page{Title: title, Active: active, Version: s.d.Version, Logout: s.d.Guard.Password != "", Data: data}
	if s.d.DockerErr != nil {
		p.DockerErr = s.d.DockerErr.Error()
	}
	return p
}

// render writes template set name's "layout.html" with p and status code.
// It renders into a buffer first, so a template error is a clean 500.
func (s *server) render(w http.ResponseWriter, name string, code int, p page) {
	s.renderTemplate(w, name, "layout.html", code, p)
}

// renderTemplate writes template tmpl of set name with data and status
// code.
func (s *server) renderTemplate(w http.ResponseWriter, name, tmpl string, code int, data any) {
	var b bytes.Buffer
	if err := s.pages[name].ExecuteTemplate(&b, tmpl, data); err != nil {
		log.Printf("web: rendering %s/%s: %v", name, tmpl, err)
		http.Error(w, "internal error rendering the page", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	w.Write(b.Bytes())
}

// message writes a page with only a heading and a line of text.
func (s *server) message(w http.ResponseWriter, code int, title, msg string) {
	p := s.newPage(title, "", nil)
	p.Message = msg
	s.render(w, "layout", code, p)
}

// notFound writes the 404 page.
func (s *server) notFound(w http.ResponseWriter, r *http.Request) {
	s.message(w, http.StatusNotFound, "Not found", "There is nothing at "+r.URL.Path+".")
}

// loginData is what login.html renders.
type loginData struct {
	Error   string
	Version string
}

// renderLogin is the guard's login page: 200, or 401 after a wrong
// password.
func (s *server) renderLogin(w http.ResponseWriter, errMsg string) {
	code := http.StatusOK
	if errMsg != "" {
		code = http.StatusUnauthorized
	}
	s.renderTemplate(w, "login", "login.html", code, loginData{Error: errMsg, Version: s.d.Version})
}

// handleLoginPage shows the login page, or sends a lab without a password
// to the Runs page.
func (s *server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if s.d.Guard.Password == "" {
		http.Redirect(w, r, "/runs", http.StatusSeeOther)
		return
	}
	s.d.Guard.LoginHandler(w, r)
}

// isHTMX reports whether r was sent by htmx.
func isHTMX(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }

// redirect sends the browser to url: HX-Redirect for htmx, 303 otherwise.
func redirect(w http.ResponseWriter, r *http.Request, url string) {
	if isHTMX(r) {
		w.Header().Set("HX-Redirect", url)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, url, http.StatusSeeOther)
}

// runForm holds the Runs form's fields as typed, so a rejected form is
// shown again as it was.
type runForm struct {
	Targets  map[string]bool
	Shape    string
	Scenario string
	Dataset  string
	N        string
	Dims     string
	Seed     string
	K        string
	Quant    string
	M        string
	EFBuild  string
	EFSearch string
	Clients  string
	Duration string
	Repeats  string
}

// defaultForm is the Runs form before anything is changed: every target,
// one primary, a synthetic vector workload.
func defaultForm(targets []deploy.TargetSpec) runForm {
	f := runForm{
		Targets:  map[string]bool{},
		Shape:    string(deploy.ShapeSingle),
		Scenario: run.ScenarioVector,
		Dataset:  "synthetic",
		N:        "100000",
		Dims:     "128",
		Seed:     "1",
		K:        "10",
		Quant:    "Q8",
		M:        "16",
		EFBuild:  "200",
		EFSearch: "",
		Clients:  "1,8,50",
		Duration: "10s",
		Repeats:  "3",
	}
	for _, t := range targets {
		f.Targets[t.Label] = true
	}
	return f
}

// parseForm reads the Runs form from r.
func parseForm(r *http.Request) runForm {
	r.ParseForm()
	f := runForm{
		Targets:  map[string]bool{},
		Shape:    r.PostFormValue("shape"),
		Scenario: r.PostFormValue("scenario"),
		Dataset:  r.PostFormValue("dataset"),
		N:        strings.TrimSpace(r.PostFormValue("n")),
		Dims:     strings.TrimSpace(r.PostFormValue("dims")),
		Seed:     strings.TrimSpace(r.PostFormValue("seed")),
		K:        strings.TrimSpace(r.PostFormValue("k")),
		Quant:    r.PostFormValue("quant"),
		M:        strings.TrimSpace(r.PostFormValue("m")),
		EFBuild:  strings.TrimSpace(r.PostFormValue("ef_build")),
		EFSearch: strings.TrimSpace(r.PostFormValue("ef_search")),
		Clients:  strings.TrimSpace(r.PostFormValue("clients")),
		Duration: strings.TrimSpace(r.PostFormValue("duration")),
		Repeats:  strings.TrimSpace(r.PostFormValue("repeats")),
	}
	for _, l := range r.PostForm["target"] {
		f.Targets[l] = true
	}
	return f
}

// request turns the form into a run request. It checks only what the form
// itself must get right (numbers that parse, known targets); everything
// else is the scheduler's to check, so its messages are the ones shown.
func (f runForm) request(targets []deploy.TargetSpec) (run.Request, error) {
	req := run.Request{Shape: deploy.Shape(f.Shape)}
	known := map[string]bool{}
	for _, t := range targets {
		known[t.Label] = true
		if f.Targets[t.Label] {
			req.Targets = append(req.Targets, t)
		}
	}
	for l := range f.Targets {
		if !known[l] {
			return req, fmt.Errorf("unknown target %q", l)
		}
	}
	var err error
	if req.Repeats, err = intField("repeats", f.Repeats, false); err != nil {
		return req, err
	}
	switch f.Scenario {
	case run.ScenarioVector:
		v, err := f.vector()
		if err != nil {
			return req, err
		}
		req.Vector = v
	case run.ScenarioKV:
		req.KV = &run.KVParams{Tests: slices.Clone(rbench.DefaultKV)}
	default:
		return req, errors.New("pick a scenario, vector or KV")
	}
	return req, nil
}

// vector reads the vector fields.
func (f runForm) vector() (*run.VectorParams, error) {
	v := &run.VectorParams{Dataset: f.Dataset, Quant: f.Quant}
	var err error
	if strings.EqualFold(f.N, "all") {
		v.N = 0
	} else if v.N, err = intField("vectors", f.N, false); err != nil {
		return nil, err
	}
	if v.Dims, err = intField("dims", f.Dims, true); err != nil {
		return nil, err
	}
	if f.Seed != "" {
		if v.Seed, err = strconv.ParseUint(f.Seed, 10, 64); err != nil {
			return nil, fmt.Errorf("seed: %q is not a whole number", f.Seed)
		}
	}
	if v.K, err = intField("k", f.K, false); err != nil {
		return nil, err
	}
	if v.M, err = intField("M", f.M, true); err != nil {
		return nil, err
	}
	if v.EFBuild, err = intField("EF build", f.EFBuild, true); err != nil {
		return nil, err
	}
	if v.EFSearch, err = intField("EF search", f.EFSearch, true); err != nil {
		return nil, err
	}
	for c := range strings.SplitSeq(f.Clients, ",") {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		n, err := intField("clients", c, false)
		if err != nil {
			return nil, err
		}
		v.Clients = append(v.Clients, n)
	}
	if v.DurationS, err = seconds(f.Duration); err != nil {
		return nil, err
	}
	return v, nil
}

// intField parses a whole number field; with optional an empty field is 0.
func intField(name, s string, optional bool) (int, error) {
	if s == "" {
		if optional {
			return 0, nil
		}
		return 0, fmt.Errorf("%s: give a number", name)
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a whole number", name, s)
	}
	return n, nil
}

// seconds parses a duration such as "10s", "2m" or a bare number of
// seconds into whole seconds.
func seconds(s string) (int, error) {
	if n, err := strconv.Atoi(s); err == nil {
		return n, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("duration: %q is not a duration such as 10s", s)
	}
	if d%time.Second != 0 {
		return 0, fmt.Errorf("duration: %q is not a whole number of seconds", s)
	}
	return int(d / time.Second), nil
}

// runsData is what runs.html renders.
type runsData struct {
	Host        *deploy.HostInfo
	HostErr     string
	HostPending bool
	ServerCPUs  string
	LoadCPUs    string
	CPUWarning  string
	Targets     []deploy.TargetSpec
	Datasets    []datasets.Dataset
	KV          []rbench.KVTest
	Form        runForm
	Error       string
	ActiveRun   string // id of the run in progress, "" when none
	Disabled    bool   // Docker is unavailable: the Run button is off
}

// runsPage builds the Runs page data around form and errMsg.
func (s *server) runsPage(ctx context.Context, form runForm, errMsg string) runsData {
	d := runsData{
		ServerCPUs: s.d.Config.ServerCPUs,
		LoadCPUs:   s.d.Config.LoadCPUs,
		Targets:    s.targets(),
		Datasets:   datasets.Known,
		KV:         rbench.DefaultKV,
		Form:       form,
		Error:      errMsg,
		Disabled:   s.d.DockerErr != nil,
	}
	if id, ok := s.d.Scheduler.Active(); ok {
		d.ActiveRun = id
	}
	if s.d.DockerErr == nil && s.d.Deployer != nil {
		host, pending, err := s.hostInfo(ctx)
		switch {
		case host != nil:
			d.Host = host
			if host.CPUs < run.RecommendedCPUs {
				d.CPUWarning = fmt.Sprintf("This host has %d CPUs, fewer than %d: the servers and the load get fewer CPUs than the default split (servers 0-3, load 4-7). Runs carry this warning.",
					host.CPUs, run.RecommendedCPUs)
			}
		case err != nil:
			d.HostErr = err.Error()
		default:
			d.HostPending = pending
		}
	}
	return d
}

// hostInfo returns the host description, starting to read it when it is
// not known yet and waiting up to hostWait (or ctx) for it. A failed read
// is returned once and tried again on the next call; pending is true while
// a read is still running.
func (s *server) hostInfo(ctx context.Context) (host *deploy.HostInfo, pending bool, err error) {
	s.hostMu.Lock()
	if s.host != nil {
		h := *s.host
		s.hostMu.Unlock()
		return &h, false, nil
	}
	if s.hostLoading == nil {
		done := make(chan struct{})
		s.hostLoading = done
		s.hostErr = nil
		go func() {
			hctx, cancel := context.WithTimeout(context.Background(), hostTimeout)
			defer cancel()
			h, err := s.d.Deployer.Host(hctx)
			s.hostMu.Lock()
			if err != nil {
				s.hostErr = err
			} else {
				s.host = &h
			}
			s.hostLoading = nil
			s.hostMu.Unlock()
			close(done)
		}()
	}
	loading := s.hostLoading
	s.hostMu.Unlock()

	timer := time.NewTimer(hostWait)
	defer timer.Stop()
	select {
	case <-loading:
	case <-timer.C:
	case <-ctx.Done():
	}
	s.hostMu.Lock()
	defer s.hostMu.Unlock()
	switch {
	case s.host != nil:
		h := *s.host
		return &h, false, nil
	case s.hostLoading == nil && s.hostErr != nil:
		err := s.hostErr
		s.hostErr = nil
		return nil, false, err
	}
	return nil, true, nil
}

// handleRuns shows the Runs page with the default form.
func (s *server) handleRuns(w http.ResponseWriter, r *http.Request) {
	s.render(w, "runs", http.StatusOK, s.newPage("Runs", "runs", s.runsPage(r.Context(), defaultForm(s.targets()), "")))
}

// targets returns the targets the Runs form offers, named after the
// configured Redis image.
func (s *server) targets() []deploy.TargetSpec { return run.DefaultTargets(s.d.Config.RedisImage) }

// handleStart starts a run from the form. Success goes to the live page; a
// rejected form is shown again with the reason: 422 for a bad request,
// 409 while another run is active, 503 without Docker. htmx gets only the
// form back; other clients the whole page.
func (s *server) handleStart(w http.ResponseWriter, r *http.Request) {
	form := parseForm(r)
	fail := func(code int, msg string) {
		data := s.runsPage(r.Context(), form, msg)
		if isHTMX(r) {
			s.renderTemplate(w, "runs", "runform", code, data)
			return
		}
		s.render(w, "runs", code, s.newPage("Runs", "runs", data))
	}
	if s.d.DockerErr != nil {
		fail(http.StatusServiceUnavailable, "Docker unavailable: "+s.d.DockerErr.Error())
		return
	}
	req, err := form.request(s.targets())
	if err != nil {
		fail(http.StatusUnprocessableEntity, err.Error())
		return
	}
	id, err := s.d.Scheduler.Start(req)
	switch {
	case errors.Is(err, run.ErrBusy):
		fail(http.StatusConflict, "Another run is in progress; start this one when it has finished.")
		return
	case err != nil:
		fail(http.StatusUnprocessableEntity, strings.TrimPrefix(err.Error(), "run: "))
		return
	}
	redirect(w, r, "/runs/"+id+"/live")
}

// liveData is what live.html renders.
type liveData struct {
	Run *run.Run
}

// loadRun reads run id from the store, writing 404 when there is none.
func (s *server) loadRun(w http.ResponseWriter, r *http.Request) (*run.Run, bool) {
	rec, err := s.d.Store.Load(r.PathValue("id"))
	if err != nil {
		s.notFound(w, r)
		return nil, false
	}
	return rec, true
}

// handleLive shows the live page of a running run. A finished run goes to
// its result (HX-Redirect for htmx, which is how the live page leaves when
// the done event arrives).
func (s *server) handleLive(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.loadRun(w, r)
	if !ok {
		return
	}
	if rec.Status != run.StatusRunning {
		redirect(w, r, "/results/"+rec.ID)
		return
	}
	s.render(w, "live", http.StatusOK, s.newPage("Run "+rec.ID, "runs", liveData{Run: rec}))
}

// handleCancel cancels the active run id: 409 when it is not the active
// one. htmx gets a "Cancelling" note in place of the button; other clients
// go back to the live page.
func (s *server) handleCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.d.Scheduler.Cancel(id); err != nil {
		if isHTMX(r) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `<span class="form-error" role="status">This run is not in progress any more.</span>`)
			return
		}
		s.message(w, http.StatusConflict, "Not running", "Run "+id+" is not the run in progress, so there is nothing to cancel.")
		return
	}
	if isHTMX(r) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<span class="muted" role="status">Cancelling: removing the servers…</span>`)
		return
	}
	http.Redirect(w, r, "/runs/"+id+"/live", http.StatusSeeOther)
}

// usToMs formats microseconds as milliseconds, exactly: 383 is "0.383".
func usToMs(us any) string {
	switch v := us.(type) {
	case int64:
		return strconv.FormatFloat(float64(v)/1000, 'f', -1, 64)
	case float64:
		return strconv.FormatFloat(v/1000, 'f', -1, 64)
	case int:
		return strconv.FormatFloat(float64(v)/1000, 'f', -1, 64)
	}
	return fmt.Sprint(us)
}

// formatFloat formats a measured value with as many digits as it has.
func formatFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// joinInts joins numbers with ", ".
func joinInts(ns []int) string {
	s := make([]string, len(ns))
	for i, n := range ns {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ", ")
}
