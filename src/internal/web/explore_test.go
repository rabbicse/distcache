// Tests for the Explore page: catalogue list and filter, operation panel,
// run rendering with hostile and binary values, refusals, reset and the
// console pre-fill.

package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// exploreOps registers the test catalogue.
func exploreOps(t *testing.T) {
	t.Helper()
	resetOps(t)
	registerOps(
		opEntry{Name: "ZINCRBY", Family: "sortedset", Summary: "Add to a member's score", Syntax: "ZINCRBY key increment member", Kind: kindDemo,
			Examples: []opExample{{
				Title: "Raise a score",
				Setup: []string{"ZADD $scores 1 alice 2 bob 3 carol"},
				Steps: []opStep{{Line: "ZINCRBY $scores 10 alice"}},
				Watch: []string{"$scores"},
			}}},
		opEntry{Name: "INCR", Family: "string", Summary: "Increment a number", Syntax: "INCR key", Kind: kindDemo,
			Examples: []opExample{{
				Setup: []string{"SET $n 5"},
				Steps: []opStep{{Line: "INCR $n"}},
				Watch: []string{"$n"},
			}}},
		opEntry{Name: "SET", Family: "string", Summary: "Store a value", Syntax: "SET key value", Kind: kindDemo,
			Examples: []opExample{{
				Steps: []opStep{{Line: "SET $s hello"}},
				Watch: []string{"$s"},
			}}},
		opEntry{Name: "BLPOP", Family: "list", Summary: "Pop, waiting", Syntax: "BLPOP key timeout", Kind: kindDemo,
			Examples: []opExample{{
				Setup: []string{"RPUSH $l a"},
				Steps: []opStep{{Line: "BLPOP $l 1"}},
				Watch: []string{"$l"},
			}}},
		opEntry{Name: "MONITOR", Family: "server", Summary: "Stream commands", Syntax: "MONITOR", Kind: kindReference},
	)
}

// getRec performs an authenticated GET and returns the recorder.
func (e *consoleEnv) getRec(path string, hdr map[string]string) *httptest.ResponseRecorder {
	return authedGet(e.c, path, e.ck, hdr)
}

func TestExplore_PageListsFamilies(t *testing.T) {
	e := newConsoleEnv(t)
	exploreOps(t)
	rec := e.getRec("/explore", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `<a href="/explore" aria-current="page"><b>Explore</b>`) {
		t.Errorf("nav link not active")
	}
	prev := -1
	for _, title := range []string{"Strings", "Lists", "Sorted sets", "Server"} {
		i := strings.Index(body, "<h2>"+title+"</h2>")
		if i < 0 || i < prev {
			t.Errorf("family %q missing or out of order (at %d, prev %d)", title, i, prev)
		}
		prev = i
	}
	if strings.Contains(body, "<h2>Hashes</h2>") {
		t.Errorf("empty family shown")
	}
	for _, n := range []string{"ZINCRBY", "INCR", "MONITOR"} {
		if !strings.Contains(body, `href="/explore/op?ex=0&amp;name=`+n+`"`) {
			t.Errorf("no link for %s", n)
		}
	}
}

func TestExplore_Filter(t *testing.T) {
	e := newConsoleEnv(t)
	exploreOps(t)
	body := e.getRec("/explore/list?q=incr", nil).Body.String()
	for _, want := range []string{"ZINCRBY", ">INCR<"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "BLPOP") || strings.Contains(body, ">SET<") {
		t.Errorf("unrelated entries listed: %s", body)
	}
	body = e.getRec("/explore/list?q=STORE+A", nil).Body.String()
	if !strings.Contains(body, ">SET<") || strings.Contains(body, "INCR") {
		t.Errorf("summary match failed: %s", body)
	}
	if body := e.getRec("/explore/list?q=zzzz", nil).Body.String(); !strings.Contains(body, "No operations match") {
		t.Errorf("empty message missing: %s", body)
	}
}

func TestExplore_OpPanel(t *testing.T) {
	e := newConsoleEnv(t)
	exploreOps(t)
	tag := e.s.exTag
	frag := e.getRec("/explore/op?name=zincrby", map[string]string{"HX-Request": "true"})
	if frag.Code != 200 || strings.Contains(frag.Body.String(), "<html") {
		t.Fatalf("fragment: status %d body %q", frag.Code, frag.Body.String())
	}
	for _, want := range []string{"ZADD ex:" + tag + ":scores 1 alice", "ZINCRBY ex:" + tag + ":scores 10 alice", "Add to a member", "ZINCRBY key increment member", `hx-post="/explore/run"`, "Setup"} {
		if !strings.Contains(frag.Body.String(), want) {
			t.Errorf("fragment missing %q", want)
		}
	}
	full := e.getRec("/explore/op?name=ZINCRBY&ex=9", nil)
	if full.Code != 200 || !strings.Contains(full.Body.String(), "<html") || !strings.Contains(full.Body.String(), "ex:"+tag+":scores") {
		t.Errorf("full page wrong: %d", full.Code)
	}
	miss := e.getRec("/explore/op?name=NOPE", nil)
	if miss.Code != http.StatusNotFound || !strings.Contains(miss.Body.String(), `value="NOPE"`) {
		t.Errorf("unknown: status %d", miss.Code)
	}
	ref := e.getRec("/explore/op?name=MONITOR", map[string]string{"HX-Request": "true"}).Body.String()
	if !strings.Contains(ref, "Stream commands") || strings.Contains(ref, "/explore/run") {
		t.Errorf("reference panel should have no Run: %s", ref)
	}
}

func TestExplore_RunRendersBeforeAfter(t *testing.T) {
	e := newConsoleEnv(t)
	exploreOps(t)
	form := url.Values{"name": {"ZINCRBY"}, "ex": {"0"}}
	r := httptest.NewRequest(http.MethodPost, "/explore/run", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(e.ck)
	rec := httptest.NewRecorder()
	e.c.Handler().ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("no CSRF: status %d", rec.Code)
	}
	rec = e.post(t, "/explore/run", form)
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	key := "ex:" + e.s.exTag + ":scores"
	for _, want := range []string{`data-side="before"`, `data-side="after"`, "Before: <span class=\"mono\">" + key, "After: ", "diff-changed", "alice", ">11<", "alice: 1"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
	before := body[strings.Index(body, `data-side="before"`):strings.Index(body, `data-side="after"`)]
	if !strings.Contains(before, "alice") || strings.Contains(before, "diff-changed") {
		t.Errorf("before view wrong: %s", before)
	}
}

func TestExplore_RunKinds(t *testing.T) {
	e := newConsoleEnv(t)
	resetOps(t)
	registerOps(
		opEntry{Name: "SETBIT", Family: "bitmap", Kind: kindDemo, Examples: []opExample{{Setup: []string{"SETBIT $b 1 1"}, Steps: []opStep{{Line: "SETBIT $b 9 1"}}, Watch: []string{"$b"}, View: "bits"}}},
		opEntry{Name: "HSET", Family: "hash", Kind: kindDemo, Examples: []opExample{{Setup: []string{"HSET $h a 1"}, Steps: []opStep{{Line: "HSET $h b 2"}}, Watch: []string{"$h"}}}},
		opEntry{Name: "RPUSH", Family: "list", Kind: kindDemo, Examples: []opExample{{Setup: []string{"RPUSH $l a"}, Steps: []opStep{{Line: "LPOP $l"}}, Watch: []string{"$l"}}}},
		opEntry{Name: "SADD", Family: "set", Kind: kindDemo, Examples: []opExample{{Steps: []opStep{{Line: "SADD $s x y"}}, Watch: []string{"$s"}}}},
		opEntry{Name: "XADD", Family: "stream", Kind: kindDemo, Examples: []opExample{{Setup: []string{"XADD $x 1-1 f v", "XGROUP CREATE $x g 0"}, Steps: []opStep{{Line: "XADD $x 2-1 f w"}}, Watch: []string{"$x"}}}},
		opEntry{Name: "GEOADD", Family: "geo", Kind: kindDemo, Examples: []opExample{{Steps: []opStep{{Line: "GEOADD $g 13.4 52.5 berlin"}}, Watch: []string{"$g"}, View: "geo"}}},
		opEntry{Name: "PFADD", Family: "hyperloglog", Kind: kindDemo, Examples: []opExample{{Steps: []opStep{{Line: "PFADD $p a b c"}}, Watch: []string{"$p"}}}},
		opEntry{Name: "JSONSET", Family: "string", Kind: kindDemo, Examples: []opExample{{Steps: []opStep{{Line: `SET $j "{\"a\":[1,2]}"`}}, Watch: []string{"$j"}}}},
	)
	cases := map[string][]string{
		"SETBIT": {"bit-grid", "bit-changed"}, "HSET": {"<th scope=\"col\">Field", "diff-added"},
		"RPUSH": {"diff-removed", "(no key)"}, "SADD": {"diff-added", "(no key)"},
		"XADD": {"Consumer groups", "chart-timeline", "diff-added"}, "GEOADD": {"chart-scatter", "berlin"},
		"PFADD": {"PFCOUNT", "(no key)"}, "JSONSET": {"json-tree"},
	}
	for name, wants := range cases {
		rec := e.post(t, "/explore/run", url.Values{"name": {name}, "ex": {"0"}})
		if rec.Code != 200 {
			t.Errorf("%s: status %d", name, rec.Code)
		}
		for _, w := range wants {
			if !strings.Contains(rec.Body.String(), w) {
				t.Errorf("%s: missing %q in %s", name, w, rec.Body.String())
			}
		}
	}
}

func TestExplore_TruncatedNote(t *testing.T) {
	res := runResult{
		Before: []keySnap{{Key: "ex:a:k", Exists: true, Type: "list", TTL: -1, Truncated: true}},
		After:  []keySnap{{Key: "ex:a:k", Exists: true, Type: "list", TTL: -1, Elems: []string{"x"}, Truncated: true}},
	}
	res.Diffs = []keyDiff{diffSnap(res.Before[0], res.After[0])}
	e := newConsoleEnv(t)
	var sb strings.Builder
	if err := e.c.tmpl.ExecuteTemplate(&sb, "explore-result", buildResultView(res, "")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sb.String(), "compares only the first 200 elements") {
		t.Errorf("note missing: %s", sb.String())
	}
	res.Diffs[0].Truncated = false
	sb.Reset()
	_ = e.c.tmpl.ExecuteTemplate(&sb, "explore-result", buildResultView(res, ""))
	if strings.Contains(sb.String(), "compares only") {
		t.Errorf("note shown without truncation")
	}
}

func TestExplore_HostileValues(t *testing.T) {
	e := newConsoleEnv(t)
	exploreOps(t)
	rec := e.post(t, "/explore/run", url.Values{"name": {"SET"}, "ex": {"0"}, "line": {`SET $s "<script>x</script>"`}})
	body := rec.Body.String()
	if rec.Code != 200 || strings.Contains(body, "<script>") || !strings.Contains(body, "&lt;script&gt;x&lt;/script&gt;") {
		t.Errorf("script not escaped: %d %s", rec.Code, body)
	}
	rec = e.post(t, "/explore/run", url.Values{"name": {"SET"}, "ex": {"0"}, "line": {`SET $s "\xff\x00"`}})
	body = rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "ff 00") || !strings.Contains(body, "ff00") || strings.IndexByte(body, 0xff) >= 0 || strings.IndexByte(body, 0) >= 0 {
		t.Errorf("binary not hex: %q", body)
	}
}

func TestExplore_Refusals(t *testing.T) {
	e := newConsoleEnv(t)
	exploreOps(t)
	cases := []struct {
		name string
		form url.Values
		want string
	}{
		{"outside", url.Values{"name": {"INCR"}, "line": {"INCR user:1"}}, "only changes its own keys"},
		{"blocking", url.Values{"name": {"BLPOP"}, "line": {"BLPOP $l 0"}}, "timeout above 0"},
		{"command changed", url.Values{"name": {"INCR"}, "line": {"DECR $n"}}, "use the Console for others"},
		{"not demo", url.Values{"name": {"MONITOR"}}, "not run in the explorer"},
		{"unknown op", url.Values{"name": {"NOPE"}}, "Unknown operation"},
		{"bad line", url.Values{"name": {"INCR"}, "line": {`INCR "a`}}, "could not run"},
	}
	for _, c := range cases {
		c.form.Set("ex", "0")
		rec := e.post(t, "/explore/run", c.form)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), c.want) || !strings.Contains(rec.Body.String(), "msg-error") {
			t.Errorf("%s: status %d body %s", c.name, rec.Code, rec.Body.String())
		}
	}
}

func TestExplore_ErrorReplyKeepsRendering(t *testing.T) {
	e := newConsoleEnv(t)
	exploreOps(t)
	rec := e.post(t, "/explore/run", url.Values{"name": {"ZINCRBY"}, "ex": {"0"}, "line": {"ZINCRBY $scores abc alice"}})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "reply-error") {
		t.Errorf("error reply not shown: %s", rec.Body.String())
	}
}

func TestExplore_Reset(t *testing.T) {
	e := newConsoleEnv(t)
	exploreOps(t)
	e.post(t, "/explore/run", url.Values{"name": {"INCR"}, "ex": {"0"}})
	key := "ex:" + e.s.exTag + ":n"
	if v := dataDo(t, e.s, "EXISTS", key); v.Int != 1 {
		t.Fatal("key not created")
	}
	rec := e.post(t, "/explore/reset", url.Values{})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Removed 1 explorer keys") {
		t.Errorf("reset: %d %s", rec.Code, rec.Body.String())
	}
	if v := dataDo(t, e.s, "EXISTS", key); v.Int != 0 {
		t.Error("key still exists")
	}
}

func TestConsole_PrefillLine(t *testing.T) {
	e := newConsoleEnv(t)
	e.exec(t, "SET keep 1")
	rec := e.getRec("/console?line=FLUSHDB", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `value="FLUSHDB"`) {
		t.Errorf("no prefill: %d", rec.Code)
	}
	if got := e.exec(t, "DBSIZE"); !strings.Contains(got, ">1<") {
		t.Errorf("DBSIZE changed: %s", got)
	}
	if rec := e.getRec("/console?line=%22%3E%3Cscript%3E", nil); strings.Contains(rec.Body.String(), "<script>") {
		t.Error("prefill not escaped")
	}
}

// TestExplore_AuditLogsRuns checks explorer runs leave a "web explore" audit
// line with user, ip, operation, example and whether the line was edited, and
// never the arguments.
func TestExplore_AuditLogsRuns(t *testing.T) {
	e := newConsoleEnv(t)
	op, ok := lookupOp("SET")
	if !ok {
		t.Fatal("SET missing from the catalogue")
	}
	panel := buildPanel(op, 0, e.s)
	e.post(t, "/explore/run", url.Values{"name": {"SET"}, "ex": {"0"}, "line": {panel.Last}})
	out := e.lb.String()
	for _, want := range []string{"web explore", "op=SET", "ex=0", "edited=false", "user=", "ip="} {
		if !strings.Contains(out, want) {
			t.Fatalf("audit line lacks %q: %q", want, out)
		}
	}
	e.post(t, "/explore/run", url.Values{"name": {"SET"}, "ex": {"0"}, "line": {"SET " + exploreKey(e.s.exTag, "mykey") + " hunter2"}})
	out = e.lb.String()
	if !strings.Contains(out, "edited=true") {
		t.Fatalf("edited run not logged as edited: %q", out)
	}
	if strings.Contains(out, "hunter2") || strings.Contains(out, "mykey") {
		t.Fatalf("arguments leaked into log: %q", out)
	}
	e.post(t, "/explore/ref", url.Values{"name": {"INFO"}, "ex": {"0"}})
	if out := e.lb.String(); !strings.Contains(out, "op=INFO") {
		t.Fatalf("reference run not logged: %q", out)
	}
}
