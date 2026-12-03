// Tests for the browser session's two server sessions: the data pages (keys,
// key viewers, keyspace, dashboard memory control, Pub/Sub listing and
// publish) run on their own session, so an open console transaction or a
// blocking console command neither breaks them nor receives their commands,
// and both sessions follow the database the browser selected.

package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// countEntries returns how many reply items an EXEC fragment lists.
func countEntries(fragment string) int { return strings.Count(fragment, "<li>") }

func TestDataSession_ConsoleMultiDoesNotLeak(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SET", "foo", "bar")
	e.exec(t, "MULTI")
	if out := e.exec(t, "SET a 1"); !strings.Contains(out, "QUEUED") {
		t.Fatalf("SET in MULTI: %s", out)
	}
	code, body := e.get("/keys", nil)
	if code != http.StatusOK || !strings.Contains(body, encodeKey("foo")) {
		t.Fatalf("/keys during MULTI: status %d body %s", code, body)
	}
	body = e.openKey(t, "foo")
	if strings.Contains(body, "QUEUED") || !strings.Contains(body, "string") {
		t.Fatalf("/key during MULTI: %s", body)
	}
	if code, body = e.get("/keyspace", nil); code != http.StatusOK || strings.Contains(body, "QUEUED") {
		t.Fatalf("/keyspace during MULTI: status %d body %s", code, body)
	}
	if code, body = e.get("/", nil); code != http.StatusOK || strings.Contains(body, "QUEUED") {
		t.Fatalf("dashboard during MULTI: status %d body %s", code, body)
	}
	if code, body = e.get("/pubsub", nil); code != http.StatusOK || strings.Contains(body, "Could not read") {
		t.Fatalf("/pubsub during MULTI: status %d body %s", code, body)
	}
	if out := e.post(t, "/pubsub/publish", url.Values{"channel": {"c"}, "message": {"m"}}).Body.String(); !strings.Contains(out, "data-receivers=\"0\"") {
		t.Fatalf("publish during MULTI: %s", out)
	}
	out := e.exec(t, "EXEC")
	if n := countEntries(out); n != 1 {
		t.Fatalf("EXEC returned %d replies, want only the console's 1: %s", n, out)
	}
	if v, err := e.s.doOK("GET", "a"); err != nil || string(v.Str) != "1" {
		t.Fatalf("GET a after EXEC: %v %q", err, v.Str)
	}
}

func TestDataSession_BlockingConsoleDoesNotBlockPages(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SET", "foo", "bar")
	done := make(chan string, 1)
	go func() {
		rec := e.post(t, "/console/exec", url.Values{"cmd": {"BLPOP nolist 3"}})
		done <- rec.Body.String()
	}()
	// The console holds its lock for the whole BLPOP.
	waitFor(t, "the console BLPOP to start", func() bool {
		if e.s.mu.TryLock() {
			e.s.mu.Unlock()
			return false
		}
		return true
	})
	got := make(chan int, 1)
	go func() {
		code, _ := e.get("/keys", nil)
		got <- code
	}()
	select {
	case code := <-got:
		if code != http.StatusOK {
			t.Fatalf("/keys while the console blocks: status %d", code)
		}
	case <-time.After(time.Second):
		t.Fatal("/keys waited for the blocking console command")
	}
	<-done
}

func TestDataSession_KeyspaceSwitchDuringMultiQueuesNothing(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SELECT", "2")
	e.must(t, "SET", "in2", "v")
	e.must(t, "SELECT", "0")
	e.exec(t, "MULTI")
	e.exec(t, "SET a 1")
	if rec := e.post(t, "/keyspace/db", url.Values{"db": {"2"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /keyspace/db: status %d", rec.Code)
	}
	_, body := e.get("/keyspace", nil)
	if !strings.Contains(body, `<option value="2" selected>`) {
		t.Fatalf("keyspace did not switch to db2: %s", body)
	}
	if !strings.Contains(body, "data-console-db=\"0\"") {
		t.Fatalf("keyspace page does not say the console stayed on db0: %s", body)
	}
	if _, body = e.get("/keys", nil); !strings.Contains(body, encodeKey("in2")) {
		t.Fatalf("/keys is not on db2: %s", body)
	}
	out := e.exec(t, "EXEC")
	if n := countEntries(out); n != 1 {
		t.Fatalf("EXEC returned %d replies, want 1 (no queued SELECT): %s", n, out)
	}
	// The console stayed on db0, where its SET ran.
	if out := e.exec(t, "GET a"); !strings.Contains(out, ">1<") {
		t.Fatalf("console GET a on db0: %s", out)
	}
}

func TestDataSession_DatabaseFollowsBothWays(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SET", "zero", "v")
	e.exec(t, "SELECT 4")
	e.exec(t, "SET four v")
	if _, body := e.get("/keys", nil); !strings.Contains(body, encodeKey("four")) || strings.Contains(body, encodeKey("zero")) {
		t.Fatalf("/keys did not follow the console's SELECT 4: %s", body)
	}
	if rec := e.post(t, "/keyspace/db", url.Values{"db": {"0"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /keyspace/db: status %d", rec.Code)
	}
	if out := e.exec(t, "GET zero"); !strings.Contains(out, ">v<") {
		t.Fatalf("console did not follow the keyspace switch to db0: %s", out)
	}
	if _, body := e.get("/keyspace", nil); strings.Contains(body, "data-console-db") {
		t.Fatalf("keyspace warns about the console although both are on db0: %s", body)
	}
}

func TestDataSession_ClosedWithBrowserSession(t *testing.T) {
	e := newConsoleEnv(t)
	// A subscription makes the data session's lifetime visible in NUMSUB.
	if _, err := e.s.data.Exec("SUBSCRIBE", "probe"); err != nil {
		t.Fatal(err)
	}
	if n := numSub(t, e, "probe"); n != 1 {
		t.Fatalf("NUMSUB probe = %d, want 1", n)
	}
	e.c.deleteSession(e.s.id)
	if n := numSub(t, e, "probe"); n != 0 {
		t.Fatalf("NUMSUB probe = %d after the browser session ended, want 0", n)
	}
}

// A SELECT queued inside a console MULTI never ran, so it must not move the
// data pages' database, neither when queued nor after DISCARD.
func TestDataSession_QueuedSelectKeepsSelection(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SELECT", "2")
	e.must(t, "SET", "in2", "v")
	e.must(t, "SELECT", "0")
	e.exec(t, "MULTI")
	if rec := e.post(t, "/keyspace/db", url.Values{"db": {"2"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /keyspace/db: status %d", rec.Code)
	}
	if out := e.exec(t, "SELECT 5"); !strings.Contains(out, "QUEUED") {
		t.Fatalf("SELECT 5 was not queued: %s", out)
	}
	wantDB2 := func(when string) {
		t.Helper()
		if _, body := e.get("/keyspace", nil); !strings.Contains(body, `<option value="2" selected>`) {
			t.Fatalf("keyspace left db2 %s: %s", when, body)
		}
		if got := e.s.data.DB(); got != 2 {
			t.Fatalf("data session on db%d %s, want db2", got, when)
		}
	}
	wantDB2("after the queued SELECT")
	e.exec(t, "DISCARD")
	wantDB2("after DISCARD")
}

// A SELECT the console runs outside MULTI moves the data pages along.
func TestDataSession_PlainSelectMovesDataPages(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SELECT", "3")
	e.must(t, "SET", "in3", "v")
	e.must(t, "SELECT", "0")
	e.exec(t, "SELECT 3")
	if _, body := e.get("/keyspace", nil); !strings.Contains(body, `<option value="3" selected>`) {
		t.Fatalf("keyspace did not follow SELECT 3: %s", body)
	}
	if got := e.s.data.DB(); got != 3 {
		t.Fatalf("data session on db%d, want db3", got)
	}
}
