// INFO reports exact totals of the striped counters (stripes.go): clients
// on many stripes, then CONFIG RESETSTAT.

package server_test

import (
	"strconv"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestStripedStats_InfoTotals runs commands from more clients than there
// are stripes and checks INFO's command, hit and miss totals and the
// per-command call counts exactly.
func TestStripedStats_InfoTotals(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	if got := admin.DoS("CONFIG", "RESETSTAT"); got != "+OK" {
		t.Fatalf("CONFIG RESETSTAT = %s", got)
	}
	const clients = 70 // more than the 64 stripes
	for i := range clients {
		c := testutil.MustDial(t, addr)
		k := "k" + strconv.Itoa(i)
		if got := c.DoS("SET", k, "v"); got != "+OK" {
			t.Fatalf("SET = %s", got)
		}
		if got := c.DoS("GET", k); got != `"v"` {
			t.Fatalf("GET = %s", got)
		}
		if got := c.DoS("GET", "missing"); got != "(nil)" {
			t.Fatalf("GET missing = %s", got)
		}
	}
	// CONFIG RESETSTAT counts itself once it has run.
	if got := infoInt(t, admin, "stats", "total_commands_processed"); got != 1+3*clients {
		t.Errorf("total_commands_processed = %d, want %d", got, 1+3*clients)
	}
	if got := infoInt(t, admin, "stats", "keyspace_hits"); got != clients {
		t.Errorf("keyspace_hits = %d, want %d", got, clients)
	}
	if got := infoInt(t, admin, "stats", "keyspace_misses"); got != clients {
		t.Errorf("keyspace_misses = %d, want %d", got, clients)
	}
	if got := infoInt(t, admin, "stats", "total_net_input_bytes"); got <= 0 {
		t.Errorf("total_net_input_bytes = %d, want > 0", got)
	}
	v, err := admin.Do("INFO", "commandstats")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"cmdstat_get:calls=" + strconv.Itoa(2*clients) + ",",
		"cmdstat_set:calls=" + strconv.Itoa(clients) + ","} {
		if !containsLine(string(v.Str), want) {
			t.Errorf("INFO commandstats has no line starting %q:\n%s", want, v.Str)
		}
	}
	if got := admin.DoS("CONFIG", "RESETSTAT"); got != "+OK" {
		t.Fatalf("CONFIG RESETSTAT = %s", got)
	}
	if got := infoInt(t, admin, "stats", "keyspace_hits"); got != 0 {
		t.Errorf("keyspace_hits after RESETSTAT = %d, want 0", got)
	}
	// RESETSTAT and the INFO above have run since the reset.
	if got := infoInt(t, admin, "stats", "total_commands_processed"); got != 2 {
		t.Errorf("total_commands_processed after RESETSTAT = %d, want 2", got)
	}
}

// containsLine reports whether some line of info starts with prefix.
func containsLine(info, prefix string) bool {
	for i := 0; i < len(info); {
		end := i
		for end < len(info) && info[end] != '\n' {
			end++
		}
		line := info[i:end]
		if len(line) >= len(prefix) && line[:len(prefix)] == prefix {
			return true
		}
		i = end + 1
	}
	return false
}
