// Tests of the catch-up watcher against in-process fake RESP servers that
// answer INFO replication with scripted offsets. No Docker is needed.
package repl

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// infoServer is a fake server whose every INFO replication reply carries
// field with the value next returns; it counts the INFO commands.
type infoServer struct {
	addr  string
	calls atomic.Int64
}

// newInfoServer starts an infoServer that stops when t ends.
func newInfoServer(t *testing.T, field string, next func(call int64) int64) *infoServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &infoServer{addr: ln.Addr().String()}
	var wg sync.WaitGroup
	var conns sync.Map
	t.Cleanup(func() {
		ln.Close()
		conns.Range(func(k, _ any) bool { k.(net.Conn).Close(); return true })
		wg.Wait()
	})
	wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Store(c, true)
			wg.Go(func() {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					if err := skipCommand(r); err != nil {
						return
					}
					n := s.calls.Add(1)
					body := fmt.Sprintf("# Replication\r\nrole:x\r\n%s:%d\r\n", field, next(n))
					if _, err := fmt.Fprintf(c, "$%d\r\n%s\r\n", len(body), body); err != nil {
						return
					}
				}
			})
		}
	})
	return s
}

// skipCommand reads one RESP array of bulk strings.
func skipCommand(r *bufio.Reader) error {
	line, err := r.ReadString('\n')
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "*")))
	if err != nil {
		return err
	}
	for range n {
		line, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		size, err := strconv.Atoi(strings.TrimSpace(line[1:]))
		if err != nil {
			return err
		}
		if _, err := io.ReadFull(r, make([]byte, size+2)); err != nil {
			return err
		}
	}
	return nil
}

func TestWait_PollsUntilReplicasReachTheOffset(t *testing.T) {
	primary := newInfoServer(t, "master_repl_offset", func(int64) int64 { return 500 })
	// One replica gains 100 per read, the other is there at once.
	slow := newInfoServer(t, "slave_repl_offset", func(n int64) int64 { return 100 * n })
	fast := newInfoServer(t, "slave_repl_offset", func(int64) int64 { return 600 })
	w, err := Dial(primary.addr, []string{slow.addr, fast.addr})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	since := time.Now()
	took, err := w.Wait(context.Background(), since, time.Millisecond, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if took <= 0 || took > 5*time.Second {
		t.Errorf("took %s", took)
	}
	if got := slow.calls.Load(); got != 5 {
		t.Errorf("slow replica read %d times, want 5 (100..500)", got)
	}
	if got := fast.calls.Load(); got != 1 {
		t.Errorf("caught-up replica read %d times, want 1", got)
	}
	if got := primary.calls.Load(); got != 1 {
		t.Errorf("primary read %d times, want 1", got)
	}
}

func TestWait_MeasuresFromSince(t *testing.T) {
	primary := newInfoServer(t, "master_repl_offset", func(int64) int64 { return 1 })
	replica := newInfoServer(t, "slave_repl_offset", func(int64) int64 { return 1 })
	w, err := Dial(primary.addr, []string{replica.addr})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	took, err := w.Wait(context.Background(), time.Now().Add(-time.Second), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if took < time.Second {
		t.Errorf("took %s, want at least the 1s since the writes ended", took)
	}
}

func TestWait_Timeout(t *testing.T) {
	primary := newInfoServer(t, "master_repl_offset", func(int64) int64 { return 500 })
	replica := newInfoServer(t, "slave_repl_offset", func(int64) int64 { return 7 })
	w, err := Dial(primary.addr, []string{replica.addr})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	_, err = w.Wait(context.Background(), time.Now(), time.Millisecond, 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "did not catch up") || !strings.Contains(err.Error(), "slave_repl_offset 7") {
		t.Errorf("err = %v, want a timeout naming the offsets", err)
	}
}

func TestWait_Cancelled(t *testing.T) {
	primary := newInfoServer(t, "master_repl_offset", func(int64) int64 { return 500 })
	replica := newInfoServer(t, "slave_repl_offset", func(int64) int64 { return 0 })
	w, err := Dial(primary.addr, []string{replica.addr})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := w.Wait(ctx, time.Now(), time.Millisecond, time.Minute); err != context.DeadlineExceeded {
		t.Errorf("err = %v, want the context's error", err)
	}
}

func TestWait_MissingField(t *testing.T) {
	primary := newInfoServer(t, "something_else", func(int64) int64 { return 1 })
	replica := newInfoServer(t, "slave_repl_offset", func(int64) int64 { return 1 })
	w, err := Dial(primary.addr, []string{replica.addr})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if _, err := w.Wait(context.Background(), time.Now(), 0, time.Second); err == nil || !strings.Contains(err.Error(), "master_repl_offset") {
		t.Errorf("err = %v, want one naming master_repl_offset", err)
	}
}

func TestDial_NeedsReplicas(t *testing.T) {
	if _, err := Dial("127.0.0.1:1", nil); err == nil {
		t.Error("Dial without replicas succeeded")
	}
}

func TestField(t *testing.T) {
	info := "# Replication\r\nrole:slave\r\nslave_repl_offset:42\r\n"
	if got := Field(info, "slave_repl_offset"); got != "42" {
		t.Errorf("slave_repl_offset = %q", got)
	}
	if got := Field(info, "master_repl_offset"); got != "" {
		t.Errorf("missing field = %q", got)
	}
}
