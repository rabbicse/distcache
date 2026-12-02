//go:build load

package load

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestConnectionChurn: clients repeatedly connect, PING, SET/GET and close.
// Afterwards connected_clients must fall back to the baseline: no leaks.
func TestConnectionChurn(t *testing.T) {
	s := newScenario(t, "churn")
	defer s.finish()
	baseline, err := s.ctl.infoInt("clients", "connected_clients")
	if err != nil {
		t.Fatal(err)
	}
	s.run(runOpts{clients: cfg.clients, noDial: true}, func(w *worker) (int, error) {
		c, err := s.dial()
		if err != nil {
			return 0, err
		}
		defer c.close()
		if v, err := c.do("PING"); err != nil || string(v.Str) != "PONG" {
			return 0, fmt.Errorf("PING = %q, %v", v.Str, err)
		}
		w.seq++
		key, val := s.key("churn", strconv.Itoa(w.id)), strconv.FormatUint(w.seq, 10)
		if err := c.ok("SET", key, val); err != nil {
			return 0, err
		}
		v, err := c.do("GET", key)
		if err != nil {
			return 0, err
		}
		if !sameBytes(v.Str, val) {
			return 0, fmt.Errorf("GET = %q, want %q", v.Str, val)
		}
		return 1, nil
	})

	// The server notices closed sockets asynchronously; give it a few seconds.
	// baseline already counts the control connection; allow slack for other
	// users of a shared server.
	const slack = 2
	var cur int64
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if cur, err = s.ctl.infoInt("clients", "connected_clients"); err != nil {
			t.Fatal(err)
		}
		if cur <= baseline+slack || time.Now().After(deadline) {
			break
		}
	}
	t.Logf("connected_clients: baseline %d, after churn %d", baseline, cur)
	if cur > baseline+slack {
		s.errorf("leaked connections: connected_clients %d, baseline %d", cur, baseline)
	}
}

// TestPubSubFanOut: subscribers on one channel, publishers sending
// sequence-numbered messages. Every subscriber must receive every message
// exactly once and in per-publisher order.
func TestPubSubFanOut(t *testing.T) {
	const subscribers = 8
	publishers := min(cfg.clients, 8)
	s := newScenario(t, "pubsub")
	defer s.finish()
	channel := s.key("chan")

	var wg sync.WaitGroup
	received := make([]int64, subscribers)
	for i := 0; i < subscribers; i++ {
		c, err := s.dial()
		if err != nil {
			t.Fatal(err)
		}
		defer c.close()
		v, err := c.do("SUBSCRIBE", channel)
		if err != nil || len(v.Elems) != 3 || string(v.Elems[0].Str) != "subscribe" {
			t.Fatalf("SUBSCRIBE confirmation: %v %q", err, v.Str)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			received[i] = s.subscriberLoop(c, i, publishers)
		}()
	}

	published := make([]int, publishers) // messages sent per publisher
	s.run(runOpts{clients: publishers, pace: time.Millisecond}, func(w *worker) (int, error) {
		v, err := w.c.do("PUBLISH", channel, fmt.Sprintf("%d:%d", w.id, published[w.id]))
		if err != nil {
			return 0, err
		}
		if n, err := wantInt(v); err != nil || n != subscribers {
			return 0, fmt.Errorf("PUBLISH reached %d subscribers (%v), want %d", n, err, subscribers)
		}
		published[w.id]++
		return 1, nil
	})

	// Per-publisher order means END arrives after every message of that
	// publisher, so subscribers can tell when they are done.
	total := 0
	for id, n := range published {
		total += n
		if err := s.ctl.send("PUBLISH", channel, fmt.Sprintf("END:%d:%d", id, n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ctl.flush(); err != nil {
		t.Fatal(err)
	}
	for range published {
		if _, err := s.ctl.read(); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	if total == 0 {
		s.errorf("no messages were published")
	}
	for i, n := range received {
		if int(n) != total {
			s.errorf("subscriber %d received %d messages, want %d", i, n, total)
		}
	}
	t.Logf("pubsub: %d messages x %d subscribers = %d deliveries", total, subscribers, total*subscribers)
}

// subscriberLoop consumes messages on c until END markers from all publishers
// have arrived, verifying exactly-once, in-order delivery per publisher. It
// returns the number of data messages received.
func (s *scenario) subscriberLoop(c *conn, sub, publishers int) int64 {
	next := make([]int, publishers)
	var got int64
	ended := 0
	for ended < publishers {
		v, err := c.read()
		if err != nil {
			s.errorf("subscriber %d: %v", sub, err)
			return got
		}
		if len(v.Elems) != 3 || string(v.Elems[0].Str) != "message" {
			s.errorf("subscriber %d: unexpected push of type %c with %d elements", sub, v.Type, len(v.Elems))
			return got
		}
		payload := string(v.Elems[2].Str)
		if rest, isEnd := strings.CutPrefix(payload, "END:"); isEnd {
			var id, n int
			if _, err := fmt.Sscanf(rest, "%d:%d", &id, &n); err != nil || id >= publishers || next[id] != n {
				s.errorf("subscriber %d: END %q but saw %v messages per publisher", sub, payload, next)
				return got
			}
			ended++
			continue
		}
		idStr, seqStr, _ := strings.Cut(payload, ":")
		id, err1 := strconv.Atoi(idStr)
		seq, err2 := strconv.Atoi(seqStr)
		if err1 != nil || err2 != nil || id < 0 || id >= publishers {
			s.errorf("subscriber %d: malformed message %q", sub, payload)
			return got
		}
		if seq != next[id] {
			s.errorf("subscriber %d: publisher %d sent seq %d, expected %d (lost, duplicated or reordered)", sub, id, seq, next[id])
			return got
		}
		next[id]++
		got++
	}
	return got
}

// TestReliableQueue: producers LPUSH unique ids, consumers BRPOP them; every
// id must be consumed exactly once.
func TestReliableQueue(t *testing.T) {
	s := newScenario(t, "queue")
	defer s.finish()
	producers := max(cfg.clients/2, 1)
	consumers := max(cfg.clients-producers, 1)
	queue := s.key("queue")

	produced := make([]int, producers)
	consumed := make([][]string, consumers)
	var finished atomic.Int64
	var done atomic.Bool // set once every producer has stopped

	s.run(runOpts{clients: producers + consumers, selfStop: true}, func(w *worker) (int, error) {
		if w.id < producers { // producer
			if !time.Now().Before(w.deadline) {
				if finished.Add(1) == int64(producers) {
					done.Store(true)
				}
				return 0, errStop
			}
			v, err := w.c.do("LPUSH", queue, fmt.Sprintf("%d:%d", w.id, produced[w.id]))
			if err != nil {
				return 0, err
			}
			if n, err := wantInt(v); err != nil || n < 1 {
				return 0, fmt.Errorf("LPUSH reply %d, %v", n, err)
			}
			produced[w.id]++
			return 1, nil
		}
		// Consumer. Read the done flag before BRPOP: if it was already set,
		// every push had completed, so a nil reply means the queue is empty.
		w.noLat = true // blocking time would swamp the latency figures
		c := w.id - producers
		wasDone := done.Load()
		v, err := w.c.do("BRPOP", queue, "1")
		if err != nil {
			return 0, err
		}
		if v.Null || len(v.Elems) == 0 {
			if wasDone {
				return 0, errStop
			}
			return 0, nil
		}
		if len(v.Elems) != 2 {
			return 0, fmt.Errorf("BRPOP reply has %d elements", len(v.Elems))
		}
		consumed[c] = append(consumed[c], string(v.Elems[1].Str))
		return 1, nil
	})

	seen := map[string]bool{}
	dups := 0
	for _, ids := range consumed {
		for _, id := range ids {
			if seen[id] {
				dups++
			}
			seen[id] = true
		}
	}
	missing, total := 0, 0
	for p, n := range produced {
		total += n
		for i := 0; i < n; i++ {
			if !seen[fmt.Sprintf("%d:%d", p, i)] {
				missing++
			}
		}
	}
	// Each produced op was also consumed, so s.ops double counts; report jobs.
	t.Logf("queue: %d jobs produced, %d distinct consumed, %d duplicates, %d missing", total, len(seen), dups, missing)
	if total == 0 {
		s.errorf("no jobs were produced")
	}
	if dups > 0 || missing > 0 || len(seen) != total {
		s.errorf("queue invariant broken: %d duplicates, %d missing of %d jobs", dups, missing, total)
	}
	if n, err := s.ctl.listLen(queue); err != nil || n != 0 {
		s.errorf("queue not empty at end: len %d, %v", n, err)
	}
}

// listLen returns LLEN of key.
func (c *conn) listLen(key string) (int64, error) {
	v, err := c.do("LLEN", key)
	if err != nil {
		return 0, err
	}
	return wantInt(v)
}

// TestTransactions: WATCH/MULTI/EXEC transfers between accounts with retry on
// abort. The total balance must be conserved, both at every audit during the
// run and at the end.
func TestTransactions(t *testing.T) {
	const (
		accounts = 20
		initial  = 1000
		auditPer = 50 // each worker audits every auditPer-th transfer
	)
	s := newScenario(t, "tx")
	defer s.finish()
	keys := make([]string, accounts)
	for i := range keys {
		keys[i] = s.key("acct", strconv.Itoa(i))
		if err := s.ctl.ok("SET", keys[i], strconv.Itoa(initial)); err != nil {
			t.Fatal(err)
		}
	}
	var aborts atomic.Int64

	// sum reads all balances with one atomic MGET.
	sum := func(c *conn) (int64, error) {
		v, err := c.do(append([]string{"MGET"}, keys...)...)
		if err != nil {
			return 0, err
		}
		if len(v.Elems) != accounts {
			return 0, fmt.Errorf("MGET returned %d values", len(v.Elems))
		}
		var total int64
		for _, e := range v.Elems {
			n, err := strconv.ParseInt(string(e.Str), 10, 64)
			if e.Null || err != nil {
				return 0, fmt.Errorf("bad balance %q", e.Str)
			}
			total += n
		}
		return total, nil
	}
	balance := func(v []byte) (int64, error) { return strconv.ParseInt(string(v), 10, 64) }

	s.run(runOpts{clients: cfg.clients}, func(w *worker) (int, error) {
		w.seq++
		if w.seq%auditPer == 0 {
			if total, err := sum(w.c); err != nil || total != accounts*initial {
				return 0, fmt.Errorf("audit: total %d (%v), want %d", total, err, accounts*initial)
			}
		}
		a := w.rng.IntN(accounts)
		b := w.rng.IntN(accounts - 1)
		if b >= a {
			b++
		}
		amount := int64(1 + w.rng.IntN(10))
		for attempt := 0; attempt < 10_000; attempt++ {
			if err := w.c.ok("WATCH", keys[a], keys[b]); err != nil {
				return 0, err
			}
			if err := w.c.send("GET", keys[a]); err != nil {
				return 0, err
			}
			if err := w.c.send("GET", keys[b]); err != nil {
				return 0, err
			}
			if err := w.c.flush(); err != nil {
				return 0, err
			}
			va, err := w.c.read()
			if err != nil {
				return 0, err
			}
			vb, err := w.c.read()
			if err != nil {
				return 0, err
			}
			balA, err1 := balance(va.Str)
			balB, err2 := balance(vb.Str)
			if err1 != nil || err2 != nil {
				return 0, fmt.Errorf("unreadable balances %q %q", va.Str, vb.Str)
			}
			if balA < amount {
				return 1, w.c.ok("UNWATCH") // insufficient funds: nothing to do
			}
			for _, cmd := range [][]string{
				{"MULTI"},
				{"DECRBY", keys[a], strconv.FormatInt(amount, 10)},
				{"INCRBY", keys[b], strconv.FormatInt(amount, 10)},
				{"EXEC"},
			} {
				if err := w.c.send(cmd...); err != nil {
					return 0, err
				}
			}
			if err := w.c.flush(); err != nil {
				return 0, err
			}
			for _, want := range []string{"OK", "QUEUED", "QUEUED"} {
				v, err := w.c.read()
				if err != nil {
					return 0, err
				}
				if string(v.Str) != want {
					return 0, fmt.Errorf("transaction queueing reply %q, want %s", v.Str, want)
				}
			}
			ex, err := w.c.read()
			if err != nil {
				return 0, err
			}
			if ex.Null { // a watched key changed: retry
				aborts.Add(1)
				continue
			}
			// A successful EXEC means nobody touched either key since WATCH,
			// so the results are exactly predictable.
			if len(ex.Elems) != 2 || ex.Elems[0].Int != balA-amount || ex.Elems[1].Int != balB+amount {
				return 0, fmt.Errorf("EXEC results %v, want [%d %d]", ex.Elems, balA-amount, balB+amount)
			}
			return 1, nil
		}
		return 0, fmt.Errorf("transfer starved after 10000 aborted attempts")
	})
	t.Logf("tx: %d transfers, %d aborted attempts retried", s.ops.Load(), aborts.Load())
	if total, err := sum(s.ctl); err != nil || total != accounts*initial {
		s.errorf("final total %d (%v), want %d", total, err, accounts*initial)
	}
}

// TestEvictionUnderPressure writes several times the memory limit under
// allkeys-lru: no errors, memory near the limit, server still responsive. It
// needs CONFIG SET, so it only runs against the in-process server.
func TestEvictionUnderPressure(t *testing.T) {
	if cfg.addr != "" {
		t.Skip("eviction needs CONFIG SET, which is never sent to an external server")
	}
	const (
		limit    = 32 << 20
		valueLen = 4096
		target   = 4 * limit // bytes of values to write
	)
	s := newScenario(t, "eviction")
	defer s.finish()
	if err := s.ctl.ok("CONFIG", "SET", "maxmemory", "32mb"); err != nil {
		t.Fatal(err)
	}
	if err := s.ctl.ok("CONFIG", "SET", "maxmemory-policy", "allkeys-lru"); err != nil {
		t.Fatal(err)
	}
	var written, oom atomic.Int64
	value := strings.Repeat("e", valueLen)
	s.run(runOpts{clients: cfg.clients, selfStop: true}, func(w *worker) (int, error) {
		if !time.Now().Before(w.deadline) && written.Load() >= target {
			return 0, errStop
		}
		w.seq++
		err := w.c.ok("SET", s.key("ev", strconv.Itoa(w.id), strconv.FormatUint(w.seq, 10)), value)
		if re, isReply := err.(*replyError); isReply && strings.HasPrefix(re.msg, "OOM") {
			// DistCache bounds each eviction pass to 50ms and then refuses the
			// write; on a loaded or -race build that happens spuriously. Count
			// it (judged against a threshold below) instead of aborting.
			oom.Add(1)
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		written.Add(valueLen)
		return 1, nil
	})

	used, err := s.ctl.infoInt("memory", "used_memory")
	if err != nil {
		t.Fatal(err)
	}
	evicted, err := s.ctl.infoInt("stats", "evicted_keys")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("eviction: wrote %d MB, used_memory %.1f MB (limit 32), evicted_keys %d",
		written.Load()>>20, float64(used)/(1<<20), evicted)
	if used > limit+limit/4 {
		s.errorf("used_memory %d exceeds the %d limit by more than 25%%", used, limit)
	}
	if n, attempts := oom.Load(), oom.Load()+s.ops.Load(); n*100 > attempts {
		s.errorf("%d of %d writes (>1%%) were refused with OOM although allkeys-lru can always evict", n, attempts)
	} else if n > 0 {
		t.Logf("eviction: %d of %d writes got a transient OOM reply (eviction pass timed out under load)", n, attempts)
	}
	if evicted == 0 {
		s.errorf("nothing was evicted although %d MB were written", written.Load()>>20)
	}
	// The server must still answer and accept writes.
	if err := s.ctl.ok("SET", s.key("after"), "ok"); err != nil {
		s.errorf("SET after eviction: %v", err)
	}
	if v, err := s.ctl.do("GET", s.key("after")); err != nil || string(v.Str) != "ok" {
		s.errorf("GET after eviction: %q, %v", v.Str, err)
	}
}
