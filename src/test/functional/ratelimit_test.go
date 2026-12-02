// Functional scenario: API rate limiting. A fixed window (INCR + EXPIRE NX)
// and a sliding window (sorted set inside MULTI/EXEC), both checked under
// concurrent clients that must never be admitted beyond the limit.
package functional_test

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// fixedWindowAllow admits a request if the per-window counter stays within limit.
func fixedWindowAllow(c *testutil.Client, key string, limit int64, windowSec string) bool {
	v, err := c.Do("INCR", key)
	if err != nil {
		return false
	}
	// NX sets the TTL only on the first request of the window.
	c.DoS("EXPIRE", key, windowSec, "NX")
	return v.Int <= limit
}

func TestRateLimit_FixedWindowConcurrent(t *testing.T) {
	c, addr := newClient(t)
	const limit, clients, perClient = 25, 8, 10
	var allowed atomic.Int64
	var wg sync.WaitGroup
	for range clients {
		cc := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range perClient {
				if fixedWindowAllow(cc, "rl:user1", limit, "60") {
					allowed.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if got := allowed.Load(); got != limit {
		t.Fatalf("allowed = %d, want exactly %d", got, limit)
	}
	expect(t, c, `"`+itoa(clients*perClient)+`"`, "GET", "rl:user1")
}

func TestRateLimit_FixedWindowResets(t *testing.T) {
	c, _ := newClient(t)
	for i := 1; i <= 3; i++ {
		if !fixedWindowAllow(c, "rl:w", 3, "100") {
			t.Fatalf("request %d denied", i)
		}
	}
	if fixedWindowAllow(c, "rl:w", 3, "100") {
		t.Fatal("4th request must be denied")
	}
	if ttl := integer(t, c, "TTL", "rl:w"); ttl < 98 {
		t.Fatalf("window TTL = %d; NX must set it once, not refresh it", ttl)
	}
	// A short window: after it lapses the counter starts again.
	fixedWindowAllow(c, "rl:short", 1, "1")
	c.DoS("PEXPIRE", "rl:short", "100")
	waitFor(t, "window to lapse", func() bool { return c.DoS("EXISTS", "rl:short") == ":0" })
	if !fixedWindowAllow(c, "rl:short", 1, "1") {
		t.Fatal("first request of a new window denied")
	}
}

// slidingAllow records the request in a sorted set and reports whether the
// number of requests in the trailing window is within limit. The whole
// bookkeeping step is one MULTI/EXEC; a denied request removes itself.
func slidingAllow(t *testing.T, c *testutil.Client, key string, limit int64, nowMs int64, windowMs int64, member string) bool {
	t.Helper()
	expect(t, c, "+OK", "MULTI")
	expect(t, c, "+QUEUED", "ZREMRANGEBYSCORE", key, "-inf", strconv.FormatInt(nowMs-windowMs, 10))
	expect(t, c, "+QUEUED", "ZADD", key, strconv.FormatInt(nowMs, 10), member)
	expect(t, c, "+QUEUED", "ZCARD", key)
	expect(t, c, "+QUEUED", "PEXPIRE", key, strconv.FormatInt(windowMs, 10))
	v, err := c.Do("EXEC")
	if err != nil || len(v.Elems) != 4 {
		t.Errorf("EXEC = %v err %v", testutil.Render(v, false), err)
		return false
	}
	if v.Elems[2].Int > limit {
		c.DoS("ZREM", key, member)
		return false
	}
	return true
}

func TestRateLimit_SlidingWindowSequential(t *testing.T) {
	c, _ := newClient(t)
	const limit, window = 3, 1000
	for i, at := range []int64{0, 100, 200} {
		if !slidingAllow(t, c, "sw", limit, at, window, "r"+itoa(i)) {
			t.Fatalf("request at t=%d denied", at)
		}
	}
	if slidingAllow(t, c, "sw", limit, 300, window, "r3") {
		t.Fatal("4th request inside the window must be denied")
	}
	expect(t, c, ":3", "ZCARD", "sw") // the denied request removed itself
	// At t=1050 the t=0 request has slid out; one slot is free again.
	if !slidingAllow(t, c, "sw", limit, 1050, window, "r4") {
		t.Fatal("request after the oldest slid out must be allowed")
	}
	if slidingAllow(t, c, "sw", limit, 1060, window, "r5") {
		t.Fatal("window is full again")
	}
}

func TestRateLimit_SlidingWindowConcurrentNeverExceeds(t *testing.T) {
	_, addr := newClient(t)
	const limit, clients, perClient = 20, 8, 15
	now := time.Now().UnixMilli()
	var allowed atomic.Int64
	var wg sync.WaitGroup
	for i := range clients {
		cc := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range perClient {
				// 60s window so nothing slides out during the test.
				if slidingAllow(t, cc, "sw", limit, now, 60000, "c"+itoa(i)+"-"+itoa(j)) {
					allowed.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	got := allowed.Load()
	if got > limit {
		t.Fatalf("allowed %d requests, limit is %d", got, limit)
	}
	if got < 1 {
		t.Fatal("no request was admitted")
	}
	chk := testutil.MustDial(t, addr)
	if n := integer(t, chk, "ZCARD", "sw"); n < got || n > limit {
		t.Fatalf("ZCARD = %d, want between admitted %d and %d", n, got, limit)
	}
}
