// Tests that a write's AOF bytes reach the kernel before its reply is sent,
// for every appendfsync policy, so kill -9 never loses an acknowledged write.
package server_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestAOF_ReplyAfterKernelWrite pauses the background AOF writer, so nothing
// but the reply path can write the AOF buffer, then checks that the file
// already holds every acknowledged write when its reply arrives. Reading the
// file sees the page cache, which is what survives kill -9.
func TestAOF_ReplyAfterKernelWrite(t *testing.T) {
	for _, fsync := range []string{"always", "everysec", "no"} {
		t.Run(fsync, func(t *testing.T) {
			dir := t.TempDir()
			s, addr := testutil.StartServer(t, func(c *config.Config) {
				c.Dir = dir
				c.AppendOnly.Store(true)
				c.AppendFsync = fsync
			})
			aof := filepath.Join(dir, s.Config().AppendFilename)
			s.PauseAOFWriter(true)
			c := testutil.MustDial(t, addr)

			if got := c.DoS("SET", "ack:single", "v1"); got != "+OK" {
				t.Fatalf("SET: got %s, want +OK", got)
			}
			requireInAOF(t, aof, "ack:single")

			// A pipeline is acknowledged by one flush; all of it must be in.
			var pipe []byte
			for _, k := range []string{"ack:p1", "ack:p2", "ack:p3"} {
				pipe = resp.AppendCommandStrings(pipe, "SET", k, "v")
			}
			if _, err := c.Conn.Write(pipe); err != nil {
				t.Fatal(err)
			}
			for i := range 3 {
				v, err := c.Read()
				if err != nil || string(v.Str) != "OK" {
					t.Fatalf("pipelined SET %d: got %v, %v", i, v, err)
				}
			}
			for _, k := range []string{"ack:p1", "ack:p2", "ack:p3"} {
				requireInAOF(t, aof, k)
			}

			// MULTI/EXEC propagates from the EXEC handler.
			c.DoS("MULTI")
			c.DoS("SET", "ack:tx", "v")
			if got := c.DoS("EXEC"); got != "*[+OK]" {
				t.Fatalf("EXEC: got %s", got)
			}
			requireInAOF(t, aof, "ack:tx")

			// Scripts propagate their effects.
			if got := c.DoS("EVAL", "return redis.call('SET', KEYS[1], 'v')", "1", "ack:lua"); got != "+OK" {
				t.Fatalf("EVAL: got %s", got)
			}
			requireInAOF(t, aof, "ack:lua")
		})
	}
}

// TestAOF_BatchesKeepOrder: under everysec and no, clients write AOF batches
// outside the propagator lock. With concurrent writers and rewrites, the
// replayed file must still hold every write once, in order.
func TestAOF_BatchesKeepOrder(t *testing.T) {
	for _, fsync := range []string{"everysec", "no"} {
		t.Run(fsync, func(t *testing.T) {
			const writers, pushes = 8, 300
			dir := t.TempDir()
			mutate := func(c *config.Config) {
				c.Dir = dir
				c.AppendOnly.Store(true)
				c.AppendFsync = fsync
			}
			s, addr := testutil.StartServer(t, mutate)
			admin := testutil.MustDial(t, addr)
			var wg sync.WaitGroup
			for w := range writers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					c := testutil.MustDial(t, addr)
					for i := range pushes {
						c.DoS("RPUSH", "order:"+strconv.Itoa(w), strconv.Itoa(i))
						c.DoS("INCR", "order:total")
					}
				}()
			}
			for range 3 {
				admin.DoS("BGREWRITEAOF")
				waitInfoField(t, admin, "persistence", "aof_rewrite_in_progress:0")
			}
			wg.Wait()
			if err := s.Shutdown(false); err != nil {
				t.Fatal(err)
			}
			_, addr = testutil.StartServer(t, mutate)
			c := testutil.MustDial(t, addr)
			if got, want := c.DoS("GET", "order:total"), strconv.Quote(strconv.Itoa(writers*pushes)); got != want {
				t.Errorf("GET order:total after restart: got %s, want %s", got, want)
			}
			for w := range writers {
				v, err := c.Do("LRANGE", "order:"+strconv.Itoa(w), "0", "-1")
				if err != nil {
					t.Fatal(err)
				}
				if len(v.Elems) != pushes {
					t.Fatalf("writer %d: %d elements after restart, want %d", w, len(v.Elems), pushes)
				}
				for i, e := range v.Elems {
					if string(e.Str) != strconv.Itoa(i) {
						t.Fatalf("writer %d: element %d is %q after restart, want %d", w, i, e.Str, i)
					}
				}
			}
		})
	}
}

// requireInAOF fails unless the AOF file contains key.
func requireInAOF(t *testing.T, path, key string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(key)) {
		t.Fatalf("write to %q was acknowledged but is not in the AOF file (%d bytes)", key, len(data))
	}
}
