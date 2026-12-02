// Functional scenario: counters and unique visitors. INCRBY/DECRBY page
// counters, SETBIT/BITCOUNT/BITOP daily-active-user bitmaps and PFADD/PFCOUNT
// approximate unique counts within the HyperLogLog error bound.
package functional_test

import (
	"sync"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

func TestCounters_IncrDecr(t *testing.T) {
	c, addr := newClient(t)
	expect(t, c, ":5", "INCRBY", "stock", "5")
	expect(t, c, ":2", "DECRBY", "stock", "3")
	expect(t, c, ":1", "DECR", "stock")
	expect(t, c, `"1.5"`, "INCRBYFLOAT", "price", "1.5")
	c.DoS("SET", "text", "abc")
	if got := c.DoS("INCR", "text"); got != "-ERR value is not an integer or out of range" {
		t.Fatalf("INCR text = %s", got)
	}
	// Concurrent increments are never lost.
	var wg sync.WaitGroup
	for range 8 {
		cc := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				cc.DoS("INCR", "hits")
			}
		}()
	}
	wg.Wait()
	expect(t, c, `"800"`, "GET", "hits")
}

func TestCounters_DailyActiveUsersBitmap(t *testing.T) {
	c, _ := newClient(t)
	monday := []int{1, 2, 3, 5, 8, 13, 1000}
	tuesday := []int{2, 3, 4, 8, 21, 1000, 5000}
	for _, u := range monday {
		expect(t, c, ":0", "SETBIT", "dau:mon", itoa(u), "1")
	}
	for _, u := range tuesday {
		c.DoS("SETBIT", "dau:tue", itoa(u), "1")
	}
	expect(t, c, ":1", "SETBIT", "dau:mon", "1", "1") // returns the previous bit
	expect(t, c, ":7", "BITCOUNT", "dau:mon")
	expect(t, c, ":1", "GETBIT", "dau:mon", "13")
	expect(t, c, ":0", "GETBIT", "dau:mon", "14")
	expect(t, c, ":0", "GETBIT", "dau:mon", "999999")
	// Active both days (AND) and on either day (OR).
	expect(t, c, ":626", "BITOP", "AND", "dau:both", "dau:mon", "dau:tue")
	expect(t, c, ":4", "BITCOUNT", "dau:both")
	expect(t, c, ":626", "BITOP", "OR", "dau:any", "dau:mon", "dau:tue")
	expect(t, c, ":10", "BITCOUNT", "dau:any")
	expect(t, c, ":1", "BITPOS", "dau:mon", "1")
}

func TestCounters_UniqueVisitorsHyperLogLog(t *testing.T) {
	c, _ := newClient(t)
	const n = 10000
	// addUsers PFADDs users [from, to) in batches, each user twice in one
	// call to exercise duplicates inside a call.
	addUsers := func(key string, from, to int) {
		for lo := from; lo < to; lo += 200 {
			args := []string{"PFADD", key}
			for i := lo; i < min(lo+200, to); i++ {
				args = append(args, "user-"+itoa(i), "user-"+itoa(i))
			}
			c.DoS(args...)
		}
	}
	addUsers("uv:day1", 0, n)
	addUsers("uv:day1", 0, n) // and again across calls
	within := func(key string, want int64) {
		t.Helper()
		got := integer(t, c, "PFCOUNT", key)
		// Standard error is 0.81%; allow 3% so the check is not flaky.
		if diff := got - want; diff < -want*3/100 || diff > want*3/100 {
			t.Fatalf("PFCOUNT %s = %d, want %d +/- 3%%", key, got, want)
		}
	}
	within("uv:day1", n)
	// Second day overlaps the first by half.
	addUsers("uv:day2", n/2, n/2+n)
	within("uv:day2", n)
	expect(t, c, "+OK", "PFMERGE", "uv:both", "uv:day1", "uv:day2")
	within("uv:both", n+n/2)
	// PFCOUNT over several keys is the union without storing it.
	got := integer(t, c, "PFCOUNT", "uv:day1", "uv:day2")
	if got < 14500 || got > 15500 {
		t.Fatalf("PFCOUNT union = %d", got)
	}
	expect(t, c, ":0", "PFCOUNT", "uv:missing")
	expect(t, c, ":1", "PFADD", "small", "a", "b", "c")
	expect(t, c, ":3", "PFCOUNT", "small") // exact for small cardinalities
	expect(t, c, ":0", "PFADD", "small", "a")
}
