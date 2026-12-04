// Tests that an edit runs in the database its page showed: every form and
// form URL carries db, Save refuses a form from another database than the
// browser now selects, and Confirm runs and re-renders in the plan's database.

package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// selectDB switches the browser session's database as the keyspace selector
// does.
func (e *consoleEnv) selectDB(t *testing.T, db string) {
	t.Helper()
	if rec := e.post(t, "/keyspace/db", url.Values{"db": {db}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /keyspace/db %s: status %d", db, rec.Code)
	}
}

// TestEditDB_PageFormsCarryDB checks that the key page's forms and form URLs
// name the database the page shows.
func TestEditDB_PageFormsCarryDB(t *testing.T) {
	e := newConsoleEnv(t)
	e.selectDB(t, "2")
	dataDo(t, e.s, "HSET", "h", "f", "v")
	page := getBody(e, "/key?k="+encodeKey("h"))
	if n := strings.Count(page, `name="db" value="2"`); n < 5 {
		t.Errorf("key page has %d db fields for db2, want one per form: %s", n, page)
	}
	if strings.Contains(page, `name="db" value="0"`) {
		t.Error("key page in db2 has a form for db0")
	}
	for _, want := range []string{"/key/form?db=2&amp;", "/key/whole?k=" + encodeKey("h") + "&amp;db=2"} {
		if !strings.Contains(page, want) {
			t.Errorf("key page lacks %q", want)
		}
	}
	form := getBody(e, formURL("hash", "h", 2, "field", "f"))
	if n := strings.Count(form, `name="db" value="2"`); n != 4 {
		t.Errorf("hash form has %d db fields, want 4 (value, delete, rename, expiry): %s", n, form)
	}
	if body := getBody(e, "/keys/new"); !strings.Contains(body, `name="db" value="2"`) {
		t.Error("new-key form lacks the db field")
	}
}

// TestEditDB_ReadsUseTheURLDatabase checks that /key/form, /key/whole and
// /key/find read in the db they are given, not the selected one, and refuse
// a request without one.
func TestEditDB_ReadsUseTheURLDatabase(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "zero")
	e.selectDB(t, "2")
	dataDo(t, e.s, "HSET", "h", "f", "two")
	e.selectDB(t, "0")
	if body := getBody(e, formURL("hash", "h", 2, "field", "f")); !strings.Contains(body, "two</textarea>") {
		t.Errorf("form for db2 read: %s", body)
	}
	if body := getBody(e, "/key/whole?db=2&k="+encodeKey("h")); !strings.Contains(body, "two") || strings.Contains(body, "zero") {
		t.Errorf("whole editor for db2 read: %s", body)
	}
	if body := getBody(e, "/key/find?db=2&k="+encodeKey("h")+"&name=f"); !strings.Contains(body, "two") {
		t.Errorf("find in db2 read: %s", body)
	}
	for _, path := range []string{"/key/form?kind=hash&field=f&k=" + encodeKey("h"), "/key/whole?k=" + encodeKey("h"),
		"/key/find?name=f&k=" + encodeKey("h"), "/key/whole?db=x&k=" + encodeKey("h")} {
		if code, body := e.get(path, nil); code != http.StatusBadRequest || !strings.Contains(body, invalidDBText) {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	if got := int(e.s.selectedDB.Load()); got != 0 {
		t.Errorf("selected db = %d after reads in db2, want 0", got)
	}
}

// TestEditDB_SaveRefusesAnotherDatabase is the review's scenario: the page
// was opened in db0, the session switched to db2 where a same-typed k
// exists, and Save of a delete must not touch db2's k.
func TestEditDB_SaveRefusesAnotherDatabase(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SET", "k", "zero")
	page := getBody(e, "/key?k="+encodeKey("k"))
	if !strings.Contains(page, `value="delete"`) || !strings.Contains(page, `name="db" value="0"`) {
		t.Fatalf("db0 key page lacks the delete form: %s", page)
	}
	e.selectDB(t, "2")
	dataDo(t, e.s, "SET", "k", "two")
	rec, id := e.saveEdit(t, "k", url.Values{"kind": {"delete"}, "oldtype": {"string"}, "db": {"0"}})
	body := rec.Body.String()
	if id != "" || rec.Code != http.StatusConflict || !strings.Contains(body, changedText) {
		t.Fatalf("save from db0 while on db2: %d %s", rec.Code, body)
	}
	if !strings.Contains(body, `href="/key?k=`+encodeKey("k")+`"`) || !strings.Contains(body, "data-edit-cancel") {
		t.Errorf("conflict lacks Reload and Cancel: %s", body)
	}
	if got := string(dataDo(t, e.s, "GET", "k").Str); got != "two" {
		t.Fatalf("db2 k = %q, want it untouched", got)
	}
	e.selectDB(t, "0")
	if got := string(dataDo(t, e.s, "GET", "k").Str); got != "zero" {
		t.Fatalf("db0 k = %q, want it untouched", got)
	}
	form := url.Values{"kind": {"delete"}, "oldtype": {"string"}, "k": {encodeKey("k")}}
	if rec := e.post(t, "/key/edit", form); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), invalidDBText) {
		t.Errorf("save without db: %d %s", rec.Code, rec.Body)
	}
}

// TestEditDB_ConfirmRunsInThePlanDatabase checks that a plan saved in db0
// runs and re-renders in db0 even when the browser switches to db2 before
// Confirm, and that the confirm panel names the database.
func TestEditDB_ConfirmRunsInThePlanDatabase(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "old")
	e.selectDB(t, "2")
	dataDo(t, e.s, "HSET", "h", "f", "other")
	e.selectDB(t, "0")
	rec, id := e.saveEdit(t, "h", url.Values{"kind": {"hash-set"}, "field": {"f"}, "value": {"new"}, "oldsum": {sumOf("old")}})
	if id == "" || !strings.Contains(rec.Body.String(), "This will run in db 0:") {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	e.selectDB(t, "2")
	rec = e.confirm(t, id)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "new") || strings.Contains(body, "other") {
		t.Fatalf("confirm should re-render db0's key: %d %s", rec.Code, body)
	}
	if !strings.Contains(body, `name="db" value="0"`) {
		t.Error("re-rendered key page lost its database")
	}
	if got := hget(t, e.s, "h", "f"); got != "other" {
		t.Fatalf("db2 f = %q, want untouched", got)
	}
	if got := int(e.s.selectedDB.Load()); got != 2 {
		t.Errorf("selected db = %d, want 2", got)
	}
	e.selectDB(t, "0")
	if got := hget(t, e.s, "h", "f"); got != "new" {
		t.Fatalf("db0 f = %q, want new", got)
	}
}

// TestEditDB_FailedRestoreKeepsSelection checks that when the data session
// cannot return to the browser's database after a run, the failure is
// logged and the selection is not moved to the plan's database.
func TestEditDB_FailedRestoreKeepsSelection(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "old")
	// A selection the server refuses makes the return SELECT fail.
	e.s.selectedDB.Store(99)
	defer e.s.selectedDB.Store(0)
	res, err := e.s.runPlan(pendingPlan{plan: hashSetPlan(t, "old", "new"), db: 0})
	if err != nil || res.Conflict || res.ServerErr != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := int(e.s.selectedDB.Load()); got != 99 {
		t.Errorf("selected db = %d, want it kept at 99", got)
	}
	if !strings.Contains(e.lb.String(), "could not return to the selected database") {
		t.Errorf("restore failure not logged: %s", e.lb.String())
	}
	e.s.selectedDB.Store(0)
	if got := hget(t, e.s, "h", "f"); got != "new" {
		t.Fatalf("f = %q", got)
	}
}
