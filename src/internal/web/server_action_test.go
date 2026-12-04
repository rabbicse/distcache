// Tests for POST /server/action: the server pages' actions go through the
// edit confirm step.

package web

import (
	"html"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/web/edit"
)

// TestServerAction_SlowlogResetFlow saves and confirms a SLOWLOG RESET.
func TestServerAction_SlowlogResetFlow(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "CONFIG", "SET", "slowlog-log-slower-than", "0")
	dataDo(t, e.s, "SET", "k", "v")
	// Stop logging so the reset's own commands do not refill the log.
	dataDo(t, e.s, "CONFIG", "SET", "slowlog-log-slower-than", "-1")
	if n := dataDo(t, e.s, "SLOWLOG", "LEN"); n.Int == 0 {
		t.Fatal("slow log is empty before the reset")
	}
	rec := e.post(t, "/server/action", url.Values{"kind": {"slowlog-reset"}})
	out := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(out, "SLOWLOG RESET") || !strings.Contains(out, `hx-post="/key/confirm"`) {
		t.Fatalf("panel: %d %s", rec.Code, out)
	}
	if strings.Contains(out, "This will run in db") {
		t.Errorf("panel names a database: %s", out)
	}
	if n := dataDo(t, e.s, "SLOWLOG", "LEN"); n.Int == 0 {
		t.Fatal("Save alone reset the slow log")
	}
	m := confirmIDRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatal("no confirm id")
	}
	rec = e.confirm(t, m[1])
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != "/server/slowlog" {
		t.Fatalf("confirm: %d %v", rec.Code, rec.Header())
	}
	if n := dataDo(t, e.s, "SLOWLOG", "LEN"); n.Int != 0 {
		t.Errorf("SLOWLOG LEN = %d, want 0", n.Int)
	}
	if log := e.lb.String(); !strings.Contains(log, "kind=slowlog-reset") || !strings.Contains(log, "cmds=SLOWLOG") {
		t.Errorf("audit line missing: %s", log)
	}
}

// TestServerAction_ConfigSetShowsCurrent checks the panel's "Now" note and the change.
func TestServerAction_ConfigSetShowsCurrent(t *testing.T) {
	e := newConsoleEnv(t)
	rec := e.post(t, "/server/action", url.Values{"kind": {"config-set"}, "name": {"maxmemory-policy"}, "value": {"allkeys-lru"}})
	out := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(out, "Now: noeviction") || !strings.Contains(out, "CONFIG SET maxmemory-policy allkeys-lru") {
		t.Fatalf("panel: %d %s", rec.Code, out)
	}
	m := confirmIDRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatal("no confirm id")
	}
	rec = e.confirm(t, m[1])
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != "/server/config" {
		t.Fatalf("confirm: %d %v", rec.Code, rec.Header())
	}
	if got := configValueOf(t, e, "maxmemory-policy"); got != "allkeys-lru" {
		t.Errorf("maxmemory-policy = %q", got)
	}
}

// configValueOf reads one setting with CONFIG GET on the data session.
func configValueOf(t *testing.T, e *consoleEnv, name string) string {
	t.Helper()
	v := viewOf(dataDo(t, e.s, "CONFIG", "GET", name))
	if len(v.Items) < 2 {
		t.Fatalf("CONFIG GET %s: %+v", name, v)
	}
	return v.Items[1].Text
}

// TestServerAction_ServerErrorShown checks that a refused CONFIG SET shows
// the server's own error and changes nothing.
func TestServerAction_ServerErrorShown(t *testing.T) {
	e := newConsoleEnv(t)
	before := configValueOf(t, e, "maxmemory")
	rec := e.post(t, "/server/action", url.Values{"kind": {"config-set"}, "name": {"maxmemory"}, "value": {"abc"}})
	m := confirmIDRe.FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("no confirm id: %s", rec.Body.String())
	}
	rec = e.confirm(t, m[1])
	if body := rec.Body.String(); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(body, `class="edit-message"`) || !strings.Contains(body, "ERR") {
		t.Errorf("confirm: %d %s", rec.Code, body)
	}
	if got := configValueOf(t, e, "maxmemory"); got != before {
		t.Errorf("maxmemory = %q, want %q", got, before)
	}
}

// TestServerAction_Notes checks the extra line of client-kill and config-rewrite panels.
func TestServerAction_Notes(t *testing.T) {
	e := newConsoleEnv(t)
	rec := e.post(t, "/server/action", url.Values{"kind": {"client-kill"}, "id": {"5"}})
	if out := html.UnescapeString(rec.Body.String()); rec.Code != http.StatusOK || !strings.Contains(out, "CLIENT KILL ID 5") ||
		!strings.Contains(out, "The client's connection closes. Most client libraries reconnect.") {
		t.Errorf("client-kill panel: %d %s", rec.Code, out)
	}
	rec = e.post(t, "/server/action", url.Values{"kind": {"config-rewrite"}})
	if out := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(out, "CONFIG REWRITE") ||
		!strings.Contains(out, "Writes the running settings into the config file the server was started with.") {
		t.Errorf("config-rewrite panel: %d %s", rec.Code, out)
	}
}

// TestServerAction_CSRFAndBadKind checks the CSRF check and the refusals at Save.
func TestServerAction_CSRFAndBadKind(t *testing.T) {
	e := newConsoleEnv(t)
	rec := e.postAs(t, "/server/action", url.Values{"kind": {"slowlog-reset"}}, e.s, e.ck, false)
	if rec.Code != http.StatusForbidden {
		t.Errorf("no CSRF: %d", rec.Code)
	}
	rec = e.post(t, "/server/action", url.Values{"kind": {"delete"}, "k": {encodeKey("a")}})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("kind=delete: %d", rec.Code)
	}
	rec = e.post(t, "/server/action", url.Values{"kind": {"client-kill"}, "id": {"x"}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "id must be a client id") {
		t.Errorf("bad id: %d %s", rec.Code, rec.Body.String())
	}
}

// TestServerPageFor checks the page each server action returns to.
func TestServerPageFor(t *testing.T) {
	for k, want := range map[edit.Kind]string{
		edit.KindSlowlogReset: "/server/slowlog", edit.KindClientKill: "/server/clients",
		edit.KindConfigSet: "/server/config", edit.KindConfigRewrite: "/server/config",
		edit.KindDelete: "", edit.KindFlushAll: "",
	} {
		if got := serverPageFor(k); got != want {
			t.Errorf("serverPageFor(%s) = %q, want %q", k, got, want)
		}
	}
}

// TestEditJS_SwapsServerPaths checks edit.js treats only /server/action as a
// server edit route, so a failed GET filter never blanks a table.
func TestEditJS_SwapsServerPaths(t *testing.T) {
	js, err := os.ReadFile("static/edit.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), `"/server/action"`) {
		t.Error(`isEditPath does not match "/server/action"`)
	}
	if strings.Contains(string(js), `"/server/"`) {
		t.Error(`isEditPath still matches every "/server/" path`)
	}
}

// TestServerAction_RefusesEmptySecret checks an empty password is refused
// before any pending action exists, and the setting is left alone.
func TestServerAction_RefusesEmptySecret(t *testing.T) {
	e := newConsoleEnv(t)
	for _, name := range []string{"requirepass", "masterauth", "RequirePass"} {
		rec := e.post(t, "/server/action", url.Values{"kind": {"config-set"}, "name": {name}, "value": {""}})
		out := rec.Body.String()
		if rec.Code != http.StatusBadRequest || !strings.Contains(out, "can&#39;t be set to empty") || strings.Contains(out, `hx-post="/key/confirm"`) {
			t.Fatalf("%s: %d %s", name, rec.Code, out)
		}
	}
	e.s.pendingMu.Lock()
	n := len(e.s.pending)
	e.s.pendingMu.Unlock()
	if n != 0 {
		t.Errorf("%d pending actions after refused saves", n)
	}
}

// TestServer_NoMonitorTab checks the Server page does not link to the
// Monitor page, which a later task adds.
func TestServer_NoMonitorTab(t *testing.T) {
	e := newConsoleEnv(t)
	_, body := e.get("/server/slowlog", nil)
	if strings.Contains(body, "/server/monitor") {
		t.Errorf("page links to /server/monitor: %s", body)
	}
}
