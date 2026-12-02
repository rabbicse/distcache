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

func TestKeyspace_HostilePrefixEscaped(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SET", `<script>x</script>:1`, "v")
	_, body := e.get("/keyspace", nil)
	if strings.Contains(body, "<script>x") {
		t.Fatal("prefix not escaped")
	}
}

func TestKeyspace_DashboardTileLinks(t *testing.T) {
	e := newConsoleEnv(t)
	_, body := e.get("/", nil)
	if !strings.Contains(body, `href="/keyspace"`) {
		t.Fatal("dashboard lacks a keyspace link")
	}
}
