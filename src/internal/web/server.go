// Package web implements the DistCache web console: an HTTP server, separate
// from the RESP listener, that serves an embedded htmx-driven UI.
//
// This file holds the Console lifecycle (construction, listening, shutdown),
// routing and page rendering. Security headers and panic recovery live in
// middleware.go, authentication in auth.go, TLS material in tls.go, and each
// page in its own file (dashboard.go, console.go, keys.go, keyspace.go,
// pubsub.go, playground.go, connect.go, docs.go).
package web

import (
	"bytes"
	"context"
	"crypto/tls"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Options configures a Console.
type Options struct {
	// Server is the DistCache server the console inspects and drives.
	Server *server.Server
	// Config supplies the web-* settings.
	Config *config.Config
	// Log receives console log output; nil selects slog.Default.
	Log *slog.Logger
}

// Console is the web console HTTP server.
type Console struct {
	srv *server.Server
	cfg *config.Config
	log *slog.Logger

	// memBusy lets one Memory page analysis run at a time.
	memBusy sync.Mutex

	tmpl *template.Template
	mux  *http.ServeMux // routes; handler wraps it with the middleware chain
	h    http.Handler
	// passive holds the mux patterns of passiveRoute handlers; written only
	// during New.
	passive map[string]bool

	// now is the clock for session expiry and lockout; tests inject one.
	now func() time.Time
	// trusted holds the parsed web-trusted-proxy prefixes.
	trusted []netip.Prefix

	// docs caches the command list for autocomplete.
	docs docsCache

	// authMu guards sessions, lockouts and every session's lastSeen.
	authMu   sync.Mutex
	sessions map[string]*session
	lockouts map[netip.Prefix]*lockout
	// Global failure limiter, also guarded by authMu.
	globalFailures    int
	globalWindowStart time.Time
	globalLockedUntil time.Time

	// checkPass validates credentials; tests inject a counting hook.
	checkPass func(user, pass string) bool

	// newTicker creates the insecure-warning ticker; tests inject their own.
	newTicker func(time.Duration) (<-chan time.Time, func())

	// mu guards ln, hs and stopWarn, which Start and Close set and Addr reads.
	mu       sync.Mutex
	ln       net.Listener
	hs       *http.Server
	stopWarn chan struct{} // closed by Close to end the warning goroutine
	stopJan  chan struct{} // closed by Close to end the janitor

	// sampler and stopSampler are set once by New (when a server is attached)
	// and never reassigned; stopSampler is guarded by mu and cleared by Close.
	sampler     *sampler
	stopSampler func()
	// sampleTick supplies the sampling ticks; tests inject their own.
	sampleTick func() (<-chan time.Time, func())
	// keepalive and writeTimeout tune SSE streams; tests shorten them.
	keepalive    time.Duration
	writeTimeout time.Duration
	// streamPushLimit, when positive, overrides the server's unread-push
	// limit on Pub/Sub stream sessions; tests lower it to force an overflow.
	streamPushLimit int
	// serverEvery is the refresh period of the Server pages' stream; tests
	// shorten it.
	serverEvery time.Duration
	// monitorLimit is the longest a Monitor run may last; tests shorten it.
	monitorLimit time.Duration

	// done is closed (once, by Close) to end every Pub/Sub stream, which
	// closes its dedicated server session on the way out.
	done      chan struct{}
	closeDone sync.Once
}

// page is the data passed to layout.html for every page.
type page struct {
	Title      string
	Active     string // nav entry to highlight
	Insecure   bool   // show the insecure-banner slot
	Status     int
	Message    string
	CSRF       string           // session CSRF token (login form token on the login page)
	HXHeaders  string           // hx-headers JSON carrying CSRF
	Logout     bool             // show Logout: the session came from a password login
	Samples    []sampleGroup    // console sample panel
	History    []string         // console history, newest first
	Tiles      tilesView        // dashboard tiles
	Memory     *memoryView      // dashboard memory control
	Keys       *keysView        // key list
	Key        *keyView         // key page
	NewKey     *newKeyView      // new-key form
	Keyspace   *keyspaceView    // keyspace overview
	MemPage    *memPage         // Memory analysis page
	PubSub     *pubsubView      // Pub/Sub page
	Explore    *exploreView     // Explore page
	Server     *serverView      // Server section page
	Playground *playgroundView  // Playground page
	Settings   *settingsView    // Settings page
	Connect    *connectView     // Connect page
	Docs       *docsView        // Getting started, guide index and guides
	Cluster    *clusterTileView // dashboard cluster tile, nil when cluster mode is off
	Line       string           // console input pre-fill (GET /console?line=)
}

// setSession fills the page fields that come from the browser session: the
// CSRF token, the htmx headers carrying it and whether Logout is offered (a
// passwordless session has nothing to log out of).
func (p *page) setSession(s *session) {
	p.CSRF, p.HXHeaders, p.Logout = s.csrf, hxHeaders(s.csrf), !s.passwordless
}

// New builds the console handler and parses templates. It does not listen.
// Without a password the console answers only browsers on the same machine.
func New(o Options) (*Console, error) {
	if o.Config == nil {
		return nil, errors.New("web: nil config")
	}
	trusted, err := parsePrefixes(o.Config.WebTrustedProxy)
	if err != nil {
		return nil, fmt.Errorf("web-trusted-proxy: %w", err)
	}
	log := o.Log
	if log == nil {
		log = slog.Default()
	}
	tmpl, err := template.New("").Funcs(template.FuncMap{"asset": assetURL, "snip": docSnip}).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	static, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, fmt.Errorf("embed static: %w", err)
	}
	c := &Console{
		srv: o.Server, cfg: o.Config, log: log, tmpl: tmpl, mux: http.NewServeMux(), passive: make(map[string]bool),
		now: time.Now, trusted: trusted,
		sessions: make(map[string]*session), lockouts: make(map[netip.Prefix]*lockout),
		newTicker: defaultTicker,
		keepalive: keepaliveEvery, writeTimeout: streamWriteTimeout, serverEvery: serverRefreshEvery, monitorLimit: 5 * time.Minute,
		done:       make(chan struct{}),
		sampleTick: func() (<-chan time.Time, func()) { return defaultTicker(sampleEvery) },
	}

	c.checkPass = c.checkPassword
	c.mux.Handle("GET /static/", http.StripPrefix("/static/", staticHandler(static)))
	c.mux.HandleFunc("GET /{$}", c.handleDashboard)
	c.mux.HandleFunc("GET /events/stats", c.handleStatsStream)
	c.mux.HandleFunc("POST /settings/memory", c.handleMemory)
	c.mux.HandleFunc("GET /keys", c.handleKeys)
	c.mux.HandleFunc("GET /key", c.handleKey)
	c.mux.HandleFunc("GET /keys/new", c.handleKeysNew)
	c.mux.HandleFunc("GET /key/find", c.handleKeyFind)
	c.mux.HandleFunc("GET /key/form", c.handleKeyForm)
	c.mux.HandleFunc("GET /key/whole", c.handleKeyWhole)
	c.mux.HandleFunc("POST /key/edit", c.handleEditSave)
	c.mux.HandleFunc("POST /key/confirm", c.handleEditConfirm)
	c.mux.HandleFunc("GET /keyspace", c.handleKeyspace)
	c.mux.HandleFunc("GET /memory", c.handleMemoryPage)
	c.mux.HandleFunc("GET /memory/report", c.handleMemoryReport)
	c.mux.HandleFunc("POST /keyspace/db", c.handleKeyspaceDB)
	c.mux.HandleFunc("POST /keyspace/flush", c.handleKeyspaceFlush)
	c.mux.HandleFunc("GET /server", c.handleServer)
	c.mux.HandleFunc("GET /server/slowlog", c.handleServerSlowlog)
	c.mux.HandleFunc("GET /server/clients", c.handleServerClients)
	c.mux.HandleFunc("GET /server/config", c.handleServerConfig)
	c.mux.HandleFunc("GET /server/replication", c.handleServerReplication)
	c.mux.HandleFunc("GET /server/cluster", c.handleServerCluster)
	c.mux.HandleFunc("GET /server/gpu", c.handleServerGPU)
	c.passiveRoute("GET /server/cluster/tile", c.handleClusterTile)
	c.passiveRoute("GET /keyspace/glance", c.handleGlance)
	c.mux.HandleFunc("GET /server/monitor", c.handleServerMonitor)
	c.mux.HandleFunc("POST /server/monitor/start", c.handleMonitorStart)
	c.mux.HandleFunc("POST /server/monitor/reveal", c.handleMonitorReveal)
	c.mux.HandleFunc("GET /events/monitor", c.handleMonitorStream)
	c.mux.HandleFunc("GET /events/server", c.handleServerStream)
	c.mux.HandleFunc("POST /server/action", c.handleServerAction)
	c.mux.HandleFunc("GET /settings", c.handleSettings)
	c.mux.HandleFunc("POST /settings/action", c.handleSettingsAction)
	c.mux.HandleFunc("GET /explore", c.handleExplore)
	c.mux.HandleFunc("GET /explore/list", c.handleExploreList)
	c.mux.HandleFunc("GET /explore/op", c.handleExploreOp)
	c.mux.HandleFunc("POST /explore/run", c.handleExploreRun)
	c.mux.HandleFunc("POST /explore/ref", c.handleExploreRef)
	c.mux.HandleFunc("POST /explore/reset", c.handleExploreReset)
	c.mux.HandleFunc("GET /playground", c.handlePlayground)
	c.mux.HandleFunc("POST /playground/run", c.handlePlaygroundRun)
	c.mux.HandleFunc("POST /playground/run-all", c.handlePlaygroundRunAll)
	c.mux.HandleFunc("POST /playground/reset", c.handlePlaygroundReset)
	c.mux.HandleFunc("GET /connect", c.handleConnect)
	c.mux.HandleFunc("GET /docs", c.handleDocsIndex)
	c.mux.HandleFunc("GET /docs/start", c.handleDocsStart)
	c.mux.HandleFunc("GET /docs/{slug}", c.handleDocsGuide)
	c.mux.HandleFunc("GET /console", c.handleConsolePage)
	c.mux.HandleFunc("POST /console/exec", c.handleExec)
	c.mux.HandleFunc("POST /console/seed", c.handleSeed)
	c.mux.HandleFunc("GET /console/complete", c.handleComplete)
	c.mux.HandleFunc("GET /pubsub", c.handlePubSub)
	c.passiveRoute("GET /pubsub/channels", c.handleChannels)
	c.mux.HandleFunc("POST /pubsub/publish", c.handlePublish)
	c.mux.HandleFunc("GET /events/pubsub", c.handlePubSubStream)
	c.mux.HandleFunc("GET /login", c.handleLoginGet)
	c.mux.HandleFunc("POST /login", c.handleLoginPost)
	c.mux.HandleFunc("POST /logout", c.handleLogout)
	c.mux.HandleFunc("/", c.notFound)

	// Chain order: recover -> headers -> session/CSRF -> mux.
	var h http.Handler = c.mux
	h = c.requireAuth(h)
	h = securityHeaders(h)
	h = recoverer(log, c.renderError, h)
	c.h = h
	// The sampler goroutine is owned by Close. Tests that build a Console
	// without closing it leak one idle goroutine, which is harmless.
	c.startSampler()
	return c, nil
}

// Handler returns the full middleware-wrapped handler, for httptest.
func (c *Console) Handler() http.Handler { return c.h }

// resolveTLS returns the TLS configuration for the listener, or nil for plain
// HTTP, by delegating to the package-level resolveTLS with the data directory.
func (c *Console) resolveTLS() (*tls.Config, error) {
	return resolveTLS(c.cfg, c.cfg.Dir, c.log)
}

// defaultTicker is the production ticker for the insecure warning.
func defaultTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

// Start binds WebBind:WebPort and serves in the background. It returns once
// the socket is bound. Callers skip Start when WebPort is 0 (console disabled).
func (c *Console) Start() error {
	tlsCfg, err := c.resolveTLS()
	if err != nil {
		return fmt.Errorf("web tls: %w", err)
	}
	addr := net.JoinHostPort(c.cfg.WebBind, strconv.Itoa(c.cfg.WebPort))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("web listen %s: %w", addr, err)
	}
	hs := &http.Server{
		Handler:           c.h,
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
		// WriteTimeout is deliberately unset: it would kill long-lived SSE streams.
		IdleTimeout: 2 * time.Minute,
		ErrorLog:    slog.NewLogLogger(c.log.Handler(), slog.LevelWarn),
	}
	if !c.authRequired() && !isLoopbackBind(c.cfg.WebBind) {
		c.log.Warn("web console answers only this machine until requirepass is set")
	}
	c.mu.Lock()
	c.ln, c.hs = ln, hs
	c.stopJan = make(chan struct{})
	go c.janitor(c.stopJan) // owned by Close, which closes stopJan
	if insecureEffective(c.cfg) {
		c.stopWarn = make(chan struct{})
		ticks, stop := c.newTicker(insecureWarnEvery)
		// Owned by Close, which closes stopWarn; the ticker stops with it.
		go func(done chan struct{}) {
			defer stop()
			warnInsecure(c.log, ticks, done)
		}(c.stopWarn)
	}
	c.mu.Unlock()

	// The goroutine ends when Close shuts hs down.
	go func() {
		var err error
		if tlsCfg != nil {
			err = hs.ServeTLS(ln, "", "")
		} else {
			err = hs.Serve(ln)
		}
		if !errors.Is(err, http.ErrServerClosed) {
			c.log.Error("web console stopped", "err", err)
		}
	}()
	return nil
}

// Addr returns the bound listen address, or "" before Start.
func (c *Console) Addr() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ln == nil {
		return ""
	}
	return c.ln.Addr().String()
}

// Scheme returns "https" when the started console serves TLS and "http"
// otherwise, including before Start.
func (c *Console) Scheme() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hs != nil && c.hs.TLSConfig != nil {
		return "https"
	}
	return "http"
}

// Close ends the Pub/Sub streams, stops the sampler, drops every session and
// gracefully stops the listener (the last is a no-op before Start).
func (c *Console) Close() error {
	c.closeDone.Do(func() { close(c.done) })
	c.mu.Lock()
	hs, ln := c.hs, c.ln
	if c.stopWarn != nil {
		close(c.stopWarn)
		c.stopWarn = nil
	}
	if c.stopJan != nil {
		close(c.stopJan)
		c.stopJan = nil
	}
	stopSampler := c.stopSampler
	c.stopSampler = nil
	c.mu.Unlock()
	if stopSampler != nil {
		stopSampler()
	}
	defer c.closeAllSessions()
	if hs == nil {
		return nil
	}
	// Serve may not have registered the listener yet, in which case Shutdown
	// would leave the port bound; close it explicitly (double close is harmless).
	defer func() { _ = ln.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := hs.Shutdown(ctx); err != nil {
		return hs.Close()
	}
	return nil
}

// insecure reports whether the banner slot should show: web-insecure with
// plain HTTP beyond loopback.
func (c *Console) insecure() bool { return insecureEffective(c.cfg) }

func (c *Console) notFound(w http.ResponseWriter, r *http.Request) {
	c.renderError(w, http.StatusNotFound, "Page not found")
}

// renderError writes the error page with the given status.
func (c *Console) renderError(w http.ResponseWriter, status int, msg string) {
	c.render(w, status, "error.html", page{Title: strconv.Itoa(status), Status: status, Message: msg, Insecure: c.insecure()})
}

// render executes a template into a buffer first so a template failure can
// still produce a clean 500 instead of a half-written page.
func (c *Console) render(w http.ResponseWriter, status int, name string, p page) {
	var buf bytes.Buffer
	if err := c.tmpl.ExecuteTemplate(&buf, name, p); err != nil {
		c.log.Error("render template", "name", name, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes()) // client write errors are not actionable
}

// staticHandler serves embedded assets with explicit Content-Type values so
// the result does not depend on the host's mime database.
func staticHandler(fsys fs.FS) http.Handler {
	fileServer := http.FileServerFS(fsys)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// No directory listings: FileServer would index the embedded tree.
		if r.URL.Path == "" || strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		if ct := staticType(path.Ext(r.URL.Path)); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		if r.URL.Query().Get("v") == assetVersion {
			// The URL changes whenever an asset does, so the browser may keep it.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		fileServer.ServeHTTP(w, r)
	})
}

func staticType(ext string) string {
	switch ext {
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	}
	return mime.TypeByExtension(ext)
}
