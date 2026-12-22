// Tests and benchmarks of the read deadline that backs up timeout (the idle
// client timeout) in the goroutine client loop: it is moved about once a
// second, not before every request, it never comes before the timeout, and
// it is cleared when timeout is turned off or the client subscribes.

package server_test

import (
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// startWithTimeout starts a server whose timeout is to seconds.
func startWithTimeout(t testing.TB, to string) (*server.Server, string) {
	t.Helper()
	return testutil.StartServer(t, func(c *config.Config) {
		if err := c.Set("timeout", to, true); err != nil {
			t.Fatal(err)
		}
	})
}

// TestIdleDeadline_NotSetPerRequest serves 200 requests, one per read, with
// timeout on: the deadline is set once or twice, not once per request.
func TestIdleDeadline_NotSetPerRequest(t *testing.T) {
	s, _ := startWithTimeout(t, "300")
	chunks := make([][]byte, 200)
	for i := range chunks {
		chunks[i] = resp.AppendCommandStrings(nil, "PING")
	}
	conn := serveScript(s, chunks...)
	if n := len(conn.deadlines); n == 0 || n > 3 {
		t.Fatalf("200 requests set the read deadline %d times, want 1 to 3", n)
	}
	if got := replies(t, conn); len(got) != 200 {
		t.Fatalf("got %d replies, want 200", len(got))
	}
}

// TestIdleDeadline_NeverBeforeTimeout checks every deadline set lies at
// least timeout after the moment it was set, and at most a few seconds
// later: the cron closes idle clients (checkClientTimeouts), the deadline
// only backs it up.
func TestIdleDeadline_NeverBeforeTimeout(t *testing.T) {
	s, _ := startWithTimeout(t, "300")
	conn := serveScript(s, resp.AppendCommandStrings(nil, "PING"), resp.AppendCommandStrings(nil, "PING"))
	if len(conn.deadlines) == 0 {
		t.Fatal("no read deadline set with timeout 300")
	}
	for i, d := range conn.deadlines {
		ahead := d.Sub(conn.setAt[i])
		if ahead < 300*time.Second-50*time.Millisecond || ahead > 305*time.Second {
			t.Fatalf("deadline %d is %v ahead, want about 300s to 305s", i, ahead)
		}
	}
}

// TestIdleDeadline_ClearedWhenTimeoutOff turns timeout off from the client
// itself: the deadline set before is cleared, so it cannot close the client.
func TestIdleDeadline_ClearedWhenTimeoutOff(t *testing.T) {
	s, _ := startWithTimeout(t, "300")
	conn := serveScript(s,
		resp.AppendCommandStrings(nil, "PING"),
		resp.AppendCommandStrings(nil, "CONFIG", "SET", "timeout", "0"),
		resp.AppendCommandStrings(nil, "PING"))
	if len(conn.deadlines) < 2 {
		t.Fatalf("deadlines %v: want one set and one cleared", conn.deadlines)
	}
	if last := conn.deadlines[len(conn.deadlines)-1]; !last.IsZero() {
		t.Fatalf("last read deadline %v after timeout 0, want none", last)
	}
}

// TestIdleDeadline_ClearedForPubSub subscribes: the subscriber gets no
// deadline, as timeout does not apply to it.
func TestIdleDeadline_ClearedForPubSub(t *testing.T) {
	s, _ := startWithTimeout(t, "300")
	conn := serveScript(s,
		resp.AppendCommandStrings(nil, "PING"),
		resp.AppendCommandStrings(nil, "SUBSCRIBE", "ch"),
		resp.AppendCommandStrings(nil, "PING"))
	if len(conn.deadlines) < 2 {
		t.Fatalf("deadlines %v: want one set and one cleared", conn.deadlines)
	}
	if last := conn.deadlines[len(conn.deadlines)-1]; !last.IsZero() {
		t.Fatalf("subscriber's read deadline %v, want none", last)
	}
}

// TestIdleTimeout_Goroutine checks timeout over a real socket in goroutine
// mode: an idle client is closed within a few seconds, and one that sends a
// request every 300 ms for longer than timeout stays.
func TestIdleTimeout_Goroutine(t *testing.T) {
	_, addr := startWithTimeout(t, "1")
	busy := testutil.MustDial(t, addr)
	idle := testutil.MustDial(t, addr)
	if got := idle.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING = %s", got)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 10 {
			if got := busy.DoS("PING"); got != "+PONG" {
				t.Errorf("busy client PING = %s", got)
				return
			}
			time.Sleep(300 * time.Millisecond)
		}
	}()
	_ = idle.Conn.SetReadDeadline(time.Now().Add(6 * time.Second))
	start := time.Now()
	var one [1]byte
	if _, err := idle.Conn.Read(one[:]); err != io.EOF {
		t.Fatalf("idle client read = %v, want EOF", err)
	}
	if d := time.Since(start); d < 800*time.Millisecond {
		t.Fatalf("idle client closed after %v, before timeout 1s", d)
	}
	wg.Wait()
}

// oneByOneConn is a net.Conn that returns req once per read, n times, then
// io.EOF, and discards writes. Its read deadlines go to a real TCP socket,
// so a deadline costs what it costs on a client's socket (a runtime timer
// update), while reads and writes cost no system calls.
type oneByOneConn struct {
	req  []byte
	left int
	tcp  *net.TCPConn
}

// Read returns req until n reads are done.
func (c *oneByOneConn) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, io.EOF
	}
	c.left--
	return copy(p, c.req), nil
}

// Write discards p.
func (c *oneByOneConn) Write(p []byte) (int, error) { return len(p), nil }

// Close does nothing; the benchmark closes the socket.
func (c *oneByOneConn) Close() error { return nil }

// LocalAddr returns the socket's local address.
func (c *oneByOneConn) LocalAddr() net.Addr { return c.tcp.LocalAddr() }

// RemoteAddr returns the socket's peer, a loopback address.
func (c *oneByOneConn) RemoteAddr() net.Addr { return c.tcp.RemoteAddr() }

// SetDeadline sets the socket's deadlines.
func (c *oneByOneConn) SetDeadline(t time.Time) error { return c.tcp.SetDeadline(t) }

// SetReadDeadline sets the socket's read deadline.
func (c *oneByOneConn) SetReadDeadline(t time.Time) error { return c.tcp.SetReadDeadline(t) }

// SetWriteDeadline sets the socket's write deadline.
func (c *oneByOneConn) SetWriteDeadline(t time.Time) error { return c.tcp.SetWriteDeadline(t) }

// benchUnpipelined serves b.N PINGs, one per read, through the client loop
// of a server with timeout to; one op is one request.
func benchUnpipelined(b *testing.B, to string) {
	s, _ := startWithTimeout(b, to)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = ln.Close() }() // best-effort: test cleanup
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		accepted <- c
	}()
	dial, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = dial.Close() }() // best-effort: test cleanup
	peer := <-accepted
	if peer == nil {
		b.Fatal("accept failed")
	}
	defer func() { _ = peer.Close() }() // best-effort: test cleanup
	conn := &oneByOneConn{req: resp.AppendCommandStrings(nil, "PING"), left: b.N, tcp: peer.(*net.TCPConn)}
	b.ReportAllocs()
	b.ResetTimer()
	s.ServeConn(conn)
}

// BenchmarkUnpipelinedTimeoutOff is the control: timeout 0 sets no
// deadline.
func BenchmarkUnpipelinedTimeoutOff(b *testing.B) { benchUnpipelined(b, "0") }

// BenchmarkUnpipelinedTimeout300 has timeout 300, which before this change
// moved the socket's read deadline before every request.
func BenchmarkUnpipelinedTimeout300(b *testing.B) { benchUnpipelined(b, "300") }

// BenchmarkPingRoundTripTimeout300 runs PING round trips over loopback TCP
// from GOMAXPROCS clients at once with timeout 300: the whole request path,
// system calls and scheduler included.
func BenchmarkPingRoundTripTimeout300(b *testing.B) {
	_, addr := startWithTimeout(b, "300")
	req := resp.AppendCommandStrings(nil, "PING")
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			b.Error(err)
			return
		}
		defer func() { _ = c.Close() }() // best-effort: test cleanup
		buf := make([]byte, 64)
		for pb.Next() {
			if _, err := c.Write(req); err != nil {
				b.Error(err)
				return
			}
			if _, err := io.ReadAtLeast(c, buf, len("+PONG\r\n")); err != nil {
				b.Error(err)
				return
			}
		}
	})
}
