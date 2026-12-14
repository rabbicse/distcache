// Tests for the Server section: the redirect, the slow log page, the live
// stream's updates and limits, and that the stream stays out of MONITOR.

package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// TestServer_RedirectsToSlowlog checks that /server lands on the first tab.
func TestServer_RedirectsToSlowlog(t *testing.T) {
	e := newConsoleEnv(t)
	rec := authedGet(e.c, "/server", e.ck, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/server/slowlog" {
		t.Fatalf("got %d %q, want 303 /server/slowlog", rec.Code, rec.Header().Get("Location"))
	}
}

// TestServer_SlowlogShowsEntries checks that an entry shows escaped, with the
// threshold linked to the config tab, a Reset button and Server marked current.
func TestServer_SlowlogShowsEntries(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "CONFIG", "SET", "slowlog-log-slower-than", "0")
	e.must(t, "SET", "<script>x", "\xff")
	code, body := e.get("/server/slowlog", nil)
	if code != http.StatusOK {
		t.Fatalf("got status %d, want 200", code)
	}
	if !strings.Contains(body, "&lt;script&gt;x") || strings.Contains(body, "<script>x") {
		t.Errorf("command is not escaped:\n%s", body)
	}
	for _, want := range []string{`href="/server/config?q=slowlog"`, `<span class="mono">0</span>`, `Reset`, `aria-current="page"><b>Server</b>`, `sse-connect="/events/server?page=slowlog"`, `id="edit-panel"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %s", want)
		}
	}
}

// serverStream is an open /events/server connection.
type serverStream struct {
	resp   *http.Response
	events <-chan sseEvent
	cancel context.CancelFunc
}

// openServerStream opens /events/server?query as the env's browser.
func openServerStream(t *testing.T, base string, e *consoleEnv, query string) *serverStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/events/server?"+query, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	req.AddCookie(e.ck)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	st := &serverStream{resp: res, cancel: cancel}
	t.Cleanup(func() {
		cancel()
		_ = res.Body.Close()
	})
	if res.StatusCode == http.StatusOK {
		st.events = readSSE(res.Body)
	}
	return st
}

// next returns the first "update" event satisfying match within d.
func (st *serverStream) next(t *testing.T, d time.Duration, match func(sseEvent) bool) sseEvent {
	t.Helper()
	timeout := time.After(d)
	for {
		select {
		case ev, ok := <-st.events:
			if !ok {
				t.Fatal("stream ended while waiting for an update")
			}
			if ev.event == "update" && (match == nil || match(ev)) {
				return ev
			}
		case <-timeout:
			t.Fatalf("no matching update within %v", d)
		}
	}
}

// TestServer_StreamUpdatesOnChange checks that the stream sends the first
// body, sends another when the slow log gains an entry, and then goes quiet.
func TestServer_StreamUpdatesOnChange(t *testing.T) {
	e, ts := newPubSubServer(t)
	e.c.serverEvery = 20 * time.Millisecond
	e.c.keepalive = 30 * time.Millisecond
	st := openServerStream(t, ts.URL, e, "page=slowlog")
	if st.resp.StatusCode != http.StatusOK {
		t.Fatalf("got status %d, want 200", st.resp.StatusCode)
	}
	st.next(t, 2*time.Second, nil)

	// Log one entry, then stop logging so the stream's own reads do not
	// keep changing the page.
	e.must(t, "CONFIG", "SET", "slowlog-log-slower-than", "0")
	e.must(t, "SET", "marker-key", "v")
	e.must(t, "CONFIG", "SET", "slowlog-log-slower-than", "-1")
	st.next(t, 2*time.Second, func(ev sseEvent) bool { return strings.Contains(ev.data, "marker-key") })

	// Let in-flight updates land, then expect five quiet ticks.
	quiet := time.After(150 * time.Millisecond)
	for waiting := true; waiting; {
		select {
		case ev := <-st.events:
			if ev.event == "update" {
				quiet = time.After(150 * time.Millisecond)
			}
		case <-quiet:
			waiting = false
		}
	}
	idle := time.After(5 * 20 * time.Millisecond)
	for {
		select {
		case ev := <-st.events:
			if ev.event == "update" {
				t.Fatalf("update with no change: %q", ev.data)
			}
		case <-idle:
			return
		}
	}
}

// TestServer_StreamLimits checks the page whitelist and the per-session cap.
func TestServer_StreamLimits(t *testing.T) {
	e, ts := newPubSubServer(t)
	if st := openServerStream(t, ts.URL, e, "page=nope"); st.resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("page=nope: got status %d, want 400", st.resp.StatusCode)
	}
	for range maxServerStreams {
		st := openServerStream(t, ts.URL, e, "page=clients")
		if st.resp.StatusCode != http.StatusOK {
			t.Fatalf("got status %d, want 200", st.resp.StatusCode)
		}
		st.next(t, 2*time.Second, nil)
	}
	if st := openServerStream(t, ts.URL, e, "page=clients"); st.resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("stream %d: got status %d, want 429", maxServerStreams+1, st.resp.StatusCode)
	}
}

// TestServer_StreamHiddenFromMonitor checks that a replication stream's reads
// never show up in MONITOR.
func TestServer_StreamHiddenFromMonitor(t *testing.T) {
	e, ts := newPubSubServer(t)
	e.c.serverEvery = 10 * time.Millisecond
	mon := e.srv.NewSession()
	t.Cleanup(mon.Close)
	if v, err := mon.Exec("MONITOR"); err != nil || v.Type == '-' {
		t.Fatalf("MONITOR: %v %v", v, err)
	}
	st := openServerStream(t, ts.URL, e, "page=replication")
	st.next(t, 2*time.Second, nil)
	time.Sleep(100 * time.Millisecond)
	st.cancel()
	if all := strings.Join(drainMonitor(t, mon), "\n"); strings.Contains(all, `"INFO"`) {
		t.Fatalf("monitor shows the stream's reads:\n%s", all)
	}
}

// TestDurationText checks the three units.
func TestDurationText(t *testing.T) {
	for micros, want := range map[int64]string{850: "850 µs", 12345: "12.3 ms", 1240000: "1.24 s"} {
		if got := durationText(micros); got != want {
			t.Errorf("durationText(%d) = %q, want %q", micros, got, want)
		}
	}
}

// TestServer_SlowlogHidesPasswords checks the Slow log page shows (redacted)
// for an AUTH password a network client sent, never the password itself.
func TestServer_SlowlogHidesPasswords(t *testing.T) {
	const secret = "hunter2-distinctive-pw"
	e, addr := newClientsEnv(t)
	e.must(t, "CONFIG", "SET", "slowlog-log-slower-than", "0")
	cl := dialClient(t, addr)
	cl.DoS("AUTH", secret)
	cl.DoS("CONFIG", "SET", "masterauth", secret)
	code, body := e.get("/server/slowlog", nil)
	if code != http.StatusOK {
		t.Fatalf("got status %d, want 200", code)
	}
	if strings.Contains(body, secret) || strings.Contains(body, testPass) {
		t.Errorf("Slow log page leaks a password:\n%s", body)
	}
	if !strings.Contains(body, "(redacted)") {
		t.Errorf("Slow log page lacks (redacted):\n%s", body)
	}
}

// TestReplyErr_NamesErrorReply checks that an error reply with no Go error
// logs its text, and that a Go error wins.
func TestReplyErr_NamesErrorReply(t *testing.T) {
	if got := replyErr(resp.Value{Type: '-', Str: []byte("ERR boom")}, nil); got != "ERR boom" {
		t.Errorf("error reply: got %v", got)
	}
	e := errors.New("io")
	if got := replyErr(resp.Value{}, e); got != e {
		t.Errorf("Go error: got %v", got)
	}
	if got := replyErr(resp.Value{Type: '+', Str: []byte("OK")}, nil); got != nil {
		t.Errorf("ok reply: got %v", got)
	}
}
