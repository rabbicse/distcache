// Tests for the Clients tab: the network client table, the console sessions
// table, CLIENT KILL through the confirm step, and forged query parameters.

package web

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// newClientsEnv builds a console over a listening in-process server, so raw
// network clients can connect to it, and returns it with the server address.
// The console has a password, which raw clients must AUTH with.
func newClientsEnv(t *testing.T) (*consoleEnv, string) {
	t.Helper()
	var cfg *config.Config
	srv, addr := testutil.StartServerOpts(t, testutil.Options{Mutate: func(c *config.Config) {
		cfg = c
		if err := c.Set("requirepass", testPass, true); err != nil {
			t.Fatal(err)
		}
	}})
	log, lb := newBufLogger()
	c, err := New(Options{Server: srv, Config: cfg, Log: log})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ck := loginCookieOK(t, c)
	s := c.sessionByID(ck.Value)
	if s == nil {
		t.Fatal("no session for login cookie")
	}
	return &consoleEnv{c: c, srv: srv, ck: ck, s: s, lb: lb}, addr
}

// dialClient opens an authenticated raw RESP client to addr.
func dialClient(t *testing.T, addr string) *testutil.Client {
	t.Helper()
	cl, err := testutil.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cl.Close() })
	if v, err := cl.Do("AUTH", testPass); err != nil || v.Type == '-' {
		t.Fatalf("AUTH: %v %+v", err, v)
	}
	return cl
}

// clientsFixture connects a named client and a client blocked in BLPOP and
// returns the blocked client's id and the BLPOP result channel.
func clientsFixture(t *testing.T, addr string) (blockedID string, blpop chan error) {
	t.Helper()
	named := dialClient(t, addr)
	if v, err := named.Do("CLIENT", "SETNAME", "app<b>"); err != nil || v.Type == '-' {
		t.Fatalf("SETNAME: %v %+v", err, v)
	}
	blocked := dialClient(t, addr)
	id, err := blocked.Do("CLIENT", "ID")
	if err != nil {
		t.Fatal(err)
	}
	blpop = make(chan error, 1)
	go func() {
		_, err := blocked.Do("BLPOP", "q", "0")
		blpop <- err
	}()
	return strconv.FormatInt(id.Int, 10), blpop
}

// blockedRow is the end of the clients table row of a client blocked in
// BLPOP: its command, then the "b" flag, set once it is really waiting.
const blockedRow = `class="mono">blpop</td><td class="mono">b<`

// waitForBody polls GET path until its body contains want.
func waitForBody(t *testing.T, e *consoleEnv, path, want string) string {
	t.Helper()
	var body string
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		_, body = e.get(path, nil)
		if strings.Contains(body, want) {
			return body
		}
	}
	t.Fatalf("GET %s never contained %q:\n%s", path, want, body)
	return ""
}

// TestServer_ClientsShowsNetworkClients checks both rows, the escaped name,
// the blocked client's command and flag, and the console sessions table.
func TestServer_ClientsShowsNetworkClients(t *testing.T) {
	e, addr := newClientsEnv(t)
	id, _ := clientsFixture(t, addr)
	body := waitForBody(t, e, "/server/clients", blockedRow)
	if !strings.Contains(body, "app&lt;b&gt;") || strings.Contains(body, "app<b>") {
		t.Errorf("name not escaped: %s", body)
	}
	var row string
	for _, r := range strings.Split(body, "</tr>") {
		if strings.Contains(r, "blpop") {
			row = r
		}
	}
	if row == "" || !strings.Contains(row, `class="mono">b<`) || !strings.Contains(row, `name="id" value="`+id+`"`) {
		t.Errorf("blocked row: %q", row)
	}
	if !strings.Contains(body, "Console sessions") || !strings.Contains(body, ">default<") || !strings.Contains(body, "192.0.2.1") {
		t.Errorf("console sessions missing: %s", body)
	}
}

// TestServer_ClientKillFlow saves and confirms a CLIENT KILL of the blocked
// client: the browser is sent back to the page, the client's connection
// closes and the audit line names the kind.
func TestServer_ClientKillFlow(t *testing.T) {
	e, addr := newClientsEnv(t)
	id, blpop := clientsFixture(t, addr)
	waitForBody(t, e, "/server/clients", blockedRow)
	rec := e.post(t, "/server/action", url.Values{"kind": {"client-kill"}, "id": {id}})
	m := confirmIDRe.FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusOK || m == nil {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	rec = e.confirm(t, m[1])
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != "/server/clients" {
		t.Fatalf("confirm: %d %v", rec.Code, rec.Header())
	}
	select {
	case err := <-blpop:
		if err == nil {
			t.Error("BLPOP returned without an error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked client was not disconnected")
	}
	if log := e.lb.String(); !strings.Contains(log, "kind=client-kill") {
		t.Errorf("audit line missing: %s", log)
	}
}

// TestServer_ClientKillGone checks that confirming a kill of a client that
// has since disconnected shows the server's "No such client" text.
func TestServer_ClientKillGone(t *testing.T) {
	e, addr := newClientsEnv(t)
	cl := dialClient(t, addr)
	idv, err := cl.Do("CLIENT", "ID")
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(idv.Int, 10)
	rec := e.post(t, "/server/action", url.Values{"kind": {"client-kill"}, "id": {id}})
	m := confirmIDRe.FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("no confirm id: %s", rec.Body.String())
	}
	_ = cl.Close()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, body := e.get("/server/clients", nil); !strings.Contains(body, `value="`+id+`"`) {
			break
		}
	}
	rec = e.confirm(t, m[1])
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "No such client") {
		t.Errorf("confirm: %d %s", rec.Code, rec.Body.String())
	}
}

// TestServer_ClientsForgedParams checks that a bad sort, a bad dir and a 10 KB
// filter are tolerated and that the filter echoed into the stream URL is cut.
func TestServer_ClientsForgedParams(t *testing.T) {
	e, _ := newClientsEnv(t)
	long := strings.Repeat("a", 10<<10)
	code, body := e.get("/server/clients?sort=../x&dir=sideways&q="+long, nil)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	m := regexp.MustCompile(`sse-connect="([^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no stream URL: %.300s", body)
	}
	u, err := url.Parse(html.UnescapeString(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(u.Query().Get("q")); n == 0 || n > 200 {
		t.Errorf("stream q is %d bytes, want 1..200", n)
	}
}
