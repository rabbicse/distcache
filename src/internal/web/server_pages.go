// The Server section: one page per tab (slow log, clients, config,
// replication, cluster, monitor) under /server, and the SSE stream (GET /events/server)
// that refreshes the live tabs. A page's body is rendered by serverBody, which
// both the page handlers and the stream use, so a refresh shows exactly what
// a reload would. The tabs live in their own files (server_slowlog.go, ...).

package web

import (
	"bytes"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
)

const (
	// maxServerStreams caps open /events/server streams per browser session.
	maxServerStreams = 4
	// serverRefreshEvery is how often a live Server page re-reads its data.
	serverRefreshEvery = 2 * time.Second
)

// serverView is the data for the "server" template: the tab bar, the rendered
// body of the current tab and, for a live tab, the stream that refreshes it.
type serverView struct {
	// Tab is one of slowlog, clients, config, replication, cluster or monitor.
	Tab string
	// Body is the tab's rendered body, as produced by serverBody.
	Body template.HTML
	// Stream is the /events/server URL for a live tab; "" for a static one.
	Stream string
	// Filter is the cleaned query of the Clients tab, for its filter box;
	// zero on the other tabs.
	Filter clientsQuery
	// Search is the cleaned filter of the Config tab, for its search box;
	// "" on the other tabs.
	Search string
	// ClusterOn is true on the Cluster tab when cluster mode is on, which
	// shows the key-to-slot helper; Key is the key typed into it and KeySlot
	// its result, nil before a key is given.
	ClusterOn bool
	Key       string
	KeySlot   *clusterKeyView
	// GPU is true when the GPU tab is listed: INFO gpu reports a helper,
	// connected or not.
	GPU bool
}

// serverStreamPages are the tabs that refresh over the stream.
var serverStreamPages = map[string]bool{"slowlog": true, "clients": true, "replication": true, "cluster": true, "gpu": true}

// handleServer sends /server to the first tab.
func (c *Console) handleServer(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/server/slowlog", http.StatusSeeOther)
}

// serverTitles are the page titles of the Server tabs.
var serverTitles = map[string]string{
	"slowlog": "Slow log", "clients": "Clients", "config": "Config",
	"replication": "Replication", "cluster": "Cluster", "gpu": "GPU", "monitor": "Monitor",
}

// serverPage renders the Server page for tab, reading its body on the
// browser's data session.
func (c *Console) serverPage(w http.ResponseWriter, r *http.Request, tab string) {
	s := sessionOf(r)
	var body string
	var keySlot *clusterKeyView
	var gpuListed bool
	key, hasKey := parseKeySlotQuery(r.URL.Query())
	err := s.withData(func(db *server.Session) (berr error) {
		if tab == "cluster" && hasKey && c.clusterOn() {
			keySlot = c.clusterKeySlot(db, key)
		}
		gpuListed = c.gpuListed(db)
		body, berr = c.serverBody(tab, r.URL.Query(), db)
		return berr
	})
	if err != nil {
		if errors.Is(err, errNoSession) {
			c.renderError(w, http.StatusServiceUnavailable, "The console has no server attached.")
			return
		}
		c.log.Warn("web server page", "tab", tab, "err", err)
		c.renderError(w, http.StatusInternalServerError, "The page could not be read.")
		return
	}
	v := &serverView{Tab: tab, Body: template.HTML(body), GPU: gpuListed}
	if serverStreamPages[tab] {
		v.Stream = "/events/server?page=" + tab
	}
	if tab == "clients" {
		v.Filter = parseClientsQuery(r.URL.Query())
		v.Stream = v.Filter.streamURL()
	}
	if tab == "config" {
		v.Search = parseConfigQuery(r.URL.Query())
	}
	if tab == "cluster" {
		v.ClusterOn, v.KeySlot = c.clusterOn(), keySlot
		if keySlot != nil {
			v.Key = keySlot.Key
		}
		if !v.ClusterOn {
			v.Stream = "" // nothing changes until a restart
		}
	}
	p := page{Title: serverTitles[tab], Active: "server", Insecure: c.insecure(), Server: v}
	p.setSession(s)
	c.render(w, http.StatusOK, "layout.html", p)
}

// serverBody renders the body of the Server page named page, reading through
// d. q is the page's query string.
func (c *Console) serverBody(page string, q url.Values, d *server.Session) (string, error) {
	var view any
	switch page {
	case "slowlog":
		view = c.slowlogView(d)
	case "clients":
		view = c.clientsView(parseClientsQuery(q), d)
	case "replication":
		view = c.replicationView(d)
	case "config":
		view = c.configView(parseConfigQuery(q), d)
	case "cluster":
		view = c.clusterView(d)
	case "gpu":
		view = c.gpuView(d)
	case "monitor":
		view = c.monitorBodyView()
	default:
		return "", errors.New("web: unknown server page " + page)
	}
	var buf bytes.Buffer
	if err := c.tmpl.ExecuteTemplate(&buf, "server-"+page+"-body", view); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// handleServerStream is the SSE stream behind the live Server tabs. Every
// serverEvery it renders the tab's body on its own hidden server session and
// sends it as an "update" event when it differs from the last one sent. It is
// capped per browser session and ends when the client leaves, the browser
// session ends, a write fails or the console closes.
func (c *Console) handleServerStream(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	pageName := r.URL.Query().Get("page")
	if !serverStreamPages[pageName] {
		http.Error(w, "unknown page", http.StatusBadRequest)
		return
	}
	if c.srv == nil {
		http.Error(w, "server pages unavailable", http.StatusServiceUnavailable)
		return
	}
	if s.serverStreams.Add(1) > maxServerStreams {
		s.serverStreams.Add(-1)
		http.Error(w, "too many open server pages for this session", http.StatusTooManyRequests)
		return
	}
	defer s.serverStreams.Add(-1)
	db := c.newHiddenSessionAs(s.user)
	defer db.Close()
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
	tick := time.NewTicker(c.serverEvery)
	defer tick.Stop()
	var last string
	// push renders the body and sends it when it changed; false ends the stream.
	push := func() bool {
		body, err := c.serverBody(pageName, r.URL.Query(), db)
		if err != nil {
			c.log.Warn("web server stream", "page", pageName, "err", err)
			return true
		}
		if body == last {
			return true
		}
		last = body
		return c.streamWrite(w, rc, sseFrame("update", []byte(body)))
	}
	if !push() {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-c.done:
			return
		case <-keepalive.C:
			if !c.sessionLive(s) || !c.streamWrite(w, rc, []byte(": keepalive\n\n")) {
				return
			}
		case <-tick.C:
			if !c.sessionLive(s) || !push() {
				return
			}
		}
	}
}
