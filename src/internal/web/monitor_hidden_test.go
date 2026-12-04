// Tests that the console's own reads stay out of MONITOR while what people do
// through it shows, and that sessions record the browser's address.

package web

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
)

// drainMonitor reads every MONITOR line the session has pending.
func drainMonitor(t *testing.T, mon *server.Session) []string {
	t.Helper()
	var lines []string
	for {
		v, err := mon.ReadPush(100 * time.Millisecond)
		if err != nil {
			return lines
		}
		lines = append(lines, string(v.Str))
	}
}

// TestMonitorHidden_ConsoleTraffic checks that key page, keyspace, sampler
// style reads stay out of MONITOR, while the Console page, an edit and a
// publish show.
func TestMonitorHidden_ConsoleTraffic(t *testing.T) {
	e := newConsoleEnv(t)
	mon := e.srv.NewSession()
	t.Cleanup(mon.Close)
	if v, err := mon.Exec("MONITOR"); err != nil || v.Type == '-' {
		t.Fatalf("MONITOR: %v %v", v, err)
	}
	e.must(t, "HSET", "k", "f", "old")

	if code, _ := e.get("/key?k="+encodeKey("k")+"&db=0", nil); code != 200 {
		t.Fatalf("key page: %d", code)
	}
	if code, _ := e.get("/keyspace", nil); code != 200 {
		t.Fatalf("keyspace: %d", code)
	}
	hs := e.c.newHiddenSession()
	_, _ = hs.Exec("INFO")
	_, _ = hs.Exec("TYPE", "k")
	hs.Close()
	e.exec(t, "SET typed 1")
	e.confirmOK(t, "k", url.Values{"kind": {"hash-set"}, "field": {"f"}, "value": {"new"}, "oldsum": {sumOf("old")}})
	e.post(t, "/pubsub/publish", url.Values{"channel": {"c"}, "message": {"m"}})

	all := strings.Join(drainMonitor(t, mon), "\n")
	for _, want := range []string{`"SET" "typed" "1"`, `"MULTI"`, `"HSET" "k"`, `"EXEC"`, `"PUBLISH" "c" "m"`} {
		if !strings.Contains(all, want) {
			t.Errorf("monitor lacks %s:\n%s", want, all)
		}
	}
	for _, bad := range []string{`"TYPE"`, `"SCAN"`, `"INFO"`, `"HGETALL"`, `"HSCAN"`, `"COMMAND"`, `"SELECT"`} {
		if strings.Contains(all, bad) {
			t.Errorf("monitor shows console read %s:\n%s", bad, all)
		}
	}
}

// TestSession_RecordsIP checks that a login records the browser's address.
func TestSession_RecordsIP(t *testing.T) {
	e := newConsoleEnv(t)
	if e.s.ip != "192.0.2.1" { // httptest's default remote address
		t.Fatalf("session ip = %q, want 192.0.2.1", e.s.ip)
	}
}
