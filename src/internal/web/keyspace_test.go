// Tests for the keyspace overview page and its sampler: exact figures for a
// small database, bounded estimated sampling for a large one, vanishing keys,
// the database selector and the links from bars to the key browser.

package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// seedStrings stores n string keys named prefix+i, many per MSET call.
func (e *consoleEnv) seedStrings(t *testing.T, prefix string, n int) {
	t.Helper()
	for lo := 0; lo < n; lo += 1000 {
		args := []string{"MSET"}
		for i := lo; i < min(lo+1000, n); i++ {
			args = append(args, prefix+strconv.Itoa(i), "v")
		}
		e.must(t, args...)
	}
}

// TestKeyspace_ExactForSmallDB checks the exact type, memory, prefix and
// expiry figures of a small database.
func TestKeyspace_ExactForSmallDB(t *testing.T) {
	e := newConsoleEnv(t)
	e.seedStrings(t, "user:", 40)
	for i := range 30 {
		k := "session:" + strconv.Itoa(i)
		e.must(t, "HSET", k, "f", "v")
		if i < 20 {
			e.must(t, "EXPIRE", k, "30")
		}
	}
	for i := range 10 {
		e.must(t, "ZADD", "z"+strconv.Itoa(i), "1", "m")
	}
	smp, err := sampleKeyspace(e.s, keyspaceMaxKeys, keyspaceBudget, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if smp.Estimated || smp.Sampled != 80 || smp.DBSize != 80 {
		t.Fatalf("sample = %+v", smp)
	}
	if smp.ByType["string"].Keys != 40 || smp.ByType["hash"].Keys != 30 || smp.ByType["zset"].Keys != 10 {
		t.Fatalf("by type = %+v", smp.ByType)
	}
	if smp.Expiry[1] != 20 || smp.Expiry[0] != 60 {
		t.Fatalf("expiry = %v", smp.Expiry)
	}
	code, body := e.get("/keyspace", nil)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	for _, want := range []string{`data-chart="keyspace-types"`, `data-chart="keyspace-memory"`, `data-chart="keyspace-prefixes"`, `data-chart="keyspace-expiry"`, ">user<", ">session<", "(no prefix)", "&lt; 1 min: 20 keys", "Sampled 80 of 80"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "estimate") {
		t.Error("exact page shows an estimate mark")
	}
}

// TestKeyspace_SamplesLargeDB checks that a large database is sampled quickly
// and marked as an estimate.
func TestKeyspace_SamplesLargeDB(t *testing.T) {
	e := newConsoleEnv(t)
	e.seedStrings(t, "big:", 50000)
	start := time.Now()
	code, body := e.get("/keyspace", nil)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("page took %v", d)
	}
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	i := strings.Index(body, "Sampled ")
	if i < 0 {
		t.Fatal("page lacks the sampled note")
	}
	var n, m int
	if _, err := fmtSscan(body[i:], &n, &m); err != nil || n > 10000 || n == 0 || m != 50000 {
		t.Fatalf("note %q: n=%d m=%d err=%v", body[i:i+40], n, m, err)
	}
	if !strings.Contains(body, "(estimate)") {
		t.Error("no estimate marks")
	}
}

// fmtSscan parses "Sampled N of M" at the start of s.
func fmtSscan(s string, n, m *int) (int, error) {
	f := strings.Fields(s)
	if len(f) < 4 {
		return 0, http.ErrNotSupported
	}
	var err error
	if *n, err = strconv.Atoi(f[1]); err != nil {
		return 0, err
	}
	if *m, err = strconv.Atoi(f[3]); err != nil {
		return 0, err
	}
	return 2, nil
}

// TestKeyspace_VanishingKeysSkipped checks that keys deleted while sampling
// are skipped.
func TestKeyspace_VanishingKeysSkipped(t *testing.T) {
	e := newConsoleEnv(t)
	e.seedStrings(t, "v:", 100)
	keyspaceAfterScan = func(keys []string) {
		for i, k := range keys {
			if i%10 == 0 {
				e.must(t, "DEL", k)
			}
		}
	}
	t.Cleanup(func() { keyspaceAfterScan = nil })
	smp, err := sampleKeyspace(e.s, keyspaceMaxKeys, keyspaceBudget, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	left, err := e.s.doOK("DBSIZE")
	if err != nil {
		t.Fatal(err)
	}
	if smp.Sampled != left.Int || smp.Sampled >= 100 || smp.Sampled == 0 {
		t.Fatalf("sampled %d, live keys %d", smp.Sampled, left.Int)
	}
}

// TestKeyspace_DatabaseSelector checks the database selector lists databases
// with keys and switches the browser's database.
func TestKeyspace_DatabaseSelector(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SELECT", "3")
	e.seedStrings(t, "other:", 5)
	e.must(t, "SELECT", "0")
	_, body := e.get("/keyspace", nil)
	if !strings.Contains(body, "is empty") || !strings.Contains(body, `<option value="3">db3 (5 keys)</option>`) {
		t.Fatalf("db 0 view: %s", body)
	}
	if rec := e.post(t, "/keyspace/db", url.Values{"db": {"3"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST status %d", rec.Code)
	}
	_, body = e.get("/keyspace", nil)
	if strings.Contains(body, "is empty") || !strings.Contains(body, ">other<") {
		t.Fatalf("db 3 view: %s", body)
	}
	if rec := e.post(t, "/keyspace/db", url.Values{"db": {"999"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad db: status %d", rec.Code)
	}
}

// TestKeyspace_PerDatabaseCounts checks the keys-per-database chart.
func TestKeyspace_PerDatabaseCounts(t *testing.T) {
	e := newConsoleEnv(t)
	e.seedStrings(t, "a:", 3)
	_, body := e.get("/keyspace", nil)
	if strings.Contains(body, `data-chart="keyspace-dbs"`) {
		t.Fatal("one database shows the per-database chart")
	}
	e.must(t, "SELECT", "2")
	e.seedStrings(t, "b:", 4)
	e.must(t, "SELECT", "0")
	_, body = e.get("/keyspace", nil)
	i := strings.Index(body, `data-chart="keyspace-dbs"`)
	if i < 0 {
		t.Fatal("no per-database chart")
	}
	if n := strings.Count(body[i:strings.Index(body[i:], "</svg>")+i], "<rect"); n != 2 {
		t.Fatalf("got %d bars, want 2", n)
	}
}

// TestKeyspace_BarsLinkToBrowser checks that the chart segments link to the
// filtered key browser.
func TestKeyspace_BarsLinkToBrowser(t *testing.T) {
	e := newConsoleEnv(t)
	e.seedStrings(t, "user:", 3)
	e.must(t, "HSET", "h", "f", "v")
	_, body := e.get("/keyspace", nil)
	for _, want := range []string{`href="/keys?pattern=user%3A%2A"`, `href="/keys?type=hash"`, `href="/keys?type=string"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks link %s", want)
		}
	}
}

// TestKeyspace_HostilePrefixEscaped checks that a key prefix with markup is
// escaped.
func TestKeyspace_HostilePrefixEscaped(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SET", `<script>x</script>:1`, "v")
	_, body := e.get("/keyspace", nil)
	if strings.Contains(body, "<script>x") {
		t.Fatal("prefix not escaped")
	}
}

// TestKeyspace_DashboardTileLinks checks that the dashboard links to the
// keyspace page.
func TestKeyspace_DashboardTileLinks(t *testing.T) {
	e := newConsoleEnv(t)
	_, body := e.get("/", nil)
	if !strings.Contains(body, `href="/keyspace"`) {
		t.Fatal("dashboard lacks a keyspace link")
	}
}

// flushForm is the keyspace page's flush form for kind in database db.
func flushForm(kind, db, typed string) url.Values {
	return url.Values{"kind": {kind}, "db": {db}, "typed": {typed}}
}

// TestKeyspace_FlushFlow drives FLUSHDB and FLUSHALL: the typed confirmation,
// the panel, single-use ids, other databases kept, and refusal of a database
// the server lacks.
func TestKeyspace_FlushFlow(t *testing.T) {
	e := newConsoleEnv(t)
	e.seedStrings(t, "a:", 12)
	e.must(t, "SELECT", "3")
	e.seedStrings(t, "b:", 12)
	e.must(t, "SELECT", "0")
	dataDo(t, e.s, "SELECT", "5")
	e.seedStrings(t, "c:", 16)
	dataDo(t, e.s, "SELECT", "0")
	_, body := e.get("/keyspace", nil)
	if !strings.Contains(body, `hx-post="/keyspace/flush"`) {
		t.Fatal("keyspace page has no flush form")
	}

	// A wrong name is refused and runs nothing.
	rec := e.post(t, "/keyspace/flush", flushForm("flushdb", "3", "db2"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "type db3 to confirm") {
		t.Fatalf("wrong name: %d %s", rec.Code, rec.Body.String())
	}

	rec = e.post(t, "/keyspace/flush", flushForm("flushdb", "3", "db3"))
	out := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(out, "Removes 12 keys in db3") || !strings.Contains(out, "FLUSHDB") {
		t.Fatalf("flushdb panel: %d %s", rec.Code, out)
	}
	if strings.Contains(out, "Open in console") || strings.Contains(out, "Runs as one transaction") {
		t.Error("flush panel has a console link or transaction note")
	}
	if !strings.Contains(out, "This will run in db 3:") {
		t.Errorf("flush panel does not name the database: %s", out)
	}
	m := confirmIDRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatal("no confirm id")
	}
	if rec := e.confirm(t, m[1]); rec.Code != http.StatusOK {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.confirm(t, m[1]); rec.Code != http.StatusGone || !strings.Contains(rec.Body.String(), expiredEditText) {
		t.Errorf("second confirm: %d %s", rec.Code, rec.Body.String())
	}
	if n := dataDo(t, e.s, "DBSIZE"); n.Int != 12 {
		t.Errorf("db0 size = %d, want 12 (browser db untouched)", n.Int)
	}
	dataDo(t, e.s, "SELECT", "5")
	if n := dataDo(t, e.s, "DBSIZE"); n.Int != 16 {
		t.Errorf("db5 size = %d, want 16 (other databases untouched)", n.Int)
	}
	dataDo(t, e.s, "SELECT", "0")
	if got := int(e.s.selectedDB.Load()); got != 0 {
		t.Errorf("selected db = %d, want 0", got)
	}
	dataDo(t, e.s, "SELECT", "3")
	if n := dataDo(t, e.s, "DBSIZE"); n.Int != 0 {
		t.Errorf("db3 size = %d, want 0", n.Int)
	}
	dataDo(t, e.s, "SELECT", "0")

	// A database the server does not have is refused at Save.
	for _, kind := range []string{"flushdb", "flushall"} {
		typed := map[string]string{"flushdb": "db16", "flushall": "all"}[kind]
		rec := e.post(t, "/keyspace/flush", flushForm(kind, "16", typed))
		if body := rec.Body.String(); rec.Code != http.StatusBadRequest || !strings.Contains(body, "There is no db16") || !strings.Contains(body, `class="edit-message"`) {
			t.Errorf("%s db16: %d %s", kind, rec.Code, body)
		}
	}

	// FLUSHALL: the panel counts keys and databases; confirm empties all.
	if rec := e.post(t, "/keyspace/flush", flushForm("flushall", "0", "db0")); rec.Code != http.StatusBadRequest {
		t.Fatalf("flushall wrong name: %d", rec.Code)
	}
	rec = e.post(t, "/keyspace/flush", flushForm("flushall", "0", "all"))
	out = rec.Body.String()
	if !strings.Contains(out, "Removes 28 keys in 2 databases") {
		t.Fatalf("flushall panel: %s", out)
	}
	m = confirmIDRe.FindStringSubmatch(out)
	if rec := e.confirm(t, m[1]); rec.Code != http.StatusOK {
		t.Fatalf("confirm all: %d %s", rec.Code, rec.Body.String())
	}
	if n := dataDo(t, e.s, "DBSIZE"); n.Int != 0 {
		t.Errorf("db0 size after flushall = %d", n.Int)
	}
}
