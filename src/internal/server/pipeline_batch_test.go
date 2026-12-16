// Tests for running consecutive pipelined writes to one key under one lock
// acquisition: the replies and side effects must be those of running them one
// by one.
package server_test

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// pipeline writes all the commands in one packet and returns the rendered
// replies.
func batchPipeline(t *testing.T, c *testutil.Client, cmds [][]string) []string {
	t.Helper()
	var req []byte
	for _, cmd := range cmds {
		req = resp.AppendCommandStrings(req, cmd...)
	}
	if _, err := c.Conn.Write(req); err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(cmds))
	for i := range cmds {
		v, err := c.Read()
		if err != nil {
			t.Fatalf("reply %d: %v", i, err)
		}
		out[i] = testutil.Render(v, false)
	}
	return out
}

// TestPipelineBatch_MatchesOneByOne sends each script pipelined to one server
// and command by command to another and compares every reply and the data.
func TestPipelineBatch_MatchesOneByOne(t *testing.T) {
	repeat := func(n int, f func(i int) []string) [][]string {
		var out [][]string
		for i := range n {
			out = append(out, f(i))
		}
		return out
	}
	scripts := map[string][][]string{
		"sadd, with duplicates, longer than a batch": repeat(100, func(i int) []string {
			return []string{"SADD", "k", fmt.Sprint(i % 30)}
		}),
		"incr": repeat(50, func(int) []string { return []string{"INCR", "k"} }),
		"errors inside a run": {
			{"HSET", "k", "f", "1"},
			{"HSET", "k", "f"},           // arity
			{"HSET", "k", "f", "2", "g"}, // odd pairs
			{"HSET", "k", "f", "3"},
			{"HSET", "k", "h", "4"},
		},
		"wrong type": {
			{"SET", "k", "string"},
			{"SADD", "k", "a"},
			{"SADD", "k", "b"},
			{"GET", "k"},
		},
		"runs broken by other keys and commands": {
			{"SADD", "k", "a"}, {"SADD", "k", "b"}, {"SADD", "j", "c"}, {"SADD", "k", "d"},
			{"SCARD", "k"}, {"SREM", "k", "a"}, {"SREM", "k", "b"}, {"sadd", "k", "e"}, {"SADD", "k", "f"},
		},
		"list": repeat(40, func(i int) []string { return []string{"RPUSH", "k", fmt.Sprint(i)} }),
		"pops, past the end of the list": append(
			[][]string{{"RPUSH", "k", "a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}},
			append(repeat(8, func(int) []string { return []string{"RPOP", "k"} }),
				repeat(8, func(int) []string { return []string{"LPOP", "k"} })...)...),
		"pops with a count": {
			{"RPUSH", "k", "a", "b", "c", "d", "e", "f"},
			{"LPOP", "k"}, {"LPOP", "k", "2"}, {"LPOP", "k", "0"}, {"LPOP", "k", "-1"},
			{"LPOP", "k", "1", "2"}, {"LPOP", "k", "9"}, {"LPOP", "k"}, {"LPOP", "k", "1"},
		},
		"zadd": repeat(40, func(i int) []string { return []string{"ZADD", "k", fmt.Sprint(i), fmt.Sprint(i % 7)} }),
		// Explicit IDs, so that both servers make the same ones.
		"xadd": repeat(40, func(i int) []string {
			return []string{"XADD", "k", fmt.Sprintf("%d-%d", 1+i/3, i%3), "f", fmt.Sprint(i)}
		}),
		"xadd errors and options inside a run": {
			{"XADD", "k", "NOMKSTREAM", "5-1", "f", "v"}, // no stream yet: null
			{"XADD", "k", "5-1", "f", "v"},
			{"XADD", "k", "5-1", "f", "v"}, // not above the top ID
			{"XADD", "k", "5-*", "f", "v"},
			{"XADD", "k", "6-*", "f"}, // odd field count
			{"XADD", "k", "0-0", "f", "v"},
			{"XADD", "k", "MAXLEN", "2", "7-1", "f", "v"},
			{"XADD", "k", "MAXLEN", "=", "2", "8-1", "f", "v"},
			{"XADD", "k", "MINID", "8", "9-1", "f", "v"},
			{"XADD", "k", "NOMKSTREAM", "10-1", "f", "v", "g", "w"},
			{"XADD", "k", "MAXLEN", "~", "1", "11-1", "f", "v"},
			{"XADD", "k", "MAXLEN", "1", "LIMIT", "5", "12-1", "f", "v"}, // LIMIT without ~
		},
		"xadd on the wrong type": {
			{"SADD", "k", "a"}, {"XADD", "k", "1-1", "f", "v"}, {"XADD", "k", "1-2", "f", "v"},
		},
		"multi": {
			{"INCR", "k"}, {"MULTI"}, {"INCR", "k"}, {"INCR", "k"}, {"EXEC"}, {"INCR", "k"}, {"INCR", "k"},
		},
		"select": {
			{"INCR", "k"}, {"INCR", "k"}, {"SELECT", "1"}, {"INCR", "k"}, {"INCR", "k"},
		},
	}
	reads := [][]string{
		{"SMEMBERS", "k"}, {"SMEMBERS", "j"}, {"HGETALL", "k"}, {"GET", "k"},
		{"LRANGE", "k", "0", "-1"}, {"ZRANGE", "k", "0", "-1", "WITHSCORES"},
		{"XRANGE", "k", "-", "+"}, {"XINFO", "STREAM", "k"},
	}
	for name, script := range scripts {
		t.Run(name, func(t *testing.T) {
			_, a := testutil.StartServer(t, nil)
			_, b := testutil.StartServer(t, nil)
			piped, single := testutil.MustDial(t, a), testutil.MustDial(t, b)
			got := batchPipeline(t, piped, script)
			for i, cmd := range script {
				if want := single.DoS(cmd...); got[i] != want {
					t.Fatalf("reply %d to %v = %q, one by one %q", i, cmd, got[i], want)
				}
			}
			for _, r := range reads {
				x, y := piped.DoS(r...), single.DoS(r...)
				if r[0] == "SMEMBERS" || r[0] == "HGETALL" {
					xv, _ := piped.Do(r...)
					yv, _ := single.Do(r...)
					x, y = testutil.Render(xv, true), testutil.Render(yv, true)
				}
				if x != y {
					t.Fatalf("%v = %q, one by one %q", r, x, y)
				}
			}
		})
	}
}

// TestPipelineBatch_SideEffects checks what each command of a run must still
// do on its own: statistics, WATCH, keyspace events and the AOF.
func TestPipelineBatch_SideEffects(t *testing.T) {
	dir := t.TempDir()
	conf := func(c *config.Config) {
		c.Dir = dir
		c.AppendOnly.Store(true)
	}
	srv, addr := testutil.StartServer(t, conf)
	c, watcher, sub := testutil.MustDial(t, addr), testutil.MustDial(t, addr), testutil.MustDial(t, addr)
	c.DoS("CONFIG", "SET", "notify-keyspace-events", "KEA")
	sub.DoS("SUBSCRIBE", "__keyevent@0__:sadd")
	watcher.DoS("WATCH", "k")

	var cmds [][]string
	for i := range 20 {
		cmds = append(cmds, []string{"SADD", "k", fmt.Sprint(i)})
	}
	batchPipeline(t, c, cmds)

	if info := c.DoS("INFO", "commandstats"); !strings.Contains(info, "cmdstat_sadd:calls=20,") {
		t.Errorf("commandstats does not count 20 calls:\n%s", info)
	}
	watcher.DoS("MULTI")
	watcher.DoS("PING")
	if got := watcher.DoS("EXEC"); got != "(nil-array)" {
		t.Errorf("EXEC after a watched key changed = %q, want (nil-array)", got)
	}
	for i := range 20 {
		if v, err := sub.Read(); err != nil {
			t.Fatalf("keyspace event %d: %v", i, err)
		} else if !strings.Contains(testutil.Render(v, false), "k") {
			t.Fatalf("keyspace event %d = %s", i, testutil.Render(v, false))
		}
	}
	if err := srv.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, addr = testutil.StartServer(t, conf)
	if got := testutil.MustDial(t, addr).DoS("SCARD", "k"); got != ":20" {
		t.Errorf("SCARD after replaying the AOF = %q", got)
	}
}

// TestPipelineBatch_Concurrent has many connections pipeline INCR on one key:
// every reply must be distinct, rising per connection, and none lost.
func TestPipelineBatch_Concurrent(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	const clients, rounds, depth = 20, 50, 16
	var wg sync.WaitGroup
	for range clients {
		c := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			var req []byte
			for range depth {
				req = resp.AppendCommandStrings(req, "INCR", "k")
			}
			var last int64
			for range rounds {
				if _, err := c.Conn.Write(req); err != nil {
					t.Error(err)
					return
				}
				for range depth {
					v, err := c.Read()
					if err != nil || v.Int <= last {
						t.Errorf("INCR = %v after %d, err %v", v.Int, last, err)
						return
					}
					last = v.Int
				}
			}
		}()
	}
	wg.Wait()
	want := fmt.Sprintf("%q", fmt.Sprint(clients*rounds*depth))
	if got := testutil.MustDial(t, addr).DoS("GET", "k"); got != want {
		t.Errorf("GET = %s, want %s", got, want)
	}
}

// TestPipelineBatch_Runs checks that a pipeline of writes to one key really
// is batched, and that ones that must not be are left alone.
func TestPipelineBatch_Runs(t *testing.T) {
	var batched atomic.Int64
	server.SetBatchHook(func(n int) { batched.Add(int64(n)) })
	t.Cleanup(func() { server.SetBatchHook(nil) })
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	run := func(cmd string) int64 {
		var cmds [][]string
		for i := range 16 {
			cmds = append(cmds, []string{cmd, "k:" + cmd, fmt.Sprint(i)})
		}
		before := batched.Load()
		batchPipeline(t, c, cmds)
		return batched.Load() - before
	}
	if n := run("SADD"); n < 8 {
		t.Errorf("only %d of 16 pipelined SADDs were batched", n)
	}
	// A pipeline over many keys makes the connection look ahead less often,
	// but a run on one key that follows must still be batched.
	var mixed [][]string
	for i := range 64 {
		mixed = append(mixed, []string{"SADD", fmt.Sprintf("spread:%d", i), "m"})
	}
	for i := range 64 {
		mixed = append(mixed, []string{"SADD", "hot", fmt.Sprint(i)})
	}
	before := batched.Load()
	batchPipeline(t, c, mixed)
	if n := batched.Load() - before; n < 32 {
		t.Errorf("only %d of 64 SADDs to one key were batched after a spread pipeline", n)
	}
	// SET can reply with the old value, however large, so it is not batched.
	if n := run("SET"); n != 0 {
		t.Errorf("%d SETs were batched", n)
	}
	// MONITOR must see each command as it is admitted.
	mon := testutil.MustDial(t, addr)
	mon.DoS("MONITOR")
	if n := run("SADD"); n != 0 {
		t.Errorf("%d SADDs were batched while MONITOR was on", n)
	}
}

// Pops are batched, but a batch must not pile up large replies while it holds
// the shard lock.
func TestPipelineBatch_Pops(t *testing.T) {
	var batches []int // written by the one client's commands, read after their replies
	var mu sync.Mutex
	server.SetBatchHook(func(n int) {
		mu.Lock()
		defer mu.Unlock()
		batches = append(batches, n)
	})
	t.Cleanup(func() { server.SetBatchHook(nil) })
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	run := func(cmd, value string) (largest, total int) {
		for range 16 {
			c.DoS("RPUSH", "k", value)
		}
		mu.Lock()
		batches = nil
		mu.Unlock()
		var cmds [][]string
		for range 16 {
			cmds = append(cmds, []string{cmd, "k"})
		}
		for i, r := range batchPipeline(t, c, cmds) {
			if !strings.Contains(r, value) {
				t.Fatalf("%s reply %d does not hold the value", cmd, i)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		for _, n := range batches {
			largest, total = max(largest, n), total+n
		}
		return largest, total
	}
	for _, cmd := range []string{"LPOP", "RPOP"} {
		if _, total := run(cmd, "v"); total < 8 {
			t.Errorf("only %d of 16 pipelined %ss were batched", total, cmd)
		}
		// Four 10 KB replies pass the 32 KB a batch may buffer.
		if largest, _ := run(cmd, strings.Repeat("x", 10<<10)); largest > 4 {
			t.Errorf("a batch of %ss ran %d commands with 10 KB replies", cmd, largest)
		}
		// A reply this large is written to the socket at once, with the
		// shard lock held, so nothing may follow it in the same batch.
		if largest, _ := run(cmd, strings.Repeat("x", 100<<10)); largest > 1 {
			t.Errorf("a batch of %ss ran %d commands with 100 KB replies", cmd, largest)
		}
	}
}

// A client that goes over its output buffer limit is closed, and the commands
// it pipelined after that do not run: a pop among them would remove an element
// that nobody receives. The lengths left are those of running one by one.
func TestPipelineBatch_StopsAtOutputLimit(t *testing.T) {
	for _, tc := range []struct {
		name, limit   string
		values, size  int
		wantRemaining string
	}{
		{"first reply over the limit", "normal 64kb 0 0", 6, 100 << 10, "5"},
		{"over the limit after the batch ended", "normal 40kb 0 0", 16, 20 << 10, "12"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, addr := testutil.StartServer(t, nil)
			c := testutil.MustDial(t, addr)
			value := strings.Repeat("x", tc.size)
			for range tc.values {
				c.DoS("RPUSH", "k", value)
			}
			c.DoS("CONFIG", "SET", "client-output-buffer-limit", tc.limit)
			conn, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			pipeline := strings.Repeat("*2\r\n$4\r\nLPOP\r\n$1\r\nk\r\n", tc.values)
			if _, err := io.WriteString(conn, pipeline); err != nil {
				t.Fatal(err)
			}
			// Reading ends when the server closes the connection.
			if _, err := io.Copy(io.Discard, conn); errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatal("the server did not close the connection")
			}
			if got := c.DoS("LLEN", "k"); !strings.Contains(got, tc.wantRemaining) {
				t.Errorf("LLEN = %s, want %s", got, tc.wantRemaining)
			}
		})
	}
}
