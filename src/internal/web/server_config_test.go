// Tests for the Config and Replication tabs: the grouped settings with their
// inline forms, secrets never shown, CONFIG SET and REWRITE through the confirm
// step, and the replication page.

package web

import (
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
)

// TestSecretConfig checks which settings the console treats as secrets.
func TestSecretConfig(t *testing.T) {
	for n, want := range map[string]bool{"requirepass": true, "masterauth": true, "MasterAuth": true,
		"tls-key-file-pass": true, "tls-client-key-file-pass": true, "tls-key-file": false, "maxmemory": false, "dir": false} {
		if got := secretConfig(n); got != want {
			t.Errorf("secretConfig(%q) = %v, want %v", n, got, want)
		}
	}
}

// TestServer_ConfigPage checks the filtered page: editable rows with Save
// forms, a protected row read-only with its reason, and the rewrite button.
func TestServer_ConfigPage(t *testing.T) {
	e := newConsoleEnv(t)
	_, body := e.get("/server/config?q=slowlog", nil)
	for _, w := range []string{"slowlog-log-slower-than", "slowlog-max-len", `value="config-set"`, `value="config-rewrite"`, `hx-post="/server/action"`} {
		if !strings.Contains(body, w) {
			t.Errorf("page lacks %q", w)
		}
	}
	if strings.Count(body, `value="config-set"`) != 2 {
		t.Errorf("want two Save forms: %s", body)
	}
	_, body = e.get("/server/config?q=dir", nil)
	if !strings.Contains(body, "read-only in the console; set it in the config file") {
		t.Errorf("dir lacks its reason: %s", body)
	}
	if strings.Contains(body, `name="name" value="dir"`) {
		t.Errorf("dir has a Save form")
	}
}

// TestServer_ConfigSecretsHidden checks that the page and the confirm panel
// never carry the configured password.
func TestServer_ConfigSecretsHidden(t *testing.T) {
	e := newConsoleEnv(t)
	_, body := e.get("/server/config?q=requirepass", nil)
	if strings.Contains(body, testPass) {
		t.Errorf("config page shows the password")
	}
	if !strings.Contains(body, "(set)") {
		t.Errorf("config page lacks (set): %s", body)
	}
	rec := e.post(t, "/server/action", url.Values{"kind": {"config-set"}, "name": {"requirepass"}, "value": {"other"}})
	if out := rec.Body.String(); strings.Contains(out, testPass) || !strings.Contains(out, "Now: (set)") {
		t.Errorf("panel: %s", out)
	}
}

// TestServer_ConfigEmptyValueNote checks the "Now" note for an empty value.
func TestServer_ConfigEmptyValueNote(t *testing.T) {
	e := newConsoleEnv(t)
	rec := e.post(t, "/server/action", url.Values{"kind": {"config-set"}, "name": {"unixsocket"}, "value": {"x"}})
	if out := rec.Body.String(); !strings.Contains(out, "Now: (empty)") {
		t.Errorf("panel: %s", out)
	}
}

// TestServer_ConfigSetProtectedRefused checks the server's refusal of a
// protected setting.
func TestServer_ConfigSetProtectedRefused(t *testing.T) {
	e := newConsoleEnv(t)
	before := configValueOf(t, e, "dir")
	rec := e.post(t, "/server/action", url.Values{"kind": {"config-set"}, "name": {"dir"}, "value": {"/tmp"}})
	m := confirmIDRe.FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("no confirm id: %s", rec.Body.String())
	}
	rec = e.confirm(t, m[1])
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(html.UnescapeString(rec.Body.String()), "can't set protected config") {
		t.Errorf("confirm: %d %s", rec.Code, rec.Body.String())
	}
	if got := configValueOf(t, e, "dir"); got != before {
		t.Errorf("dir = %q, want %q", got, before)
	}
}

// TestServer_ConfigRewriteNoFile checks CONFIG REWRITE without a config file.
func TestServer_ConfigRewriteNoFile(t *testing.T) {
	e := newConsoleEnv(t)
	rec := e.post(t, "/server/action", url.Values{"kind": {"config-rewrite"}})
	m := confirmIDRe.FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("no confirm id: %s", rec.Body.String())
	}
	rec = e.confirm(t, m[1])
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "without a config file") {
		t.Errorf("confirm: %d %s", rec.Code, rec.Body.String())
	}
}

// TestServer_ConfigRewriteWrites checks CONFIG SET then CONFIG REWRITE against
// a real config file, and that both actions are audited.
func TestServer_ConfigRewriteWrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "distcache.conf")
	if err := os.WriteFile(path, []byte("maxmemory-policy noeviction\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Dir = dir
	if err := cfg.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Set("requirepass", testPass, true); err != nil {
		t.Fatal(err)
	}
	srv := server.New(cfg, nil)
	log, lb := newBufLogger()
	c, err := New(Options{Server: srv, Config: cfg, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ck := loginCookieOK(t, c)
	e := &consoleEnv{c: c, srv: srv, ck: ck, s: c.sessionByID(ck.Value), lb: lb}
	for _, form := range []url.Values{
		{"kind": {"config-set"}, "name": {"maxmemory-policy"}, "value": {"allkeys-lru"}},
		{"kind": {"config-rewrite"}},
	} {
		rec := e.post(t, "/server/action", form)
		m := confirmIDRe.FindStringSubmatch(rec.Body.String())
		if m == nil {
			t.Fatalf("no confirm id: %s", rec.Body.String())
		}
		if rec := e.confirm(t, m[1]); rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != "/server/config" {
			t.Fatalf("confirm: %d %s", rec.Code, rec.Body.String())
		}
	}
	b, err := os.ReadFile(path)
	if err != nil || !strings.Contains(strings.ReplaceAll(string(b), `"`, ""), "maxmemory-policy allkeys-lru") {
		t.Errorf("config file: %v %s", err, b)
	}
	if log := lb.String(); strings.Count(log, "web edit") != 2 || !strings.Contains(log, "cmds=CONFIG") {
		t.Errorf("audit lines: %s", log)
	}
}

// TestServer_ReplicationPage checks a standalone server's replication page.
func TestServer_ReplicationPage(t *testing.T) {
	e := newConsoleEnv(t)
	_, body := e.get("/server/replication", nil)
	if !strings.Contains(body, "master") || !strings.Contains(body, "connected replicas: 0") {
		t.Errorf("page: %s", body)
	}
}

// TestServer_ConfigEmptyEditableInput checks that an editable setting with an
// empty value gets an empty input, not the "(empty)" display text, while the
// row still reads "(empty)".
func TestServer_ConfigEmptyEditableInput(t *testing.T) {
	e := newConsoleEnv(t)
	_, body := e.get("/server/config?q=notify-keyspace-events", nil)
	if !strings.Contains(body, `notify-keyspace-events" value="" spellcheck`) || strings.Contains(body, `value="(empty)"`) {
		t.Errorf("input for an empty setting: %s", body)
	}
}

// TestServer_ConfigSetSecretHidden checks that the confirm panel for a
// password change hides the value and has no console link, and that Confirm
// still applies the real value.
func TestServer_ConfigSetSecretHidden(t *testing.T) {
	const secret = "s3cret-Zq9-distinct"
	e := newConsoleEnv(t)
	rec := e.post(t, "/server/action", url.Values{"kind": {"config-set"}, "name": {"requirepass"}, "value": {secret}})
	out := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Contains(out, secret) || strings.Contains(out, "open-console") || !strings.Contains(out, "CONFIG SET requirepass (hidden)") {
		t.Fatalf("panel: %d %s", rec.Code, out)
	}
	m := confirmIDRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatal("no confirm id")
	}
	if rec := e.confirm(t, m[1]); rec.Code != http.StatusOK {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body.String())
	}
	if got := e.c.cfg.RequirePass(); got != secret {
		t.Errorf("requirepass not applied: %q", got)
	}
}

// TestServer_ConfigSecretState checks that the requirepass row and its input
// placeholder read "(set)" with a password and "(not set)" without one.
func TestServer_ConfigSecretState(t *testing.T) {
	e := newConsoleEnv(t)
	var view configView
	shown := func() configRow {
		err := e.s.withData(func(db *server.Session) error {
			view = e.c.configView("requirepass", db)
			return nil
		})
		if err != nil || len(view.Groups) != 1 {
			t.Fatalf("view: %v %+v", err, view)
		}
		// The filter also matches requirepass-file; pick the password row.
		for _, r := range view.Groups[0].Rows {
			if r.Name == "requirepass" {
				return r
			}
		}
		t.Fatalf("no requirepass row: %+v", view)
		return configRow{}
	}
	if r := shown(); r.Shown != "(set)" || !r.Secret {
		t.Errorf("with a password: %+v", r)
	}
	if err := e.c.cfg.Set("requirepass", "", true); err != nil {
		t.Fatal(err)
	}
	if r := shown(); r.Shown != "(not set)" {
		t.Errorf("without a password: %+v", r)
	}
	// The template prints Shown in the placeholder.
	var buf strings.Builder
	if err := e.c.tmpl.ExecuteTemplate(&buf, "server-config-body", view); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, `placeholder="(not set): type`) {
		t.Errorf("placeholder: %s", out)
	}
}
