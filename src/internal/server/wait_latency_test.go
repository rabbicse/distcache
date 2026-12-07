// Tests that WAIT returns as soon as the replicas acknowledge, instead of on
// a polling tick.

package server_test

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestWait_ReturnsOnAck runs SET then WAIT 1 0 against a master with one
// replica. Every WAIT must count the replica; without the race detector the
// median WAIT must also stay under 2.5 ms, below the 5 ms polling interval
// WAIT used to sleep between ack checks.
func TestWait_ReturnsOnAck(t *testing.T) {
	_, mAddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, mAddr)
	_, rAddr := testutil.StartServer(t, nil)
	r := testutil.MustDial(t, rAddr)
	replicaOf(t, r, mAddr)
	waitInfoField(t, r, "replication", "master_link_status:up")

	const rounds = 60
	lat := make([]time.Duration, 0, rounds)
	for i := 0; i < rounds; i++ {
		if got := m.DoS("SET", "k"+strconv.Itoa(i), "v"); got != "+OK" {
			t.Fatalf("SET: %s", got)
		}
		t0 := time.Now()
		if got := m.DoS("WAIT", "1", "0"); got != ":1" {
			t.Fatalf("WAIT 1 0 round %d = %s, want :1", i, got)
		}
		lat = append(lat, time.Since(t0))
	}
	if raceEnabled {
		return
	}
	slices.Sort(lat)
	if med := lat[rounds/2]; med > 2500*time.Microsecond {
		t.Fatalf("median WAIT latency %v over %d rounds, want at most 2.5ms (max %v)", med, rounds, lat[rounds-1])
	}
}
