//go:build load

// This file holds the load scenarios of the web console's Server pages: a
// Monitor open while clients hammer the server, and the Clients page with a
// thousand idle connections.

package load

import (
	"bufio"
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/web"
)

const (
	// monitorLineCap is the most line frames a whole second may carry.
	monitorLineCap = 50
	// monitorRSSBudget is how much used_memory_rss may grow during the Monitor run.
	monitorRSSBudget = 64 << 20
	// idleClients is the number of idle connections of the Clients page scenario.
	idleClients = 1000
	// clientsPageGets is how many times the Clients page is fetched.
	clientsPageGets = 50
	// fdsNeeded is the file descriptor limit the 1,000-connection scenario
	// wants: both ends of every connection live in this process.
	fdsNeeded = 2*idleClients + 300
)

var (
	// monitorStreamRe finds the stream path in the fragment POST /server/monitor/start returns.
	monitorStreamRe = regexp.MustCompile(`sse-connect="(/events/monitor\?t=[^"]+)"`)
	// killFormRe matches the Kill form each Clients page row carries.
	killFormRe = regexp.MustCompile(`name="kind" value="client-kill"`)
)

// startLoadConsole puts a web console over the scenario's in-process server and
// returns a browser session on it. It skips the test for an external server.
func startLoadConsole(t *testing.T, s *scenario) *loadConsole {
	t.Helper()
	console, err := web.New(web.Options{Server: s.tg.srv, Config: s.tg.conf})
	if err != nil {
		t.Fatalf("web.New: %v", err)
	}
	t.Cleanup(func() { _ = console.Close() })
	hs := httptest.NewServer(console.Handler())
	t.Cleanup(hs.Close)
	lc, err := newLoadConsole(hs.URL)
	if err != nil {
		t.Fatalf("console session: %v", err)
	}
	return lc
}

// startMonitor posts Start on the Monitor page and returns the stream path.
func (lc *loadConsole) startMonitor(cmd, key string, limit int) (string, error) {
	code, body, err := lc.do(http.MethodPost, "/server/monitor/start",
		url.Values{"cmd": {cmd}, "key": {key}, "limit": {strconv.Itoa(limit)}})
	if err != nil {
		return "", err
	}
	m := monitorStreamRe.FindStringSubmatch(body)
	if code != http.StatusOK || m == nil {
		return "", fmt.Errorf("POST /server/monitor/start: %d, no stream path: %.200s", code, body)
	}
	return html.UnescapeString(m[1]), nil
}

// readSSE opens the event stream at path with this browser's session and calls
// until for every frame (event name and joined data lines). It returns nil
// when until reports true, and an error when the stream ends or timeout passes
// first.
func (lc *loadConsole) readSSE(path string, until func(event, data string) bool, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, lc.base+path, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Jar: lc.hc.Jar}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %d", path, resp.StatusCode)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var event string
	var data []string
	for sc.Scan() {
		switch line := sc.Text(); {
		case line == "":
			if event != "" && until(event, strings.Join(data, "\n")) {
				return nil
			}
			event, data = "", nil
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = append(data, strings.TrimPrefix(line, "data: "))
		}
	}
	return fmt.Errorf("GET %s: no wanted frame within %v (stream error: %v)", path, timeout, sc.Err())
}

// TestLoad_MonitorUnderLoad: LOAD_CLIENTS clients SET and GET over a fixed set of
// keys for LOAD_DURATION while a Monitor with a limit of the duration plus two
// seconds is open. No whole second carries more than 50 line frames, the
// server's RSS grows by less than 64 MiB, the stream ends with "time limit
// reached", a new Start on the same browser session then succeeds (the finished
// run was cleared) and no client sees an error.
func TestLoad_MonitorUnderLoad(t *testing.T) {
	if cfg.addr != "" {
		t.Skip("needs an in-process web console; LOAD_ADDR points at an external server")
	}
	s := newScenario(t, "monitor")
	defer s.finish()
	lc := startLoadConsole(t, s)

	const keys = 1000
	limit := int((cfg.duration + 2*time.Second + time.Second - 1) / time.Second) // whole seconds, rounded up
	for i := 0; i < keys; i++ {
		if err := s.ctl.ok("SET", s.key("m", strconv.Itoa(i)), "0123456789abcdef"); err != nil {
			t.Fatal(err)
		}
	}
	// Warm up for about a second so the runtime's one-time growth (connection
	// buffers, goroutine stacks, caches) is in the baseline. The RSS here is the
	// whole in-process server plus this load generator, not the console alone.
	warmEnd := time.Now().Add(time.Second)
	for time.Now().Before(warmEnd) {
		for i := 0; i < keys; i++ {
			if err := s.ctl.ok("SET", s.key("m", strconv.Itoa(i)), "0123456789abcdef"); err != nil {
				t.Fatal(err)
			}
		}
	}
	rssBefore, err := s.ctl.infoInt("memory", "used_memory_rss")
	if err != nil {
		t.Fatal(err)
	}

	stream, err := lc.startMonitor("", "", limit)
	if err != nil {
		t.Fatal(err)
	}
	perSecond := map[int64]int{}
	total, stopped := 0, ""
	streamErr := make(chan error, 1)
	connected := make(chan struct{})
	go func() {
		first := true
		streamErr <- lc.readSSE(stream, func(event, data string) bool {
			if first {
				first = false
				close(connected)
			}
			switch event {
			case "line":
				perSecond[time.Now().Unix()]++
				total++
			case "stopped":
				stopped = data
				return true
			}
			return false
		}, time.Duration(limit)*time.Second+30*time.Second)
	}()

	// Wait until the stream delivers its first frame, so the run is on before
	// the load starts. A trickle of SETs makes the first line frame appear.
	waitConnected := time.After(15 * time.Second)
poll:
	for {
		if err := s.ctl.ok("SET", s.key("m", "ping"), "x"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-connected:
			break poll
		case err := <-streamErr:
			t.Fatalf("monitor stream ended before the load started: %v", err)
		case <-waitConnected:
			t.Fatal("monitor stream delivered nothing within 15 s")
		case <-time.After(20 * time.Millisecond):
		}
	}

	s.run(runOpts{clients: cfg.clients}, func(w *worker) (int, error) {
		k := s.key("m", strconv.Itoa(w.rng.IntN(keys)))
		if err := w.c.ok("SET", k, "0123456789abcdef"); err != nil {
			return 0, err
		}
		if _, err := w.c.do("GET", k); err != nil {
			return 0, err
		}
		return 2, nil
	})

	if err := <-streamErr; err != nil {
		t.Fatalf("monitor stream: %v", err)
	}
	// The limiter opens a window at its first event and admits 50 frames in
	// it, so the exact cap holds per server window (see the limiter's unit
	// test), not per wall-clock second. A one-second bucket overlaps at most
	// two windows, and two adjacent buckets at most three.
	peak := 0
	for sec, n := range perSecond {
		peak = max(peak, n)
		t.Logf("monitor: second %d carried %d line frames", sec, n)
		if n > 2*monitorLineCap {
			t.Errorf("second %d carried %d line frames, want at most %d", sec, n, 2*monitorLineCap)
		}
		if n+perSecond[sec+1] > 3*monitorLineCap {
			t.Errorf("seconds %d and %d carried %d line frames together, want at most %d", sec, sec+1, n+perSecond[sec+1], 3*monitorLineCap)
		}
	}
	durSecs := int(cfg.duration / time.Second)
	if maxTotal := monitorLineCap * (limit + 1); total > maxTotal {
		t.Errorf("%d line frames in a run of %d s, want at most %d", total, limit, maxTotal)
	}
	// Lower bounds: under saturation the cap is reached, so the stream is
	// neither silent nor throttled below it.
	if peak < monitorLineCap/2 {
		t.Errorf("peak %d lines per second, want at least %d under saturation", peak, monitorLineCap/2)
	}
	if minTotal := monitorLineCap / 2 * max(durSecs-1, 0); total < minTotal {
		t.Errorf("%d line frames, want at least %d under saturation", total, minTotal)
	}
	t.Logf("monitor: %d line frames over %d seconds, peak %d lines per second, stream ended with %q", total, len(perSecond), peak, stopped)
	if !strings.Contains(stopped, "time limit reached") {
		t.Errorf("stopped frame = %q, want it to name `time limit reached`", stopped)
	}

	rssAfter, err := s.ctl.infoInt("memory", "used_memory_rss")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("monitor: used_memory_rss %d -> %d bytes (grew %d)", rssBefore, rssAfter, rssAfter-rssBefore)
	if grew := rssAfter - rssBefore; grew >= monitorRSSBudget {
		t.Errorf("used_memory_rss grew by %d bytes, want less than %d", grew, monitorRSSBudget)
	}

	// The finished run is gone (the server clears it before it sends the
	// stopped frame): the same session can start another one.
	if _, err := lc.startMonitor("", "", 1); err != nil {
		t.Errorf("Start after the run ended: %v", err)
	}
	if n := s.errs.Load(); n != 0 {
		t.Errorf("%d client errors", n)
	}
}

// raiseFDLimit lifts the soft file descriptor limit towards want, but not past
// the hard limit, and returns the soft limit in force afterwards.
func raiseFDLimit(want uint64) uint64 {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		return 0
	}
	if lim.Cur < want {
		next := syscall.Rlimit{Cur: min(want, lim.Max), Max: lim.Max}
		if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &next); err == nil {
			_ = syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim)
		}
	}
	return lim.Cur
}

// TestLoad_ClientsPageWith1000Connections: 1,000 idle RESP connections are
// open while the Clients page is fetched 50 times. Every response lists at
// least 1,000 rows, the p99 stays within LOAD_P99_MAX, and one live stream of
// the page delivers an update within 5 s.
func TestLoad_ClientsPageWith1000Connections(t *testing.T) {
	if cfg.addr != "" {
		t.Skip("needs an in-process web console; LOAD_ADDR points at an external server")
	}
	if got := raiseFDLimit(fdsNeeded); got < fdsNeeded {
		t.Skipf("file descriptor limit is %d, the scenario needs %d (both ends of 1,000 connections); raise it with ulimit -n", got, fdsNeeded)
	}
	s := newScenario(t, "clients-page")
	defer s.finish()
	lc := startLoadConsole(t, s)

	for i := 0; i < idleClients; i++ {
		c, err := s.dial()
		if err != nil {
			t.Fatalf("idle connection %d: %v", i, err)
		}
		defer c.close()
	}
	if n, err := s.ctl.infoInt("clients", "connected_clients"); err != nil || n < idleClients {
		t.Fatalf("connected_clients = %d (%v), want at least %d", n, err, idleClients)
	}

	lats := make([]time.Duration, 0, clientsPageGets)
	start := time.Now()
	for i := 0; i < clientsPageGets; i++ {
		t0 := time.Now()
		code, body, err := lc.do(http.MethodGet, "/server/clients", nil)
		d := time.Since(t0)
		if err != nil || code != http.StatusOK {
			s.errorf("GET /server/clients #%d: %d, %v", i, code, err)
			continue
		}
		if rows := len(killFormRe.FindAllStringIndex(body, -1)); rows < idleClients {
			s.errorf("GET /server/clients #%d lists %d rows, want at least %d", i, rows, idleClients)
		}
		lats = append(lats, d)
		s.hist.add(d)
	}
	s.elapsed += time.Since(start)
	s.ops.Add(int64(len(lats)))
	s.clients = 1
	if len(lats) > 0 {
		sort.Slice(lats, func(i, j int) bool { return lats[i] < lats[j] })
		t.Logf("clients-page: %d GETs, p50=%v p99=%v max=%v", len(lats), lats[len(lats)/2], lats[min(len(lats)-1, len(lats)*99/100)], lats[len(lats)-1])
	}

	err := lc.readSSE("/events/server?page=clients", func(event, _ string) bool { return event == "update" }, 5*time.Second)
	if err != nil {
		t.Errorf("clients stream: no update within 5 s: %v", err)
	}
}
