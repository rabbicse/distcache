// Web console Server pages end-to-end tests: the real distcache-server binary
// serves the console (over its self-signed TLS in one test), a plain HTTP
// client plays the browser, and go-redis plays the application.

package e2e

import (
	"bufio"
	"context"
	"crypto/tls"
	"html"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

var (
	// monitorStreamRe finds the stream path in the fragment POST /server/monitor/start returns.
	monitorStreamRe = regexp.MustCompile(`sse-connect="(/events/monitor\?t=[^"]+)"`)
	// clientRowRe finds a Clients page row's id and name.
	clientRowRe = regexp.MustCompile(`<tr><td class="mono">(\d+)</td><td class="mono">[^<]*</td><td>([^<]*)</td>`)
)

// newTLSEditBrowser returns a browser on an https console with a self-signed
// certificate, which it accepts, and waits until the console answers.
func newTLSEditBrowser(t *testing.T, base string) *editBrowser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // the console's certificate is self-signed
	t.Cleanup(tr.CloseIdleConnections)
	b := &editBrowser{t: t, base: base, hc: &http.Client{Jar: jar, Timeout: 10 * time.Second, Transport: tr}}
	waitFor(t, 10*time.Second, "console over TLS", func() bool {
		resp, err := b.hc.Get(base + "/login")
		if err != nil {
			return false
		}
		_ = resp.Body.Close() // best-effort: probe only
		return true
	})
	return b
}

// startMonitor posts Start on the Monitor page and returns the stream path.
func (b *editBrowser) startMonitor(cmd, key string, limit int) string {
	b.t.Helper()
	code, body := b.post("/server/monitor/start", url.Values{"cmd": {cmd}, "key": {key}, "limit": {strconv.Itoa(limit)}})
	m := monitorStreamRe.FindStringSubmatch(body)
	if code != http.StatusOK || m == nil {
		b.t.Fatalf("POST /server/monitor/start: %d, no stream path:\n%.300s", code, body)
	}
	return html.UnescapeString(m[1])
}

// readSSE opens the event stream at path with this browser's session and calls
// until for every frame (event name and joined data lines). It returns when
// until reports true and fails the test when the stream ends or timeout passes
// first.
func (b *editBrowser) readSSE(path string, until func(event, data string) bool, timeout time.Duration) {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.base+path, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	resp, err := (&http.Client{Jar: b.hc.Jar, Transport: b.hc.Transport}).Do(req)
	if err != nil {
		b.t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }() // best-effort: test teardown
	if resp.StatusCode != http.StatusOK {
		b.t.Fatalf("GET %s: %d", path, resp.StatusCode)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var event string
	var data []string
	for sc.Scan() {
		switch line := sc.Text(); {
		case line == "":
			if event != "" && until(event, strings.Join(data, "\n")) {
				return
			}
			event, data = "", nil
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = append(data, strings.TrimPrefix(line, "data: "))
		}
	}
	b.t.Fatalf("GET %s: no wanted frame within %v (stream error: %v)", path, timeout, sc.Err())
}

// serverAction runs a server action through Save and Confirm and returns the
// Confirm's status.
func (b *editBrowser) serverAction(form url.Values) int {
	b.t.Helper()
	code, body := b.post("/server/action", form)
	m := editConfirmIDRe.FindStringSubmatch(body)
	if code != http.StatusOK || m == nil {
		b.t.Fatalf("POST /server/action %v: %d, no confirm id:\n%.300s", form, code, body)
	}
	code, _ = b.confirm(html.UnescapeString(m[1]))
	return code
}

// clientIDByName returns the id the Clients page lists for the client named
// name, or "" when none is listed.
func (b *editBrowser) clientIDByName(name string) string {
	b.t.Helper()
	_, page := b.get("/server/clients")
	for _, m := range clientRowRe.FindAllStringSubmatch(page, -1) {
		if m[2] == name {
			return m[1]
		}
	}
	return ""
}

// TestWebServer_MonitorShowsGoRedis starts the server with a password and the
// console on all interfaces (so over its self-signed TLS), logs in, starts a
// Monitor for two seconds and has go-redis SET a key. The stream shows the
// command with the value masked, then ends with "time limit reached".
func TestWebServer_MonitorShowsGoRedis(t *testing.T) {
	ctx := context.Background()
	wp := freePort(t)
	p := startProc(t, t.TempDir(), "--requirepass", "pw", "--web-port", strconv.Itoa(wp), "--web-bind", "0.0.0.0")
	b := newTLSEditBrowser(t, "https://127.0.0.1:"+strconv.Itoa(wp))
	b.login("pw")

	stream := b.startMonitor("", "", 2)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
				_ = p.rc.Set(ctx, "e2e:mon", "v", 0).Err() // MONITOR only sees later commands, so keep writing
			}
		}
	}()
	defer func() { close(stop); <-done }()

	sawLine := false
	stopped := ""
	b.readSSE(stream, func(event, data string) bool {
		switch event {
		case "line":
			if strings.Contains(strings.ToLower(data), "set e2e:mon …") {
				sawLine = true
			}
		case "stopped":
			stopped = data
			return true
		}
		return false
	}, 10*time.Second)
	if !sawLine {
		t.Error("the stream never showed `set e2e:mon …` (go-redis sends lowercase) before it ended")
	}
	if !strings.Contains(stopped, "time limit reached") {
		t.Errorf("stopped frame = %q, want it to name `time limit reached`", stopped)
	}
}

// TestWebServer_ClientKillReconnects kills a go-redis client from the Clients
// page. go-redis reconnects, so its next PING succeeds, and CLIENT LIST then
// shows the name e2e-app on a new id.
func TestWebServer_ClientKillReconnects(t *testing.T) {
	ctx := context.Background()
	wp := freePort(t)
	p := startProc(t, t.TempDir(), "--web-port", strconv.Itoa(wp))
	b := openConsole(t, "http://127.0.0.1:"+strconv.Itoa(wp))

	app := redis.NewClient(&redis.Options{Addr: p.rc.Options().Addr, ClientName: "e2e-app", PoolSize: 1})
	t.Cleanup(func() { _ = app.Close() })
	if err := app.Ping(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	var oldID string
	waitFor(t, 5*time.Second, "e2e-app on the Clients page", func() bool {
		oldID = b.clientIDByName("e2e-app")
		return oldID != ""
	})

	if code := b.serverAction(url.Values{"kind": {"client-kill"}, "id": {oldID}}); code != http.StatusOK {
		t.Fatalf("confirm client-kill: %d", code)
	}
	waitFor(t, 5*time.Second, "go-redis PING after the kill", func() bool { return app.Ping(ctx).Err() == nil })
	if err := app.Ping(ctx).Err(); err != nil {
		t.Fatalf("PING after reconnect: %v", err)
	}
	waitFor(t, 5*time.Second, "a new id for e2e-app", func() bool {
		id := b.clientIDByName("e2e-app")
		return id != "" && id != oldID
	})
	if list := p.rc.ClientList(ctx).Val(); !strings.Contains(list, "name=e2e-app") || strings.Contains(list, "id="+oldID+" ") {
		t.Fatalf("CLIENT LIST after the kill:\n%s", list)
	}
}

// TestWebServer_ReplicationBothSides runs a master and a replica process. The
// master's Replication page lists the replica's address as online and the
// replica's page names the master with its link up.
func TestWebServer_ReplicationBothSides(t *testing.T) {
	mwp, rwp := freePort(t), freePort(t)
	master := startProc(t, t.TempDir(), "--web-port", strconv.Itoa(mwp))
	replica := startProc(t, t.TempDir(), "--web-port", strconv.Itoa(rwp))
	replicate(t, replica.rc, master.rc.Options().Addr)
	mb := openConsole(t, "http://127.0.0.1:"+strconv.Itoa(mwp))
	rb := openConsole(t, "http://127.0.0.1:"+strconv.Itoa(rwp))

	if got := infoField(t, replica.rc, "replication", "master_link_status"); got != "up" {
		t.Fatalf("INFO master_link_status on the replica = %q, want up", got)
	}
	_, replicaPort := hostPort(replica.rc.Options().Addr)
	_, masterPort := hostPort(master.rc.Options().Addr)
	var page string
	waitFor(t, 10*time.Second, "the master's page to list the replica online", func() bool {
		_, page = mb.get("/server/replication")
		return strings.Contains(page, ":"+replicaPort+"</td>") && strings.Contains(page, "<td>online</td>")
	})
	if !strings.Contains(page, "connected replicas: 1") {
		t.Errorf("master page lacks `connected replicas: 1`:\n%.800s", page)
	}
	waitFor(t, 10*time.Second, "the replica's page to show its link up", func() bool {
		_, page = rb.get("/server/replication")
		return strings.Contains(page, "127.0.0.1:"+masterPort) && strings.Contains(page, `link <span class="mono">up</span>`)
	})
}
