//go:build linux

// Integration tests for net-mode epoll: requests served by the event loops,
// and every kind of hand-over to a goroutine.

package server_test

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// startEpoll starts a server in net-mode epoll; mutate may change more.
func startEpoll(t *testing.T, mutate func(c *config.Config)) string {
	t.Helper()
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		if err := c.Set("net-mode", "epoll", true); err != nil {
			t.Fatal(err)
		}
		if mutate != nil {
			mutate(c)
		}
	})
	return addr
}

// TestEpoll_Basics checks INFO's multiplexing_api and plain commands.
func TestEpoll_Basics(t *testing.T) {
	c := testutil.MustDial(t, startEpoll(t, nil))
	info, err := c.Do("INFO", "server")
	if err != nil || !strings.Contains(string(info.Str), "multiplexing_api:epoll") {
		t.Fatalf("INFO server: %v\n%s", err, info.Str)
	}
	if got := c.DoS("SET", "k", "v"); got != "+OK" {
		t.Fatalf("SET = %s", got)
	}
	if got := c.DoS("GET", "k"); got != `"v"` {
		t.Fatalf("GET = %s", got)
	}
	if got := c.DoS("NOSUCHCMD"); !strings.HasPrefix(got, "-ERR unknown command") {
		t.Fatalf("unknown command = %s", got)
	}
	if got := c.DoS("CONFIG", "GET", "net-mode"); !strings.Contains(got, "epoll") {
		t.Fatalf("CONFIG GET net-mode = %s", got)
	}
}

// TestEpoll_SplitPipeline writes a long pipeline in odd-sized pieces and
// checks every reply arrives in order.
func TestEpoll_SplitPipeline(t *testing.T) {
	c := testutil.MustDial(t, startEpoll(t, nil))
	const n = 2000
	var buf []byte
	for range n {
		buf = resp.AppendCommandStrings(buf, "INCR", "ctr")
	}
	go func() {
		for i := 0; i < len(buf); i += 333 {
			_, _ = c.Conn.Write(buf[i:min(i+333, len(buf))])
			time.Sleep(50 * time.Microsecond)
		}
	}()
	for i := 1; i <= n; i++ {
		v, err := c.Read()
		if err != nil || v.Int != int64(i) {
			t.Fatalf("reply %d = %+v, %v", i, v, err)
		}
	}
}

// TestEpoll_HandOffSlowInput checks input the loop's parser does not take:
// an inline command, a value larger than the read buffer, and a protocol
// error, each answered as in goroutine mode.
func TestEpoll_HandOffSlowInput(t *testing.T) {
	addr := startEpoll(t, nil)
	c := testutil.MustDial(t, addr)
	if _, err := c.Conn.Write([]byte("PING\r\n")); err != nil {
		t.Fatal(err)
	}
	if v, err := c.Read(); err != nil || string(v.Str) != "PONG" {
		t.Fatalf("inline PING = %+v, %v", v, err)
	}
	if got := c.DoS("SET", "a", "b"); got != "+OK" {
		t.Fatalf("SET after hand-over = %s", got)
	}
	c2 := testutil.MustDial(t, addr)
	big := strings.Repeat("x", 3<<20)
	if got := c2.DoS("SET", "big", big); got != "+OK" {
		t.Fatalf("SET 3 MiB = %.60s", got)
	}
	if v, err := c2.Do("GET", "big"); err != nil || string(v.Str) != big {
		t.Fatalf("GET 3 MiB: %d bytes, %v", len(v.Str), err)
	}
	c3 := testutil.MustDial(t, addr)
	if _, err := c3.Conn.Write([]byte("*1\r\n$x\r\n")); err != nil {
		t.Fatal(err)
	}
	if v, err := c3.Read(); err != nil || !strings.Contains(string(v.Str), "Protocol error") {
		t.Fatalf("protocol error reply = %+v, %v", v, err)
	}
}

// TestEpoll_BlockingHandsOff checks that BLPOP moves its client off the loop
// while other clients keep being served, and is woken by a push.
func TestEpoll_BlockingHandsOff(t *testing.T) {
	addr := startEpoll(t, func(c *config.Config) {
		_ = c.Set("threads", "1", true) // one loop: a stuck loop would show
	})
	blocked := testutil.MustDial(t, addr)
	if err := blocked.Send("BLPOP", "q", "5"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	other := testutil.MustDial(t, addr)
	start := time.Now()
	for range 10 {
		if got := other.DoS("PING"); got != "+PONG" {
			t.Fatalf("PING = %s", got)
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("other client took %v while BLPOP waited", d)
	}
	if got := other.DoS("RPUSH", "q", "x"); got != ":1" {
		t.Fatalf("RPUSH = %s", got)
	}
	v, err := blocked.Read()
	if err != nil || len(v.Elems) != 2 || string(v.Elems[1].Str) != "x" {
		t.Fatalf("BLPOP = %+v, %v", v, err)
	}
	if got := blocked.DoS("GET", "nope"); got != "(nil)" {
		t.Fatalf("GET after BLPOP = %s", got)
	}
}

// TestEpoll_PubSub checks SUBSCRIBE (handed off) and PUBLISH (on a loop).
func TestEpoll_PubSub(t *testing.T) {
	addr := startEpoll(t, nil)
	sub := testutil.MustDial(t, addr)
	if v, err := sub.Do("SUBSCRIBE", "ch"); err != nil || len(v.Elems) != 3 {
		t.Fatalf("SUBSCRIBE = %+v, %v", v, err)
	}
	pub := testutil.MustDial(t, addr)
	if got := pub.DoS("PUBLISH", "ch", "hello"); got != ":1" {
		t.Fatalf("PUBLISH = %s", got)
	}
	v, err := sub.Read()
	if err != nil || len(v.Elems) != 3 || string(v.Elems[2].Str) != "hello" {
		t.Fatalf("message = %+v, %v", v, err)
	}
}

// TestEpoll_ScriptsAndTransactions checks EVAL (handed off) and MULTI/EXEC
// (on the loop).
func TestEpoll_ScriptsAndTransactions(t *testing.T) {
	addr := startEpoll(t, nil)
	c := testutil.MustDial(t, addr)
	if got := c.DoS("EVAL", "return redis.call('INCR', KEYS[1])", "1", "n"); got != ":1" {
		t.Fatalf("EVAL = %s", got)
	}
	m := testutil.MustDial(t, addr)
	m.DoS("MULTI")
	m.DoS("INCR", "n")
	m.DoS("INCR", "n")
	if v, err := m.Do("EXEC"); err != nil || len(v.Elems) != 2 || v.Elems[1].Int != 3 {
		t.Fatalf("EXEC = %+v, %v", v, err)
	}
}

// TestEpoll_ClientKillAndQuit checks that CLIENT KILL and QUIT close a loop
// client's connection.
func TestEpoll_ClientKillAndQuit(t *testing.T) {
	addr := startEpoll(t, nil)
	victim := testutil.MustDial(t, addr)
	id := victim.DoS("CLIENT", "ID")
	admin := testutil.MustDial(t, addr)
	if got := admin.DoS("CLIENT", "KILL", "ID", strings.TrimPrefix(id, ":")); got != ":1" {
		t.Fatalf("CLIENT KILL = %s", got)
	}
	if _, err := victim.Read(); err == nil {
		t.Fatal("killed connection still open")
	}
	q := testutil.MustDial(t, addr)
	if got := q.DoS("QUIT"); got != "+OK" {
		t.Fatalf("QUIT = %s", got)
	}
	_ = q.Conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadAll(q.Conn); err != nil {
		t.Fatalf("after QUIT: %v", err)
	}
}

// TestEpoll_IdleTimeout checks that timeout closes an idle loop client.
func TestEpoll_IdleTimeout(t *testing.T) {
	addr := startEpoll(t, func(c *config.Config) { _ = c.Set("timeout", "1", true) })
	c := testutil.MustDial(t, addr)
	c.DoS("PING")
	_ = c.Conn.SetReadDeadline(time.Now().Add(6 * time.Second))
	var one [1]byte
	if _, err := c.Conn.Read(one[:]); err != io.EOF {
		t.Fatalf("idle client read = %v, want EOF", err)
	}
}

// TestEpoll_Auth checks NOAUTH and AUTH on a loop.
func TestEpoll_Auth(t *testing.T) {
	addr := startEpoll(t, func(c *config.Config) { _ = c.Set("requirepass", "pw", true) })
	c := testutil.MustDial(t, addr)
	if got := c.DoS("GET", "k"); !strings.HasPrefix(got, "-NOAUTH") {
		t.Fatalf("GET before AUTH = %s", got)
	}
	if got := c.DoS("AUTH", "pw"); got != "+OK" {
		t.Fatalf("AUTH = %s", got)
	}
	if got := c.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING = %s", got)
	}
}

// TestEpoll_ManyClients runs concurrent pipelining clients and checks the
// total.
func TestEpoll_ManyClients(t *testing.T) {
	addr := startEpoll(t, nil)
	const clients, per = 40, 250
	var wg sync.WaitGroup
	errs := make(chan error, clients)
	for range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := testutil.Dial(addr)
			if err != nil {
				errs <- err
				return
			}
			defer func() { _ = c.Close() }()
			var buf []byte
			for range per {
				buf = resp.AppendCommandStrings(buf, "INCR", "total")
			}
			if _, err := c.Conn.Write(buf); err != nil {
				errs <- err
				return
			}
			for range per {
				if _, err := c.Read(); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	c := testutil.MustDial(t, addr)
	if got := c.DoS("GET", "total"); got != strconv.Quote(fmt.Sprint(clients*per)) {
		t.Fatalf("total = %s, want %d", got, clients*per)
	}
}

// TestEpoll_LargeReplyToSlowReader checks that a reply larger than the
// socket buffers reaches a client that reads slowly, complete and in order
// (the loop hands the rest to a goroutine), and that the loop serves others
// meanwhile. One loop, so a loop waiting on the slow reader would show.
func TestEpoll_LargeReplyToSlowReader(t *testing.T) {
	addr := startEpoll(t, func(c *config.Config) { _ = c.Set("threads", "1", true) })
	c := testutil.MustDial(t, addr)
	big := bytes.Repeat([]byte("y"), 8<<20)
	if got := c.DoS("SET", "big", string(big)); got != "+OK" {
		t.Fatalf("SET = %.40s", got)
	}
	if err := c.Send("GET", "big"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // the reply fills the socket buffers
	other := testutil.MustDial(t, addr)
	if got := other.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING = %s", got)
	}
	v, err := c.Read()
	if err != nil || !bytes.Equal(v.Str, big) {
		t.Fatalf("GET big: %d bytes, %v", len(v.Str), err)
	}
	if got := c.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING after the large reply = %s", got)
	}
}
