// Functional scenario: a job queue. Producers LPUSH jobs; concurrent
// consumers use BRPOP (simple queue) or BLMOVE into a processing list
// (reliable-queue pattern). Every job must be processed exactly once.
package functional_test

import (
	"sync"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// runConsumers starts n goroutines that call pop until it reports done, and
// returns how many times each job was seen.
func runConsumers(t *testing.T, addr string, n int, pop func(c *testutil.Client) (job string, ok bool, done bool)) map[string]int {
	t.Helper()
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for range n {
		c := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				job, ok, done := pop(c)
				if done {
					return
				}
				if ok {
					mu.Lock()
					seen[job]++
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	return seen
}

func produce(t *testing.T, addr string, producers, perProducer int) int {
	t.Helper()
	var wg sync.WaitGroup
	for p := range producers {
		c := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range perProducer {
				if got := c.DoS("LPUSH", "queue", "job-"+itoa(p)+"-"+itoa(i)); got[0] != ':' {
					t.Errorf("LPUSH = %s", got)
					return
				}
			}
		}()
	}
	wg.Wait()
	return producers * perProducer
}

func checkExactlyOnce(t *testing.T, seen map[string]int, total int) {
	t.Helper()
	if len(seen) != total {
		t.Fatalf("processed %d distinct jobs, want %d", len(seen), total)
	}
	for job, n := range seen {
		if n != 1 {
			t.Errorf("%s processed %d times", job, n)
		}
	}
}

func TestQueue_BRPOPExactlyOnce(t *testing.T) {
	c, addr := newClient(t)
	total := produce(t, addr, 4, 50)
	expect(t, c, ":"+itoa(total), "LLEN", "queue")
	seen := runConsumers(t, addr, 6, func(c *testutil.Client) (string, bool, bool) {
		v, err := c.Do("BRPOP", "queue", "0.2")
		if err != nil {
			t.Errorf("BRPOP: %v", err)
			return "", false, true
		}
		if v.Null || len(v.Elems) == 0 {
			return "", false, true // queue drained: the blocking pop timed out
		}
		return string(v.Elems[1].Str), true, false
	})
	checkExactlyOnce(t, seen, total)
	expect(t, c, ":0", "EXISTS", "queue")
}

func TestQueue_ReliableBLMOVE(t *testing.T) {
	c, addr := newClient(t)
	total := produce(t, addr, 3, 40)
	seen := runConsumers(t, addr, 5, func(c *testutil.Client) (string, bool, bool) {
		v, err := c.Do("BLMOVE", "queue", "processing", "RIGHT", "LEFT", "0.2")
		if err != nil {
			t.Errorf("BLMOVE: %v", err)
			return "", false, true
		}
		if v.Null {
			return "", false, true
		}
		job := string(v.Str)
		// "Process", then acknowledge by removing it from the processing list.
		if got := c.DoS("LREM", "processing", "1", job); got != ":1" {
			t.Errorf("LREM %s = %s", job, got)
		}
		return job, true, false
	})
	checkExactlyOnce(t, seen, total)
	expect(t, c, ":0", "LLEN", "processing")
	expect(t, c, ":0", "LLEN", "queue")
}

func TestQueue_CrashedWorkerJobsRecoverable(t *testing.T) {
	c, _ := newClient(t)
	c.DoS("LPUSH", "queue", "a", "b", "c") // queue (head..tail): c b a
	expect(t, c, `"a"`, "LMOVE", "queue", "processing", "RIGHT", "LEFT")
	expect(t, c, `"b"`, "LMOVE", "queue", "processing", "RIGHT", "LEFT")
	// The worker "crashes": a janitor requeues everything still in processing.
	for {
		got := c.DoS("LMOVE", "processing", "queue", "RIGHT", "LEFT")
		if got == "(nil)" {
			break
		}
	}
	expect(t, c, ":3", "LLEN", "queue")
	expect(t, c, `*["b", "a", "c"]`, "LRANGE", "queue", "0", "-1")
}

func TestQueue_BlockedConsumerWakesOnPush(t *testing.T) {
	c, addr := newClient(t)
	w := testutil.MustDial(t, addr)
	if err := w.Send("BRPOP", "queue", "5"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "consumer to block", func() bool { return infoField(c, "clients", "blocked_clients") == "1" })
	expect(t, c, ":1", "LPUSH", "queue", "job")
	v, err := w.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := testutil.Render(v, false); got != `*["queue", "job"]` {
		t.Fatalf("BRPOP woke with %s", got)
	}
}
