// Tests for the Settings page: the cards built from the config table, the
// controls and read-only rows, changes through the confirm step with the card
// refreshed afterwards, the password form that never shows a password, ACL
// read-only mode and the cluster-only card.

package web

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
)

// settingsPage loads /settings and fails the test unless it answers 200.
func settingsPage(t *testing.T, e *consoleEnv) string {
	t.Helper()
	code, body := e.get("/settings", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /settings: %d %s", code, body)
	}
	return body
}

// settingsConfirmID posts a Settings action and returns its confirm id,
// failing the test when the answer is not a confirm panel.
func settingsConfirmID(t *testing.T, e *consoleEnv, form url.Values) (id, panel string) {
	t.Helper()
	rec := e.post(t, "/settings/action", form)
	panel = rec.Body.String()
	m := confirmIDRe.FindStringSubmatch(panel)
	if rec.Code != http.StatusOK || m == nil {
		t.Fatalf("settings action %v: %d %s", form, rec.Code, panel)
	}
	return m[1], panel
}

// TestSettings_PageRendersGroups checks the nav entry, the cards of the
// standalone server, their index and the controls of each kind.
func TestSettings_PageRendersGroups(t *testing.T) {
	e := newConsoleEnv(t)
	body := settingsPage(t, e)
	wantAll(t, "settings page", body,
		`<a href="/settings" aria-current="page"><b>Settings</b>`,
		`id="settings-memory"`, `id="settings-persistence"`, `id="settings-slowlog"`, `id="settings-clients"`,
		`id="settings-security"`, `id="settings-replication"`, `id="settings-performance"`,
		`href="#settings-memory"`, "Memory and eviction",
		// A select for an enum, with the live value chosen.
		`<select id="set-maxmemory-policy" name="value">`, `<option value="noeviction" selected>`,
		// A toggle for yes/no.
		`id="set-replica-read-only" name="value" value="yes" checked`,
		// A size with units.
		`id="set-repl-backlog-size" name="value" value="1"`, `<option value="mb" selected>MB</option>`, "1mb (1048576 bytes)",
		// A bounded number.
		`id="set-maxmemory-samples" name="value" value="5" min="1" max="64"`,
		// Text, and the help line.
		`id="set-save"`, "Snapshot rules as seconds and changes pairs",
		// Every change goes through the settings action.
		`hx-post="/settings/action"`, `name="card" value="memory"`,
	)
	// The other pages link here too.
	if _, other := e.get("/server/slowlog", nil); !strings.Contains(other, `<a href="/settings"><b>Settings</b>`) {
		t.Error("the main nav lacks Settings")
	}
}

// TestSettings_ImmutableReadOnly checks that a setting fixed at startup and
// one the page keeps read-only show their value and reason without a form,
// and that the action refuses them.
func TestSettings_ImmutableReadOnly(t *testing.T) {
	e := newConsoleEnv(t)
	body := settingsPage(t, e)
	wantAll(t, "settings page", body, `for="set-shards">shards</label>`, "restart needed", whyRestart, `for="set-protected-mode"`, whyHere)
	for _, bad := range []string{`name="name" value="shards"`, `name="name" value="protected-mode"`, `id="set-shards" name="value"`} {
		if strings.Contains(body, bad) {
			t.Errorf("page has %q", bad)
		}
	}
	for _, f := range []url.Values{
		{"kind": {"config-set"}, "card": {"performance"}, "name": {"shards"}, "value": {"8"}},
		{"kind": {"config-set"}, "card": {"security"}, "name": {"protected-mode"}, "value": {"no"}},
		{"kind": {"config-set"}, "card": {"memory"}, "name": {"slowlog-max-len"}, "value": {"9"}}, // not on that card
	} {
		rec := e.post(t, "/settings/action", f)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "can&#39;t be changed on the Settings page") {
			t.Errorf("%v: %d %s", f, rec.Code, rec.Body.String())
		}
	}
}

// TestSettings_MissingParamHidden checks that a setting this build does not
// register has no row, and that a card with none left is dropped.
func TestSettings_MissingParamHidden(t *testing.T) {
	e := newConsoleEnv(t)
	body := settingsPage(t, e)
	for _, g := range settingsGroups {
		for _, sp := range g.settings {
			if strings.HasSuffix(sp.name, "*") || e.c.cfg.Has(sp.name) {
				continue
			}
			if strings.Contains(body, `for="set-`+sp.name+`"`) {
				t.Errorf("page shows unregistered %s", sp.name)
			}
		}
	}
	values := map[string]string{"maxmemory": "0"}
	g := settingsGroupSpec{id: "x", title: "X", settings: []settingSpec{{name: "no-such-setting"}, {name: "maxmemory"}}}
	sg, ok := e.c.settingsGroup(g, values, true)
	if !ok || len(sg.Rows) != 1 || sg.Rows[0].Name != "maxmemory" {
		t.Errorf("group with one missing setting: %v %+v", ok, sg)
	}
	g.settings = []settingSpec{{name: "no-such-setting"}, {name: "no-such-*"}}
	if _, ok := e.c.settingsGroup(g, values, true); ok {
		t.Error("a card with no registered setting is shown")
	}
}

// TestSettings_CompatOnlyHidden checks that settings accepted only for
// redis.conf compatibility have no row, that the page counts them and points
// to the Config tab, and that the action refuses them.
func TestSettings_CompatOnlyHidden(t *testing.T) {
	e := newConsoleEnv(t)
	body := settingsPage(t, e)
	var hidden int
	for _, g := range settingsGroups {
		if g.clusterOnly {
			continue
		}
		for _, sp := range g.settings {
			info, ok := e.c.cfg.Info(sp.name)
			if !ok || !info.Ignored {
				continue
			}
			hidden++
			if strings.Contains(body, `for="set-`+sp.name+`"`) {
				t.Errorf("page shows compatibility-only %s", sp.name)
			}
		}
	}
	if hidden == 0 {
		t.Skip("this build has no compatibility-only setting on the page")
	}
	wantAll(t, "settings page", body, strconv.Itoa(hidden)+" redis.conf-only settings are hidden", `see <a href="/server/config">Server`)
	if strings.Contains(body, "has no effect") {
		t.Error("page still marks settings as having no effect")
	}
}

// TestSettings_SetGoesThroughConfirm checks that Apply only shows the exact
// CONFIG SET, that Confirm runs it, and that the card then comes back with
// the live value and a note.
func TestSettings_SetGoesThroughConfirm(t *testing.T) {
	e := newConsoleEnv(t)
	id, panel := settingsConfirmID(t, e, url.Values{"kind": {"config-set"}, "card": {"memory"}, "name": {"maxmemory"}, "value": {"2"}, "unit": {"gb"}})
	wantAll(t, "panel", panel, "CONFIG SET maxmemory 2gb", "Now: 0", `hx-target="#settings-panel-memory"`)
	if got := configValueOf(t, e, "maxmemory"); got != "0" {
		t.Fatalf("Apply alone changed maxmemory to %q", got)
	}
	rec := e.confirm(t, id)
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Retarget") != "#settings-memory" || rec.Header().Get("HX-Reswap") != "outerHTML" {
		t.Fatalf("confirm: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
	wantAll(t, "refreshed card", rec.Body.String(), `id="settings-memory"`, "maxmemory changed.", "2gb (2147483648 bytes)")
	if got := configValueOf(t, e, "maxmemory"); got != "2147483648" {
		t.Errorf("maxmemory = %q", got)
	}
	// A value typed with its own unit keeps it.
	_, panel = settingsConfirmID(t, e, url.Values{"kind": {"config-set"}, "card": {"memory"}, "name": {"maxmemory"}, "value": {"512mb"}, "unit": {"gb"}})
	wantAll(t, "panel", panel, "CONFIG SET maxmemory 512mb")
	// A toggle that is off posts only its hidden "no"; on, "yes" comes last.
	_, panel = settingsConfirmID(t, e, url.Values{"kind": {"config-set"}, "card": {"replication"}, "name": {"replica-read-only"}, "value": {"no"}})
	wantAll(t, "panel", panel, "CONFIG SET replica-read-only no")
	_, panel = settingsConfirmID(t, e, url.Values{"kind": {"config-set"}, "card": {"persistence"}, "name": {"rdbcompression"}, "value": {"no", "yes"}})
	wantAll(t, "panel", panel, "CONFIG SET rdbcompression yes")
	// A refused value shows the server's error in the card's panel.
	id, _ = settingsConfirmID(t, e, url.Values{"kind": {"config-set"}, "card": {"memory"}, "name": {"maxmemory-samples"}, "value": {"999"}})
	if rec := e.confirm(t, id); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "between 1 and 64") {
		t.Errorf("refused confirm: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.post(t, "/settings/action", url.Values{"kind": {"config-set"}, "card": {"memory"}, "name": {"maxmemory"}, "value": {"1"}, "unit": {"tb"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown unit: %d", rec.Code)
	}
}

// TestSettings_PasswordNeverRendered checks that neither the page, the
// confirm panel nor the refreshed card carry the password, that the two
// fields must match, and that Confirm sets the new one.
func TestSettings_PasswordNeverRendered(t *testing.T) {
	const secret = "n3w-Settings-pw-Zq"
	e := newConsoleEnv(t)
	body := settingsPage(t, e)
	if strings.Contains(body, testPass) {
		t.Fatal("settings page shows the password")
	}
	wantAll(t, "security card", body, `id="set-requirepass" name="value" placeholder="New password" autocomplete="new-password"`, `name="repeat"`, "(set)", "ACL LIST in the console")
	rec := e.post(t, "/settings/action", url.Values{"kind": {"config-set"}, "card": {"security"}, "name": {"requirepass"}, "value": {secret}, "repeat": {"other"}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "don&#39;t match") {
		t.Errorf("mismatch: %d %s", rec.Code, rec.Body.String())
	}
	id, panel := settingsConfirmID(t, e, url.Values{"kind": {"config-set"}, "card": {"security"}, "name": {"requirepass"}, "value": {secret}, "repeat": {secret}})
	if strings.Contains(panel, secret) || strings.Contains(panel, testPass) || !strings.Contains(panel, "CONFIG SET requirepass (hidden)") {
		t.Fatalf("panel: %s", panel)
	}
	rec = e.confirm(t, id)
	if out := rec.Body.String(); strings.Contains(out, secret) || strings.Contains(out, testPass) {
		t.Errorf("confirm answer shows a password: %s", out)
	}
	if got := e.c.cfg.RequirePass(); got != secret {
		t.Errorf("requirepass not applied")
	}
}

// TestSettings_ACLReadOnly checks that a user without CONFIG SET sees the
// values with no forms, and that the server still refuses a forged change.
func TestSettings_ACLReadOnly(t *testing.T) {
	e := newConsoleEnv(t)
	srvDo(t, e.srv, "OK", "ACL", "SETUSER", "viewer", "on", ">viewpw", "~*", "&*", "+@all", "-config|set", "-config|rewrite")
	rec := postLoginAs(t, e.c, "viewer", "viewpw", nil)
	ck := findCookie(rec.Result().Cookies(), sessionCookie)
	if ck == nil {
		t.Fatalf("viewer login: %d", rec.Code)
	}
	v := &consoleEnv{c: e.c, srv: e.srv, ck: ck, s: e.c.sessionByID(ck.Value), lb: e.lb}
	body := settingsPage(t, v)
	wantAll(t, "viewer page", body, "Read-only: your user may not run CONFIG SET.", whyNoPermission, `for="set-maxmemory">maxmemory</label>`)
	for _, bad := range []string{`name="kind" value="config-set"`, `name="kind" value="config-rewrite"`, `name="repeat"`} {
		if strings.Contains(body, bad) {
			t.Errorf("viewer page has %q", bad)
		}
	}
	id, _ := settingsConfirmID(t, v, url.Values{"kind": {"config-set"}, "card": {"memory"}, "name": {"maxmemory"}, "value": {"1"}, "unit": {"mb"}})
	if rec := v.confirm(t, id); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "NOPERM") {
		t.Errorf("forged change: %d %s", rec.Code, rec.Body.String())
	}
	if got := configValueOf(t, e, "maxmemory"); got != "0" {
		t.Errorf("maxmemory = %q", got)
	}
	// The default user still gets the forms.
	if body := settingsPage(t, e); !strings.Contains(body, `name="kind" value="config-set"`) {
		t.Error("default user lacks the forms")
	}
}

// TestSettings_ClusterCardOnlyInClusterMode checks that the Cluster card and
// its action are absent on a standalone server and present in cluster mode.
func TestSettings_ClusterCardOnlyInClusterMode(t *testing.T) {
	e := newConsoleEnv(t)
	body := settingsPage(t, e)
	for _, bad := range []string{`id="settings-cluster"`, `for="set-cluster-node-timeout"`, `href="#settings-cluster"`} {
		if strings.Contains(body, bad) {
			t.Errorf("standalone page has %q", bad)
		}
	}
	rec := e.post(t, "/settings/action", url.Values{"kind": {"config-set"}, "card": {"cluster"}, "name": {"cluster-node-timeout"}, "value": {"5000"}})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("cluster action on a standalone server: %d %s", rec.Code, rec.Body.String())
	}
	// The view in cluster mode has the card, with the bus port fixed at startup.
	var view settingsView
	if err := e.s.withData(func(db *server.Session) error {
		view = e.c.settingsView(db, defaultUser, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, g := range view.Groups {
		if g.ID != "cluster" {
			continue
		}
		found = true
		for _, r := range g.Rows {
			if r.Name == "cluster-port" && (!r.ReadOnly || r.Badge != badgeRestart) {
				t.Errorf("cluster-port row: %+v", r)
			}
			if r.Name == "cluster-node-timeout" && (r.ReadOnly || r.Control != controlNumber) {
				t.Errorf("cluster-node-timeout row: %+v", r)
			}
		}
	}
	if !found {
		t.Error("cluster-mode view lacks the Cluster card")
	}
}

// TestSettings_ClusterModePage checks the Cluster card on a cluster node.
func TestSettings_ClusterModePage(t *testing.T) {
	e, _ := newClusterEnv(t)
	body := settingsPage(t, e)
	wantAll(t, "cluster page", body, `id="settings-cluster"`, `id="set-cluster-node-timeout" name="value" value="1000"`)
}

// TestSettings_SaveToConfigFile checks the Save button with a config file,
// its confirm panel and the file written by Confirm; without a file there is
// no button.
func TestSettings_SaveToConfigFile(t *testing.T) {
	if body := settingsPage(t, newConsoleEnv(t)); strings.Contains(body, `value="config-rewrite"`) {
		t.Error("Save to config file offered without a config file")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "distcache.conf")
	if err := os.WriteFile(path, []byte("maxmemory-samples 5\n"), 0o600); err != nil {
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
	wantAll(t, "page", settingsPage(t, e), `value="config-rewrite"`, path)

	id, _ := settingsConfirmID(t, e, url.Values{"kind": {"config-set"}, "card": {"memory"}, "name": {"maxmemory-samples"}, "value": {"7"}})
	rec := e.confirm(t, id)
	wantAll(t, "refreshed card", rec.Body.String(), "maxmemory-samples changed.", "Save to "+path)
	id, panel := settingsConfirmID(t, e, url.Values{"kind": {"config-rewrite"}})
	wantAll(t, "rewrite panel", panel, "CONFIG REWRITE", `hx-target="#settings-panel-file"`)
	rec = e.confirm(t, id)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Saved the running settings to") {
		t.Fatalf("rewrite confirm: %d %s", rec.Code, rec.Body.String())
	}
	b, err := os.ReadFile(path)
	// CONFIG REWRITE writes every value quoted (maxmemory-samples "7"), as
	// TestServer_ConfigRewriteWrites also allows for.
	if err != nil || !strings.Contains(strings.ReplaceAll(string(b), `"`, ""), "maxmemory-samples 7") {
		t.Errorf("config file: %v %s", err, b)
	}
}

// TestHumanSize checks the split of a byte count into number, unit and text.
func TestHumanSize(t *testing.T) {
	for in, want := range map[string][3]string{
		"0":          {"0", "b", "0"},
		"1048576":    {"1", "mb", "1mb (1048576 bytes)"},
		"2147483648": {"2", "gb", "2gb (2147483648 bytes)"},
		"1536":       {"1536", "b", "1536 bytes"},
		"1000":       {"1000", "b", "1000 bytes"},
		"x":          {"x", "b", "x"},
	} {
		num, unit, shown := humanSize(in)
		if num != want[0] || unit != want[1] || shown != want[2] {
			t.Errorf("humanSize(%q) = %q %q %q, want %v", in, num, unit, shown, want)
		}
	}
}
