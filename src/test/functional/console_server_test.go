// This file holds the functional story of the web console's Server pages: an
// on-call person finds a slow command, a blocked client and the written value
// through the console while an application uses the same server over RESP.

package functional_test

import (
	"bufio"
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// monitorStreamRe finds the stream path in the fragment POST /server/monitor/start returns.
var monitorStreamRe = regexp.MustCompile(`sse-connect="(/events/monitor\?t=[^"]+)"`)

// readSSE opens the event stream at path with this browser's session and calls
// until for every frame (event name and joined data lines). It returns when
// until reports true and fails the test when the stream ends or timeout passes
// first.
func (cc *consoleClient) readSSE(path string, until func(event, data string) bool, timeout time.Duration) {
	cc.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cc.base+path, nil)
	if err != nil {
		cc.t.Fatal(err)
	}
	resp, err := (&http.Client{Jar: cc.hc.Jar}).Do(req)
	if err != nil {
		cc.t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		cc.t.Fatalf("GET %s: %d", path, resp.StatusCode)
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
	cc.t.Fatalf("GET %s: no wanted frame within %v (stream error: %v)", path, timeout, sc.Err())
}

// startMonitor posts Start on the Monitor page and returns the stream path the
// returned fragment connects to.
func (cc *consoleClient) startMonitor(cmd, key string, limit int) string {
	cc.t.Helper()
	code, body := cc.post("/server/monitor/start", url.Values{"cmd": {cmd}, "key": {key}, "limit": {strconv.Itoa(limit)}})
	m := monitorStreamRe.FindStringSubmatch(body)
	if code != http.StatusOK || m == nil {
		cc.t.Fatalf("POST /server/monitor/start: %d, no stream path:\n%.300s", code, body)
	}
	return html.UnescapeString(m[1])
}

// waitPage polls GET path until its body contains want and returns that body.
func (cc *consoleClient) waitPage(path, want string) string {
	cc.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		code, body := cc.get(path)
		if code == http.StatusOK && strings.Contains(body, want) {
			return body
		}
		if time.Now().After(deadline) {
			cc.t.Fatalf("GET %s never contained %q (last status %d):\n%.500s", path, want, code, body)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// action runs a server action through Save and Confirm and returns the
// Confirm's status.
func (cc *consoleClient) action(form url.Values) int {
	cc.t.Helper()
	code, body := cc.post("/server/action", form)
	m := consoleConfirmRe.FindStringSubmatch(body)
	if code != http.StatusOK || m == nil {
		cc.t.Fatalf("POST /server/action %v: %d, no confirm id:\n%.300s", form, code, body)
	}
	code, _ = cc.confirm(html.UnescapeString(m[1]))
	return code
}

// TestConsoleServer_OnCallFindsSlowCommand: the app runs a slow SORT while a
// second app client waits in BLPOP. The on-call person turns the slow log on,
// finds the SORT and the waiting client in the console, kills the waiting
// client, and watches the app's next write in Monitor with its value masked.
func TestConsoleServer_OnCallFindsSlowCommand(t *testing.T) {
	_, addr, web := startConsole(t)

	if code := web.action(url.Values{"kind": {"config-set"}, "name": {"slowlog-log-slower-than"}, "value": {"0"}}); code != http.StatusOK {
		t.Fatalf("confirm config-set: %d", code)
	}

	app := testutil.MustDial(t, addr)
	items := make([]string, 0, 10_002)
	items = append(items, "RPUSH", "biglist")
	for i := 10_000; i > 0; i-- {
		items = append(items, strconv.Itoa(i))
	}
	expect(t, app, ":10000", items...)
	if v, err := app.Do("SORT", "biglist"); err != nil || len(v.Elems) != 10_000 {
		t.Fatalf("SORT: %v, %d elements", err, len(v.Elems))
	}

	blocked := testutil.MustDial(t, addr)
	blockedID := integer(t, blocked, "CLIENT", "ID")
	blpop := make(chan error, 1)
	go func() {
		_, err := blocked.Do("BLPOP", "jobs", "0")
		blpop <- err
	}()

	// The Slow log page shows the SORT with the app's address.
	body := web.waitPage("/server/slowlog", "SORT")
	want := app.Conn.LocalAddr().String()
	found := false
	for _, r := range strings.Split(body, "</tr>") {
		if strings.Contains(r, "SORT") && strings.Contains(r, want) {
			found = true
		}
	}
	if !found {
		t.Errorf("no slow log row has both SORT and the app's address %s:\n%.800s", want, body)
	}

	// The Clients page shows the blocked client running blpop.
	idCell := fmt.Sprintf(`name="id" value="%d"`, blockedID)
	body = web.waitPage("/server/clients", "blpop")
	var row string
	for _, r := range strings.Split(body, "</tr>") {
		if strings.Contains(r, idCell) {
			row = r
		}
	}
	if !strings.Contains(row, "blpop") {
		t.Fatalf("no clients row for id %d with blpop:\n%.800s", blockedID, body)
	}

	// Killing it through Save and Confirm ends the BLPOP with an error.
	if code := web.action(url.Values{"kind": {"client-kill"}, "id": {strconv.FormatInt(blockedID, 10)}}); code != http.StatusOK {
		t.Fatalf("confirm client-kill: %d", code)
	}
	select {
	case err := <-blpop:
		if err == nil {
			t.Fatal("BLPOP returned without an error after CLIENT KILL")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("BLPOP still blocked 5 s after CLIENT KILL")
	}

	// Monitor shows the app's SET with the value masked. The app keeps
	// writing until the line arrives, since MONITOR only sees later commands.
	stream := web.startMonitor("", "", 5)
	writer := testutil.MustDial(t, addr)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
				_, _ = writer.Do("SET", "user:1", "hunter2-secret")
			}
		}
	}()
	defer func() { close(stop); <-done }()
	var seen string
	web.readSSE(stream, func(event, data string) bool {
		if event == "line" && strings.Contains(data, "SET user:1 …") {
			seen = data
			return true
		}
		return false
	}, 10*time.Second)
	if strings.Contains(seen, "hunter2-secret") {
		t.Errorf("Monitor line leaks the value: %s", seen)
	}
}
