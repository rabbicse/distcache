//go:build load

// This file holds the replicas load scenario: pipelined writers on a master
// that feeds several in-process replicas from one shared replication stream.

package load

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// replBufferSlack is how far mem_total_replication_buffers may exceed the
// backlog size: the most a replica may lag before its output limit drops it
// (the default hard limit, 256 MiB) plus a little for framing.
const replBufferSlack = 256<<20 + 64<<10

// replicaCount is the number of in-process replicas, from LOAD_REPLICAS
// (default 2).
func replicaCount(t *testing.T) int {
	t.Helper()
	s := os.Getenv("LOAD_REPLICAS")
	if s == "" {
		return 2
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		t.Fatalf("LOAD_REPLICAS=%q: want a positive integer", s)
	}
	return n
}

// debugDigest returns DEBUG DIGEST of the server c talks to.
func debugDigest(c *conn) (string, error) {
	v, err := c.do("DEBUG", "DIGEST")
	return string(v.Str), err
}

// TestReplicas: pipelined SET/INCR writers load a master that feeds several
// in-process replicas from its one shared stream. Every write must succeed,
// WAIT must see every replica, the replicas must end on the master's offset
// and digest, and the shared replication buffers must stay within the backlog
// plus the output limit on every 100 ms sample. It needs an in-process master,
// so it is skipped when LOAD_ADDR names an external server.
func TestReplicas(t *testing.T) {
	if cfg.addr != "" {
		t.Skip("needs in-process replicas of an in-process master; LOAD_ADDR points at an external server")
	}
	n := replicaCount(t)
	s := newScenario(t, "replicas")
	defer s.finish()

	host, port, err := net.SplitHostPort(s.tg.addr)
	if err != nil {
		t.Fatal(err)
	}
	cv, err := s.ctl.do("CONFIG", "GET", "repl-backlog-size")
	if err != nil || len(cv.Elems) != 2 {
		t.Fatalf("CONFIG GET repl-backlog-size = %v, %v", cv.Elems, err)
	}
	backlog, err := strconv.ParseInt(string(cv.Elems[1].Str), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	limit := backlog + replBufferSlack

	replicas := make([]*conn, n)
	for i := range replicas {
		_, raddr := testutil.StartServer(t, nil)
		c, err := dialConn(raddr, "")
		if err != nil {
			t.Fatalf("dial replica %d: %v", i, err)
		}
		t.Cleanup(c.close)
		if err := c.ok("REPLICAOF", host, port); err != nil {
			t.Fatalf("REPLICAOF on replica %d: %v", i, err)
		}
		replicas[i] = c
	}
	deadline := time.Now().Add(10 * time.Second)
	for i, c := range replicas {
		for {
			st, err := c.infoField("replication", "master_link_status")
			if err == nil && st == "up" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("replica %d link never came up (%q, %v)", i, st, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	// Sample the master's replication buffer memory every 100 ms.
	sampler, err := dialConn(s.tg.addr, s.tg.password)
	if err != nil {
		t.Fatal(err)
	}
	defer sampler.close()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var peak int64
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			mem, err := sampler.infoInt("memory", "mem_total_replication_buffers")
			if err != nil {
				s.errorf("replicas: sampling mem_total_replication_buffers: %v", err)
				return
			}
			peak = max(peak, mem)
			if mem > limit {
				s.errorf("replicas: mem_total_replication_buffers %d exceeds backlog %d + 256 MiB + 64 KiB", mem, backlog)
			}
		}
	}()

	s.run(runOpts{clients: cfg.clients}, func(w *worker) (int, error) {
		for i := 0; i < cfg.pipeline; i++ {
			w.seq++
			var err error
			if i%2 == 0 {
				err = w.c.send("SET", s.key("r", strconv.Itoa(w.id), strconv.FormatUint(w.seq%1000, 10)), strconv.FormatUint(w.seq, 10))
			} else {
				err = w.c.send("INCR", s.key("ctr", strconv.Itoa(w.id)))
			}
			if err != nil {
				return 0, err
			}
		}
		if err := w.c.flush(); err != nil {
			return 0, err
		}
		for i := 0; i < cfg.pipeline; i++ {
			v, err := w.c.read()
			if err != nil {
				return 0, err
			}
			if v.Type == '-' {
				return 0, fmt.Errorf("error reply %q", v.Str)
			}
		}
		return cfg.pipeline, nil
	})
	close(stop)
	wg.Wait()
	t.Logf("replicas=%d peak mem_total_replication_buffers=%d (limit %d)", n, peak, limit)

	v, err := s.ctl.do("WAIT", strconv.Itoa(n), "10000")
	if got, gerr := wantInt(v); err != nil || gerr != nil || got != int64(n) {
		t.Fatalf("WAIT %d 10000 = %d, %v %v; want %d", n, got, err, gerr, n)
	}
	want, err := debugDigest(s.ctl)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range replicas {
		// The master's offset is read again on every poll: its cron PINGs
		// the replicas, which moves the offset after the writers stop.
		off, masterOff := "", ""
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if masterOff, err = s.ctl.infoField("replication", "master_repl_offset"); err != nil {
				t.Fatal(err)
			}
			if off, err = c.infoField("replication", "slave_repl_offset"); err == nil && off == masterOff {
				break
			}
		}
		if off != masterOff {
			t.Errorf("replica %d slave_repl_offset = %s, master_repl_offset = %s", i, off, masterOff)
		}
		if got, err := debugDigest(c); err != nil || got != want {
			t.Errorf("replica %d digest = %s (%v), master %s", i, got, err, want)
		}
	}
}
