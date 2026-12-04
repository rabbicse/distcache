//go:build !windows

// Zero-loss kill test: every write acknowledged before a SIGKILL must be
// present after a restart, for each appendfsync policy. SIGKILL leaves the
// kernel page cache intact, so this checks that a reply is sent only after
// the write's AOF bytes were handed to the kernel; it does not test fsync.
package e2e

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
)

func TestCrashKeepsEveryAcknowledgedWrite(t *testing.T) {
	tests := []struct {
		fsync string
		// killAfter is how many acknowledged writes, over all connections,
		// trigger the kill; always fsyncs each batch, so it gets fewer.
		killAfter int64
	}{
		{"everysec", 20000},
		{"no", 20000},
		{"always", 400},
	}
	for _, tc := range tests {
		t.Run(tc.fsync, func(t *testing.T) {
			for _, conns := range []int{1, 8} {
				t.Run(fmt.Sprintf("conns=%d", conns), func(t *testing.T) {
					crashAndCheck(t, tc.fsync, conns, tc.killAfter, 0)
				})
			}
		})
	}
}

// TestCrashKeepsEveryAcknowledgedWriteWithReplicas repeats the kill test with
// two replica processes attached to the master, so the shared replication
// stream is being fanned out while the master dies.
func TestCrashKeepsEveryAcknowledgedWriteWithReplicas(t *testing.T) {
	crashAndCheck(t, "everysec", 8, 20000, 2)
}

// crashAndCheck runs conns connections of sequential SETs, kills the server
// with SIGKILL once killAfter writes are acknowledged, restarts it on the
// same directory and requires every acknowledged key. With replicas > 0 that
// many replica processes are attached to the master before the load starts.
func crashAndCheck(t *testing.T, fsync string, conns int, killAfter int64, replicas int) {
	dir := t.TempDir()
	args := []string{"--appendonly", "yes", "--appendfsync", fsync}
	p := startProc(t, dir, args...)
	for range replicas {
		r := startProc(t, t.TempDir())
		replicate(t, r.rc, p.rc.Options().Addr)
	}

	acked := make([]int, conns) // per connection: SETs 0..acked-1 got +OK
	var total atomic.Int64
	reached := make(chan struct{})
	var once sync.Once
	var wg sync.WaitGroup
	for w := range conns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := context.Background()
			for i := 0; ; i++ {
				if p.rc.Set(ctx, fmt.Sprintf("ack:%d:%d", w, i), i, 0).Err() != nil {
					return // server killed
				}
				acked[w] = i + 1
				if total.Add(1) >= killAfter {
					once.Do(func() { close(reached) })
				}
			}
		}()
	}
	<-reached
	if err := p.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_, _ = p.cmd.Process.Wait() // reap; exit status is "killed"
	wg.Wait()

	p2 := startProc(t, dir, args...)
	ctx := context.Background()
	missing, required := 0, 0
	for w, n := range acked {
		required += n
		for lo := 0; lo < n; lo += 500 {
			hi := min(lo+500, n)
			keys := make([]string, 0, hi-lo)
			for i := lo; i < hi; i++ {
				keys = append(keys, fmt.Sprintf("ack:%d:%d", w, i))
			}
			vals, err := p2.rc.MGet(ctx, keys...).Result()
			if err != nil {
				t.Fatal(err)
			}
			for j, v := range vals {
				if s, _ := v.(string); s != strconv.Itoa(lo+j) {
					if missing < 5 {
						t.Errorf("%s = %v after restart, want %d (acknowledged before the kill)", keys[j], v, lo+j)
					}
					missing++
				}
			}
		}
	}
	if required < int(killAfter) {
		t.Fatalf("only %d writes acknowledged, want at least %d", required, killAfter)
	}
	if missing > 0 {
		t.Fatalf("%s, %d connections: %d of %d acknowledged writes lost by SIGKILL", fsync, conns, missing, required)
	}
	t.Logf("%s, %d connections: all %d acknowledged writes present after SIGKILL", fsync, conns, required)
}
