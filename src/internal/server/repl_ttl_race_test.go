// Test of repl-backlog-ttl racing with replicas attaching under concurrent
// writes.

package server_test

import (
	"math/rand"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestBacklogTTL_RaceWithAttach runs writers while the one-second backlog TTL
// expires the stream between short-lived replicas, then checks a real replica
// attached afterwards converges. Run with -race.
func TestBacklogTTL_RaceWithAttach(t *testing.T) {
	_, mAddr := testutil.StartServer(t, nil)
	ctl := testutil.MustDial(t, mAddr)
	mustOK(t, ctl, "CONFIG", "SET", "repl-backlog-ttl", "1")
	stop := time.Now().Add(3 * time.Second)
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		c := testutil.MustDial(t, mAddr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; time.Now().Before(stop); i++ {
				if _, err := c.Do("SET", "k"+strconv.Itoa(w*1000+i%50), strconv.Itoa(i)); err != nil {
					t.Errorf("writer %d: %v", w, err)
					return
				}
			}
		}()
	}
	rng := rand.New(rand.NewSource(1))
	for time.Now().Before(stop) {
		r := recordStream(t, mAddr)
		r.c.Close()
		time.Sleep(time.Duration(rng.Intn(1500)) * time.Millisecond)
	}
	wg.Wait()
	_, rAddr := testutil.StartServer(t, nil)
	rep := testutil.MustDial(t, rAddr)
	replicaOf(t, rep, mAddr)
	// WAIT returns as soon as one replica acknowledges; poll for it with a
	// generous deadline so a slow shared runner does not fail the test.
	deadline := time.Now().Add(30 * time.Second)
	for {
		if got := ctl.DoS("WAIT", "1", "5000"); got == ":1" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("replica never acknowledged")
		}
	}
	want := ctl.DoS("DEBUG", "DIGEST")
	for {
		if got := rep.DoS("DEBUG", "DIGEST"); got == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("digest mismatch: master %s replica %s", want, rep.DoS("DEBUG", "DIGEST"))
		}
		time.Sleep(20 * time.Millisecond)
	}
}
