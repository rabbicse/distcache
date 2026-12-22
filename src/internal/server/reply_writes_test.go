// Tests of how many socket writes the client loop makes: the replies to the
// commands that arrive in one read go out in one write, in goroutine mode
// and in net-mode epoll. A write is a system call, so these pin down the
// request path's system call count.

package server_test

import (
	"bytes"
	"io"
	"net"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// scriptConn is a net.Conn whose reads return the chunks of a script, one
// chunk per read, and then io.EOF. It records every write and every read
// deadline set on it, standing in for the system calls a socket would make.
type scriptConn struct {
	mu     sync.Mutex
	chunks [][]byte
	// out holds every byte written, writes counts the Write calls.
	out    []byte
	writes int
	// deadlines holds every read deadline set, in order, and setAt when
	// each was set.
	deadlines []time.Time
	setAt     []time.Time
}

// Read returns the next chunk of the script (or as much of it as fits in
// p), then io.EOF once the script is used up.
func (c *scriptConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.chunks) == 0 {
		return 0, io.EOF
	}
	n := copy(p, c.chunks[0])
	if c.chunks[0] = c.chunks[0][n:]; len(c.chunks[0]) == 0 {
		c.chunks = c.chunks[1:]
	}
	return n, nil
}

// Write records p as one write.
func (c *scriptConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writes++
	c.out = append(c.out, p...)
	return len(p), nil
}

// Close does nothing: the script ends the connection.
func (c *scriptConn) Close() error { return nil }

// LocalAddr returns a loopback address.
func (c *scriptConn) LocalAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 6379}
}

// RemoteAddr returns a loopback address, so protected mode lets it in.
func (c *scriptConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 50001}
}

// SetDeadline sets the read deadline.
func (c *scriptConn) SetDeadline(t time.Time) error { return c.SetReadDeadline(t) }

// SetReadDeadline records t and when it was set.
func (c *scriptConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadlines = append(c.deadlines, t)
	c.setAt = append(c.setAt, time.Now())
	return nil
}

// SetWriteDeadline does nothing.
func (c *scriptConn) SetWriteDeadline(time.Time) error { return nil }

// writeCount returns how many writes were made.
func (c *scriptConn) writeCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writes
}

// serveScript runs chunks through s's client loop as one connection's input
// and returns the connection once the loop has ended.
func serveScript(s *server.Server, chunks ...[]byte) *scriptConn {
	conn := &scriptConn{chunks: chunks}
	s.ServeConn(conn)
	return conn
}

// replies renders every reply written to conn.
func replies(t *testing.T, conn *scriptConn) []string {
	t.Helper()
	conn.mu.Lock()
	out := bytes.Clone(conn.out)
	conn.mu.Unlock()
	r := resp.NewReader(bytes.NewReader(out), 0)
	var got []string
	for {
		v, err := r.ReadValue()
		if err == io.EOF {
			return got
		}
		if err != nil {
			t.Fatalf("reply %d: %v", len(got), err)
		}
		got = append(got, testutil.Render(v, false))
	}
}

// incrs returns n INCR requests of key, encoded back to back.
func incrs(key string, n int) []byte {
	var b []byte
	for range n {
		b = resp.AppendCommandStrings(b, "INCR", key)
	}
	return b
}

// wantCounts checks that got are the replies 1..n of consecutive INCRs.
func wantCounts(t *testing.T, got []string, n int) {
	t.Helper()
	if len(got) != n {
		t.Fatalf("got %d replies, want %d: %q", len(got), n, got)
	}
	for i, g := range got {
		if want := ":" + strconv.Itoa(i+1); g != want {
			t.Fatalf("reply %d = %q, want %d", i, g, i+1)
		}
	}
}

// TestReplyWrites_PipelineOneWrite sends 16 requests in one read: their
// replies leave in a single write.
func TestReplyWrites_PipelineOneWrite(t *testing.T) {
	s, _ := testutil.StartServer(t, nil)
	conn := serveScript(s, incrs("ctr", 16))
	if n := conn.writeCount(); n != 1 {
		t.Fatalf("16 pipelined requests took %d writes, want 1", n)
	}
	wantCounts(t, replies(t, conn), 16)
}

// TestReplyWrites_TwoReadsTwoWrites sends two pipelines in two reads: one
// write for each.
func TestReplyWrites_TwoReadsTwoWrites(t *testing.T) {
	s, _ := testutil.StartServer(t, nil)
	conn := serveScript(s, incrs("ctr", 16), incrs("ctr", 16))
	if n := conn.writeCount(); n != 2 {
		t.Fatalf("two reads of 16 requests took %d writes, want 2", n)
	}
	wantCounts(t, replies(t, conn), 32)
}

// TestReplyWrites_UnpipelinedOneWriteEach sends one request per read, as a
// client that waits for each reply does: one write per request, none extra.
func TestReplyWrites_UnpipelinedOneWriteEach(t *testing.T) {
	s, _ := testutil.StartServer(t, nil)
	chunks := make([][]byte, 8)
	for i := range chunks {
		chunks[i] = incrs("ctr", 1)
	}
	conn := serveScript(s, chunks...)
	if n := conn.writeCount(); n != 8 {
		t.Fatalf("8 unpipelined requests took %d writes, want 8", n)
	}
	wantCounts(t, replies(t, conn), 8)
}

// TestReplyWrites_SplitRequestOneWrite cuts the fourth request of a
// pipeline across two reads: the replies of the first three wait for it and
// all four leave in one write, in order.
func TestReplyWrites_SplitRequestOneWrite(t *testing.T) {
	s, _ := testutil.StartServer(t, nil)
	all := incrs("ctr", 4)
	cut := len(all) - 7 // inside the fourth request
	conn := serveScript(s, bytes.Clone(all[:cut]), bytes.Clone(all[cut:]))
	if n := conn.writeCount(); n != 1 {
		t.Fatalf("a pipeline split inside a request took %d writes, want 1", n)
	}
	wantCounts(t, replies(t, conn), 4)
}

// TestReplyWrites_TCP checks the same over a real socket in every net mode
// this platform has: a pipeline of 16 sent in one write is answered with one
// write, and each of 8 round trips with one.
func TestReplyWrites_TCP(t *testing.T) {
	modes := []string{config.NetModeGoroutine}
	if runtime.GOOS == "linux" {
		modes = append(modes, config.NetModeEpoll)
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			s, addr := testutil.StartServer(t, func(c *config.Config) {
				if err := c.Set("net-mode", mode, true); err != nil {
					t.Fatal(err)
				}
			})
			c := testutil.MustDial(t, addr)
			idv, err := c.Do("CLIENT", "ID")
			if err != nil {
				t.Fatal(err)
			}
			id := idv.Int
			before := s.ClientReplyWrites(id)
			if _, err := c.Conn.Write(incrs("ctr", 16)); err != nil {
				t.Fatal(err)
			}
			for i := 1; i <= 16; i++ {
				if v, err := c.Read(); err != nil || v.Int != int64(i) {
					t.Fatalf("reply %d = %+v, %v", i, v, err)
				}
			}
			if d := s.ClientReplyWrites(id) - before; d != 1 {
				t.Fatalf("16 pipelined requests took %d writes, want 1", d)
			}
			before = s.ClientReplyWrites(id)
			for i := 17; i <= 24; i++ {
				if v, err := c.Do("INCR", "ctr"); err != nil || v.Int != int64(i) {
					t.Fatalf("INCR = %+v, %v; want %d", v, err, i)
				}
			}
			if d := s.ClientReplyWrites(id) - before; d != 8 {
				t.Fatalf("8 round trips took %d writes, want 8", d)
			}
		})
	}
}
