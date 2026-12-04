// Tests for the key page edit routes: Save shows the plan, Confirm runs it.

package web

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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

// confirmIDRe finds the confirm id in a confirm panel.
var confirmIDRe = regexp.MustCompile(`name="id" value="([^"]+)"`)

// saveEdit posts /key/edit and returns the response and the confirm id ("" if none).
func (e *consoleEnv) saveEdit(t *testing.T, key string, form url.Values) (*httptest.ResponseRecorder, string) {
	t.Helper()
	form.Set("k", encodeKey(key))
	if !form.Has("db") {
		form.Set("db", "0")
	}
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

// sumOf returns the checksum of s, as an edit form carries it.
func sumOf(s string) string { return edit.Sum([]byte(s)) }

// TestEdit_HashFieldFlow drives a hash field edit end to end: the form, Save
// without effect, Confirm, and an audit line that leaks no names or values.
func TestEdit_HashFieldFlow(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "old")
	page := getBody(e, "/key?k="+encodeKey("h"))
	if strings.Contains(page, "oldsum") || strings.Contains(page, ">old<") && strings.Contains(page, "<textarea") {
		t.Fatalf("key page embeds the edit form: %s", page)
	}
	form := getBody(e, formPath("hash", "h", "field", "f"))
	if want := `name="oldsum" value="` + sumOf("old") + `"`; !strings.Contains(form, want) || !strings.Contains(form, "old</textarea>") {
		t.Fatalf("form lacks %s: %s", want, form)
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

// TestEdit_ConflictMessage checks that a value changed between Save and
// Confirm is a conflict that shows the current value and writes nothing.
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

// TestEdit_ConfirmTwiceRunsOnce checks that a confirm id runs its plan once.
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

// TestEdit_OtherSessionCannotConfirm checks that a confirm id works only in
// the browser session that saved it.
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

// TestEdit_OddBytesRoundTrip checks that values with quotes, spaces and
// newlines reach the server unchanged.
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

// TestEdit_CSRFRequired checks that Save and Confirm refuse a request without
// the CSRF token.
func TestEdit_CSRFRequired(t *testing.T) {
	e := newConsoleEnv(t)
	form := url.Values{"k": {encodeKey("h")}, "kind": {"set-add"}, "member": {"m"}, "id": {"x"}}
	for _, path := range []string{"/key/edit", "/key/confirm"} {
		if rec := e.postAs(t, path, form, e.s, e.ck, false); rec.Code != http.StatusForbidden {
			t.Fatalf("%s without token: %d", path, rec.Code)
		}
	}
}

// TestEdit_BadFormIsInvalid checks that a form the builder refuses gets 400
// and no confirm id.
func TestEdit_BadFormIsInvalid(t *testing.T) {
	e := newConsoleEnv(t)
	rec, id := e.saveEdit(t, "h", url.Values{"kind": {"list-push"}, "end": {"middle"}, "value": {"x"}})
	if rec.Code != http.StatusBadRequest || id != "" || !strings.Contains(rec.Body.String(), "end must be head or tail") {
		t.Fatalf("bad form: %d %s", rec.Code, rec.Body)
	}
}

// TestEdit_StringTooLarge checks that a string over the edit limit offers the
// console instead of a form, and a small one a form.
func TestEdit_StringTooLarge(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SET", "big", strings.Repeat("x", 70000))
	body := getBody(e, "/key?k="+encodeKey("big"))
	if strings.Contains(body, "data-edit-open") || !strings.Contains(body, "too large to edit here") {
		t.Fatal("large string offers an Edit button or lacks the note")
	}
	dataDo(t, e.s, "SET", "small", "hello")
	if body := getBody(e, "/key?k="+encodeKey("small")); !strings.Contains(body, "data-edit-open") {
		t.Fatal("small string has no Edit button")
	}
	if body := getBody(e, formPath("string", "small")); !strings.Contains(body, `value="string-set"`) {
		t.Fatalf("small string form: %s", body)
	}
}

// TestEdit_LastElementNote checks that removing the only element of a
// collection warns that the key will be deleted.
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

// TestEdit_LastElementConfirmDeletesKey checks that confirming the removal of
// the last element deletes the key.
func TestEdit_LastElementConfirmDeletesKey(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SADD", "s", "only")
	_, id := e.saveEdit(t, "s", url.Values{"kind": {"set-del"}, "member": {"only"}})
	rec := e.confirm(t, id)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "no longer exists") {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body)
	}
}

// TestEdit_OpenInConsoleLink checks the confirm panel's console link for a
// one-command plan, and its absence for several commands.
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

// TestEdit_ReadsOnlyThatElement checks that editing one element of a large
// list reads and writes only that element.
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

// TestEdit_LongStringsGetForm checks that strings up to the edit limit get an
// edit form.
func TestEdit_LongStringsGetForm(t *testing.T) {
	e := newConsoleEnv(t)
	for _, n := range []int{1000, 60000} {
		key := "str" + strconv.Itoa(n)
		dataDo(t, e.s, "SET", key, strings.Repeat("a", n))
		if body := getBody(e, formPath("string", key)); !strings.Contains(body, `value="string-set"`) {
			t.Fatalf("%d-char string has no edit form", n)
		}
	}
}

// TestEdit_LongHashValueGetsEditButton checks that a long hash value is still
// editable in place.
func TestEdit_LongHashValueGetsEditButton(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", strings.Repeat("v", 1000))
	body := getBody(e, "/key?k="+encodeKey("h"))
	if !strings.Contains(body, "data-edit-open") || strings.Contains(body, "Open in console") {
		t.Fatal("1000-char hash value has no Edit button")
	}
}

// TestEdit_UneditableRowLinksToConsole checks that a binary hash value gets
// an Open in console link instead of an Edit button.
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

// oldSumRe finds the checksum a row's edit form carries.
var oldSumRe = regexp.MustCompile(`name="oldsum" value="([^"]+)"`)

// confirmOK saves form for key, confirms it and fails the test on any refusal.
func (e *consoleEnv) confirmOK(t *testing.T, key string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	rec, id := e.saveEdit(t, key, form)
	if id == "" {
		t.Fatalf("save %v: %d %s", form, rec.Code, rec.Body)
	}
	rec = e.confirm(t, id)
	if rec.Code != 200 {
		t.Fatalf("confirm %v: %d %s", form, rec.Code, rec.Body)
	}
	return rec
}

// TestEdit_FindByNameLargeHash checks that find by name reaches any field of
// a hash too large to page through.
func TestEdit_FindByNameLargeHash(t *testing.T) {
	e := newConsoleEnv(t)
	args := []string{"HSET", "big"}
	for i := 0; i < 20000; i++ {
		args = append(args, "f"+strconv.Itoa(i), "v"+strconv.Itoa(i))
	}
	dataDo(t, e.s, args...)
	page := getBody(e, "/key?k="+encodeKey("big"))
	if !strings.Contains(page, `hx-get="/key/find"`) {
		t.Fatal("hash page has no find box")
	}
	body := getBody(e, "/key/find?db=0&k="+encodeKey("big")+"&name=f19999")
	if !strings.Contains(body, "data-edit-open") || !strings.Contains(body, "f19999") {
		t.Fatalf("find: %s", body)
	}
	fm := formURLRe.FindStringSubmatch(body)
	if fm == nil {
		t.Fatalf("found row has no form URL: %s", body)
	}
	form := getBody(e, html.UnescapeString(fm[1]))
	if !strings.Contains(form, `value="hash-set"`) || !strings.Contains(form, "v19999") {
		t.Fatalf("form: %s", form)
	}
	m := oldSumRe.FindStringSubmatch(form)
	if m == nil {
		t.Fatal("found row has no oldsum")
	}
	e.confirmOK(t, "big", url.Values{"kind": {"hash-set"}, "field": {"f19999"}, "value": {"changed"}, "oldsum": {m[1]}})
	if got := hget(t, e.s, "big", "f19999"); got != "changed" {
		t.Fatalf("HGET = %q", got)
	}
	if body := getBody(e, "/key/find?db=0&k="+encodeKey("big")+"&name=nope"); !strings.Contains(body, "Not found: nope") {
		t.Fatalf("miss: %s", body)
	}
}

// TestEdit_FindSetAndZset checks find by name on sets and sorted sets,
// including misses.
func TestEdit_FindSetAndZset(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SADD", "s", "a", "b")
	dataDo(t, e.s, "ZADD", "z", "1.5", "one", "2", "two")
	if body := getBody(e, "/key/find?db=0&k="+encodeKey("s")+"&name=b"); !strings.Contains(body, "data-edit-open") {
		t.Fatalf("set find: %s", body)
	}
	if body := getBody(e, formPath("set", "s", "member", "b")); !strings.Contains(body, `value="set-rename"`) {
		t.Fatalf("set form: %s", body)
	}
	if body := getBody(e, "/key/find?db=0&k="+encodeKey("s")+"&name=zz"); !strings.Contains(body, "Not found: zz") {
		t.Fatalf("set miss: %s", body)
	}
	body := getBody(e, "/key/find?db=0&k="+encodeKey("z")+"&name=one")
	if !strings.Contains(body, "data-edit-open") {
		t.Fatalf("zset find: %s", body)
	}
	if form := getBody(e, formPath("zset", "z", "member", "one")); !strings.Contains(form, `value="zset-score"`) || !strings.Contains(form, sumOf("1.5")) || !strings.Contains(form, `value="zset-rename"`) {
		t.Fatalf("zset form: %s", form)
	}
	if body := getBody(e, "/key/find?db=0&k="+encodeKey("z")+"&name=zz"); !strings.Contains(body, "Not found: zz") {
		t.Fatalf("zset miss: %s", body)
	}
	for _, k := range []string{"s", "z"} {
		if page := getBody(e, "/key?k="+encodeKey(k)); !strings.Contains(page, `hx-get="/key/find"`) {
			t.Fatalf("%s page has no find box", k)
		}
	}
}

// TestEdit_ZsetFlows drives the sorted set score, rename, add and delete
// edits.
func TestEdit_ZsetFlows(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "ZADD", "z", "1.5", "a", "3", "b")
	page := getBody(e, "/key?k="+encodeKey("z"))
	if strings.Contains(page, "oldsum") {
		t.Fatalf("zset page embeds the score checksum: %s", page)
	}
	if form := getBody(e, formPath("zset", "z", "member", "a")); !strings.Contains(form, `name="oldsum" value="`+sumOf("1.5")+`"`) {
		t.Fatalf("zset form lacks the score checksum: %s", form)
	}
	e.confirmOK(t, "z", url.Values{"kind": {"zset-score"}, "member": {"a"}, "score": {"9"}, "oldsum": {sumOf("1.5")}})
	if got := string(dataDo(t, e.s, "ZSCORE", "z", "a").Str); got != "9" {
		t.Fatalf("score = %q", got)
	}
	e.confirmOK(t, "z", url.Values{"kind": {"zset-rename"}, "member": {"b"}, "newmember": {"c"}, "oldsum": {sumOf("3")}})
	if got := string(dataDo(t, e.s, "ZSCORE", "z", "c").Str); got != "3" {
		t.Fatalf("renamed score = %q", got)
	}
	e.confirmOK(t, "z", url.Values{"kind": {"zset-add"}, "member": {"d"}, "score": {"0.5"}})
	e.confirmOK(t, "z", url.Values{"kind": {"zset-del"}, "member": {"d"}})
	if n := dataDo(t, e.s, "ZCARD", "z").Int; n != 2 {
		t.Fatalf("ZCARD = %d", n)
	}
	_, id := e.saveEdit(t, "z", url.Values{"kind": {"zset-score"}, "member": {"a"}, "score": {"1"}, "oldsum": {sumOf("9")}})
	dataDo(t, e.s, "ZADD", "z", "10", "a")
	if rec := e.confirm(t, id); rec.Code != http.StatusConflict {
		t.Fatalf("stale zset-score: %d %s", rec.Code, rec.Body)
	}
}

// TestEdit_GeoMoveAndAdd drives moving and adding a place on a geo key.
func TestEdit_GeoMoveAndAdd(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "GEOADD", "g", "13.361389", "38.115556", "Palermo", "15.087269", "37.502669", "Catania")
	score := string(dataDo(t, e.s, "ZSCORE", "g", "Palermo").Str)
	page := getBody(e, "/key?k="+encodeKey("g"))
	if !strings.Contains(page, `value="geo-add"`) {
		t.Fatalf("geo page lacks the add form: %s", page)
	}
	if form := getBody(e, formPath("zset", "g", "member", "Palermo")); !strings.Contains(form, `value="geo-move"`) || !strings.Contains(form, sumOf(score)) {
		t.Fatalf("geo form: %s", form)
	}
	e.confirmOK(t, "g", url.Values{"kind": {"geo-move"}, "member": {"Palermo"}, "lon": {"14"}, "lat": {"38"}, "oldsum": {sumOf(score)}})
	e.confirmOK(t, "g", url.Values{"kind": {"geo-add"}, "member": {"Rome"}, "lon": {"12.5"}, "lat": {"41.9"}})
	if n := dataDo(t, e.s, "ZCARD", "g").Int; n != 3 {
		t.Fatalf("ZCARD = %d", n)
	}
}

// TestEdit_RenameNoReplace checks that a key rename refuses an existing name
// unless Replace is ticked.
func TestEdit_RenameNoReplace(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SET", "a", "1")
	dataDo(t, e.s, "SET", "b", "2")
	rec, id := e.saveEdit(t, "a", url.Values{"kind": {"rename"}, "newname": {"b"}})
	if !strings.Contains(rec.Body.String(), "RENAMENX a b") || strings.Contains(rec.Body.String(), "This replaces the existing key.") {
		t.Fatalf("save: %s", rec.Body)
	}
	rec = e.confirm(t, id)
	body := rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(body, "a key with that name already exists") || strings.Contains(body, "ERR") {
		t.Fatalf("confirm: %d %s", rec.Code, body)
	}
	if got := string(dataDo(t, e.s, "GET", "b").Str); got != "2" {
		t.Fatalf("b = %q, was overwritten", got)
	}
	rec, id = e.saveEdit(t, "a", url.Values{"kind": {"rename"}, "newname": {"b"}, "replace": {"on"}})
	body = rec.Body.String()
	if !strings.Contains(body, "RENAME a b") || !strings.Contains(body, "This replaces the existing key.") {
		t.Fatalf("replace panel: %s", body)
	}
	if rec = e.confirm(t, id); rec.Code != 200 {
		t.Fatalf("replace confirm: %d %s", rec.Code, rec.Body)
	}
	if got := string(dataDo(t, e.s, "GET", "b").Str); got != "1" {
		t.Fatalf("b = %q", got)
	}
	if v := dataDo(t, e.s, "EXISTS", "a"); v.Int != 0 {
		t.Fatal("a still exists")
	}
	_, id = e.saveEdit(t, "b", url.Values{"kind": {"rename"}, "newname": {"c"}})
	rec = e.confirm(t, id)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `data-viewer="string"`) {
		t.Fatalf("plain rename should show the new key: %d %s", rec.Code, rec.Body)
	}
}

// TestEdit_CreateExistingIsConflict checks that creating a key whose name
// exists is a conflict.
func TestEdit_CreateExistingIsConflict(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SET", "taken", "x")
	_, id := e.saveEdit(t, "", url.Values{"kind": {"create"}, "keyname": {"taken"}, "type": {"string"}, "value": {"y"}})
	if id == "" {
		t.Fatal("no confirm id")
	}
	rec := e.confirm(t, id)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "changed since you opened it, reload") {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body)
	}
	if got := string(dataDo(t, e.s, "GET", "taken").Str); got != "x" {
		t.Fatalf("existing key overwritten: %q", got)
	}
}

// TestEdit_CreateEveryType creates one key of every type the new-key form
// offers.
func TestEdit_CreateEveryType(t *testing.T) {
	e := newConsoleEnv(t)
	tests := []struct {
		typ  string
		form url.Values
		want string
	}{
		{"string", url.Values{"value": {"v"}}, "string"},
		{"hash", url.Values{"field": {"f"}, "value": {"v"}}, "hash"},
		{"list", url.Values{"value": {"v"}}, "list"},
		{"set", url.Values{"member": {"m"}}, "set"},
		{"zset", url.Values{"member": {"m"}, "score": {"1"}}, "zset"},
		{"stream", url.Values{"field1": {"a"}, "value1": {"1"}, "field2": {""}, "value2": {""}}, "stream"},
		{"hll", url.Values{"element": {"e"}}, "string"},
	}
	for _, tc := range tests {
		name := "new-" + tc.typ
		tc.form.Set("kind", "create")
		tc.form.Set("keyname", name)
		tc.form.Set("type", tc.typ)
		tc.form.Set("seconds", "600")
		rec := e.confirmOK(t, "", tc.form)
		if !strings.Contains(rec.Body.String(), `data-viewer="`) {
			t.Fatalf("%s: confirm did not show the key: %s", tc.typ, rec.Body)
		}
		if got := string(dataDo(t, e.s, "TYPE", name).Str); got != tc.want {
			t.Fatalf("%s: TYPE = %q", tc.typ, got)
		}
		if ttl := dataDo(t, e.s, "TTL", name).Int; ttl <= 0 || ttl > 600 {
			t.Fatalf("%s: TTL = %d", tc.typ, ttl)
		}
	}
	if body := getBody(e, "/key?k="+encodeKey("new-hll")); !strings.Contains(body, `data-viewer="hll"`) {
		t.Fatal("created hll is not shown as HyperLogLog")
	}
}

// TestEdit_NewKeyForm checks the new-key page renders its form.
func TestEdit_NewKeyForm(t *testing.T) {
	e := newConsoleEnv(t)
	body := getBody(e, "/keys/new")
	for _, want := range []string{`name="keyname"`, `value="create"`, `data-new-key-for="zset"`, `id="edit-panel"`, `class="key-page`} {
		if !strings.Contains(body, want) {
			t.Fatalf("new-key page lacks %s", want)
		}
	}
	if !strings.Contains(getBody(e, "/keys"), `href="/keys/new"`) {
		t.Fatal("key list has no New key link")
	}
}

// TestEdit_TTLSetAndRemove drives setting and removing a key's expiry, a
// stale expiry state, and a time in the past.
func TestEdit_TTLSetAndRemove(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SET", "k", "v")
	page := getBody(e, "/key?k="+encodeKey("k"))
	if !strings.Contains(page, `name="oldttl" value="persistent"`) || strings.Contains(page, `value="ttl-remove"`) {
		t.Fatalf("persistent key page: %s", page)
	}
	e.confirmOK(t, "k", url.Values{"kind": {"ttl-set"}, "seconds": {"300"}, "oldttl": {"persistent"}})
	if ttl := dataDo(t, e.s, "TTL", "k").Int; ttl <= 0 || ttl > 300 {
		t.Fatalf("TTL = %d", ttl)
	}
	if page := getBody(e, "/key?k="+encodeKey("k")); !strings.Contains(page, `name="oldttl" value="expiring"`) || !strings.Contains(page, `value="ttl-remove"`) {
		t.Fatal("expiring key page lacks the remove form")
	}
	_, id := e.saveEdit(t, "k", url.Values{"kind": {"ttl-set"}, "seconds": {"10"}, "oldttl": {"persistent"}})
	if rec := e.confirm(t, id); rec.Code != http.StatusConflict {
		t.Fatalf("stale TTL state: %d %s", rec.Code, rec.Body)
	}
	e.confirmOK(t, "k", url.Values{"kind": {"ttl-remove"}})
	if ttl := dataDo(t, e.s, "TTL", "k").Int; ttl != -1 {
		t.Fatalf("TTL = %d after PERSIST", ttl)
	}
	rec, id := e.saveEdit(t, "k", url.Values{"kind": {"ttl-set"}, "seconds": {"0"}, "oldttl": {"persistent"}})
	if id != "" || rec.Code != http.StatusBadRequest {
		t.Fatalf("seconds 0: %d %s", rec.Code, rec.Body)
	}
	rec = e.confirmOK(t, "k", url.Values{"kind": {"ttl-set"}, "at": {"1"}, "oldttl": {"persistent"}})
	if !strings.Contains(rec.Body.String(), "no longer exists") {
		t.Fatalf("EXPIREAT in the past should delete the key: %s", rec.Body)
	}
}

// TestEdit_StreamAddAndDelete drives adding and deleting stream entries.
func TestEdit_StreamAddAndDelete(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "XADD", "x", "1-1", "a", "1")
	rec := e.confirmOK(t, "x", url.Values{"kind": {"stream-add"}, "field1": {"b"}, "value1": {"2"}, "field2": {""}, "value2": {""}})
	if !strings.Contains(rec.Body.String(), "b=2") {
		t.Fatalf("new entry not shown: %s", rec.Body)
	}
	if n := dataDo(t, e.s, "XLEN", "x").Int; n != 2 {
		t.Fatalf("XLEN = %d", n)
	}
	if page := getBody(e, "/key?k="+encodeKey("x")); !strings.Contains(page, `name="id" value="1-1"`) {
		t.Fatal("stream page has no delete form for 1-1")
	}
	e.confirmOK(t, "x", url.Values{"kind": {"stream-del"}, "id": {"1-1"}})
	if n := dataDo(t, e.s, "XLEN", "x").Int; n != 1 {
		t.Fatalf("XLEN = %d after XDEL", n)
	}
	_, id := e.saveEdit(t, "x", url.Values{"kind": {"stream-del"}, "id": {"1-1"}})
	if rec := e.confirm(t, id); rec.Code != http.StatusConflict {
		t.Fatalf("second delete: %d %s", rec.Code, rec.Body)
	}
}

// TestEdit_HLLAddAndDeleteKey drives adding a HyperLogLog element and
// deleting the key.
func TestEdit_HLLAddAndDeleteKey(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "PFADD", "p", "a")
	page := getBody(e, "/key?k="+encodeKey("p"))
	if !strings.Contains(page, `value="hll-add"`) {
		t.Fatal("hll page has no add form")
	}
	e.confirmOK(t, "p", url.Values{"kind": {"hll-add"}, "element": {"b"}})
	if n := dataDo(t, e.s, "PFCOUNT", "p").Int; n != 2 {
		t.Fatalf("PFCOUNT = %d", n)
	}
	_, id := e.saveEdit(t, "p", url.Values{"kind": {"delete"}, "oldtype": {"hash"}})
	if rec := e.confirm(t, id); rec.Code != http.StatusConflict {
		t.Fatalf("delete with the wrong type: %d", rec.Code)
	}
	rec := e.confirmOK(t, "p", url.Values{"kind": {"delete"}, "oldtype": {"string"}})
	if !strings.Contains(rec.Body.String(), "no longer exists") || dataDo(t, e.s, "EXISTS", "p").Int != 0 {
		t.Fatalf("key not deleted: %s", rec.Body)
	}
}

// formPath is the URL of the edit form of one element.
func formPath(kind, key string, kv ...string) string {
	return formURL(kind, key, 0, kv...)
}

// formURLRe finds the edit form URL of a row's Edit button.
var formURLRe = regexp.MustCompile(`hx-get="(/key/form[^"]*)"`)

// TestEdit_PageHasNoEmbeddedValues checks that the key page carries no edit
// forms or values, only Edit buttons, so it stays small.
func TestEdit_PageHasNoEmbeddedValues(t *testing.T) {
	e := newConsoleEnv(t)
	args := []string{"HSET", "h"}
	for i := 0; i < 100; i++ {
		args = append(args, "f"+strconv.Itoa(i), strings.Repeat("x", 10*1024))
	}
	dataDo(t, e.s, args...)
	body := getBody(e, "/key?k="+encodeKey("h"))
	if len(body) >= 100*1024 {
		t.Fatalf("page is %d bytes", len(body))
	}
	for _, gone := range []string{"<textarea", "oldsum", `name="kind" value="hash-set"`} {
		if strings.Contains(body, gone) {
			t.Fatalf("page still embeds %q", gone)
		}
	}
	if n := strings.Count(body, "data-edit-open"); n != 100 {
		t.Fatalf("%d Edit buttons, want 100", n)
	}
	dataDo(t, e.s, "RPUSH", "l", strings.Repeat("y", 10*1024))
	if body := getBody(e, "/key?k="+encodeKey("l")); strings.Contains(body, "<textarea") || len(body) > 20*1024 {
		t.Fatalf("list page embeds the value (%d bytes)", len(body))
	}
}

// TestEdit_FormForVanishedElementIsConflict checks that opening the form of
// an element that is gone is a conflict, for every kind.
func TestEdit_FormForVanishedElementIsConflict(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "v")
	dataDo(t, e.s, "HDEL", "h", "f")
	dataDo(t, e.s, "HSET", "h", "g", "v")
	rec, body := e.get(formPath("hash", "h", "field", "f"), nil)
	if rec != http.StatusConflict || !strings.Contains(body, "changed since you opened it, reload") {
		t.Fatalf("hash: %d %s", rec, body)
	}
	for _, c := range []struct {
		kind, key string
		kv        []string
	}{
		{"list", "nolist", []string{"index", "0"}}, {"set", "h", []string{"member", "x"}}, {"zset", "h", []string{"member", "x"}}, {"string", "nostr", nil},
	} {
		rec, body := e.get(formPath(c.kind, c.key, c.kv...), nil)
		if rec != http.StatusConflict || !strings.Contains(body, "changed since you opened it, reload") {
			t.Fatalf("%s: %d %s", c.kind, rec, body)
		}
	}
}

// TestEdit_FormForBinaryValueLinksToConsole checks that a binary value's form
// is the console link.
func TestEdit_FormForBinaryValueLinksToConsole(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "\xff\xfe")
	body := getBody(e, formPath("hash", "h", "field", "f"))
	if strings.Contains(body, `name="value"`) || !strings.Contains(body, "Open in console") || !strings.Contains(body, `value="hash-del"`) {
		t.Fatalf("binary form: %s", body)
	}
}

// TestEdit_CRLFBecomesLF checks that textarea line breaks posted as CRLF are
// stored as LF.
func TestEdit_CRLFBecomesLF(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "old")
	e.confirmOK(t, "h", url.Values{"kind": {"hash-set"}, "field": {"f"}, "value": {"a\r\nb"}, "oldsum": {sumOf("old")}})
	if got := hget(t, e.s, "h", "f"); got != "a\nb" {
		t.Fatalf("HGET = %q, want a\\nb", got)
	}
}

// TestEdit_FormsCarryDeleteAndFreshSum checks that each fetched form carries
// a Delete and the checksum of the value just read.
func TestEdit_FormsCarryDeleteAndFreshSum(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "v")
	dataDo(t, e.s, "RPUSH", "l", "a", "b")
	dataDo(t, e.s, "SADD", "s", "m")
	dataDo(t, e.s, "ZADD", "z", "1", "m")
	for _, tc := range []struct{ path, kind string }{
		{formPath("hash", "h", "field", "f"), "hash-del"},
		{formPath("list", "l", "index", "1"), "list-del"},
		{formPath("set", "s", "member", "m"), "set-del"},
		{formPath("zset", "z", "member", "m"), "zset-del"},
	} {
		if body := getBody(e, tc.path); !strings.Contains(body, `value="`+tc.kind+`"`) {
			t.Fatalf("%s form lacks the delete form: %s", tc.kind, body)
		}
	}
	body := getBody(e, formPath("list", "l", "index", "1"))
	if m := oldSumRe.FindStringSubmatch(body); m == nil || m[1] != sumOf("b") {
		t.Fatalf("list form checksum: %s", body)
	}
	e.confirmOK(t, "l", url.Values{"kind": {"list-del"}, "index": {"1"}, "oldsum": {sumOf("b")}})
	if n := dataDo(t, e.s, "LLEN", "l").Int; n != 1 {
		t.Fatalf("LLEN = %d", n)
	}
}

// TestEdit_OversizeElementsStayDeletable checks that elements too large or
// odd to edit can still be deleted.
func TestEdit_OversizeElementsStayDeletable(t *testing.T) {
	e := newConsoleEnv(t)
	big := strings.Repeat("z", 70000)
	dataDo(t, e.s, "HSET", "h", "f", big, "keep", "1")
	dataDo(t, e.s, "RPUSH", "l", "first", big)
	for _, tc := range []struct {
		key, path, kind string
		fields          url.Values
		left            func() int64
	}{
		{"h", formPath("hash", "h", "field", "f"), "hash-del", url.Values{}, func() int64 { return dataDo(t, e.s, "HLEN", "h").Int }},
		{"l", formPath("list", "l", "index", "1"), "list-del", url.Values{}, func() int64 { return dataDo(t, e.s, "LLEN", "l").Int }},
	} {
		body := getBody(e, tc.path)
		if !strings.Contains(body, "Open in console") || !strings.Contains(body, `value="`+tc.kind+`"`) || !strings.Contains(body, "too large to edit here") {
			t.Fatalf("%s fragment: %.300s", tc.kind, body)
		}
		form := url.Values{"kind": {tc.kind}}
		if tc.kind == "hash-del" {
			form.Set("field", "f")
		} else {
			form.Set("index", "1")
			m := oldSumRe.FindStringSubmatch(body)
			if m == nil {
				t.Fatalf("list delete form has no oldsum: %s", body)
			}
			form.Set("oldsum", m[1])
		}
		e.confirmOK(t, tc.key, form)
		if n := tc.left(); n != 1 {
			t.Fatalf("%s: %d elements left, want 1", tc.kind, n)
		}
	}
}

// wholePath is the URL of the whole-value editor of key.
func wholePath(key string) string { return "/key/whole?db=0&k=" + encodeKey(key) }

// wholeSum returns the oldsum field of an editor fragment.
func wholeSum(t *testing.T, body string) string {
	t.Helper()
	m := regexp.MustCompile(`name="oldsum" value="([^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no oldsum in %s", body)
	}
	return m[1]
}

// TestWhole_ReplaceKeepsTTL checks that replacing a whole value keeps the
// key's expiry.
func TestWhole_ReplaceKeepsTTL(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "a", "1", "b", "2")
	dataDo(t, e.s, "PEXPIRE", "h", "600000")
	at := dataDo(t, e.s, "PEXPIRETIME", "h").Int
	page := getBody(e, "/key?k="+encodeKey("h"))
	if !strings.Contains(page, "Edit as text") || !strings.Contains(page, "data-whole-open") || strings.Contains(page, `"a"`) && strings.Contains(page, "whole-form") {
		t.Fatalf("page: want only the button")
	}
	body := getBody(e, wholePath("h"))
	if !strings.Contains(body, "&#34;a&#34;: &#34;1&#34;") {
		t.Fatalf("editor lacks canonical text: %s", body)
	}
	form := url.Values{"kind": {"replace"}, "type": {"hash"}, "expireat": {strconv.FormatInt(at, 10)}, "oldsum": {wholeSum(t, body)},
		"text": {"{\r\n  \"a\": \"1\",\r\n  \"b\": \"changed\",\r\n  \"c\": \"3\"\r\n}"}}
	rec, id := e.saveEdit(t, "h", form)
	if rec.Code != 200 || id == "" {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	if got := hget(t, e.s, "h", "b"); got != "2" {
		t.Fatalf("Save alone changed the hash: %q", got)
	}
	if rec = e.confirm(t, id); rec.Code != 200 {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body)
	}
	if got := hget(t, e.s, "h", "b"); got != "changed" {
		t.Fatalf("b = %q", got)
	}
	if got := hget(t, e.s, "h", "c"); got != "3" {
		t.Fatalf("c = %q", got)
	}
	if got := dataDo(t, e.s, "PEXPIRETIME", "h").Int; got != at {
		t.Fatalf("PEXPIRETIME = %d, want %d kept", got, at)
	}
	if log := e.lb.String(); !strings.Contains(log, "kind=replace cmds=DEL,HSET,PEXPIREAT keys=1") {
		t.Fatalf("audit: %s", log)
	}
}

// TestWhole_ReplaceEachType replaces the whole value of every editable type.
func TestWhole_ReplaceEachType(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SET", "s", "old")
	dataDo(t, e.s, "RPUSH", "l", "a", "b")
	dataDo(t, e.s, "SADD", "set", "a")
	dataDo(t, e.s, "ZADD", "z", "1", "m")
	for _, c := range []struct{ key, typ, text string }{
		{"s", "string", "new\nvalue"}, {"l", "list", `["x","y","x"]`}, {"set", "set", `["p","q"]`}, {"z", "zset", `{"m":2.5,"n":"-inf"}`},
	} {
		sum := wholeSum(t, getBody(e, wholePath(c.key)))
		rec, id := e.saveEdit(t, c.key, url.Values{"kind": {"replace"}, "type": {c.typ}, "expireat": {"-1"}, "oldsum": {sum}, "text": {c.text}})
		if id == "" {
			t.Fatalf("%s save: %d %s", c.typ, rec.Code, rec.Body)
		}
		if rec = e.confirm(t, id); rec.Code != 200 {
			t.Fatalf("%s confirm: %d %s", c.typ, rec.Code, rec.Body)
		}
	}
	if got := string(dataDo(t, e.s, "GET", "s").Str); got != "new\nvalue" {
		t.Errorf("string = %q", got)
	}
	if n := dataDo(t, e.s, "LLEN", "l").Int; n != 3 {
		t.Errorf("LLEN = %d", n)
	}
	if n := dataDo(t, e.s, "SCARD", "set").Int; n != 2 {
		t.Errorf("SCARD = %d", n)
	}
	if got := string(dataDo(t, e.s, "ZSCORE", "z", "m").Str); got != "2.5" {
		t.Errorf("score = %q", got)
	}
}

// TestWhole_ConflictWhenChanged checks that a key changed after the editor
// opened is a conflict at Save and at Confirm.
func TestWhole_ConflictWhenChanged(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "RPUSH", "l", "a", "b")
	sum := wholeSum(t, getBody(e, wholePath("l")))
	_, id := e.saveEdit(t, "l", url.Values{"kind": {"replace"}, "type": {"list"}, "expireat": {"-1"}, "oldsum": {sum}, "text": {`["a","c"]`}})
	if id == "" {
		t.Fatal("save failed")
	}
	dataDo(t, e.s, "RPUSH", "l", "theirs")
	rec := e.confirm(t, id)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "changed since you opened it, reload") {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body)
	}
	if n := dataDo(t, e.s, "LLEN", "l").Int; n != 3 {
		t.Fatalf("LLEN = %d, the list was rewritten", n)
	}
	// A type change is a conflict too, and so is a stale sum at Save time.
	_, id = e.saveEdit(t, "l", url.Values{"kind": {"replace"}, "type": {"list"}, "expireat": {"-1"}, "oldsum": {wholeSum(t, getBody(e, wholePath("l")))}, "text": {`["z"]`}})
	dataDo(t, e.s, "DEL", "l")
	dataDo(t, e.s, "SET", "l", "str")
	if rec = e.confirm(t, id); rec.Code != http.StatusConflict {
		t.Fatalf("type change: %d %s", rec.Code, rec.Body)
	}
	rec, id = e.saveEdit(t, "l", url.Values{"kind": {"replace"}, "type": {"list"}, "expireat": {"-1"}, "oldsum": {sum}, "text": {`["z"]`}})
	if id != "" || rec.Code != http.StatusConflict {
		t.Fatalf("stale save: %d %s", rec.Code, rec.Body)
	}
}

// TestWhole_NotOfferedOverLimits checks that keys over the element or byte
// limit are not offered as text.
func TestWhole_NotOfferedOverLimits(t *testing.T) {
	e := newConsoleEnv(t)
	args := []string{"RPUSH", "big"}
	for i := 0; i < 1001; i++ {
		args = append(args, "x")
	}
	dataDo(t, e.s, args...)
	dataDo(t, e.s, "SET", "bigstr", strings.Repeat("a", 65537))
	dataDo(t, e.s, "HSET", "wide", "f", strings.Repeat("a", 66000))
	for _, k := range []string{"big", "bigstr", "wide"} {
		body := getBody(e, wholePath(k))
		if strings.Contains(body, "<textarea") || !strings.Contains(body, "too large to edit as text") {
			t.Errorf("%s: %s", k, body)
		}
	}
	dataDo(t, e.s, "SET", "ok", strings.Repeat("a", 65536))
	if body := getBody(e, wholePath("ok")); !strings.Contains(body, "<textarea") {
		t.Errorf("65536-byte string refused: %.200s", body)
	}
}

// TestWhole_NotOfferedForBinary checks that keys with binary values get the
// console link instead of the editor.
func TestWhole_NotOfferedForBinary(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "RPUSH", "bin", "ok", "\xff\xfe")
	body := getBody(e, wholePath("bin"))
	if strings.Contains(body, "<textarea") || !strings.Contains(body, "Open in console") {
		t.Fatalf("binary list: %s", body)
	}
	dataDo(t, e.s, "SET", "cr", "a\rb")
	if body = getBody(e, wholePath("cr")); strings.Contains(body, "<textarea") {
		t.Fatalf("string with CR: %s", body)
	}
	// Control characters in a hash are fine: JSON escapes them.
	dataDo(t, e.s, "HSET", "ctl", "f\x00", "a\r\nb")
	if body = getBody(e, wholePath("ctl")); !strings.Contains(body, "<textarea") {
		t.Fatalf("control characters refused: %s", body)
	}
}

// TestWhole_NotOfferedWithFieldTTL checks that a hash with field expiries is
// not offered as text.
func TestWhole_NotOfferedWithFieldTTL(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "a", "1", "b", "2")
	dataDo(t, e.s, "HEXPIRE", "h", "600", "FIELDS", "1", "a")
	body := getBody(e, wholePath("h"))
	if strings.Contains(body, "<textarea") || !strings.Contains(body, "This hash has field expiries, which rewriting it would drop.") {
		t.Fatalf("body: %s", body)
	}
}

// TestWhole_ConfirmPanelShowsDiff checks the replace confirm panel: the diff,
// summarized commands, its footer, and no panel for an unchanged text.
func TestWhole_ConfirmPanelShowsDiff(t *testing.T) {
	e := newConsoleEnv(t)
	args := []string{"HSET", "h"}
	for i := 0; i < 1000; i++ {
		args = append(args, fmt.Sprintf("f%04d", i), "v")
	}
	dataDo(t, e.s, args...)
	body := getBody(e, wholePath("h"))
	text := html.UnescapeString(regexp.MustCompile(`(?s)<textarea[^>]*>\n(.*?)</textarea>`).FindStringSubmatch(body)[1])
	text = strings.Replace(text, `"f0001": "v"`, `"f0001": "changed"`, 1)
	text = strings.Replace(text, `"f0002": "v",`, "", 1)
	rec, id := e.saveEdit(t, "h", url.Values{"kind": {"replace"}, "type": {"hash"}, "expireat": {"-1"}, "oldsum": {wholeSum(t, body)}, "text": {text}})
	panel := rec.Body.String()
	if id == "" {
		t.Fatalf("save: %d %s", rec.Code, panel)
	}
	for _, want := range []string{"~ &#34;f0001&#34;: &#34;v&#34; → &#34;changed&#34;", "- &#34;f0002&#34;: &#34;v&#34;", "HSET h", "more arguments", "DEL h"} {
		if !strings.Contains(panel, want) {
			t.Errorf("panel lacks %q: %s", want, panel)
		}
	}
	if !strings.Contains(panel, "Runs as one transaction.") || strings.Contains(panel, "open each command") {
		t.Errorf("replace panel footer: %s", panel)
	}
	if len(panel) > 4000 || strings.Contains(panel, "f0500") {
		t.Errorf("panel lists the whole key (%d bytes)", len(panel))
	}
	// No change: nothing to confirm.
	rec, id = e.saveEdit(t, "h", url.Values{"kind": {"replace"}, "type": {"hash"}, "expireat": {"-1"}, "oldsum": {wholeSum(t, body)}, "text": {html.UnescapeString(regexp.MustCompile(`(?s)<textarea[^>]*>\n(.*?)</textarea>`).FindStringSubmatch(body)[1])}})
	if id != "" || !strings.Contains(rec.Body.String(), "No changes") {
		t.Fatalf("no-op save: %d %s", rec.Code, rec.Body.String()[:200])
	}
}

// TestWhole_RejectsBadText checks that invalid editor text is refused at
// Save.
func TestWhole_RejectsBadText(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SADD", "s", "a")
	sum := wholeSum(t, getBody(e, wholePath("s")))
	rec, id := e.saveEdit(t, "s", url.Values{"kind": {"replace"}, "type": {"set"}, "expireat": {"-1"}, "oldsum": {sum}, "text": {`["a","a"]`}})
	if id != "" || rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "duplicate") {
		t.Fatalf("duplicate: %d %s", rec.Code, rec.Body)
	}
}

// TestWhole_ConflictWhenTTLChanged checks that an expiry changed after the
// editor opened is a conflict.
func TestWhole_ConflictWhenTTLChanged(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "RPUSH", "l", "a")
	dataDo(t, e.s, "PEXPIRE", "l", "600000")
	body := getBody(e, wholePath("l"))
	at := dataDo(t, e.s, "PEXPIRETIME", "l").Int
	_, id := e.saveEdit(t, "l", url.Values{"kind": {"replace"}, "type": {"list"}, "expireat": {strconv.FormatInt(at, 10)}, "oldsum": {wholeSum(t, body)}, "text": {`["b"]`}})
	if id == "" {
		t.Fatal("save failed")
	}
	dataDo(t, e.s, "EXPIRE", "l", "3000")
	rec := e.confirm(t, id)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "changed since you opened it, reload") {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body)
	}
	if got := string(dataDo(t, e.s, "LINDEX", "l", "0").Str); got != "a" {
		t.Fatalf("list rewritten: %q", got)
	}
}

// TestWhole_NotOfferedForGeo checks that a geo key points to its map rows
// instead of the text editor.
func TestWhole_NotOfferedForGeo(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "GEOADD", "places", "13.361389", "38.115556", "Palermo", "15.087269", "37.502669", "Catania")
	body := getBody(e, wholePath("places"))
	if strings.Contains(body, "<textarea") || !strings.Contains(body, "Edit places on the map rows instead.") {
		t.Fatalf("geo set: %s", body)
	}
	dataDo(t, e.s, "ZADD", "plain", "1", "a", "2", "b")
	if body = getBody(e, wholePath("plain")); !strings.Contains(body, "<textarea") {
		t.Fatalf("plain zset refused: %s", body)
	}
}

// TestEdit_RenameToExistingNameRefused checks that a hash field or sorted
// set member rename onto a name that exists is refused at Save, and is a
// conflict at Confirm when the name appeared in between.
func TestEdit_RenameToExistingNameRefused(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "1", "g", "2")
	dataDo(t, e.s, "ZADD", "z", "1", "m", "2", "n")
	saves := []struct {
		key  string
		form url.Values
		want string
	}{
		{"h", url.Values{"kind": {"hash-rename-field"}, "field": {"f"}, "newfield": {"g"}, "oldsum": {sumOf("1")}}, "a field with that name already exists"},
		{"z", url.Values{"kind": {"zset-rename"}, "member": {"m"}, "newmember": {"n"}, "oldsum": {sumOf("1")}}, "a member with that name already exists"},
	}
	for _, c := range saves {
		rec, id := e.saveEdit(t, c.key, c.form)
		if id != "" || rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d %s", c.form.Get("kind"), rec.Code, rec.Body)
		}
	}
	// The target appears between Save and Confirm.
	_, hid := e.saveEdit(t, "h", url.Values{"kind": {"hash-rename-field"}, "field": {"f"}, "newfield": {"x"}, "oldsum": {sumOf("1")}})
	_, zid := e.saveEdit(t, "z", url.Values{"kind": {"zset-rename"}, "member": {"m"}, "newmember": {"x"}, "oldsum": {sumOf("1")}})
	if hid == "" || zid == "" {
		t.Fatal("rename to a free name was refused")
	}
	dataDo(t, e.s, "HSET", "h", "x", "theirs")
	dataDo(t, e.s, "ZADD", "z", "9", "x")
	for _, id := range []string{hid, zid} {
		if rec := e.confirm(t, id); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), changedText) {
			t.Errorf("confirm onto an appeared name: %d %s", rec.Code, rec.Body)
		}
	}
	if got := hget(t, e.s, "h", "x"); got != "theirs" {
		t.Errorf("h x = %q, overwritten", got)
	}
	if got := hget(t, e.s, "h", "f"); got != "1" {
		t.Errorf("h f = %q, want kept", got)
	}
	if got := string(dataDo(t, e.s, "ZSCORE", "z", "x").Str); got != "9" {
		t.Errorf("z x score = %q, overwritten", got)
	}
	if n := dataDo(t, e.s, "ZCARD", "z").Int; n != 3 {
		t.Errorf("ZCARD = %d, want 3", n)
	}
	// A free name still renames.
	e.confirmOK(t, "h", url.Values{"kind": {"hash-rename-field"}, "field": {"f"}, "newfield": {"y"}, "oldsum": {sumOf("1")}})
	if got := hget(t, e.s, "h", "y"); got != "1" || dataDo(t, e.s, "HEXISTS", "h", "f").Int != 0 {
		t.Errorf("rename f to y: y=%q", got)
	}
}

// TestEdit_HashFieldRenameAndTTLForms drives the hash row's rename and field
// expiry forms through Save and Confirm.
func TestEdit_HashFieldRenameAndTTLForms(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "v", "other", "w")
	form := getBody(e, formPath("hash", "h", "field", "f"))
	for _, want := range []string{`value="hash-rename-field"`, `name="newfield"`, `value="hash-field-ttl"`, `name="seconds"`, "now: none"} {
		if !strings.Contains(form, want) {
			t.Fatalf("hash form lacks %q: %s", want, form)
		}
	}
	sum := oldSumRe.FindStringSubmatch(form)[1]
	e.confirmOK(t, "h", url.Values{"kind": {"hash-rename-field"}, "field": {"f"}, "newfield": {"g"}, "oldsum": {sum}})
	if got := hget(t, e.s, "h", "g"); got != "v" || dataDo(t, e.s, "HEXISTS", "h", "f").Int != 0 {
		t.Fatalf("after rename: g=%q", got)
	}
	rec := e.confirmOK(t, "h", url.Values{"kind": {"hash-field-ttl"}, "field": {"g"}, "seconds": {"100"}})
	if rec.Header().Get("HX-Retarget") != ".key-page" {
		t.Fatalf("field ttl confirm: %v", rec.Header())
	}
	ttl := dataDo(t, e.s, "HTTL", "h", "FIELDS", "1", "g")
	if len(ttl.Elems) != 1 || ttl.Elems[0].Int <= 0 || ttl.Elems[0].Int > 100 {
		t.Fatalf("HTTL = %+v", ttl)
	}
	if form := getBody(e, formPath("hash", "h", "field", "g")); !strings.Contains(form, "now: expires in") {
		t.Errorf("form does not show the field expiry: %s", form)
	}
	e.confirmOK(t, "h", url.Values{"kind": {"hash-field-ttl"}, "field": {"g"}, "seconds": {""}})
	if ttl := dataDo(t, e.s, "HTTL", "h", "FIELDS", "1", "g"); len(ttl.Elems) != 1 || ttl.Elems[0].Int != -1 {
		t.Fatalf("HTTL after persist = %+v", ttl)
	}
}

// TestEdit_TTLSetBothFieldsAndPastTime checks that seconds and a Unix time
// together are refused, and that a time in the past is flagged as deleting
// the key.
func TestEdit_TTLSetBothFieldsAndPastTime(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SET", "k", "v")
	rec, id := e.saveEdit(t, "k", url.Values{"kind": {"ttl-set"}, "seconds": {"10"}, "at": {"4000000000"}, "oldttl": {"persistent"}})
	if id != "" || rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not both") {
		t.Fatalf("both fields: %d %s", rec.Code, rec.Body)
	}
	rec, id = e.saveEdit(t, "k", url.Values{"kind": {"ttl-set"}, "at": {"1"}, "oldttl": {"persistent"}})
	if id == "" || !strings.Contains(rec.Body.String(), "This deletes the key.") {
		t.Fatalf("past time: %d %s", rec.Code, rec.Body)
	}
	rec, id = e.saveEdit(t, "k", url.Values{"kind": {"ttl-set"}, "at": {"4000000000"}, "oldttl": {"persistent"}})
	if id == "" || strings.Contains(rec.Body.String(), "This deletes the key.") {
		t.Fatalf("future time: %d %s", rec.Code, rec.Body)
	}
}

// TestEdit_ConflictOffersReloadAndCancel checks the Confirm conflict panel
// and the stale-row message of /key/form both offer Reload and Cancel.
func TestEdit_ConflictOffersReloadAndCancel(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "old")
	_, id := e.saveEdit(t, "h", url.Values{"kind": {"hash-set"}, "field": {"f"}, "value": {"new"}, "oldsum": {sumOf("old")}})
	dataDo(t, e.s, "HSET", "h", "f", "theirs")
	reload := `href="/key?k=` + encodeKey("h") + `"`
	rec := e.confirm(t, id)
	if body := rec.Body.String(); rec.Code != http.StatusConflict || !strings.Contains(body, reload) || !strings.Contains(body, "data-edit-cancel") {
		t.Errorf("confirm conflict: %d %s", rec.Code, body)
	}
	dataDo(t, e.s, "HDEL", "h", "f")
	code, body := e.get(formPath("hash", "h", "field", "f"), nil)
	if code != http.StatusConflict || !strings.Contains(body, changedText) || !strings.Contains(body, reload) || !strings.Contains(body, "data-edit-cancel") {
		t.Errorf("stale row: %d %s", code, body)
	}
}

// TestEdit_ErrorRepliesAreFragments checks that the edit routes answer
// server-side failures with a message fragment, and that edit.js swaps every
// 4xx and 5xx of /key/ and /keyspace/flush into the page.
func TestEdit_ErrorRepliesAreFragments(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "RPUSH", "l", "a")
	_, id := e.saveEdit(t, "l", url.Values{"kind": {"list-push"}, "end": {"tail"}, "value": {"b"}})
	// A run that fails after the id is spent.
	e.s.dataMu.Lock()
	e.s.closed = true
	e.s.dataMu.Unlock()
	rec := e.confirm(t, id)
	e.s.dataMu.Lock()
	e.s.closed = false
	e.s.dataMu.Unlock()
	if body := rec.Body.String(); rec.Code != http.StatusInternalServerError || !strings.Contains(body, `class="edit-message"`) ||
		!strings.Contains(body, "may or may not have been applied") {
		t.Errorf("failed confirm: %d %s", rec.Code, body)
	}
	js, err := os.ReadFile("static/edit.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(js)
	if !strings.Contains(src, `"/keyspace/flush"`) || !strings.Contains(src, `"/key/"`) || strings.Contains(src, "< 500") {
		t.Errorf("edit.js does not swap every error of the edit routes:\n%s", src)
	}
}

// TestEdit_RowFormsUseTheUIFont checks the stylesheet gives buttons and
// labels fetched into a monospace row the UI font.
func TestEdit_RowFormsUseTheUIFont(t *testing.T) {
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`\.edit-slot button[^{]*\{[^}]*font-family: var\(--sans\)`).Match(css) {
		t.Error("app.css does not set the UI font on .edit-slot buttons")
	}
}

// TestEdit_AddToDeletedKeyCreatesIt pins the behaviour the guide describes:
// adding a hash field to a key deleted after Save creates the key again with
// just that field, while a list push to a deleted key is a conflict.
func TestEdit_AddToDeletedKeyCreatesIt(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "a", "1")
	_, id := e.saveEdit(t, "h", url.Values{"kind": {"hash-add"}, "field": {"b"}, "value": {"2"}})
	dataDo(t, e.s, "DEL", "h")
	if rec := e.confirm(t, id); rec.Code != http.StatusOK {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body)
	}
	if n := dataDo(t, e.s, "HLEN", "h").Int; n != 1 || hget(t, e.s, "h", "b") != "2" {
		t.Fatalf("HLEN = %d, want the key recreated with b only", n)
	}
	dataDo(t, e.s, "RPUSH", "l", "a")
	_, id = e.saveEdit(t, "l", url.Values{"kind": {"list-push"}, "end": {"tail"}, "value": {"b"}})
	dataDo(t, e.s, "DEL", "l")
	if rec := e.confirm(t, id); rec.Code != http.StatusConflict {
		t.Fatalf("list push to a deleted key: %d %s", rec.Code, rec.Body)
	}
}
