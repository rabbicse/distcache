// This file implements the dashboard: a once-per-second statistics sampler
// with a fifteen-minute history ring, the SSE stream that pushes the rendered
// panels to the browser, and the maxmemory/policy control. The view model
// behind the panels (tiles, time-series charts, status strip, shard heatmap)
// is built in dashboard_view.go. In cluster mode the page also carries a
// cluster tile, built in server_cluster.go.

package web

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
)

const (
	// ringSize is how many samples the sampler keeps: fifteen minutes at
	// 1 Hz, the longest window the dashboard offers. The ring holds only
	// scalar points (see point), so it stays near 100 KiB.
	ringSize = 900
	// sampleEvery is the sampling period.
	sampleEvery = time.Second
	// keepaliveEvery is the SSE comment interval that keeps proxies from
	// closing an idle stream.
	keepaliveEvery = 15 * time.Second
	// streamWriteTimeout bounds each SSE write+flush so a client that stops
	// reading cannot pin its handler goroutine and session.
	streamWriteTimeout = 10 * time.Second
	// maxStreamsPerSession caps open dashboard streams per browser session.
	maxStreamsPerSession = 4
	// idleOpacity is the faintest heatmap cell; it keeps 3:1 contrast with
	// the card surface so idle shards stay visible.
	idleOpacity = 0.25

	sparkW, sparkH = 240, 36 // sparkline viewBox (Pub/Sub rate)
	heatCell       = 14      // heatmap cell edge, in viewBox units
	heatGap        = 2
	meterW         = 160 // meter viewBox width
	noValue        = "—"
	maxSizeArg     = 32 // longest accepted maxmemory string
	topShards      = 4  // rows in the busiest-shards table below the heatmap
)

// evictionPolicies are the values CONFIG SET maxmemory-policy accepts; the
// control validates against them before sending anything to the server.
var evictionPolicies = []string{
	"noeviction", "allkeys-lru", "allkeys-lfu", "allkeys-random",
	"volatile-lru", "volatile-lfu", "volatile-random", "volatile-ttl",
}

// point is the scalar part of one statistics sample: what the time-series
// charts need. The per-shard slice is kept only for the newest two samples.
type point struct {
	T time.Time
	// Monotonic counters; charts plot their per-second deltas.
	Commands, Writes, Hits, Misses, Evicted, Expired int64
	NetIn, NetOut, CmdCalls, CmdNanos                int64
	CPUUser, CPUSys                                  float64
	// Gauges; charts plot them as they are.
	Used, Max, Clients, Blocked, Keys int64
}

// pointOf extracts the chart values of a snapshot.
func pointOf(s server.StatsSnapshot) point {
	var keys int64
	for _, sh := range s.Shards {
		keys += sh.Keys
	}
	return point{T: s.Time,
		Commands: s.Commands, Writes: s.Writes, Hits: s.Hits, Misses: s.Misses,
		Evicted: s.Evicted, Expired: s.Expired, NetIn: s.NetIn, NetOut: s.NetOut,
		CmdCalls: s.CmdCalls, CmdNanos: s.CmdNanos, CPUUser: s.CPUUser, CPUSys: s.CPUSys,
		Used: s.UsedMemory, Max: s.MaxMemory, Clients: s.Clients, Blocked: s.Blocked, Keys: keys}
}

// sampler keeps the last ringSize points plus the newest two full
// snapshots. One goroutine per Console feeds it; any number of SSE handlers
// read it. Frames are rendered lazily, once per sample and window, by the
// first stream that asks, so an unwatched dashboard costs no rendering.
type sampler struct {
	mu        sync.Mutex // guards every field below
	ring      []point    // circular, len ringSize once full
	head      int        // index of the oldest point once the ring is full
	cur, prev *server.StatsSnapshot
	seq       uint64                 // bumped by every add
	changed   chan struct{}          // closed and replaced on every add
	frames    map[string][]byte      // rendered SSE event per window key for seq
	render    func(tilesView) []byte // set before the goroutine starts; may be nil
	stopped   bool
	stop      chan struct{} // closed by shutdown; unblocks waiters
}

func newSampler() *sampler {
	return &sampler{changed: make(chan struct{}), stop: make(chan struct{}), frames: map[string][]byte{}}
}

// add records a snapshot, dropping the oldest point beyond ringSize, and
// wakes everyone waiting for the next sample.
func (s *sampler) add(snap server.StatsSnapshot) {
	p := pointOf(snap)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.ring) < ringSize {
		s.ring = append(s.ring, p)
	} else {
		s.ring[s.head] = p
		s.head = (s.head + 1) % ringSize
	}
	s.prev, s.cur = s.cur, &snap
	s.seq++
	clear(s.frames)
	close(s.changed)
	s.changed = make(chan struct{})
}

// lastLocked returns up to n of the newest points, oldest first. The caller
// holds mu.
func (s *sampler) lastLocked(n int) []point {
	n = min(n, len(s.ring))
	out := make([]point, 0, n)
	for i := len(s.ring) - n; i < len(s.ring); i++ {
		out = append(out, s.ring[(s.head+i)%len(s.ring)])
	}
	return out
}

// last returns up to n of the newest points, oldest first.
func (s *sampler) last(n int) []point {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastLocked(n)
}

// view builds the dashboard view for win from the current history.
func (s *sampler) view(win window) tilesView {
	s.mu.Lock()
	defer s.mu.Unlock()
	return buildTiles(s.lastLocked(win.Secs+1), s.cur, s.prev, win)
}

// next returns a channel closed when a sample newer than the current one
// arrives, or when the sampler shuts down.
func (s *sampler) next() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// currentFrame returns the SSE event bytes for the newest sample in win,
// rendering them on first use; nil without a renderer or on a render error.
func (s *sampler) currentFrame(win window) []byte {
	s.mu.Lock()
	if f, ok := s.frames[win.Key]; ok || s.render == nil {
		s.mu.Unlock()
		return f
	}
	seq := s.seq
	v := buildTiles(s.lastLocked(win.Secs+1), s.cur, s.prev, win)
	s.mu.Unlock()
	f := s.render(v) // outside mu: a slow render must not hold up add
	s.mu.Lock()
	if s.seq == seq {
		s.frames[win.Key] = f
	}
	s.mu.Unlock()
	return f
}

// shutdown releases waiters and SSE handlers; it is idempotent.
func (s *sampler) shutdown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopped {
		s.stopped = true
		close(s.stop)
	}
}

// run samples once immediately, then on every tick until done closes. The
// immediate sample means a freshly opened dashboard never starts empty.
func (s *sampler) run(ticks <-chan time.Time, done <-chan struct{}, src func() server.StatsSnapshot) {
	s.add(src())
	for {
		select {
		case <-ticks:
			s.add(src())
		case <-done:
			return
		}
	}
}

// startSampler launches the sampler goroutine. It is owned by Close, which
// calls stopSampler. Without a server there is nothing to sample.
func (c *Console) startSampler() {
	if c.srv == nil {
		return
	}
	s := newSampler()
	s.render = c.renderFrame
	ticks, stopTick := c.sampleTick()
	done, finished := make(chan struct{}), make(chan struct{})
	s.mu.Lock()
	first := s.changed // closed by the first add
	s.mu.Unlock()
	go func() {
		defer close(finished)
		defer stopTick()
		s.run(ticks, done, c.srv.Stats)
	}()
	// Wait for run's immediate sample, so a page rendered right after start
	// already has its tiles and heatmap.
	<-first
	c.sampler = s
	c.stopSampler = func() {
		close(done)
		s.shutdown()
		<-finished
	}
}

// currentTiles builds the dashboard view for win, tolerating no sampler.
func (c *Console) currentTiles(win window) tilesView {
	if c.sampler == nil {
		return buildTiles(nil, nil, nil, win)
	}
	return c.sampler.view(win)
}

// memoryView is the data for the memory-control fragment.
type memoryView struct {
	MaxMemory string
	Policy    string
	Policies  []string
	Error     string
	OK        bool
}

// Limit is maxmemory for the collapsed summary: "unlimited" for 0, a
// binary size for a byte count, or the value as the server gave it.
func (v memoryView) Limit() string {
	n, err := strconv.ParseInt(v.MaxMemory, 10, 64)
	switch {
	case err != nil:
		return v.MaxMemory
	case n <= 0:
		return "unlimited"
	}
	return humanBytes(n)
}

// memoryControl reads the current maxmemory and policy through the data
// session.
func (c *Console) memoryControl(s *session) memoryView {
	v := memoryView{MaxMemory: "0", Policy: "noeviction", Policies: evictionPolicies}
	_ = s.withData(func(db *server.Session) error {
		if m := configValue(db, "maxmemory"); m != "" {
			v.MaxMemory = m
		}
		if p := configValue(db, "maxmemory-policy"); p != "" {
			v.Policy = p
		}
		return nil
	})
	return v
}

// configValue returns one CONFIG GET value, or "" on any failure. The caller
// holds the data session lock.
func configValue(db *server.Session, name string) string {
	r, err := db.Exec("CONFIG", "GET", name)
	if err != nil {
		return ""
	}
	view := viewOf(r)
	switch {
	case view.Kind == "map" && len(view.Items) >= 2:
		return view.Items[1].Text
	case view.Kind == "array" && len(view.Items) >= 2:
		return view.Items[1].Text
	}
	return ""
}

// handleDashboard renders the dashboard page.
func (c *Console) handleDashboard(w http.ResponseWriter, r *http.Request) {
	p := page{Title: "Dashboard", Active: "dashboard", Insecure: c.insecure()}
	if s := sessionOf(r); s != nil {
		p.setSession(s)
		mv := c.memoryControl(s)
		p.Memory = &mv
		p.Cluster = c.dashboardClusterTile(s)
	}
	p.Tiles = c.currentTiles(windowOf(r.URL.Query().Get("w")))
	c.render(w, http.StatusOK, "layout.html", p)
}

// handleMemory applies maxmemory and maxmemory-policy from the form. The
// policy is validated here; the size is validated by the server, whose error
// reply is shown inline.
func (c *Console) handleMemory(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		c.writeMemory(w, s, "request too large")
		return
	}
	size := strings.TrimSpace(r.PostFormValue("maxmemory"))
	policy := r.PostFormValue("policy")
	switch {
	case s.data == nil:
		c.writeMemory(w, s, "console has no server attached")
	case size == "" || len(size) > maxSizeArg || strings.ContainsAny(size, " \t\r\n"):
		c.writeMemory(w, s, "maxmemory must be a size such as 512mb, 4gb or 0")
	case !slices.Contains(evictionPolicies, policy):
		c.writeMemory(w, s, "unknown eviction policy")
	default:
		c.writeMemory(w, s, c.applyMemory(r, s, size, policy))
	}
}

// applyMemory runs both CONFIG SET commands on the data session, maxmemory
// first so an invalid size leaves the policy untouched. It returns an error
// message or "". Every attempt, rejected or not, is audited.
func (c *Console) applyMemory(r *http.Request, s *session, size, policy string) string {
	var out string
	err := s.withData(func(db *server.Session) error {
		for i, kv := range [][2]string{{"maxmemory", size}, {"maxmemory-policy", policy}} {
			msg := c.setConfig(r, s, db, kv[0], kv[1])
			if msg == "" {
				continue
			}
			if i > 0 {
				out = fmt.Sprintf("maxmemory set to %s; policy not changed: %s", size, msg)
			} else {
				out = msg
			}
			return nil
		}
		return nil
	})
	if err != nil {
		c.log.Warn("web setting", "err", err)
		return "internal error applying the setting"
	}
	return out
}

// setConfig runs one CONFIG SET on db and audits the outcome. The caller
// holds the data session lock.
func (c *Console) setConfig(r *http.Request, s *session, db *server.Session, name, value string) string {
	ip := clientIP(r, c.trusted).String()
	v, err := db.Exec("CONFIG", "SET", name, value)
	if err != nil {
		c.log.Warn("web setting", "user", s.user, "ip", ip, "setting", name, "value", value, "result", "error", "err", err)
		return "internal error applying the setting"
	}
	if view := viewOf(v); view.Kind == "error" {
		c.log.Info("web setting", "user", s.user, "ip", ip, "setting", name, "value", value, "result", "error")
		return view.Text
	}
	c.log.Info("web setting", "user", s.user, "ip", ip, "setting", name, "value", value, "result", "ok")
	return ""
}

// writeMemory renders the memory-control fragment with the outcome of an
// apply: errMsg, or "Saved." when it is empty.
func (c *Console) writeMemory(w http.ResponseWriter, s *session, errMsg string) {
	v := c.memoryControl(s)
	v.Error, v.OK = errMsg, errMsg == ""
	c.renderFragment(w, "memory", v)
}

// renderFrame renders the SSE tiles event for v; the sampler calls it at
// most once per sample and window. It returns nil if the template fails.
func (c *Console) renderFrame(v tilesView) []byte {
	var buf bytes.Buffer
	if err := c.tmpl.ExecuteTemplate(&buf, "tiles", v); err != nil {
		c.log.Error("render tiles", "err", err)
		return nil
	}
	return sseFrame("tiles", buf.Bytes())
}

// sseFrame wraps rendered HTML as one SSE event. Each line becomes a data
// line (the browser joins them with newlines). A carriage return also ends
// an SSE line, so any CR left in the HTML (from user data) is written as the
// character reference &#13;, which renders the same in text and attributes.
func sseFrame(event string, html []byte) []byte {
	var out bytes.Buffer
	out.WriteString("event: " + event + "\n")
	body := strings.ReplaceAll(strings.TrimSpace(string(html)), "\r", "&#13;")
	for line := range strings.SplitSeq(body, "\n") {
		out.WriteString("data: " + line + "\n")
	}
	out.WriteString("\n")
	return out.Bytes()
}

// sessionLive reports whether s is still the registered session and has not
// ended: not expired, and not a passwordless session after a password was
// set. Unlike sessionByID it does not refresh the idle timer, so an open
// stream does not keep a session alive.
func (c *Console) sessionLive(s *session) bool {
	c.authMu.Lock()
	defer c.authMu.Unlock()
	return c.sessions[s.id] == s && !c.ended(s, c.now())
}

// streamWrite writes b and flushes under a write deadline, then clears the
// deadline. It reports whether the client is still reachable.
func (c *Console) streamWrite(w http.ResponseWriter, rc *http.ResponseController, b []byte) bool {
	// Unsupported deadlines (some test recorders) are not fatal.
	_ = rc.SetWriteDeadline(time.Now().Add(c.writeTimeout))
	_, err := w.Write(b)
	if err == nil {
		err = rc.Flush()
	}
	_ = rc.SetWriteDeadline(time.Time{})
	return err == nil
}

// handleStatsStream is the SSE endpoint: one "tiles" event per sample for
// the window named by the w query parameter (default five minutes), a
// keepalive comment while idle, and a return when the client leaves, its
// session ends or the sampler stops. Streams are capped per session.
func (c *Console) handleStatsStream(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if c.sampler == nil {
		http.Error(w, "statistics unavailable", http.StatusServiceUnavailable)
		return
	}
	if s.streams.Add(1) > maxStreamsPerSession {
		s.streams.Add(-1)
		http.Error(w, "too many open dashboards for this session", http.StatusTooManyRequests)
		return
	}
	defer s.streams.Add(-1)
	win := windowOf(r.URL.Query().Get("w"))
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if !c.streamWrite(w, rc, []byte(": connected\n\n")) {
		return
	}
	keepalive := time.NewTicker(c.keepalive)
	defer keepalive.Stop()
	wake := c.sampler.next()
	for {
		if f := c.sampler.currentFrame(win); f != nil && !c.streamWrite(w, rc, f) {
			return
		}
		for woke := false; !woke; {
			select {
			case <-r.Context().Done():
				return
			case <-c.sampler.stop:
				return
			case <-keepalive.C:
				if !c.sessionLive(s) || !c.streamWrite(w, rc, []byte(": keepalive\n\n")) {
					return
				}
			case <-wake:
				if !c.sessionLive(s) {
					return
				}
				wake, woke = c.sampler.next(), true
			}
		}
	}
}
