// Tests for the key page edit routes: Save shows the plan, Confirm runs it.

package web

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/web/edit"
)

// postAs posts form to path with the given cookie and session CSRF token.
func (e *consoleEnv) postAs(t *testing.T, path string, form url.Values, s *session, ckOK *http.Cookie, withToken bool) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if withToken {
		r.Header.Set("X-CSRF-Token", s.csrf)
	}
	r.Header.Set("HX-Request", "true")
	r.AddCookie(ckOK)
	rec := httptest.NewRecorder()
	e.c.Handler().ServeHTTP(rec, r)
	return rec
}

var confirmIDRe = regexp.MustCompile(`name="id" value="([^"]+)"`)

// saveEdit posts /key/edit and returns the response and the confirm id ("" if none).
func (e *consoleEnv) saveEdit(t *testing.T, key string, form url.Values) (*httptest.ResponseRecorder, string) {
	t.Helper()
	form.Set("k", encodeKey(key))
	rec := e.post(t, "/key/edit", form)
	id := ""
	if m := confirmIDRe.FindStringSubmatch(rec.Body.String()); m != nil {
		id = m[1]
	}
	return rec, id
}

// confirm posts /key/confirm for id.
func (e *consoleEnv) confirm(t *testing.T, id string) *httptest.ResponseRecorder {
	t.Helper()
	return e.post(t, "/key/confirm", url.Values{"id": {id}})
}

func sumOf(s string) string { return edit.Sum([]byte(s)) }

func TestEdit_HashFieldFlow(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "old")
	page := getBody(e, "/key?k="+encodeKey("h"))
	if want := `name="oldsum" value="` + sumOf("old") + `"`; !strings.Contains(page, want) {
		t.Fatalf("key page lacks %s", want)
	}
	rec, id := e.saveEdit(t, "h", url.Values{"kind": {"hash-set"}, "field": {"f"}, "value": {"new"}, "oldsum": {sumOf("old")}})
	if rec.Code != 200 || id == "" || !strings.Contains(rec.Body.String(), "HSET h f new") {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	if got := hget(t, e.s, "h", "f"); got != "old" {
		t.Fatalf("Save alone changed the value to %q", got)
	}
	rec = e.confirm(t, id)
	if rec.Code != 200 || rec.Header().Get("HX-Retarget") != ".key-page" {
		t.Fatalf("confirm: %d %v", rec.Code, rec.Header())
	}
	if got := hget(t, e.s, "h", "f"); got != "new" {
		t.Fatalf("HGET = %q", got)
	}
	log := e.lb.String()
	if !strings.Contains(log, "web edit") || !strings.Contains(log, "kind=hash-set cmds=HSET keys=1") {
		t.Fatalf("audit line missing: %s", log)
	}
	for _, bad := range []string{"new", "old", "key=h", " h "} {
		if strings.Contains(log, bad) {
			t.Fatalf("log leaks %q: %s", bad, log)
		}
	}
}

func TestEdit_ConflictMessage(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "old")
	_, id := e.saveEdit(t, "h", url.Values{"kind": {"hash-set"}, "field": {"f"}, "value": {"new"}, "oldsum": {sumOf("old")}})
	dataDo(t, e.s, "HSET", "h", "f", "theirs")
	rec := e.confirm(t, id)
	body := rec.Body.String()
	if rec.Code != http.StatusConflict || !strings.Contains(body, "changed since you opened it, reload") || !strings.Contains(body, "theirs") {
		t.Fatalf("conflict: %d %s", rec.Code, body)
	}
	if got := hget(t, e.s, "h", "f"); got != "theirs" {
		t.Fatalf("value overwritten: %q", got)
	}
}

func TestEdit_ConfirmTwiceRunsOnce(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "RPUSH", "l", "a")
	_, id := e.saveEdit(t, "l", url.Values{"kind": {string(edit.KindListPush)}, "end": {"tail"}, "value": {"b"}})
	if rec := e.confirm(t, id); rec.Code != 200 {
		t.Fatalf("first confirm: %d %s", rec.Code, rec.Body)
	}
	if body := e.confirm(t, id).Body.String(); !strings.Contains(body, "already applied") {
		t.Fatalf("second confirm: %s", body)
	}
	if n := dataDo(t, e.s, "LLEN", "l").Int; n != 2 {
		t.Fatalf("LLEN = %d, want 2", n)
	}
}

func TestEdit_OtherSessionCannotConfirm(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "RPUSH", "l", "a")
	_, id := e.saveEdit(t, "l", url.Values{"kind": {string(edit.KindListPush)}, "end": {"tail"}, "value": {"b"}})
	ckB := loginCookieOK(t, e.c)
	sB := e.c.sessionByID(ckB.Value)
	rec := e.postAs(t, "/key/confirm", url.Values{"id": {id}}, sB, ckB, true)
	unknown := e.postAs(t, "/key/confirm", url.Values{"id": {"nope"}}, sB, ckB, true)
	if rec.Code != unknown.Code || rec.Body.String() != unknown.Body.String() || !strings.Contains(rec.Body.String(), "already applied") {
		t.Fatalf("session B got %d %s, unknown id got %d %s", rec.Code, rec.Body, unknown.Code, unknown.Body)
	}
	if n := dataDo(t, e.s, "LLEN", "l").Int; n != 1 {
		t.Fatalf("LLEN = %d, the plan ran", n)
	}
	if rec := e.confirm(t, id); rec.Code != 200 {
		t.Fatalf("owner confirm: %d", rec.Code)
	}
}

func TestEdit_OddBytesRoundTrip(t *testing.T) {
	e := newConsoleEnv(t)
	field, val := "a b\n\x00", "\"q\"\xff"
	dataDo(t, e.s, "HSET", "h", field, "x")
	rec, id := e.saveEdit(t, "h", url.Values{"kind": {"hash-set"}, "field": {field}, "value": {val}, "oldsum": {sumOf("x")}})
	if id == "" {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	if rec := e.confirm(t, id); rec.Code != 200 {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body)
	}
	if got := hget(t, e.s, "h", field); got != val {
		t.Fatalf("HGET = %q, want %q", got, val)
	}
}

func TestEdit_CSRFRequired(t *testing.T) {
	e := newConsoleEnv(t)
	form := url.Values{"k": {encodeKey("h")}, "kind": {"set-add"}, "member": {"m"}, "id": {"x"}}
	for _, path := range []string{"/key/edit", "/key/confirm"} {
		if rec := e.postAs(t, path, form, e.s, e.ck, false); rec.Code != http.StatusForbidden {
			t.Fatalf("%s without token: %d", path, rec.Code)
		}
	}
}

func TestEdit_BadFormIsInvalid(t *testing.T) {
	e := newConsoleEnv(t)
	rec, id := e.saveEdit(t, "h", url.Values{"kind": {"list-push"}, "end": {"middle"}, "value": {"x"}})
	if rec.Code != http.StatusBadRequest || id != "" || !strings.Contains(rec.Body.String(), "end must be head or tail") {
		t.Fatalf("bad form: %d %s", rec.Code, rec.Body)
	}
}

func TestEdit_StringTooLarge(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SET", "big", strings.Repeat("x", 70000))
	body := getBody(e, "/key?k="+encodeKey("big"))
	if strings.Contains(body, `value="string-set"`) || !strings.Contains(body, "too large to edit here") {
		t.Fatal("large string offers a form or lacks the note")
	}
	dataDo(t, e.s, "SET", "small", "hello")
	if body := getBody(e, "/key?k="+encodeKey("small")); !strings.Contains(body, `value="string-set"`) {
		t.Fatal("small string has no edit form")
	}
}

func TestEdit_LastElementNote(t *testing.T) {
	e := newConsoleEnv(t)
	const note = "This removes the last element, so the key will be deleted."
	dataDo(t, e.s, "SADD", "s", "only")
	rec, _ := e.saveEdit(t, "s", url.Values{"kind": {"set-del"}, "member": {"only"}})
	if !strings.Contains(rec.Body.String(), note) {
		t.Fatalf("no note: %s", rec.Body)
	}
	dataDo(t, e.s, "SADD", "s", "two")
	rec, _ = e.saveEdit(t, "s", url.Values{"kind": {"set-del"}, "member": {"only"}})
	if strings.Contains(rec.Body.String(), note) {
		t.Fatal("note shown for a two-member set")
	}
}

func TestEdit_LastElementConfirmDeletesKey(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SADD", "s", "only")
	_, id := e.saveEdit(t, "s", url.Values{"kind": {"set-del"}, "member": {"only"}})
	rec := e.confirm(t, id)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "no longer exists") {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body)
	}
}

func TestEdit_OpenInConsoleLink(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SADD", "s", "a", "b")
	rec, _ := e.saveEdit(t, "s", url.Values{"kind": {"set-add"}, "member": {"new member"}})
	want := "/console?line=" + url.QueryEscape(quoteLine([]string{"SADD", "s", "new member"}))
	m := regexp.MustCompile(`href="(/console\?line=[^"]*)"`).FindStringSubmatch(rec.Body.String())
	if m == nil || html.UnescapeString(m[1]) != want {
		t.Fatalf("link %v, want %s in %s", m, want, rec.Body)
	}
	rec, _ = e.saveEdit(t, "s", url.Values{"kind": {"set-rename"}, "member": {"a"}, "newmember": {"c"}})
	body := rec.Body.String()
	if strings.Contains(body, "/console?line=") || !strings.Contains(body, "Runs as one transaction; open each command in the console separately.") {
		t.Fatalf("two-command plan: %s", body)
	}
	page := getBody(e, "/console?line="+url.QueryEscape(`SADD s "new member"`))
	if !strings.Contains(page, `value="SADD s &#34;new member&#34;"`) {
		t.Fatalf("console does not prefill the line: %s", page)
	}
}

func TestEdit_ReadsOnlyThatElement(t *testing.T) {
	e := newConsoleEnv(t)
	args := []string{"RPUSH", "big"}
	for i := 0; i < 100000; i++ {
		args = append(args, strconv.Itoa(i))
	}
	dataDo(t, e.s, args...)
	_, id := e.saveEdit(t, "big", url.Values{"kind": {"list-set"}, "index": {"50000"}, "value": {"x"}, "oldsum": {sumOf("50000")}})
	if id == "" {
		t.Fatal("no confirm id")
	}
	calls := func(cmd string) int {
		out := string(dataDo(t, e.s, "INFO", "commandstats").Str)
		m := regexp.MustCompile(`cmdstat_` + cmd + `:calls=(\d+)`).FindStringSubmatch(out)
		if m == nil {
			return 0
		}
		n, _ := strconv.Atoi(m[1])
		return n
	}
	before := map[string]int{"lrange": calls("lrange"), "lindex": calls("lindex"), "lset": calls("lset")}
	pp, ok := e.s.takePending(id, time.Now())
	if !ok {
		t.Fatal("no pending plan")
	}
	res, err := e.s.runPlan(pp)
	if err != nil || res.Conflict || res.ServerErr != "" {
		t.Fatalf("run: %+v %v", res, err)
	}
	if d := calls("lrange") - before["lrange"]; d != 0 {
		t.Fatalf("LRANGE ran %d times during the run", d)
	}
	if calls("lindex")-before["lindex"] != 1 || calls("lset")-before["lset"] != 1 {
		t.Fatal("expected one LINDEX guard and one LSET write")
	}
	if got := string(dataDo(t, e.s, "LINDEX", "big", "50000").Str); got != "x" {
		t.Fatalf("element = %q", got)
	}
}

// getBody fetches path as the env's browser session and returns the body.
func getBody(e *consoleEnv, path string) string {
	_, body := e.get(path, nil)
	return body
}

func TestEdit_LongStringsGetForm(t *testing.T) {
	e := newConsoleEnv(t)
	for _, n := range []int{1000, 60000} {
		key := "str" + strconv.Itoa(n)
		dataDo(t, e.s, "SET", key, strings.Repeat("a", n))
		if body := getBody(e, "/key?k="+encodeKey(key)); !strings.Contains(body, `value="string-set"`) {
			t.Fatalf("%d-char string has no edit form", n)
		}
	}
}

func TestEdit_LongHashValueGetsEditButton(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", strings.Repeat("v", 1000))
	body := getBody(e, "/key?k="+encodeKey("h"))
	if !strings.Contains(body, "data-edit-open") || strings.Contains(body, "Open in console") {
		t.Fatal("1000-char hash value has no Edit button")
	}
}

func TestEdit_UneditableRowLinksToConsole(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "\xff\xfe")
	body := getBody(e, "/key?k="+encodeKey("h"))
	want := html.EscapeString(url.QueryEscape(quoteLine([]string{"HGET", "h", "f"})))
	if strings.Contains(body, "data-edit-open") || !strings.Contains(body, "Open in console") ||
		!strings.Contains(strings.ReplaceAll(body, "&#43;", "+"), "/console?line="+want) {
		t.Fatalf("binary row: %s", body)
	}
}
