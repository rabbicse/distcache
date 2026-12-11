// Tests that each command of a pipeline batch is admitted as it would be on
// its own.
package server_test

import (
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// A run that crosses maxmemory part way must be refused from there on.
func TestPipelineBatch_StopsAtMaxmemory(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("SADD", "k", "first")
	info := c.DoS("INFO", "memory")
	_, rest, ok := strings.Cut(info, "used_memory:")
	if !ok {
		t.Fatalf("no used_memory in %q", info)
	}
	line, _, _ := strings.Cut(rest, `\r\n`)
	used, err := strconv.Atoi(line)
	if err != nil {
		t.Fatal(err)
	}
	c.DoS("CONFIG", "SET", "maxmemory", strconv.Itoa(used+2000))
	var cmds [][]string
	for i := range 16 {
		cmds = append(cmds, []string{"SADD", "k", fmt.Sprintf("%0300d", i)})
	}
	var ran, refused int
	for _, r := range batchPipeline(t, c, cmds) {
		if strings.Contains(r, "OOM") {
			refused++
		} else {
			ran++
		}
	}
	if ran > 10 || ran+refused != 16 {
		t.Errorf("%d SADDs ran and %d were refused; about 6 fit under maxmemory", ran, refused)
	}
}

// CLIENT REPLY SKIP drops one reply, with or without batching.
func TestPipelineBatch_ReplySkip(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	var req []byte
	for _, cmd := range [][]string{
		{"CLIENT", "REPLY", "SKIP"},
		{"INCR", "k"}, {"INCR", "k"}, {"INCR", "k"}, {"INCR", "k"},
		{"PING"},
	} {
		req = resp.AppendCommandStrings(req, cmd...)
	}
	if _, err := c.Conn.Write(req); err != nil {
		t.Fatal(err)
	}
	var got []string
	for range 4 {
		v, err := c.Read()
		if err != nil {
			t.Fatalf("after %v: %v", got, err)
		}
		got = append(got, testutil.Render(v, false))
	}
	if !strings.Contains(got[3], "PONG") {
		t.Errorf("replies %q: want three integers and PONG", got)
	}
}

// A CLIENT PAUSE that has run out no longer prevents batching.
func TestPipelineBatch_AfterPauseExpires(t *testing.T) {
	var batched atomic.Int64
	server.SetBatchHook(func(n int) { batched.Add(int64(n)) })
	t.Cleanup(func() { server.SetBatchHook(nil) })
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("CLIENT", "PAUSE", "1", "WRITE")
	time.Sleep(20 * time.Millisecond)
	var cmds [][]string
	for i := range 16 {
		cmds = append(cmds, []string{"SADD", "k", fmt.Sprint(i)})
	}
	batchPipeline(t, c, cmds)
	if n := batched.Load(); n < 8 {
		t.Errorf("only %d of 16 SADDs were batched after the pause ran out", n)
	}
}

// A batch must stop when FAILOVER starts holding back writes.
func TestPipelineBatch_StopsForFailover(t *testing.T) {
	srv, _ := testutil.StartServer(t, nil)
	before, during := srv.BatchAdmitsDuringFailover()
	if !before || during {
		t.Errorf("admitted before the failover pause = %v, during = %v; want true, false", before, during)
	}
}
