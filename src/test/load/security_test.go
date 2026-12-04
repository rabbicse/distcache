//go:build load

// This file holds the load scenarios of the secure-by-default limits: a
// stalled subscriber under a publish flood (client output buffer limits) and
// a flood of wrong AUTH attempts next to authenticated clients (AUTH pacing).
// Both change server settings, so they run against the in-process server only.

package load

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

const (
	// stalledMsgSize is the payload size of the stalled-subscriber flood.
	stalledMsgSize = 16 << 10
	// stalledMemBudget is how much used_memory may grow during the flood.
	stalledMemBudget = 64 << 20
	// authFloodSlack is how many failed AUTH attempts beyond the pacing
	// formula the flood scenario tolerates.
	authFloodSlack = 30
	// authFloodBatch is how many wrong AUTH commands the flooding connection
	// pipelines at a time.
	authFloodBatch = 50
)

// TestLoadStalledSubscriber floods a channel for LOAD_DURATION with one
// subscriber that never reads and several that do: the stalled one is closed,
// the readers receive every message, and memory stays within budget.
func TestLoadStalledSubscriber(t *testing.T) {
	s := newScenario(t, "stalled-sub")
	defer s.finish()
	if s.tg.external {
		t.Skip("the scenario sets client-output-buffer-limit, which is never sent to an external server")
	}
	if err := s.ctl.ok("CONFIG", "SET", "client-output-buffer-limit", "pubsub 16mb 8mb 10"); err != nil {
		t.Fatal(err)
	}
	ch := s.key("flood")
	base, err := s.ctl.infoInt("memory", "used_memory")
	if err != nil {
		t.Fatal(err)
	}

	// The stalled subscriber has a tiny receive buffer and never reads.
	stalled, err := net.DialTimeout("tcp", s.tg.addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stalled.Close() }() // best-effort: teardown
	if tc, ok := stalled.(*net.TCPConn); ok {
		_ = tc.SetReadBuffer(4096)
	}
	if _, err := stalled.Write(resp.AppendCommandStrings(nil, "SUBSCRIBE", ch)); err != nil {
		t.Fatal(err)
	}

	readers := max(cfg.clients/5, 2)
	received := make([]atomic.Int64, readers)
	var rwg sync.WaitGroup
	var readerConns []*conn
	for i := range readers {
		c, err := s.dial()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.do("SUBSCRIBE", ch); err != nil {
			t.Fatal(err)
		}
		c.readTimeout = time.Hour // the test closes the connection to end the read
		readerConns = append(readerConns, c)
		rwg.Add(1)
		go func() {
			defer rwg.Done()
			for {
				v, err := c.read()
				if err != nil {
					return
				}
				if len(v.Elems) == 3 && string(v.Elems[0].Str) == "message" {
					received[i].Add(1)
				}
			}
		}()
	}
	for {
		n, err := s.ctl.do("PUBSUB", "NUMSUB", ch)
		if err != nil {
			t.Fatal(err)
		}
		if len(n.Elems) == 2 && n.Elems[1].Int == int64(readers+1) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	payload := strings.Repeat("x", stalledMsgSize)
	var sent atomic.Int64
	var peak int64
	s.run(runOpts{clients: 1}, func(w *worker) (int, error) {
		if _, err := w.c.do("PUBLISH", ch, payload); err != nil {
			return 0, err
		}
		if n := sent.Add(1); n%256 == 0 {
			used, err := w.c.infoInt("memory", "used_memory")
			if err != nil {
				return 0, err
			}
			peak = max(peak, used-base)
		}
		return 1, nil
	})

	// The readers must catch up with everything published.
	deadline := time.Now().Add(20 * time.Second)
	for i := range readers {
		for received[i].Load() != sent.Load() {
			if time.Now().After(deadline) {
				s.errorf("reader %d got %d of %d messages", i, received[i].Load(), sent.Load())
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	reply, err := s.ctl.do("PUBSUB", "NUMSUB", ch)
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Elems) != 2 || reply.Elems[1].Int != int64(readers) {
		s.errorf("subscribers after the flood = %v, want only the %d readers (stalled one closed)", reply.Elems, readers)
	}
	if closed, err := s.ctl.infoInt("stats", "client_output_buffer_limit_disconnections"); err != nil || closed < 1 {
		s.errorf("client_output_buffer_limit_disconnections = %d (%v), want at least 1", closed, err)
	}
	if peak > stalledMemBudget {
		s.errorf("used_memory grew by %d bytes during the flood, budget %d", peak, int64(stalledMemBudget))
	}
	t.Logf("published %d messages of %d bytes, memory growth peak %d bytes", sent.Load(), stalledMsgSize, peak)
	_ = stalled.Close() // best-effort: teardown
	for _, c := range readerConns {
		c.close() // ends the reader goroutine's read
	}
	rwg.Wait()
}

// TestLoadAuthFailureFlood pipelines wrong AUTH commands on one connection
// while LOAD_CLIENTS authenticated clients run SET and GET: the clients see
// no error and the failed attempts stay within the AUTH pacing allowance.
func TestLoadAuthFailureFlood(t *testing.T) {
	s := newScenario(t, "auth-flood")
	defer s.finish()
	if s.tg.external {
		t.Skip("the scenario sets requirepass, which is never sent to an external server")
	}
	const password = "load-auth-flood-password"
	if err := s.ctl.ok("CONFIG", "SET", "requirepass", password); err != nil {
		t.Fatal(err)
	}
	s.tg.password = password
	before, err := s.ctl.infoInt("stats", "acl_access_denied_auth")
	if err != nil {
		t.Fatal(err)
	}

	// The flood starts once every worker has authenticated and run once: all
	// connections share one source, and pacing would delay their AUTH too.
	var ready sync.WaitGroup
	ready.Add(cfg.clients)
	var once sync.Map
	var floodStart time.Time
	flood, err := net.DialTimeout("tcp", s.tg.addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var fwg sync.WaitGroup
	fwg.Add(1)
	go func() {
		defer fwg.Done()
		defer func() { _ = flood.Close() }() // best-effort: teardown
		ready.Wait()
		floodStart = time.Now()
		r := resp.NewReader(flood, 64*1024)
		var batch []byte
		for range authFloodBatch {
			batch = resp.AppendCommandStrings(batch, "AUTH", "wrong-password")
		}
		deadline := floodStart.Add(cfg.duration)
		for time.Now().Before(deadline) {
			_ = flood.SetWriteDeadline(time.Now().Add(ioTimeout))
			if _, err := flood.Write(batch); err != nil {
				return
			}
			for range authFloodBatch {
				_ = flood.SetReadDeadline(deadline.Add(2 * time.Second))
				v, err := r.ReadValue()
				if err != nil {
					return
				}
				if v.Type != '-' {
					s.errorf("wrong AUTH answered %q (type %c)", v.Str, v.Type)
					return
				}
			}
		}
	}()

	s.run(runOpts{clients: cfg.clients}, func(w *worker) (int, error) {
		if _, loaded := once.LoadOrStore(w.id, true); !loaded {
			defer ready.Done()
		}
		key := s.key(fmt.Sprint("k", w.id))
		if err := w.c.ok("SET", key, "v"); err != nil {
			return 0, err
		}
		v, err := w.c.do("GET", key)
		if err != nil {
			return 0, err
		}
		if !sameBytes(v.Str, "v") {
			return 0, fmt.Errorf("GET %s = %q", key, v.Str)
		}
		return 2, nil
	})
	// Closing the flood connection cancels any pacing wait it is in.
	_ = flood.Close() // best-effort: the goroutine closes it too
	fwg.Wait()

	after, err := s.ctl.infoInt("stats", "acl_access_denied_auth")
	if err != nil {
		t.Fatal(err)
	}
	failed := after - before
	secs := time.Since(floodStart).Seconds()
	allowed := int64(10 + 10*secs + authFloodSlack)
	t.Logf("failed AUTH attempts %d over %.1fs, allowed %d", failed, secs, allowed)
	if failed < 10 {
		s.errorf("only %d failed AUTH attempts counted; the flood did not run", failed)
	}
	if failed > allowed {
		s.errorf("%d failed AUTH attempts in %.1fs, pacing allows at most %d", failed, secs, allowed)
	}
}
