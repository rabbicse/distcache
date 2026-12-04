// Functional scenario: a subscriber that stops reading must not hurt the
// clients that use the server as a cache.
package functional_test

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestSlowSubscriberDoesNotTakeServerDown runs a cache workload of four
// clients while a stalled subscriber receives a publish flood under the
// limit "pubsub 2mb 1mb 5": the workload sees no error and the server
// disconnects the subscriber.
func TestSlowSubscriberDoesNotTakeServerDown(t *testing.T) {
	_, addr := newClient(t)
	ctl := testutil.MustDial(t, addr)
	if got := ctl.DoS("CONFIG", "SET", "client-output-buffer-limit", "pubsub 2mb 1mb 5"); got != "+OK" {
		t.Fatalf("CONFIG SET client-output-buffer-limit = %s", got)
	}

	// The stalled subscriber has a tiny receive buffer and never reads.
	stalled, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stalled.Close() })
	if tc, ok := stalled.(*net.TCPConn); ok {
		_ = tc.SetReadBuffer(4096)
	}
	if _, err := stalled.Write(resp.AppendCommandStrings(nil, "SUBSCRIBE", "flood")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the subscriber", func() bool {
		return ctl.DoS("PUBSUB", "NUMSUB", "flood") == `*["flood", :1]`
	})

	var stop atomic.Bool
	var errCount atomic.Int64
	var firstErr atomic.Value
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := testutil.Dial(addr)
			if err != nil {
				errCount.Add(1)
				firstErr.CompareAndSwap(nil, err.Error())
				return
			}
			defer func() { _ = c.Close() }() // best-effort: teardown
			for i := 0; !stop.Load(); i++ {
				key := fmt.Sprintf("w%d:%d", w, i%50)
				if got := c.DoS("SET", key, "v"); got != "+OK" {
					errCount.Add(1)
					firstErr.CompareAndSwap(nil, "SET: "+got)
				}
				if got := c.DoS("GET", key); got != `"v"` {
					errCount.Add(1)
					firstErr.CompareAndSwap(nil, "GET: "+got)
				}
			}
		}()
	}

	payload := strings.Repeat("x", 64<<10)
	closed := false
	deadline := time.Now().Add(15 * time.Second)
	for i := 0; !closed && i < 4000 && time.Now().Before(deadline); i++ {
		if got := ctl.DoS("PUBLISH", "flood", payload); got != ":1" && got != ":0" {
			t.Fatalf("PUBLISH = %s", got)
		}
		closed = ctl.DoS("PUBSUB", "NUMSUB", "flood") == `*["flood", :0]`
	}
	stop.Store(true)
	wg.Wait()
	if !closed {
		t.Fatal("the stalled subscriber was never disconnected")
	}
	if n := errCount.Load(); n != 0 {
		t.Fatalf("cache workload had %d errors, first: %v", n, firstErr.Load())
	}
	if got := ctl.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING after the flood = %s", got)
	}
}
