// Tests for REPLICAOF edge cases around the replica link: concurrent
// REPLICAOF NO ONE must promote only once.
package server_test

import (
	"sync"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestConcurrentReplicaofNoOnePromotesOnce checks that racing REPLICAOF NO
// ONE commands promote once: replid2 stays the former master's id instead of
// becoming the first promotion's id.
func TestConcurrentReplicaofNoOnePromotesOnce(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	// The applier sleeps in the master's DEBUG SLEEP, so every promotion
	// below waits on the old link together.
	replicaOf(t, c, startSwitchSource(t, switchStream(1000)))
	waitApplying(t, c)
	id := infoStr(t, c, "replication", "master_replid")
	const n = 8
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		cl := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := cl.DoS("REPLICAOF", "NO", "ONE"); got != "+OK" {
				t.Errorf("REPLICAOF NO ONE: got %s, want +OK", got)
			}
		}()
	}
	wg.Wait()
	if got := infoStr(t, c, "replication", "master_replid2"); got != id {
		t.Fatalf("master_replid2 %s, want the former master's %s (promoted twice)", got, id)
	}
}
