// Integration tests for client output buffer limits: stalled pub/sub,
// MONITOR and replica connections are closed at their class's hard or soft
// limit, a normal client is closed on a reply above the normal hard limit,
// and queued output shows up in INFO memory.

package server_test

import (
	"bytes"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// obufMsg is the payload size the tests publish or write per command.
const obufMsg = 64 << 10

// infoInt returns the integer value of field in INFO section, or -1 when the
// field is missing.
func infoInt(t *testing.T, c *testutil.Client, section, field string) int64 {
	t.Helper()
	v, err := c.Do("INFO", section)
	if err != nil {
		t.Fatalf("INFO %s: %v", section, err)
	}
	for _, line := range strings.Split(string(v.Str), "\r\n") {
		if val, ok := strings.CutPrefix(line, field+":"); ok {
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil {
				t.Fatalf("INFO %s %s: %q", section, field, val)
			}
			return n
		}
	}
	return -1
}

// obufSetLimit runs CONFIG SET client-output-buffer-limit v on c.
func obufSetLimit(t *testing.T, c *testutil.Client, v string) {
	t.Helper()
	if got := c.DoS("CONFIG", "SET", "client-output-buffer-limit", v); got != "+OK" {
		t.Fatalf("CONFIG SET client-output-buffer-limit %q: %s", v, got)
	}
}

// stalledConn dials addr with a tiny receive buffer, sends cmd and never
// reads, so the server's output to it piles up.
func stalledConn(t *testing.T, addr string, cmd ...string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetReadBuffer(4096)
	}
	if _, err := conn.Write(resp.AppendCommandStrings(nil, cmd...)); err != nil {
		t.Fatal(err)
	}
	return conn
}

// waitNumSub polls PUBSUB NUMSUB until channel ch has n subscribers.
func waitNumSub(t *testing.T, c *testutil.Client, ch string, n int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		v, err := c.Do("PUBSUB", "NUMSUB", ch)
		if err == nil && len(v.Elems) == 2 && v.Elems[1].Int == n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("channel %s never reached %d subscribers", ch, n)
}

// publishUntilClosed publishes obufMsg-byte messages on ch until INFO stats
// reports want output-limit disconnections, and returns how many it sent.
func publishUntilClosed(t *testing.T, c *testutil.Client, ch string, want int64) int {
	t.Helper()
	payload := strings.Repeat("x", obufMsg)
	deadline := time.Now().Add(10 * time.Second)
	for i := 0; i < 2000 && time.Now().Before(deadline); i++ {
		if got := infoInt(t, c, "stats", "client_output_buffer_limit_disconnections"); got >= want {
			return i
		}
		if _, err := c.Do("PUBLISH", ch, payload); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatalf("client_output_buffer_limit_disconnections never reached %d", want)
	return 0
}

// TestStalledSubscriberClosedAtHardLimit checks that a subscriber that never
// reads is closed once its queued output passes the pubsub hard limit, that
// its memory is released, and that a reading subscriber loses nothing.
func TestStalledSubscriberClosedAtHardLimit(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	ctl := testutil.MustDial(t, addr)
	obufSetLimit(t, ctl, "pubsub 1mb 0 0")
	stalledConn(t, addr, "SUBSCRIBE", "ch")
	reader := testutil.MustDial(t, addr)
	if err := reader.Send("SUBSCRIBE", "ch"); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Read(); err != nil {
		t.Fatal(err)
	}
	waitNumSub(t, ctl, "ch", 2)
	var received atomic.Int64 // messages read, or -1 once the read failed
	go func() {
		for {
			v, err := reader.Read()
			if err != nil {
				received.Store(-1)
				return
			}
			if len(v.Elems) == 3 && len(v.Elems[2].Str) == obufMsg {
				received.Add(1)
			}
		}
	}()
	sent := publishUntilClosed(t, ctl, "ch", 1)
	deadline := time.Now().Add(10 * time.Second)
	for n := received.Load(); n != int64(sent); n = received.Load() {
		if n < 0 {
			t.Fatal("reading subscriber was disconnected")
		}
		if time.Now().After(deadline) {
			t.Fatalf("reading subscriber got %d of %d messages", n, sent)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for {
		if m := infoInt(t, ctl, "memory", "mem_clients_normal"); m < 1<<20 {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("mem_clients_normal stayed at %d", m)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := infoInt(t, ctl, "stats", "evicted_clients"); got != 0 {
		t.Fatalf("got evicted_clients %d after a byte-limit close, want 0", got)
	}
}

// TestSoftLimitAfterSeconds checks that a stalled subscriber over the pubsub
// soft limit is closed only after it stays over it for soft-seconds.
func TestSoftLimitAfterSeconds(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	ctl := testutil.MustDial(t, addr)
	obufSetLimit(t, ctl, "pubsub 0 256kb 1")
	stalledConn(t, addr, "SUBSCRIBE", "ch")
	waitNumSub(t, ctl, "ch", 1)
	payload := strings.Repeat("x", obufMsg)
	for i := 0; infoInt(t, ctl, "memory", "mem_clients_normal") <= 256<<10; i++ {
		if i == 2000 {
			t.Fatal("output never passed the soft limit")
		}
		if _, err := ctl.Do("PUBLISH", "ch", payload); err != nil {
			t.Fatal(err)
		}
	}
	over := time.Now()
	if got := infoInt(t, ctl, "stats", "client_output_buffer_limit_disconnections"); got != 0 {
		t.Fatalf("closed at once over the soft limit (disconnections %d)", got)
	}
	for infoInt(t, ctl, "stats", "client_output_buffer_limit_disconnections") == 0 {
		if time.Since(over) > 10*time.Second {
			t.Fatal("never closed after soft-seconds")
		}
		// Keep the subscriber over the soft limit: where the kernel buffers
		// more (Windows autotunes the send buffer) the server's queue drains
		// into it, falls below the limit, and the soft-limit clock restarts.
		msg := "x"
		if infoInt(t, ctl, "memory", "mem_clients_normal") <= 256<<10 {
			msg = payload
		}
		if _, err := ctl.Do("PUBLISH", "ch", msg); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if d := time.Since(over); d <= time.Second {
		t.Fatalf("closed after %v, want more than 1s", d)
	}
}

// TestMonitorUsesPubSubLimits checks that a stalled MONITOR client is held to
// the pubsub class's limits.
func TestMonitorUsesPubSubLimits(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	ctl := testutil.MustDial(t, addr)
	obufSetLimit(t, ctl, "pubsub 1mb 0 0")
	stalledConn(t, addr, "MONITOR")
	deadline := time.Now().Add(5 * time.Second)
	for infoInt(t, ctl, "clients", "connected_clients") < 2 || !strings.Contains(clientList(t, ctl), "flags=O") {
		if time.Now().After(deadline) {
			t.Fatal("MONITOR client never registered")
		}
		time.Sleep(10 * time.Millisecond)
	}
	payload := strings.Repeat("x", obufMsg)
	deadline = time.Now().Add(10 * time.Second)
	for i := 0; infoInt(t, ctl, "stats", "client_output_buffer_limit_disconnections") < 1; i++ {
		if i == 2000 || time.Now().After(deadline) {
			t.Fatal("stalled MONITOR client was never closed")
		}
		if got := ctl.DoS("SET", "k", payload); got != "+OK" {
			t.Fatalf("SET: %s", got)
		}
	}
}

// TestReplicaOutputLimit checks that a replica that never reads is closed at
// the replica class's hard limit and leaves the replica list.
func TestReplicaOutputLimit(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	ctl := testutil.MustDial(t, addr)
	obufSetLimit(t, ctl, "replica 1mb 0 0")
	stalledConn(t, addr, "PSYNC", "?", "-1")
	deadline := time.Now().Add(5 * time.Second)
	for infoInt(t, ctl, "replication", "connected_slaves") != 1 {
		if time.Now().After(deadline) {
			t.Fatal("replica never attached")
		}
		time.Sleep(10 * time.Millisecond)
	}
	payload := strings.Repeat("x", obufMsg)
	deadline = time.Now().Add(10 * time.Second)
	for i := 0; infoInt(t, ctl, "stats", "client_output_buffer_limit_disconnections") < 1; i++ {
		if i == 2000 || time.Now().After(deadline) {
			t.Fatal("stalled replica was never closed")
		}
		if got := ctl.DoS("SET", "k"+strconv.Itoa(i%16), payload); got != "+OK" {
			t.Fatalf("SET: %s", got)
		}
	}
	for infoInt(t, ctl, "replication", "connected_slaves") != 0 {
		if time.Now().After(deadline) {
			t.Fatal("connected_slaves never dropped to 0")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for infoInt(t, ctl, "memory", "mem_clients_slaves") != 0 {
		if time.Now().After(deadline) {
			t.Fatal("mem_clients_slaves never dropped to 0")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestSlowReplica_DroppedAtHardLimitOthersStream checks that a stalled replica
// is closed at the replica hard limit while two reading replicas still
// receive every byte of the shared stream, and that the stream memory falls
// back to the backlog window afterwards.
func TestSlowReplica_DroppedAtHardLimitOthersStream(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	ctl := testutil.MustDial(t, addr)
	obufSetLimit(t, ctl, "replica 8mb 0 0")
	stalledConn(t, addr, "PSYNC", "?", "-1")
	recs := []*streamRecorder{recordStream(t, addr), recordStream(t, addr)}
	deadline := time.Now().Add(15 * time.Second)
	for infoInt(t, ctl, "replication", "connected_slaves") != 3 {
		if time.Now().After(deadline) {
			t.Fatal("replicas never attached")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The readers consume while the writes go in, so only the stalled
	// replica piles up. Every SET frame is the same size, so reading 64 frames'
	// worth never waits for more than the 96 writes provide.
	// Those writes (24 MiB) put the stalled replica well over the 8 MiB
	// limit, which leaves the readers room to lag under -race load.
	payload := strings.Repeat("x", 256<<10)
	frame := int64(len("*3\r\n$3\r\nSET\r\n$2\r\nk0\r\n$262144\r\n") + len(payload) + 2)
	got := make([][]byte, len(recs))
	errs := make([]error, len(recs))
	var wg sync.WaitGroup
	for i, r := range recs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := 0; k < 64; k++ {
				b, err := r.c.ReadRaw(frame)
				if err != nil {
					errs[i] = err
					return
				}
				got[i] = append(got[i], b...)
			}
		}()
	}
	for i := 0; i < 96; i++ {
		mustOK(t, ctl, "SET", "k"+strconv.Itoa(i%8), payload)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("reader %d: %v", i, err)
		}
	}
	for infoInt(t, ctl, "stats", "client_output_buffer_limit_disconnections") < 1 {
		if time.Now().After(deadline) {
			t.Fatal("stalled replica was never closed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := infoInt(t, ctl, "stats", "client_output_buffer_limit_disconnections"); n != 1 {
		t.Fatalf("disconnections %d, want 1", n)
	}
	for infoInt(t, ctl, "replication", "connected_slaves") != 2 {
		if time.Now().After(deadline) {
			t.Fatal("connected_slaves never dropped to 2")
		}
		time.Sleep(10 * time.Millisecond)
	}
	end := infoInt(t, ctl, "replication", "master_repl_offset")
	for i, r := range recs {
		b, err := r.c.ReadRaw(end - r.Start - int64(len(got[i])))
		if err != nil {
			t.Fatalf("reader %d tail: %v", i, err)
		}
		got[i] = append(got[i], b...)
	}
	if !bytes.Equal(got[0], got[1]) {
		t.Fatal("the two readers received different streams")
	}
	for infoInt(t, ctl, "memory", "mem_total_replication_buffers") != infoInt(t, ctl, "replication", "repl_backlog_histlen") {
		if time.Now().After(deadline) {
			t.Fatal("mem_total_replication_buffers never returned to repl_backlog_histlen")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestNormalHardLimitOnHugeReply checks that a reply above the normal hard
// limit closes the client instead of being sent, and that the default normal
// limit (none) lets the same reply through.
func TestNormalHardLimitOnHugeReply(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	ctl := testutil.MustDial(t, addr)
	big := strings.Repeat("v", 2<<20)
	if got := ctl.DoS("SET", "big", big); got != "+OK" {
		t.Fatalf("SET: %s", got)
	}
	obufSetLimit(t, ctl, "normal 1mb 0 0")
	c := testutil.MustDial(t, addr)
	if v, err := c.Do("GET", "big"); err == nil {
		t.Fatalf("GET over the normal hard limit returned a %d-byte reply", len(v.Str))
	} else if err != io.EOF && !strings.Contains(err.Error(), "reset") {
		t.Fatalf("GET: got %v, want EOF", err)
	}
	if got := infoInt(t, ctl, "stats", "client_output_buffer_limit_disconnections"); got != 1 {
		t.Fatalf("got client_output_buffer_limit_disconnections %d, want 1", got)
	}
	// Small replies stay under the limit.
	c2 := testutil.MustDial(t, addr)
	if got := c2.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING: %s", got)
	}
	obufSetLimit(t, ctl, "normal 0 0 0")
	v, err := c2.Do("GET", "big")
	if err != nil || len(v.Str) != len(big) {
		t.Fatalf("GET with no normal limit: %d bytes, %v", len(v.Str), err)
	}
}

// TestUsedMemoryCountsOutput checks that output queued for a stalled
// subscriber is part of used_memory.
func TestUsedMemoryCountsOutput(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	ctl := testutil.MustDial(t, addr)
	stalledConn(t, addr, "SUBSCRIBE", "ch")
	waitNumSub(t, ctl, "ch", 1)
	before := infoInt(t, ctl, "memory", "used_memory")
	payload := strings.Repeat("x", obufMsg)
	for i := 0; infoInt(t, ctl, "memory", "mem_clients_normal") < 512<<10; i++ {
		if i == 2000 {
			t.Fatal("output never reached 512 KiB")
		}
		if _, err := ctl.Do("PUBLISH", "ch", payload); err != nil {
			t.Fatal(err)
		}
	}
	if after := infoInt(t, ctl, "memory", "used_memory"); after-before < 512<<10 {
		t.Fatalf("used_memory rose by %d, want at least %d", after-before, 512<<10)
	}
	if list := clientList(t, ctl); !subscriberOmem(list) {
		t.Fatalf("CLIENT LIST shows no omem for the stalled subscriber: %s", list)
	}
}

// subscriberOmem reports whether a CLIENT LIST line for a subscriber shows at
// least 512 KiB in omem and a non-zero oll.
func subscriberOmem(list string) bool {
	for _, line := range strings.Split(list, "\n") {
		if !strings.Contains(line, "flags=P") {
			continue
		}
		var omem, oll int64
		for _, f := range strings.Fields(line) {
			if v, ok := strings.CutPrefix(f, "omem="); ok {
				omem, _ = strconv.ParseInt(v, 10, 64)
			}
			if v, ok := strings.CutPrefix(f, "oll="); ok {
				oll, _ = strconv.ParseInt(v, 10, 64)
			}
		}
		return omem >= 512<<10 && oll > 0
	}
	return false
}

// clientList returns CLIENT LIST's text.
func clientList(t *testing.T, c *testutil.Client) string {
	t.Helper()
	v, err := c.Do("CLIENT", "LIST")
	if err != nil {
		t.Fatal(err)
	}
	return string(v.Str)
}
