// Functional scenario: optimistic locking with WATCH/MULTI/EXEC. Concurrent
// clients transfer money between two balances with check-and-set retries; the
// total must be conserved and EXEC must return nil when a watched key moved.
package functional_test

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

func TestOptimistic_ExecNilOnConflict(t *testing.T) {
	c1, addr := newClient(t)
	c2 := testutil.MustDial(t, addr)
	c1.DoS("SET", "bal", "100")
	expect(t, c1, "+OK", "WATCH", "bal")
	expect(t, c2, "+OK", "SET", "bal", "999") // another client touches it
	expect(t, c1, "+OK", "MULTI")
	expect(t, c1, "+QUEUED", "SET", "bal", "0")
	expect(t, c1, "(nil-array)", "EXEC")
	expect(t, c1, `"999"`, "GET", "bal")

	// Without interference the transaction applies and returns each reply.
	expect(t, c1, "+OK", "WATCH", "bal")
	expect(t, c1, "+OK", "MULTI")
	expect(t, c1, "+QUEUED", "INCR", "bal")
	expect(t, c1, "+QUEUED", "GET", "bal")
	expect(t, c1, `*[:1000, "1000"]`, "EXEC")
	// UNWATCH / DISCARD leave nothing behind.
	expect(t, c1, "+OK", "WATCH", "bal")
	expect(t, c1, "+OK", "UNWATCH")
	c2.DoS("SET", "bal", "1")
	expect(t, c1, "+OK", "MULTI")
	expect(t, c1, "+QUEUED", "INCR", "bal")
	expect(t, c1, "*[:2]", "EXEC")
}

func TestOptimistic_WatchedKeyExpiryOrDeleteAborts(t *testing.T) {
	c1, addr := newClient(t)
	c2 := testutil.MustDial(t, addr)
	c1.DoS("SET", "k", "v")
	expect(t, c1, "+OK", "WATCH", "k")
	c2.DoS("DEL", "k")
	expect(t, c1, "+OK", "MULTI")
	expect(t, c1, "+QUEUED", "SET", "k", "new")
	expect(t, c1, "(nil-array)", "EXEC")
	expect(t, c1, "(nil)", "GET", "k")
}

func TestOptimistic_ConcurrentTransfersConserveTotal(t *testing.T) {
	c, addr := newClient(t)
	const start, workers, transfers = 1000, 8, 20
	c.DoS("MSET", "acct:a", itoa(start), "acct:b", itoa(start))
	var retries atomic.Int64
	var wg sync.WaitGroup
	for w := range workers {
		cc := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			from, to := "acct:a", "acct:b"
			if w%2 == 1 {
				from, to = to, from
			}
			for i := range transfers {
				amount := int64(1 + (w+i)%7)
				for {
					if cc.DoS("WATCH", from, to) != "+OK" {
						t.Error("WATCH failed")
						return
					}
					fb, _ := cc.Do("GET", from)
					tb, _ := cc.Do("GET", to)
					f, _ := strconv.ParseInt(string(fb.Str), 10, 64)
					tt, _ := strconv.ParseInt(string(tb.Str), 10, 64)
					cc.DoS("MULTI")
					cc.DoS("SET", from, strconv.FormatInt(f-amount, 10))
					cc.DoS("SET", to, strconv.FormatInt(tt+amount, 10))
					v, err := cc.Do("EXEC")
					if err != nil {
						t.Errorf("EXEC: %v", err)
						return
					}
					if !v.Null {
						break
					}
					retries.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	a := integer(t, c, "INCRBY", "acct:a", "0")
	b := integer(t, c, "INCRBY", "acct:b", "0")
	if a+b != 2*start {
		t.Fatalf("total = %d (a=%d b=%d), want %d; retries=%d", a+b, a, b, 2*start, retries.Load())
	}
	// Workers move equal amounts in both directions except for the pattern
	// below, so also verify the net flow exactly.
	var net int64
	for w := range workers {
		for i := range transfers {
			amt := int64(1 + (w+i)%7)
			if w%2 == 0 {
				net -= amt
			} else {
				net += amt
			}
		}
	}
	if a != start+net {
		t.Fatalf("acct:a = %d, want %d (every transfer applied exactly once)", a, start+net)
	}
}
