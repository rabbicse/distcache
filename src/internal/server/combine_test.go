// Tests for commands run through a busy shard's combiner.

package server_test

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestCombine_HotKeysKeepOrderAndCount drives hot keys on a two-shard server
// from many clients, so most single-shard writes run on another client's
// combiner, mixed with multi-shard MSET, WATCH/MULTI/EXEC, BGSAVE and
// BGREWRITEAOF. Every INCR must count exactly once, and replaying the AOF
// must rebuild the same values: per-key propagation order matches the order
// the writes ran in.
func TestCombine_HotKeysKeepOrderAndCount(t *testing.T) {
	dir := t.TempDir()
	mutate := func(c *config.Config) {
		c.Dir = dir
		c.Shards = 2
		c.AppendOnly.Store(true)
	}
	s, addr := testutil.StartServer(t, mutate)
	const workers, each = 24, 200
	var wg sync.WaitGroup
	var execOK atomic.Int64
	for w := range workers {
		c := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range each {
				tag := fmt.Sprintf("%d.%d,", w, n)
				for _, k := range []string{"a", "b", "c", "d"} {
					if v, err := c.Do("APPEND", "log:"+k, tag); err != nil || v.Type != ':' {
						t.Errorf("APPEND log:%s = %v, %v", k, v, err)
						return
					}
				}
				_, _ = c.Do("RPUSH", "lst", tag)
				_, _ = c.Do("INCR", "ctr")
				_, _ = c.Do("SET", "ex:"+strconv.Itoa(w), tag, "EX", "1000")
				if n%10 == 0 {
					_, _ = c.Do("MSET", "log:a", "x"+tag, "log:b", "y"+tag, "log:c", "z"+tag)
					_, _ = c.Do("WATCH", "ctr")
					_, _ = c.Do("MULTI")
					_, _ = c.Do("INCR", "ctr")
					_, _ = c.Do("APPEND", "log:d", "M"+tag)
					if v, _ := c.Do("EXEC"); v.Type == '*' && !v.Null {
						execOK.Add(1)
					}
				}
				if w == 0 && n%100 == 0 {
					_, _ = c.Do("BGSAVE")
					_, _ = c.Do("BGREWRITEAOF")
				}
			}
		}()
	}
	wg.Wait()
	c := testutil.MustDial(t, addr)
	if got, want := c.DoS("GET", "ctr"), fmt.Sprintf("%q", strconv.Itoa(workers*each+int(execOK.Load()))); got != want {
		t.Fatalf("ctr = %s, want %s (each INCR once)", got, want)
	}
	keys := []string{"log:a", "log:b", "log:c", "log:d", "ctr"}
	want := map[string]string{}
	for _, k := range keys {
		want[k] = c.DoS("GET", k)
	}
	want["lst"] = c.DoS("LRANGE", "lst", "0", "-1")
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		info := c.DoS("INFO", "persistence")
		if !strings.Contains(info, "aof_rewrite_in_progress:1") && !strings.Contains(info, "rdb_bgsave_in_progress:1") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background save or rewrite still running after 10s")
		}
	}
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, addr2 := testutil.StartServer(t, mutate)
	c2 := testutil.MustDial(t, addr2)
	for _, k := range keys {
		if got := c2.DoS("GET", k); got != want[k] {
			t.Errorf("%s after AOF replay = %.80s, want %.80s", k, got, want[k])
		}
	}
	if got := c2.DoS("LRANGE", "lst", "0", "-1"); got != want["lst"] {
		t.Error("lst differs after AOF replay")
	}
}
