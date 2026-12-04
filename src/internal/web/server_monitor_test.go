// Tests for the Monitor page: starting a run, the masked line stream, revealing
// values, the rate cap and every way a run ends (time limit, request end,
// session end), plus that only one run exists per browser session.

package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

// monitorTokenRe finds the stream token in the Start fragment.
var monitorTokenRe = regexp.MustCompile(`/events/monitor\?t=([A-Za-z0-9_-]+)`)

// startMonitor posts /server/monitor/start as the env's browser and returns
// the stream token ("" when the start was refused) and the response.
func startMonitor(t *testing.T, e *consoleEnv, form url.Values) (string, string, int) {
	t.Helper()
	rec := e.post(t, "/server/monitor/start", form)
	m := monitorTokenRe.FindStringSubmatch(rec.Body.String())
	if m == nil {
		return "", rec.Body.String(), rec.Code
	}
	return m[1], rec.Body.String(), rec.Code
}

// openMonitor opens /events/monitor?t=token as the browser holding ck. When
// the status is 200 it waits for the stream to be attached to MONITOR.
func openMonitor(t *testing.T, base string, ck *http.Cookie, token string) *pubsubStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/events/monitor?t="+token, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if ck != nil {
		req.AddCookie(ck)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	st := &pubsubStream{resp: res, cancel: cancel}
	t.Cleanup(func() {
		cancel()
		_ = res.Body.Close()
	})
	if res.StatusCode == http.StatusOK {
		st.events = readSSE(res.Body)
		st.next(t, "", 2*time.Second, func(ev sseEvent) bool { return ev.comment == "connected" })
	}
	return st
}

// liveMonitor starts a run with form and opens its stream.
func liveMonitor(t *testing.T, e *consoleEnv, base string, form url.Values) *pubsubStream {
	t.Helper()
	token, body, code := startMonitor(t, e, form)
	if token == "" {
		t.Fatalf("start: status %d, no token in %s", code, body)
	}
	return openMonitor(t, base, e.ck, token)
}

// monitorsIs waits until Server.Monitors reports n.
func monitorsIs(t *testing.T, e *consoleEnv, n int, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for e.srv.Monitors() != n {
		if time.Now().After(deadline) {
			t.Fatalf("Monitors() = %d, want %d", e.srv.Monitors(), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// setFrom runs a command from an in-process client that MONITOR shows.
func setFrom(t *testing.T, e *consoleEnv, args ...string) {
	t.Helper()
	cl := e.srv.NewSession()
	defer cl.Close()
	if _, err := cl.Exec(args...); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
}

// TestMonitor_StartStreamMasked checks that a run shows commands with keys but
// not values, and that Start is audited.
func TestMonitor_StartStreamMasked(t *testing.T) {
	e, ts := newPubSubServer(t)
	st := liveMonitor(t, e, ts.URL, url.Values{})
	setFrom(t, e, "SET", "secret:1", "hunter2")
	ev := st.next(t, "line", 3*time.Second, func(ev sseEvent) bool { return strings.Contains(ev.data, "secret:1") })
	for _, want := range []string{"SET", "secret:1", "…"} {
		if !strings.Contains(ev.data, want) {
			t.Errorf("line lacks %q: %s", want, ev.data)
		}
	}
	if strings.Contains(ev.data, "hunter2") {
		t.Errorf("masked line leaks the value: %s", ev.data)
	}
	if log := e.lb.String(); !strings.Contains(log, "web monitor") || !strings.Contains(log, "action=start") {
		t.Errorf("no start audit line in:\n%s", log)
	}
}

// TestMonitor_RevealShowsValues checks that Show values unmasks later lines
// and is audited without ever logging a value.
func TestMonitor_RevealShowsValues(t *testing.T) {
	e, ts := newPubSubServer(t)
	token, _, _ := startMonitor(t, e, url.Values{})
	st := openMonitor(t, ts.URL, e.ck, token)
	if rec := e.post(t, "/server/monitor/reveal", url.Values{"t": {token}}); rec.Code != http.StatusOK {
		t.Fatalf("reveal: status %d: %s", rec.Code, rec.Body.String())
	}
	setFrom(t, e, "SET", "secret:2", "hunter2")
	ev := st.next(t, "line", 3*time.Second, func(ev sseEvent) bool { return strings.Contains(ev.data, "secret:2") })
	if !strings.Contains(ev.data, "hunter2") {
		t.Errorf("revealed line lacks the value: %s", ev.data)
	}
	log := e.lb.String()
	if !strings.Contains(log, "action=reveal") {
		t.Errorf("no reveal audit line in:\n%s", log)
	}
	if strings.Contains(log, "hunter2") {
		t.Errorf("audit log carries a value:\n%s", log)
	}
}

// TestMonitor_RevealWithoutRun checks that Show values with no run answers 404.
func TestMonitor_RevealWithoutRun(t *testing.T) {
	e := newConsoleEnv(t)
	if rec := e.post(t, "/server/monitor/reveal", url.Values{"t": {"nope"}}); rec.Code != http.StatusNotFound {
		t.Fatalf("reveal without a run: status %d, want 404", rec.Code)
	}
}

// TestMonitor_StopsAtLimit checks that a run ends at its time limit with a
// stopped event, frees its MONITOR client and audits the reason.
func TestMonitor_StopsAtLimit(t *testing.T) {
	e, ts := newPubSubServer(t)
	st := liveMonitor(t, e, ts.URL, url.Values{"limit": {"1"}})
	monitorsIs(t, e, 1, time.Second)
	ev := st.next(t, "stopped", 3*time.Second, nil)
	if !strings.Contains(ev.data, "time limit reached") {
		t.Errorf("stopped frame lacks the reason: %q", ev.data)
	}
	monitorsIs(t, e, 0, 2*time.Second)
	waitFor(t, "stop audit", func() bool {
		return strings.Contains(e.lb.String(), "action=stop") && strings.Contains(e.lb.String(), `reason="time limit reached"`)
	})
}

// TestMonitor_StartRightAfterStopped checks that a Start sent as soon as the
// stopped event arrives is accepted: the finished run is already cleared.
func TestMonitor_StartRightAfterStopped(t *testing.T) {
	e, ts := newPubSubServer(t)
	st := liveMonitor(t, e, ts.URL, url.Values{"limit": {"1"}})
	st.next(t, "stopped", 3*time.Second, nil)
	token, body, code := startMonitor(t, e, url.Values{})
	if code != http.StatusOK || token == "" {
		t.Fatalf("Start right after stopped: status %d token %q body %s", code, token, body)
	}
}

// TestMonitor_StopsWhenRequestEnds checks that cancelling the stream request
// ends the run.
func TestMonitor_StopsWhenRequestEnds(t *testing.T) {
	e, ts := newPubSubServer(t)
	st := liveMonitor(t, e, ts.URL, url.Values{})
	monitorsIs(t, e, 1, time.Second)
	st.cancel()
	monitorsIs(t, e, 0, time.Second)
}

// TestMonitor_StopsWhenSessionEnds checks that logging out ends the stream
// within a keepalive and frees the MONITOR client.
func TestMonitor_StopsWhenSessionEnds(t *testing.T) {
	e, ts := newPubSubServer(t)
	e.c.keepalive = 100 * time.Millisecond
	st := liveMonitor(t, e, ts.URL, url.Values{})
	monitorsIs(t, e, 1, time.Second)
	if rec := e.post(t, "/logout", url.Values{}); rec.Code != http.StatusSeeOther {
		t.Fatalf("logout: status %d", rec.Code)
	}
	timeout := time.After(2 * time.Second)
	for open := true; open; {
		select {
		case _, open = <-st.events:
		case <-timeout:
			t.Fatal("stream still open after logout")
		}
	}
	monitorsIs(t, e, 0, time.Second)
}

// TestMonitor_OnePerSession checks the one-run-per-session rule, and that
// another browser session has its own.
func TestMonitor_OnePerSession(t *testing.T) {
	e, ts := newPubSubServer(t)
	liveMonitor(t, e, ts.URL, url.Values{})
	token, body, code := startMonitor(t, e, url.Values{})
	if token != "" || code != http.StatusConflict || !strings.Contains(body, "Monitor is already running in another tab. Stop it there first.") {
		t.Fatalf("second start: status %d token %q body %s", code, token, body)
	}
	if rec := e.post(t, "/server/monitor/start", url.Values{}); rec.Header().Get("HX-Retarget") != "#edit-panel" {
		t.Errorf("409 lacks HX-Retarget #edit-panel: %v", rec.Header())
	}
	ck2 := loginCookieOK(t, e.c)
	s2 := e.c.sessionByID(ck2.Value)
	rec := e.postAs(t, "/server/monitor/start", url.Values{}, s2, ck2, true)
	m := monitorTokenRe.FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusOK || m == nil {
		t.Fatalf("other session start: status %d body %s", rec.Code, rec.Body.String())
	}
	openMonitor(t, ts.URL, ck2, m[1])
	monitorsIs(t, e, 2, time.Second)
}

// TestMonitor_RateCap checks that a burst reaches the browser as at most 50
// lines a second, with the rest reported as skipped.
func TestMonitor_RateCap(t *testing.T) {
	e, ts := newPubSubServer(t)
	st := liveMonitor(t, e, ts.URL, url.Values{})
	cl := e.srv.NewSession()
	defer cl.Close()
	for range 500 {
		if _, err := cl.Exec("INCR", "c"); err != nil {
			t.Fatal(err)
		}
	}
	lines, skipped := 0, false
	timeout := time.After(2500 * time.Millisecond)
	for !skipped {
		select {
		case ev := <-st.events:
			switch ev.event {
			case "line":
				lines++
			case "skipped":
				skipped = strings.Contains(ev.data, "lines skipped")
			}
		case <-timeout:
			t.Fatalf("no skipped event; %d lines", lines)
		}
	}
	if lines > 50 {
		t.Errorf("%d lines reached the browser in one second, want at most 50", lines)
	}
}

// TestMonitor_TokenSingleUse checks that a token opens one stream, and that a
// stream without a Start is refused.
func TestMonitor_TokenSingleUse(t *testing.T) {
	e, ts := newPubSubServer(t)
	if st := openMonitor(t, ts.URL, e.ck, "deadbeef"); st.resp.StatusCode != http.StatusNotFound {
		t.Fatalf("stream without Start: status %d, want 404", st.resp.StatusCode)
	}
	token, _, _ := startMonitor(t, e, url.Values{})
	first := openMonitor(t, ts.URL, e.ck, token)
	if first.resp.StatusCode != http.StatusOK {
		t.Fatalf("first use: status %d", first.resp.StatusCode)
	}
	if again := openMonitor(t, ts.URL, e.ck, token); again.resp.StatusCode != http.StatusNotFound {
		t.Fatalf("second use: status %d, want 404", again.resp.StatusCode)
	}
}

// TestMonitor_TokenOtherSession checks that another browser session cannot use
// a token it was not given.
func TestMonitor_TokenOtherSession(t *testing.T) {
	e, ts := newPubSubServer(t)
	token, _, _ := startMonitor(t, e, url.Values{})
	ck2 := loginCookieOK(t, e.c)
	if st := openMonitor(t, ts.URL, ck2, token); st.resp.StatusCode != http.StatusNotFound {
		t.Fatalf("other session: status %d, want 404", st.resp.StatusCode)
	}
}

// TestMonitor_ConsoleTrafficAbsent checks that the console's own page reads do
// not appear in a run.
func TestMonitor_ConsoleTrafficAbsent(t *testing.T) {
	e, ts := newPubSubServer(t)
	st := liveMonitor(t, e, ts.URL, url.Values{})
	e.get("/keys", nil)
	e.get("/server/clients", nil)
	setFrom(t, e, "SET", "marker", "1")
	st.next(t, "line", 3*time.Second, func(ev sseEvent) bool {
		if !strings.Contains(ev.data, "marker") {
			t.Errorf("unexpected line before the marker: %s", ev.data)
		}
		return strings.Contains(ev.data, "marker")
	})
}

// TestMonitor_OddBytes checks that hostile bytes in a revealed line are escaped
// and the frame stays on one data line.
func TestMonitor_OddBytes(t *testing.T) {
	e, ts := newPubSubServer(t)
	token, _, _ := startMonitor(t, e, url.Values{})
	st := openMonitor(t, ts.URL, e.ck, token)
	e.post(t, "/server/monitor/reveal", url.Values{"t": {token}})
	setFrom(t, e, "SET", "<b>", "\x00")
	ev := st.next(t, "line", 3*time.Second, func(ev sseEvent) bool { return strings.Contains(ev.data, "SET") })
	if !strings.Contains(ev.data, "&lt;b&gt;") || strings.Contains(ev.data, "<b>") {
		t.Errorf("key not escaped: %s", ev.data)
	}
	if !strings.Contains(ev.data, `\x00`) || strings.Contains(ev.data, "\x00") || strings.Contains(ev.data, "\n") {
		t.Errorf("odd bytes not escaped onto one line: %q", ev.data)
	}
}

// TestMonitor_Page checks the idle page: banner, form and the running count.
func TestMonitor_Page(t *testing.T) {
	e := newConsoleEnv(t)
	code, body := e.get("/server/monitor", nil)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	for _, want := range []string{"MONITOR costs server throughput while it runs.", `name="cmd"`, `name="key"`, `name="limit"`, `hx-post="/server/monitor/start"`, `aria-current="page"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// TestMonitor_CountArrivesInStream checks that the stream's one-second tick
// carries the live MONITOR client count as an out-of-band swap of the page's
// count, so it reads 1 while the run is live.
func TestMonitor_CountArrivesInStream(t *testing.T) {
	e, ts := newPubSubServer(t)
	st := liveMonitor(t, e, ts.URL, url.Values{})
	ev := st.next(t, "monitors", 3*time.Second, nil)
	for _, want := range []string{`id="monitor-count"`, `hx-swap-oob="true"`, `data-monitors="1"`, ">1<"} {
		if !strings.Contains(ev.data, want) {
			t.Errorf("count frame lacks %q: %s", want, ev.data)
		}
	}
}

// TestMonitor_StopsWhenTooFarBehind checks that a console that falls behind
// its push buffer is stopped with the reason, frees its MONITOR client and
// audits the stop.
func TestMonitor_StopsWhenTooFarBehind(t *testing.T) {
	e, ts := newPubSubServer(t)
	e.c.streamPushLimit = 1024
	st := liveMonitor(t, e, ts.URL, url.Values{})
	// A single line larger than the limit overflows the hidden session at
	// once, as a burst would, without racing the reader.
	setFrom(t, e, "SET", "k", strings.Repeat("x", 4096))
	ev := st.next(t, "stopped", 3*time.Second, nil)
	if !strings.Contains(ev.data, "too far behind") {
		t.Errorf("stopped frame lacks the reason: %q", ev.data)
	}
	monitorsIs(t, e, 0, 2*time.Second)
	waitFor(t, "stop audit", func() bool {
		return strings.Contains(e.lb.String(), "action=stop") && strings.Contains(e.lb.String(), `reason="too far behind"`)
	})
}

// TestMonitor_InProcessClientShownAsConsole checks that a command from an
// in-process client, which has no address, reads "[0 console]" not "[0 ]".
func TestMonitor_InProcessClientShownAsConsole(t *testing.T) {
	e, ts := newPubSubServer(t)
	st := liveMonitor(t, e, ts.URL, url.Values{})
	setFrom(t, e, "SET", "who", "v")
	ev := st.next(t, "line", 3*time.Second, func(ev sseEvent) bool { return strings.Contains(ev.data, "who") })
	if !strings.Contains(ev.data, "[0 console]") {
		t.Errorf("line does not name the console: %s", ev.data)
	}
}
