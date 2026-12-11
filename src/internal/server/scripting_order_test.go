// Scripts waiting for the keyspace run in the order they arrived.
package server_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// queueScripts holds scripts back, sends each of scripts from its own
// connection once the one before it is queued, and then lets them run. It
// returns the connections, replies unread.
func queueScripts(t *testing.T, s *server.Server, addr string, scripts [][]string) []*testutil.Client {
	t.Helper()
	release := s.HoldScripts()
	defer release()
	clients := make([]*testutil.Client, len(scripts))
	for i, args := range scripts {
		clients[i] = testutil.MustDial(t, addr)
		if err := clients[i].Send(args...); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for s.ScriptsAtGate() != i+1 {
			if time.Now().After(deadline) {
				t.Fatalf("script %d never reached the gate", i)
			}
			time.Sleep(time.Millisecond)
		}
	}
	return clients
}

// TestScripting_WaitingScriptsRunInArrivalOrder queues enough scripts for the
// lead to pass on several times.
func TestScripting_WaitingScriptsRunInArrivalOrder(t *testing.T) {
	s, addr := testutil.StartServer(t, nil)
	const n = 40
	scripts := make([][]string, n)
	want := "*["
	for i := range scripts {
		scripts[i] = []string{"EVAL", "return redis.call('RPUSH','order',ARGV[1])", "0", strconv.Itoa(i)}
		if i > 0 {
			want += ", "
		}
		want += `"` + strconv.Itoa(i) + `"`
	}
	want += "]"
	for i, c := range queueScripts(t, s, addr, scripts) {
		v, err := c.Read()
		if err != nil || v.Int != int64(i+1) {
			t.Errorf("script %d ran at position %d (%v)", i, v.Int, err)
		}
	}
	if got := testutil.MustDial(t, addr).DoS("LRANGE", "order", "0", "-1"); got != want {
		t.Fatalf("execution order: %s", got)
	}
}

// TestScripting_EarlierScriptsDoNotWaitForAnEndlessOne: scripts queued before
// an endless script get their replies while it runs.
func TestScripting_EarlierScriptsDoNotWaitForAnEndlessOne(t *testing.T) {
	s, addr := testutil.StartServer(t, nil)
	clients := queueScripts(t, s, addr, [][]string{
		{"EVAL", "return 1", "0"},
		{"EVAL", "return 2", "0"},
		{"EVAL", "return 3", "0"},
		{"EVAL", "while true do end", "0"},
	})
	other := testutil.MustDial(t, addr)
	defer func() {
		deadline := time.Now().Add(5 * time.Second)
		for other.DoS("SCRIPT", "KILL") != "+OK" && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
	}()
	for i, c := range clients[:3] {
		_ = c.Conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		v, err := c.Read()
		if err != nil || v.Int != int64(i+1) {
			t.Fatalf("script %d, queued before the endless one: %d, %v", i+1, v.Int, err)
		}
	}
}
