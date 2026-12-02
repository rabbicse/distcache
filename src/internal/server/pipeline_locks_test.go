// Tests for running pipelined commands under one acquisition of their shard
// locks (Client.holdLocks): results stay exact, every command that needs
// other locks releases the held ones first, and nothing deadlocks or starves.

package server_test

import (
	"bufio"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// pipeline writes every command in one write, so the server finds them all
// buffered, and returns the replies rendered as strings.
func pipeline(t *testing.T, c *testutil.Client, cmds [][]string) []string {
	t.Helper()
	var buf []byte
	for _, cmd := range cmds {
		buf = resp.AppendCommandStrings(buf, cmd...)
	}
	w := bufio.NewWriterSize(c.Conn, len(buf))
	if _, err := w.Write(buf); err != nil {
		t.Error(err)
		return nil
	}
	if err := w.Flush(); err != nil {
		t.Error(err)
		return nil
	}
	out := make([]string, len(cmds))
	for i := range cmds {
		v, err := c.Read()
		if err != nil {
			t.Errorf("reply %d of %d (%v): %v", i, len(cmds), cmds[i], err)
			return nil
		}
		out[i] = testutil.Render(v, false)
	}
	return out
}

// repeat returns n copies of cmd.
func repeat(n int, cmd ...string) [][]string {
	out := make([][]string, n)
	for i := range out {
		out[i] = cmd
	}
	return out
}

// runClients runs fn on n connections at once and waits for them, failing the
// test if they have not finished within limit (a deadlock).
func runClients(t *testing.T, addr string, n int, limit time.Duration, fn func(i int, c *testutil.Client)) {
	t.Helper()
	var wg sync.WaitGroup
	for i := range n {
		c := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn(i, c)
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("clients still running after %v: deadlock?", limit)
	}
}

func TestPipelineLocks_HotKeyCountersStayExact(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	const clients, rounds, depth = 16, 20, 100
	runClients(t, addr, clients, 30*time.Second, func(_ int, c *testutil.Client) {
		cmds := append(repeat(depth, "INCR", "hot"), repeat(depth, "GET", "hot")...)
		for range rounds {
			for i, r := range pipeline(t, c, cmds) {
				if strings.HasPrefix(r, "-") || r == "(nil)" {
					t.Errorf("reply %d: %s", i, r)
					return
				}
			}
		}
	})
	c := testutil.MustDial(t, addr)
	if got, want := c.DoS("GET", "hot"), strconv.Quote(strconv.Itoa(clients*rounds*depth)); got != want {
		t.Fatalf("GET hot = %s, want %s", got, want)
	}
}

// Every command here either needs different locks than the one before it or
// takes locks on its own (EXEC, EVAL, KEYS, SCAN, FLUSHDB, blocking pops).
// Running them back to back in pipelines from many clients must neither
// deadlock nor lose a write.
func TestPipelineLocks_MixedCommandsDoNotDeadlock(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	const clients, rounds = 12, 30
	runClients(t, addr, clients, 60*time.Second, func(i int, c *testutil.Client) {
		own := fmt.Sprintf("own:%d", i)
		cmds := [][]string{
			{"INCR", "hot"}, {"INCR", "hot"}, {"GET", "hot"},
			{"SET", own, "v"}, {"GET", own}, {"INCR", "hot"},
			{"MSET", "a", "1", "b", "2"}, {"MGET", "a", "b", "hot"},
			{"MULTI"}, {"INCR", "hot"}, {"INCR", own + ":n"}, {"EXEC"},
			{"EVAL", "return redis.call('INCR', KEYS[1])", "1", "hot"},
			{"KEYS", "own:*"}, {"SCAN", "0"}, {"DBSIZE"},
			{"SELECT", "1"}, {"INCR", "hot"}, {"SELECT", "0"},
			{"LPUSH", own + ":l", "x"}, {"BLPOP", own + ":l", "1"},
			{"SADD", "set", own}, {"SISMEMBER", "set", own},
			{"ZADD", "z", strconv.Itoa(i), own}, {"ZSCORE", "z", own},
			{"INCR", "hot"}, {"PING"}, {"INCR", "hot"},
		}
		for range rounds {
			for j, r := range pipeline(t, c, cmds) {
				if strings.HasPrefix(r, "-") {
					t.Errorf("client %d: %v -> %s", i, cmds[j], r)
					return
				}
			}
		}
	})
	c := testutil.MustDial(t, addr)
	// Per round: 5 plain INCRs, 1 in MULTI, 1 by EVAL; the db 1 INCR is separate.
	if got, want := c.DoS("GET", "hot"), strconv.Quote(strconv.Itoa(clients*rounds*7)); got != want {
		t.Fatalf("GET hot = %s, want %s", got, want)
	}
	c.DoS("SELECT", "1")
	if got, want := c.DoS("GET", "hot"), strconv.Quote(strconv.Itoa(clients*rounds)); got != want {
		t.Fatalf("db 1 GET hot = %s, want %s", got, want)
	}
}

// A long pipeline on a hot key gives the locks up every maxHeldCommands
// commands, so a second client's single commands keep getting through.
func TestPipelineLocks_LongPipelineDoesNotStarveOthers(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		c := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmds := repeat(2000, "INCR", "hot")
			for {
				select {
				case <-stop:
					return
				default:
				}
				if pipeline(t, c, cmds) == nil {
					return
				}
			}
		}()
	}
	other := testutil.MustDial(t, addr)
	for i := range 200 {
		start := time.Now()
		if r := other.DoS("INCR", "hot"); !strings.HasPrefix(r, ":") {
			t.Fatalf("INCR %d: %s", i, r)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("INCR %d took %v while pipelines ran", i, d)
		}
	}
	close(stop)
	wg.Wait()
}

// Eviction locks shards of its own choosing, so a client holding locks from
// its previous command must give them up before evicting.
func TestPipelineLocks_EvictionDuringPipelines(t *testing.T) {
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		c.MaxMemoryPolicy.Store(config.PolicyAllKeysLRU)
	})
	setup := testutil.MustDial(t, addr)
	if r := setup.DoS("CONFIG", "SET", "maxmemory", "2mb"); r != "+OK" {
		t.Fatalf("CONFIG SET maxmemory: %s", r)
	}
	val := strings.Repeat("v", 512)
	runClients(t, addr, 8, 60*time.Second, func(i int, c *testutil.Client) {
		for round := range 40 {
			var cmds [][]string
			for j := range 50 {
				cmds = append(cmds, []string{"SET", fmt.Sprintf("k:%d:%d:%d", i, round, j), val})
				cmds = append(cmds, []string{"SET", "hot", val}, []string{"GET", "hot"})
			}
			for j, r := range pipeline(t, c, cmds) {
				if strings.HasPrefix(r, "-") {
					t.Errorf("%v -> %s", cmds[j], r)
					return
				}
			}
		}
	})
}

// CLIENT PAUSE and BGSAVE take effect between pipelined commands without
// deadlocking against clients that hold shard locks.
func TestPipelineLocks_PauseAndBgsaveDuringPipelines(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	stop := make(chan struct{})
	admin := testutil.MustDial(t, addr)
	go func() {
		defer close(stop)
		for range 10 {
			admin.DoS("CLIENT", "PAUSE", "20", "WRITE")
			time.Sleep(30 * time.Millisecond)
			admin.DoS("BGSAVE")
			time.Sleep(30 * time.Millisecond)
		}
	}()
	runClients(t, addr, 8, 60*time.Second, func(_ int, c *testutil.Client) {
		cmds := append(repeat(64, "INCR", "hot"), repeat(64, "GET", "hot")...)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if pipeline(t, c, cmds) == nil {
				return
			}
		}
	})
}
