// The Monitor tab of the Server section: a live, masked view of the commands
// the server runs, built on MONITOR. A run is off until Start (POST
// /server/monitor/start) and is bound to the browser session, which may hold
// one at a time. Start stores a single-use token; the page then opens
// GET /events/monitor?t=<token>, whose handler runs MONITOR on a hidden server
// session and pumps the lines to the browser through pumpMonitor.
//
// A run shows each command with its name and keys but values replaced by an
// ellipsis, until Show values (POST /server/monitor/reveal) is used, which is
// audited. At most monitorLinesPerSecond lines a second reach the browser; the
// rest are counted and reported. A run ends when the page closes, the browser
// session ends, its time limit passes or it falls too far behind, and then
// frees its MONITOR client. Audit lines read "web monitor" with the user, ip
// and action (and reason on stop); arguments are never logged. The pause,
// stop and 500-row view limit are client-side (static/monitor.js).

package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/web/monitor"
)

const (
	// monitorLinesPerSecond caps the lines sent to the browser each second.
	monitorLinesPerSecond = 50
	// monitorViewRows is how many lines the page keeps on screen.
	monitorViewRows = 500
	// maxMonitorLimit is the longest run a person may ask for, in seconds.
	maxMonitorLimit = 300
	// maxMonitorForm bounds the Start and Reveal forms.
	maxMonitorForm = 4 << 10
	// monitorConnectGrace is how long a started run waits for its stream
	// before another Start may replace it, so a closed tab cannot block the
	// session.
	monitorConnectGrace = 30 * time.Second
	// monitorBusy is the 409 text when the session already has a run.
	monitorBusy = "Monitor is already running in another tab. Stop it there first."
)

// Reasons a run stops, as shown to the browser and written to the audit log.
const (
	stopLimit    = "time limit reached"
	stopSession  = "session ended"
	stopBehind   = "too far behind"
	stopPageGone = "page closed"
	stopShutdown = "console closed"
)

// monitorRun is one Monitor run of a browser session.
type monitorRun struct {
	// token is the single-use secret that opens the stream.
	token string
	// filter selects the commands shown.
	filter monitor.Filter
	// limit is how long the stream may run.
	limit time.Duration
	// created is when Start stored the run.
	created time.Time
	// used is set (under session.monitorMu) once a stream took the token.
	used bool
	// reveal, once set, shows values instead of masking them.
	reveal atomic.Bool
}

// monitorView is the data for "server-monitor-body".
type monitorView struct {
	// Running is Server.Monitors, the MONITOR clients across the server.
	Running int
}

// monitorRunView is the data for "server-monitor-run".
type monitorRunView struct {
	// Token opens the stream.
	Token string
	// MaxRows is the number of lines kept on screen.
	MaxRows int
}

// monitorLineView is the data for "server-monitor-line".
type monitorLineView struct {
	// Time is the wall-clock time of day.
	Time string
	// DB is the database the command ran in.
	DB int
	// Addr is the client address, "lua" for a script, or "console" for an
	// in-process client.
	Addr string
	// Text is the command, quoted for display.
	Text string
}

// handleServerMonitor renders the Monitor tab.
func (c *Console) handleServerMonitor(w http.ResponseWriter, r *http.Request) {
	c.serverPage(w, r, "monitor")
}

// monitorBodyView returns the data for the Monitor tab's body.
func (c *Console) monitorBodyView() monitorView {
	if c.srv == nil {
		return monitorView{}
	}
	return monitorView{Running: c.srv.Monitors()}
}

// auditMonitor writes the "web monitor" audit line. reason is added when not
// empty. It never carries arguments or values.
func (c *Console) auditMonitor(r *http.Request, s *session, action, reason string) {
	attrs := []any{"user", s.user, "ip", clientIP(r, c.trusted).String(), "action", action}
	if reason != "" {
		attrs = append(attrs, "reason", reason)
	}
	c.log.Info("web monitor", attrs...)
}

// handleMonitorStart stores a run for the session and returns the stream
// fragment. The form fields are cmd, key (a glob) and limit (seconds).
func (c *Console) handleMonitorStart(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if c.srv == nil {
		c.editMsg(w, http.StatusServiceUnavailable, "edit-message", editMessage{Text: "No server session"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxMonitorForm)
	if err := r.ParseForm(); err != nil {
		c.editMsg(w, http.StatusRequestEntityTooLarge, "edit-message", editMessage{Text: "The form is too large"})
		return
	}
	secs := maxMonitorLimit
	if v := strings.TrimSpace(r.PostFormValue("limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			secs = n
		}
	}
	secs = min(max(secs, 1), maxMonitorLimit)
	run := &monitorRun{
		token:   randomToken(),
		filter:  monitor.Filter{Cmd: strings.TrimSpace(r.PostFormValue("cmd")), KeyPattern: r.PostFormValue("key")},
		limit:   min(time.Duration(secs)*time.Second, c.monitorLimit),
		created: time.Now(),
	}
	s.monitorMu.Lock()
	if cur := s.monitor; cur != nil && (cur.used || time.Since(cur.created) < monitorConnectGrace) {
		s.monitorMu.Unlock()
		// Show the message in the page's message area, not over the live run.
		w.Header().Set("HX-Retarget", "#edit-panel")
		w.Header().Set("HX-Reswap", "innerHTML")
		c.editMsg(w, http.StatusConflict, "edit-message", editMessage{Text: monitorBusy})
		return
	}
	s.monitor = run
	s.monitorMu.Unlock()
	c.auditMonitor(r, s, "start", "")
	c.renderFragment(w, "server-monitor-run", monitorRunView{Token: run.token, MaxRows: monitorViewRows})
}

// handleMonitorReveal turns value masking off for the session's run, which
// must be the one named by the form field t.
func (c *Console) handleMonitorReveal(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	r.Body = http.MaxBytesReader(w, r.Body, maxMonitorForm)
	_ = r.ParseForm() // a bad form simply names no run
	s.monitorMu.Lock()
	run := s.monitor
	s.monitorMu.Unlock()
	if run == nil || !tokenEqual(run.token, r.PostFormValue("t")) {
		c.editMsg(w, http.StatusNotFound, "edit-message", editMessage{Text: "No Monitor is running"})
		return
	}
	if !run.reveal.Swap(true) {
		c.auditMonitor(r, s, "reveal", "")
	}
	c.renderFragment(w, "server-monitor-revealed", nil)
}

// takeMonitorRun returns the session's run when token matches it and no stream
// has used it yet, and marks it used; otherwise nil.
func (s *session) takeMonitorRun(token string) *monitorRun {
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	run := s.monitor
	if run == nil || run.used || !tokenEqual(run.token, token) {
		return nil
	}
	run.used = true
	return run
}

// endMonitorRun clears the session's run if it is still run.
func (s *session) endMonitorRun(run *monitorRun) {
	s.monitorMu.Lock()
	if s.monitor == run {
		s.monitor = nil
	}
	s.monitorMu.Unlock()
}

// handleMonitorStream is the SSE stream of a Monitor run. The token must be
// the session's unused one. It runs MONITOR on its own hidden server session
// and closes that session, clears the run and audits the stop on every exit.
func (c *Console) handleMonitorStream(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	run := s.takeMonitorRun(r.URL.Query().Get("t"))
	if run == nil {
		http.NotFound(w, r)
		return
	}
	reason := stopPageGone
	var db *server.Session
	var once sync.Once
	// finish closes the hidden session, clears the run and audits the stop,
	// once. The stopped frame is written after it, so a Start sent as soon as
	// the browser sees "stopped" finds the run already gone.
	finish := func() {
		once.Do(func() {
			if db != nil {
				db.Close()
			}
			s.endMonitorRun(run)
			c.auditMonitor(r, s, "stop", reason)
		})
	}
	defer finish()
	if c.srv == nil {
		http.Error(w, "monitor unavailable", http.StatusServiceUnavailable)
		return
	}
	db = c.newHiddenSessionAs(s.user)
	if c.streamPushLimit > 0 {
		db.SetPushLimit(c.streamPushLimit)
	}
	if v, err := db.Exec("MONITOR"); err != nil || v.Type == '-' || v.Type == '!' {
		c.log.Warn("web monitor start", "err", err)
		reason = "MONITOR failed"
		http.Error(w, "monitor failed", http.StatusBadGateway)
		return
	}
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if !c.streamWrite(w, rc, []byte(": connected\n\n")) {
		return
	}
	reason = c.pumpMonitor(w, r, rc, s, run, db)
	finish()
	if reason != stopPageGone && reason != stopShutdown {
		if f := c.frame("stopped", "server-monitor-stopped", reason); f != nil {
			c.streamWrite(w, rc, f)
		}
	}
}

// pumpMonitor forwards MONITOR lines from db until the client leaves, the
// console closes, the browser session ends, the run's limit passes or db falls
// too far behind, and returns the reason it stopped. Lines are parsed,
// filtered, capped and masked unless run.reveal is set. Once a second it
// reports the lines skipped so far and checks the session; a keepalive comment
// goes out every c.keepalive.
func (c *Console) pumpMonitor(w http.ResponseWriter, r *http.Request, rc *http.ResponseController, s *session, run *monitorRun, db *server.Session) string {
	keepalive := time.NewTicker(c.keepalive)
	defer keepalive.Stop()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	limit := time.NewTimer(run.limit)
	defer limit.Stop()
	lim := monitor.NewLimiter(monitorLinesPerSecond)
	var reported int64 // skipped count last sent
	for {
		select {
		case <-r.Context().Done():
			return stopPageGone
		case <-c.done:
			return stopShutdown
		case <-limit.C:
			return stopLimit
		case <-keepalive.C:
			if !c.sessionLive(s) {
				return stopSession
			}
			if !c.streamWrite(w, rc, []byte(": keepalive\n\n")) {
				return stopPageGone
			}
		case <-tick.C:
			if !c.sessionLive(s) {
				return stopSession
			}
			if f := c.frame("monitors", "server-monitor-count", c.srv.Monitors()); f != nil && !c.streamWrite(w, rc, f) {
				return stopPageGone
			}
			if n := lim.Skipped(); n > reported {
				reported = n
				if f := c.frame("skipped", "server-monitor-skipped", n); f != nil && !c.streamWrite(w, rc, f) {
					return stopPageGone
				}
			}
		default:
		}
		v, err := db.ReadPush(pushPoll)
		switch {
		case errors.Is(err, server.ErrNoPush):
			continue
		case errors.Is(err, server.ErrSessionOverflow):
			c.log.Info("web monitor stream dropped: too far behind", "user", s.user)
			return stopBehind
		case err != nil:
			c.log.Warn("web monitor read", "err", err)
			return stopPageGone
		}
		// Without a filter every line counts, so the cap is checked before
		// parsing and a refused line costs nothing. A filter needs the parsed
		// line to match, so then the cap comes last.
		unfiltered := run.filter.Cmd == "" && run.filter.KeyPattern == ""
		if unfiltered && !lim.Allow(time.Now()) {
			continue
		}
		line, err := monitor.ParseLine(string(v.Str))
		if err != nil || len(line.Args) == 0 {
			continue
		}
		keys := c.srv.KeyPositions(line.Args)
		if !run.filter.Match(line.Args, keys) || (!unfiltered && !lim.Allow(time.Now())) {
			continue
		}
		args := line.Args
		if !run.reveal.Load() {
			args = monitor.Mask(args, keys)
		}
		addr := line.Addr
		if addr == "" {
			addr = "console" // in-process clients, such as console edits, have no address
		}
		view := monitorLineView{Time: monitorClock(line.Time), DB: line.DB, Addr: addr, Text: quoteLine(args)}
		if f := c.frame("line", "server-monitor-line", view); f != nil && !c.streamWrite(w, rc, f) {
			return stopPageGone
		}
	}
}

// monitorClock formats a MONITOR timestamp ("seconds.micros") as a time of day
// with milliseconds, or returns it unchanged when it does not parse.
func monitorClock(ts string) string {
	sec, frac, _ := strings.Cut(ts, ".")
	n, err := strconv.ParseInt(sec, 10, 64)
	if err != nil {
		return ts
	}
	us, _ := strconv.ParseInt(frac, 10, 64)
	return time.Unix(n, us*1000).Format("15:04:05.000")
}
