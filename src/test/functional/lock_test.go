// Functional scenario: a distributed lock. Acquire with SET key token NX PX,
// release with a Lua compare-and-delete script, and verify mutual exclusion
// among concurrent clients plus safe behaviour on expiry.
package functional_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// releaseScript deletes the lock only if it still carries our token.
const releaseScript = `if redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("del", KEYS[1]) else return 0 end`

func TestLock_AcquireReleaseOwnership(t *testing.T) {
	c, addr := newClient(t)
	c2 := testutil.MustDial(t, addr)
	expect(t, c, "+OK", "SET", "lock:r", "tokA", "NX", "PX", "5000")
	expect(t, c2, "(nil)", "SET", "lock:r", "tokB", "NX", "PX", "5000")
	// Someone else cannot release it with the wrong token.
	expect(t, c2, ":0", "EVAL", releaseScript, "1", "lock:r", "tokB")
	expect(t, c, `"tokA"`, "GET", "lock:r")
	expect(t, c, ":1", "EVAL", releaseScript, "1", "lock:r", "tokA")
	expect(t, c2, "+OK", "SET", "lock:r", "tokB", "NX", "PX", "5000")
}

func TestLock_ExpiryHandsOverAndStaleReleaseIsHarmless(t *testing.T) {
	c, addr := newClient(t)
	c2 := testutil.MustDial(t, addr)
	expect(t, c, "+OK", "SET", "lock:r", "old", "NX", "PX", "100")
	waitFor(t, "lock to expire", func() bool { return c2.DoS("SET", "lock:r", "new", "NX", "PX", "5000") == "+OK" })
	// The original holder wakes up late and tries to release: must not steal.
	expect(t, c, ":0", "EVAL", releaseScript, "1", "lock:r", "old")
	expect(t, c, `"new"`, "GET", "lock:r")
}

func TestLock_MutualExclusionUnderContention(t *testing.T) {
	_, addr := newClient(t)
	const clients, rounds = 8, 5
	var inside, maxInside, entered atomic.Int32
	counter := 0 // protected only by the distributed lock
	var wg sync.WaitGroup
	for i := range clients {
		c := testutil.MustDial(t, addr)
		token := "client-" + itoa(i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range rounds {
				for c.DoS("SET", "lock:cs", token, "NX", "PX", "10000") != "+OK" {
					time.Sleep(time.Millisecond)
				}
				n := inside.Add(1)
				for {
					m := maxInside.Load()
					if n <= m || maxInside.CompareAndSwap(m, n) {
						break
					}
				}
				v := counter // non-atomic read-modify-write guarded by the lock
				time.Sleep(time.Millisecond)
				counter = v + 1
				entered.Add(1)
				inside.Add(-1)
				if c.DoS("EVAL", releaseScript, "1", "lock:cs", token) != ":1" {
					t.Errorf("%s failed to release its own lock", token)
				}
			}
		}()
	}
	wg.Wait()
	if maxInside.Load() != 1 {
		t.Fatalf("max concurrent holders = %d, want 1", maxInside.Load())
	}
	if counter != clients*rounds {
		t.Fatalf("counter = %d, want %d (lost update)", counter, clients*rounds)
	}
}
