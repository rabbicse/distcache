// Tests for the Playground page: every tutorial runs end to end against a
// live data session without error replies, the guard keeps every line
// inside the tutorial's prefix, Reset removes only that tutorial's keys, and
// authentication, CSRF, ACL permissions and the replica case are refused.

package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// pgPost posts form to path as the session behind ck, with its CSRF token.
func pgPost(c *Console, s *session, ck *http.Cookie, path string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("HX-Request", "true")
	if s != nil {
		r.Header.Set("X-CSRF-Token", s.csrf)
	}
	if ck != nil {
		r.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	c.Handler().ServeHTTP(rec, r)
	return rec
}

// pgKeyCount counts the keys under prefix in the data session's database.
func pgKeyCount(t *testing.T, s *session, prefix string) int {
	t.Helper()
	v := dataDo(t, s, "KEYS", prefix+"*")
	return len(v.Elems)
}

func TestPlayground_PageListsTutorials(t *testing.T) {
	e := newConsoleEnv(t)
	rec := e.getRec("/playground", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	for _, tu := range tutorials {
		if !strings.Contains(body, tu.Title) || !strings.Contains(body, "/playground?t="+tu.ID) {
			t.Errorf("tutorial %s missing from the list", tu.ID)
		}
	}
	if !strings.Contains(body, `href="/playground" aria-current="page"`) {
		t.Error("Playground nav entry not current")
	}
	rec = e.getRec("/playground?t=first-steps", nil)
	body = rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, pgPrefix(e.s.exTag, "first-steps")) || !strings.Contains(body, "Run all steps") ||
		!strings.Contains(body, "Open in Console") || !strings.Contains(body, `name="step" value="4"`) {
		t.Errorf("tutorial page: %d", rec.Code)
	}
	if rec := e.getRec("/playground?t=nope", nil); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "no tutorial named") {
		t.Errorf("unknown tutorial: %d", rec.Code)
	}
}

// TestPlayground_TutorialsAreWellFormed checks the table: unique ids, at
// least three steps each, text on every step, and every line inside the
// tutorial's prefix according to the guard.
func TestPlayground_TutorialsAreWellFormed(t *testing.T) {
	e := newConsoleEnv(t)
	if len(tutorials) < 14 {
		t.Errorf("%d tutorials, want at least 14", len(tutorials))
	}
	seen := map[string]bool{}
	for _, tu := range tutorials {
		if seen[tu.ID] {
			t.Errorf("duplicate id %s", tu.ID)
		}
		seen[tu.ID] = true
		if len(tu.Steps) < 3 || tu.Title == "" || tu.Summary == "" {
			t.Errorf("%s: %d steps, title %q", tu.ID, len(tu.Steps), tu.Title)
		}
		prefix := pgPrefix(e.s.exTag, tu.ID)
		for i, st := range tu.Steps {
			if st.Say == "" || st.Then == "" || len(st.Lines) == 0 {
				t.Errorf("%s step %d incomplete", tu.ID, i+1)
			}
			for _, l := range st.Lines {
				args, err := pgArgs(l.Line, prefix)
				if err != nil {
					t.Errorf("%s step %d: %q: %v", tu.ID, i+1, l.Line, err)
					continue
				}
				if _, err := e.c.vetPlayground(args, prefix, l.Sub); err != nil {
					t.Errorf("%s step %d: %q refused: %v", tu.ID, i+1, l.Line, err)
				}
			}
		}
	}
}

// TestPlayground_EveryTutorialRuns runs each tutorial step by step, as a
// beginner clicking Run on each step would, and checks that no reply is an
// error and nothing is refused; then runs it again with Run all over HTTP.
func TestPlayground_EveryTutorialRuns(t *testing.T) {
	for _, tu := range tutorials {
		tu := tu
		t.Run(tu.ID, func(t *testing.T) {
			e := newConsoleEnv(t)
			for i := range tu.Steps {
				res, err := e.c.runPlayground(e.s, &tu, []int{i}, false)
				if err != nil {
					t.Fatalf("step %d refused: %v", i+1, err)
				}
				if len(res) != 1 || res[0].Refusal != "" {
					t.Fatalf("step %d: %+v", i+1, res)
				}
				if got, want := len(res[0].Lines), len(tu.Steps[i].Lines); got < want {
					t.Fatalf("step %d: %d replies for %d lines", i+1, got, want)
				}
				for _, l := range res[0].Lines {
					if l.Reply.Kind == "error" {
						t.Errorf("step %d: %s replied error %s", i+1, l.Line, l.Reply.Text)
					}
				}
			}
			// Keys a tutorial touched may be gone by the end (the queue
			// tutorial empties its lists), so check what the session tracked.
			prefix, touched := pgPrefix(e.s.exTag, tu.ID), 0
			for r := range e.s.pgKeys {
				if !strings.HasPrefix(r.Key, prefix) {
					t.Errorf("tracked key %s is outside %s", r.Key, prefix)
				}
				touched++
			}
			if touched == 0 {
				t.Error("the tutorial touched no keys")
			}
			rec := e.post(t, "/playground/run-all", url.Values{"t": {tu.ID}})
			body := rec.Body.String()
			if rec.Code != http.StatusOK || !strings.Contains(body, "msg-ok") || strings.Contains(body, "reply-error") {
				t.Errorf("run all: %d %s", rec.Code, body)
			}
			if n := strings.Count(body, `hx-swap-oob="true"`); n != len(tu.Steps) {
				t.Errorf("run all: %d step results, want %d", n, len(tu.Steps))
			}
		})
	}
}

func TestPlayground_PubSubShowsTheMessage(t *testing.T) {
	e := newConsoleEnv(t)
	tu, _, _ := lookupTutorial("pubsub")
	res, err := e.c.runPlayground(e.s, tu, []int{1}, false)
	if err != nil || len(res) != 1 {
		t.Fatalf("err=%v res=%+v", err, res)
	}
	last := res[0].Lines[len(res[0].Lines)-1]
	if last.Note != "The second client received:" || !strings.Contains(last.Reply.Items[2].Text, "Hello, subscriber") {
		t.Errorf("no received message: %+v", last)
	}
}

func TestPlayground_StepRendersReplyAndExplanation(t *testing.T) {
	e := newConsoleEnv(t)
	rec := e.post(t, "/playground/run", url.Values{"t": {"first-steps"}, "step": {"0"}})
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "reply-status") || !strings.Contains(body, "What happened:") {
		t.Errorf("run: %d %s", rec.Code, body)
	}
	for _, f := range []url.Values{{"t": {"nope"}, "step": {"0"}}, {"t": {"first-steps"}, "step": {"99"}}, {"t": {"first-steps"}, "step": {"x"}}} {
		rec := e.post(t, "/playground/run", f)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "msg-error") {
			t.Errorf("%v: %d %s", f, rec.Code, rec.Body.String())
		}
	}
}

// TestPlayground_GuardRefusesOutside checks the guard on lines no tutorial
// has: keys, channels and patterns outside the prefix, keyless commands that
// reach the whole keyspace, and blocking waits.
func TestPlayground_GuardRefusesOutside(t *testing.T) {
	e := newConsoleEnv(t)
	prefix := pgPrefix(e.s.exTag, "first-steps")
	cases := []struct {
		line string
		sub  bool
	}{
		{"SET user:1 x", false},
		{"RENAME $a user:1", false},
		{"COPY $a other", false},
		{"SORT $a BY user:*", false},
		{"PUBLISH news hi", false},
		{"SUBSCRIBE news", true},
		{"SUBSCRIBE $news other", true},
		{"PSUBSCRIBE $news", true},
		{"KEYS *", false},
		{"FLUSHALL", false},
		{"FLUSHDB", false},
		{"SELECT 1", false},
		{"BLPOP $a 0", false},
		{"BLPOP $a 5", false},
		{"MONITOR", false},
		{"NOSUCHCOMMAND $a", false},
		{"pg:" + e.s.exTag + ":other:x", false},
		{"GET pg:" + e.s.exTag + ":hashes:user:1", false},
	}
	for _, c := range cases {
		args, err := pgArgs(c.line, prefix)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.c.vetPlayground(args, prefix, c.sub); err == nil {
			t.Errorf("%q was not refused", c.line)
		}
	}
	args, _ := pgArgs("SET $a 1", prefix)
	if keys, err := e.c.vetPlayground(args, prefix, false); err != nil || len(keys) != 1 || keys[0] != prefix+"a" {
		t.Errorf("SET $a: keys=%v err=%v", keys, err)
	}
}

// TestPlayground_ResetRemovesOnlyTutorialKeys checks Reset deletes the keys
// of one tutorial and leaves other tutorials', the explorer's and the user's
// own keys alone; Run all starts from a clean slate the same way.
func TestPlayground_ResetRemovesOnlyTutorialKeys(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SET", "keep", "1")
	dataDo(t, e.s, "SET", "pg:zzzz:first-steps:greeting", "other session")
	for _, id := range []string{"first-steps", "hashes"} {
		if rec := e.post(t, "/playground/run-all", url.Values{"t": {id}}); !strings.Contains(rec.Body.String(), "msg-ok") {
			t.Fatalf("run all %s: %s", id, rec.Body.String())
		}
	}
	first, hashes := pgPrefix(e.s.exTag, "first-steps"), pgPrefix(e.s.exTag, "hashes")
	n := pgKeyCount(t, e.s, first)
	if n != 2 || pgKeyCount(t, e.s, hashes) != 1 {
		t.Fatalf("keys before reset: first=%d hashes=%d", n, pgKeyCount(t, e.s, hashes))
	}
	rec := e.post(t, "/playground/reset", url.Values{"t": {"first-steps"}})
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "Removed 2 tutorial keys") || strings.Count(body, `hx-swap-oob="true"`) != 5 {
		t.Errorf("reset: %d %s", rec.Code, body)
	}
	if pgKeyCount(t, e.s, first) != 0 {
		t.Error("tutorial keys survived reset")
	}
	if pgKeyCount(t, e.s, hashes) != 1 {
		t.Error("reset removed another tutorial's keys")
	}
	for _, k := range []string{"keep", "pg:zzzz:first-steps:greeting"} {
		if v := dataDo(t, e.s, "EXISTS", k); v.Int != 1 {
			t.Errorf("reset removed %s", k)
		}
	}
	if rec := e.post(t, "/explore/reset", url.Values{}); !strings.Contains(rec.Body.String(), "Removed 0 explorer keys") {
		t.Errorf("explorer reset touched playground keys: %s", rec.Body.String())
	}
	if pgKeyCount(t, e.s, hashes) != 1 {
		t.Error("explorer reset removed playground keys")
	}
}

// TestPlayground_KeysExpire checks every playground key gets at most the
// hour-long lifetime, and that an expiry a step set is kept.
func TestPlayground_KeysExpire(t *testing.T) {
	e := newConsoleEnv(t)
	e.post(t, "/playground/run-all", url.Values{"t": {"first-steps"}})
	prefix := pgPrefix(e.s.exTag, "first-steps")
	if v := dataDo(t, e.s, "PTTL", prefix+"greeting"); v.Int <= 0 || v.Int > 120000 {
		t.Errorf("greeting PTTL = %d, want the step's 120 s", v.Int)
	}
	if v := dataDo(t, e.s, "PTTL", prefix+"visits"); v.Int <= 120000 || v.Int > pgKeyTTLms {
		t.Errorf("visits PTTL = %d, want the playground lifetime", v.Int)
	}
}

// TestPlayground_SessionCloseRemovesKeys checks logout deletes the
// session's playground keys.
func TestPlayground_SessionCloseRemovesKeys(t *testing.T) {
	e := newConsoleEnv(t)
	e.post(t, "/playground/run-all", url.Values{"t": {"sets"}})
	prefix := pgPrefix(e.s.exTag, "sets")
	if pgKeyCount(t, e.s, prefix) == 0 {
		t.Fatal("no keys")
	}
	e.c.deleteSession(e.s.id)
	v, err := e.srv.Exec("KEYS", prefix+"*")
	if err != nil || len(v.Elems) != 0 {
		t.Errorf("keys after logout: %v %v", v.Elems, err)
	}
}

func TestPlayground_CSRFAndAuthRefused(t *testing.T) {
	e := newConsoleEnv(t)
	prefix := pgPrefix(e.s.exTag, "first-steps")
	for _, path := range []string{"/playground/run", "/playground/run-all", "/playground/reset"} {
		form := url.Values{"t": {"first-steps"}, "step": {"0"}}
		if rec := pgPost(e.c, nil, e.ck, path, form); rec.Code != http.StatusForbidden {
			t.Errorf("%s without CSRF: %d", path, rec.Code)
		}
		bad := &session{csrf: "wrong"}
		if rec := pgPost(e.c, bad, e.ck, path, form); rec.Code != http.StatusForbidden {
			t.Errorf("%s with a wrong CSRF token: %d", path, rec.Code)
		}
		if rec := pgPost(e.c, e.s, nil, path, form); rec.Code == http.StatusOK {
			t.Errorf("%s without a session: %d", path, rec.Code)
		}
	}
	if rec := authedGet(e.c, "/playground", nil, nil); rec.Code != http.StatusSeeOther {
		t.Errorf("page without a session: %d", rec.Code)
	}
	if n := pgKeyCount(t, e.s, prefix); n != 0 {
		t.Errorf("a refused request created %d keys", n)
	}
}

// TestPlayground_ACLRefusal checks a user without the permission a step
// needs gets a clear refusal, and nothing outside its rights is written.
func TestPlayground_ACLRefusal(t *testing.T) {
	e := newConsoleEnv(t)
	srvDo(t, e.srv, "OK", "ACL", "SETUSER", "app", "on", ">apppw", "~app:*", "+@all")
	srvDo(t, e.srv, "OK", "ACL", "SETUSER", "reader", "on", ">readpw", "~*", "&*", "+@read", "+role")
	for _, u := range []struct{ user, pass string }{{"app", "apppw"}, {"reader", "readpw"}} {
		rec := postLoginAs(t, e.c, u.user, u.pass, nil)
		ck := findCookie(rec.Result().Cookies(), sessionCookie)
		if ck == nil {
			t.Fatalf("%s login: %d", u.user, rec.Code)
		}
		s := e.c.sessionByID(ck.Value)
		rec = pgPost(e.c, s, ck, "/playground/run", url.Values{"t": {"first-steps"}, "step": {"0"}})
		if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "Your user "+u.user+" is not allowed") {
			t.Errorf("%s: %d %s", u.user, rec.Code, body)
		}
		rec = pgPost(e.c, s, ck, "/playground/run-all", url.Values{"t": {"first-steps"}})
		if body := rec.Body.String(); !strings.Contains(body, "Stopped at step 1") {
			t.Errorf("%s run all: %s", u.user, body)
		}
		v, _ := e.srv.Exec("KEYS", pgPrefix(s.exTag, "first-steps")+"*")
		if len(v.Elems) != 0 {
			t.Errorf("%s wrote %d keys", u.user, len(v.Elems))
		}
	}
}

func TestPlayground_ReplicaRefused(t *testing.T) {
	e := newConsoleEnv(t)
	if v, err := e.srv.NewSession().Exec("REPLICAOF", "127.0.0.1", "1"); err != nil || v.Type == '-' {
		t.Fatalf("REPLICAOF: %v %q", err, v.Str)
	}
	t.Cleanup(func() { _, _ = e.srv.NewSession().Exec("REPLICAOF", "NO", "ONE") })
	tu, _, _ := lookupTutorial("first-steps")
	if _, err := e.c.runPlayground(e.s, tu, []int{0}, false); !errors.Is(err, errPlaygroundReplica) {
		t.Errorf("err = %v", err)
	}
	rec := e.post(t, "/playground/run", url.Values{"t": {"first-steps"}, "step": {"0"}})
	if !strings.Contains(rec.Body.String(), "read-only replica") {
		t.Errorf("run: %s", rec.Body.String())
	}
}

func TestPlayground_AuditLogsRuns(t *testing.T) {
	e := newConsoleEnv(t)
	e.post(t, "/playground/run", url.Values{"t": {"hashes"}, "step": {"1"}})
	log := e.lb.String()
	if !strings.Contains(log, "web playground") || !strings.Contains(log, "tutorial=hashes") || !strings.Contains(log, "step=2") {
		t.Errorf("audit line missing: %s", log)
	}
	if strings.Contains(log, "HGET") {
		t.Error("audit line logs the command")
	}
}

func TestDashboard_WelcomePanel(t *testing.T) {
	e := newConsoleEnv(t)
	body := e.getRec("/", nil).Body.String()
	for _, want := range []string{`id="welcome"`, `href="/playground"`, `href="/console"`, `href="/keys"`, "/static/welcome.js", "docs/getting-started/README.md"} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard lacks %s", want)
		}
	}
}
