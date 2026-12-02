// Tests for maxmemory eviction.

package server_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// usedMemory reads used_memory from INFO memory.
func usedMemory(t *testing.T, c *testutil.Client) int64 {
	t.Helper()
	info := c.DoS("INFO", "memory")
	for _, line := range strings.Split(info, "\\r\\n") {
		if v, ok := strings.CutPrefix(line, "used_memory:"); ok {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				t.Fatalf("used_memory %q: %v", v, err)
			}
			return n
		}
	}
	t.Fatalf("no used_memory in INFO memory: %s", info)
	return 0
}

// A write is refused with OOM only when nothing can be evicted. When there is
// more to evict than one bounded eviction pass gets through, Redis accepts the
// write and keeps evicting in the background; so must DistCache.
func TestEviction_LargeBacklogDoesNotRefuseWrites(t *testing.T) {
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		c.MaxMemoryPolicy.Store(config.PolicyAllKeysLRU)
	})
	c := testutil.MustDial(t, addr)
	for batch := range 300 {
		args := []string{"MSET"}
		for i := range 1000 {
			args = append(args, fmt.Sprintf("k:%d:%d", batch, i), "0123456789abcdef0123456789abcdef")
		}
		if r := c.DoS(args...); r != "+OK" {
			t.Fatalf("MSET: %s", r)
		}
	}
	const limit = 1 << 20
	if r := c.DoS("CONFIG", "SET", "maxmemory", strconv.Itoa(limit)); r != "+OK" {
		t.Fatalf("CONFIG SET maxmemory: %s", r)
	}
	if r := c.DoS("SET", "fresh", "v"); r != "+OK" {
		t.Fatalf("SET right after lowering maxmemory: %s", r)
	}
	// The rest of the backlog is evicted in the background until memory fits.
	deadline := time.Now().Add(20 * time.Second)
	for used := usedMemory(t, c); used > limit; used = usedMemory(t, c) {
		if time.Now().After(deadline) {
			t.Fatalf("used_memory still %d after 20s, limit %d", used, limit)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// When nothing may be evicted, a write over maxmemory is still refused.
func TestEviction_NothingEvictableRefusesWrites(t *testing.T) {
	const oom = "-OOM command not allowed when used memory > 'maxmemory'."
	for _, policy := range []string{"noeviction", "volatile-lru"} {
		t.Run(policy, func(t *testing.T) {
			_, addr := testutil.StartServer(t, nil)
			c := testutil.MustDial(t, addr)
			for i := range 2000 {
				if r := c.DoS("SET", fmt.Sprintf("k:%d", i), "0123456789abcdef0123456789abcdef"); r != "+OK" {
					t.Fatalf("SET: %s", r)
				}
			}
			if r := c.DoS("CONFIG", "SET", "maxmemory-policy", policy); r != "+OK" {
				t.Fatalf("CONFIG SET maxmemory-policy: %s", r)
			}
			if r := c.DoS("CONFIG", "SET", "maxmemory", "1kb"); r != "+OK" {
				t.Fatalf("CONFIG SET maxmemory: %s", r)
			}
			if r := c.DoS("SET", "fresh", "v"); r != oom {
				t.Fatalf("SET over maxmemory with %s: got %s, want %s", policy, r, oom)
			}
			if r := c.DoS("GET", "k:1"); r != `"0123456789abcdef0123456789abcdef"` {
				t.Fatalf("GET still works: %s", r)
			}
		})
	}
}
