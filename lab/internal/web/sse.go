// The server-sent events side of the live page: an SSE writer, and the
// handler that turns a run's scheduler events into HTML fragments the live
// page swaps in (status line, progress, one table row per sample and per
// summary row, the chart, and the done notice).

package web

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/lab/internal/run"
)

// SSE timing.
const (
	// pingInterval is how often an idle stream gets a ": ping" comment, so
	// proxies and the browser keep it open.
	pingInterval = 15 * time.Second
	// chartInterval is the shortest time between two chart re-renders.
	chartInterval = 500 * time.Millisecond
	// chartWidth and chartHeight are the live chart's size in pixels.
	chartWidth, chartHeight = 880, 300
)

// Event names sent to the live page.
const (
	sseStatus   = "status"
	sseProgress = "progress"
	sseSample   = "sample"
	sseSummary  = "summary"
	sseChart    = "chart"
	sseDone     = "done"
)

// sseWriter writes server-sent events and flushes after each one.
type sseWriter struct {
	w  io.Writer
	rc *http.ResponseController
}

// newSSEWriter sets the event-stream headers on w and returns a writer for
// it.
func newSSEWriter(w http.ResponseWriter) *sseWriter {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	return &sseWriter{w: w, rc: http.NewResponseController(w)}
}

// event writes one event named name with data, one "data:" line per line of
// data. A non-empty id is sent as the event's id, which the browser sends
// back as Last-Event-ID when it reconnects.
func (s *sseWriter) event(name, id, data string) error {
	var b strings.Builder
	b.WriteString("event: ")
	b.WriteString(name)
	b.WriteByte('\n')
	if id != "" {
		b.WriteString("id: ")
		b.WriteString(id)
		b.WriteByte('\n')
	}
	for _, line := range strings.Split(data, "\n") {
		b.WriteString("data: ")
		b.WriteString(strings.TrimSuffix(line, "\r"))
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	return s.write(b.String())
}

// comment writes a comment line, which the browser ignores.
func (s *sseWriter) comment(text string) error {
	return s.write(": " + text + "\n\n")
}

// write writes p and flushes it to the client.
func (s *sseWriter) write(p string) error {
	if _, err := io.WriteString(s.w, p); err != nil {
		return err
	}
	if err := s.rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

// liveStream is one subscriber's view of a run: the series the chart is
// drawn from and what the browser has already seen.
type liveStream struct {
	srv     *server
	out     *sseWriter
	runID   string
	seen    int // Last-Event-ID the browser sent; events up to it are not resent as rows
	series  map[string][]float64
	dirty   bool // a sample arrived since the last chart
	charted time.Time
}

// handleEvents streams the events of run id: every event so far, then the
// live ones, ending after the done event. A browser reconnecting with
// Last-Event-ID gets the rows it has not seen; the status line, progress
// and chart are always brought up to date. An unknown run is 404.
func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	history, live, cancel := s.d.Scheduler.Subscribe(id)
	defer cancel()
	if live == nil {
		s.notFound(w, r)
		return
	}
	ls := &liveStream{srv: s, runID: id, series: map[string][]float64{}}
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		ls.seen, _ = strconv.Atoi(v)
	}
	ls.out = newSSEWriter(w)

	// Replay: rows the browser has not seen, the latest status and
	// progress, then one chart.
	lastStatus, lastProgress := -1, -1
	for i, e := range history {
		switch e.Kind {
		case run.EventStatus:
			lastStatus = i
		case run.EventProgress:
			lastProgress = i
		}
	}
	for i, e := range history {
		if e.Kind == run.EventDone {
			break
		}
		if (e.Kind == run.EventStatus && i != lastStatus) || (e.Kind == run.EventProgress && i != lastProgress) {
			continue
		}
		if err := ls.send(e, false); err != nil {
			return
		}
	}
	if ls.dirty {
		if err := ls.chart(); err != nil {
			return
		}
	}
	if n := len(history); n > 0 && history[n-1].Kind == run.EventDone {
		ls.send(history[n-1], false)
		return
	}

	ping := time.NewTicker(pingInterval)
	defer ping.Stop()
	tick := time.NewTicker(chartInterval)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case e, ok := <-live:
			if !ok {
				// Dropped for falling behind: end the stream, and the
				// browser reconnects with Last-Event-ID.
				return
			}
			if err := ls.send(e, true); err != nil || e.Kind == run.EventDone {
				return
			}
		case <-tick.C:
			if ls.dirty {
				if err := ls.chart(); err != nil {
					return
				}
			}
		case <-ping.C:
			if err := ls.out.comment("ping"); err != nil {
				return
			}
		}
	}
}

// send writes event e. Sample and summary rows the browser has seen are not
// resent. A sample adds to the chart series; when live, the chart is
// re-rendered at once unless one went out less than chartInterval ago. The
// done event first brings the chart up to date.
func (ls *liveStream) send(e run.Event, live bool) error {
	id := ""
	if e.Seq > ls.seen {
		id = strconv.Itoa(e.Seq)
	}
	switch e.Kind {
	case run.EventStatus:
		return ls.fragment(sseStatus, id, "ev-status", e)
	case run.EventProgress:
		return ls.fragment(sseProgress, id, "ev-progress", e)
	case run.EventSample:
		if e.Sample == nil {
			return nil
		}
		ls.add(e.Target, float64(e.Sample.Ops))
		if id != "" {
			if err := ls.fragment(sseSample, id, "ev-sample", e.Sample); err != nil {
				return err
			}
		}
		if live && time.Since(ls.charted) >= chartInterval {
			return ls.chart()
		}
		return nil
	case run.EventSummary:
		if e.Summary == nil || id == "" {
			return nil
		}
		return ls.fragment(sseSummary, id, "ev-summary", e.Summary)
	case run.EventDone:
		if ls.dirty {
			if err := ls.chart(); err != nil {
				return err
			}
		}
		// The done event is always sent with its id, even when seen, so a
		// reconnecting page still learns the run is over.
		return ls.fragment(sseDone, strconv.Itoa(e.Seq), "ev-done", doneData{ID: ls.runID, Status: e.Text})
	}
	return nil
}

// doneData is what the done fragment shows.
type doneData struct {
	ID     string
	Status string
}

// add appends one second's ops to target's series.
func (ls *liveStream) add(target string, ops float64) {
	ls.series[target] = append(ls.series[target], ops)
	ls.dirty = true
}

// chart sends the chart re-rendered from every sample so far.
func (ls *liveStream) chart() error {
	ls.dirty = false
	ls.charted = time.Now()
	return ls.out.event(sseChart, "", string(ChartSVG(ls.series, chartWidth, chartHeight)))
}

// fragment renders the template name with data and sends it as event.
func (ls *liveStream) fragment(event, id, name string, data any) error {
	var b bytes.Buffer
	if err := ls.srv.pages["live"].ExecuteTemplate(&b, name, data); err != nil {
		return fmt.Errorf("web: rendering %s: %w", name, err)
	}
	return ls.out.event(event, id, b.String())
}
