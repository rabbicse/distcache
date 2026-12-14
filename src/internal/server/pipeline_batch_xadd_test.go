// Tests for pipelined XADD to one stream running as a batch: IDs, order,
// propagation and blocked readers must be those of running one by one.
package server_test

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/ds"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestPipelineBatch_XAddRuns checks that a pipeline of XADD * to one stream is
// batched and that every reply is a new, rising ID.
func TestPipelineBatch_XAddRuns(t *testing.T) {
	var batched atomic.Int64
	server.SetBatchHook(func(n int) { batched.Add(int64(n)) })
	t.Cleanup(func() { server.SetBatchHook(nil) })
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	var cmds [][]string
	for i := range 16 {
		cmds = append(cmds, []string{"XADD", "s", "*", "n", fmt.Sprint(i)})
	}
	replies := batchPipeline(t, c, cmds)
	if n := batched.Load(); n < 8 {
		t.Errorf("only %d of 16 pipelined XADDs were batched", n)
	}
	var last ds.StreamID
	for i, r := range replies {
		id, _, _, ok := ds.ParseStreamID(strings.Trim(r, `"`), 0)
		if !ok || id.Cmp(last) <= 0 {
			t.Fatalf("reply %d = %s after %v", i, r, last)
		}
		last = id
	}
	if got := c.DoS("XLEN", "s"); got != ":16" {
		t.Errorf("XLEN = %s, want 16", got)
	}
}

// xaddLoad has clients connections each pipeline rounds batches of depth
// XADD * to stream on addr, every entry naming its client and its sequence
// number. It checks that the IDs each connection gets back are distinct from
// all others and rise per connection.
func xaddLoad(t *testing.T, addr, stream string, clients, rounds, depth int) {
	t.Helper()
	var mu sync.Mutex
	seen := make(map[string]bool, clients*rounds*depth)
	var wg sync.WaitGroup
	for w := range clients {
		c := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			var last ds.StreamID
			for r := range rounds {
				var req []byte
				for d := range depth {
					req = resp.AppendCommandStrings(req, "XADD", stream, "*", "c", fmt.Sprint(w), "n", fmt.Sprint(r*depth+d))
				}
				if _, err := c.Conn.Write(req); err != nil {
					t.Error(err)
					return
				}
				for range depth {
					v, err := c.Read()
					if err != nil {
						t.Errorf("client %d: %v", w, err)
						return
					}
					id, _, _, ok := ds.ParseStreamID(string(v.Str), 0)
					if !ok || id.Cmp(last) <= 0 {
						t.Errorf("client %d: XADD = %q after %v", w, v.Str, last)
						return
					}
					last = id
					mu.Lock()
					dup := seen[string(v.Str)]
					seen[string(v.Str)] = true
					mu.Unlock()
					if dup {
						t.Errorf("client %d: ID %s handed out twice", w, v.Str)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
}

// checkStreamOrder reads stream from c and checks that it holds every entry of
// xaddLoad, with each client's entries in the order it sent them.
func checkStreamOrder(t *testing.T, c *testutil.Client, stream string, clients, total int) {
	t.Helper()
	v, err := c.Do("XRANGE", stream, "-", "+")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Elems) != total {
		t.Fatalf("XRANGE has %d entries, want %d", len(v.Elems), total)
	}
	next := make([]int, clients)
	for i, e := range v.Elems {
		f := e.Elems[1].Elems
		var w, n int
		if _, err := fmt.Sscan(string(f[1].Str), &w); err != nil {
			t.Fatalf("entry %d: %v", i, err)
		}
		if _, err := fmt.Sscan(string(f[3].Str), &n); err != nil {
			t.Fatalf("entry %d: %v", i, err)
		}
		if n != next[w] {
			t.Fatalf("entry %d is client %d's #%d, want #%d: per-key order lost", i, w, n, next[w])
		}
		next[w]++
	}
}

// TestPipelineBatch_XAddConcurrentOrderAndPropagation has many connections
// pipeline XADD * to one stream on a master with a replica and the AOF on.
// Every ID must be unique and rise per connection, each connection's entries
// must sit in the stream in the order it sent them, and the replica and a
// restart from the AOF must hold exactly the master's stream: what each
// batched XADD propagated (its explicit ID) matches what it did.
func TestPipelineBatch_XAddConcurrentOrderAndPropagation(t *testing.T) {
	dir := t.TempDir()
	conf := func(c *config.Config) {
		c.Dir = dir
		c.AppendOnly.Store(true)
	}
	srv, addr := testutil.StartServer(t, conf)
	_, raddr := testutil.StartServer(t, nil)
	m, r := testutil.MustDial(t, addr), testutil.MustDial(t, raddr)
	host, port, _ := net.SplitHostPort(addr)
	if got := r.DoS("REPLICAOF", host, port); got != "+OK" {
		t.Fatalf("REPLICAOF: %s", got)
	}
	waitFor(t, "the replica link", func() bool {
		return strings.Contains(r.DoS("INFO", "replication"), "master_link_status:up")
	})

	const clients, rounds, depth = 16, 25, 16
	xaddLoad(t, addr, "s", clients, rounds, depth)
	checkStreamOrder(t, m, "s", clients, clients*rounds*depth)

	want := m.DoS("XRANGE", "s", "-", "+")
	wantInfo := m.DoS("XINFO", "STREAM", "s")
	waitFor(t, "the replica to catch up", func() bool { return r.DoS("XLEN", "s") == m.DoS("XLEN", "s") })
	if got := r.DoS("XRANGE", "s", "-", "+"); got != want {
		t.Error("the replica's stream differs from the master's")
	}
	if got := r.DoS("XINFO", "STREAM", "s"); got != wantInfo {
		t.Errorf("XINFO STREAM on the replica = %s, master %s", got, wantInfo)
	}

	if err := srv.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, addr = testutil.StartServer(t, conf)
	c := testutil.MustDial(t, addr)
	if got := c.DoS("XRANGE", "s", "-", "+"); got != want {
		t.Error("the stream after replaying the AOF differs from the one written")
	}
	if got := c.DoS("XINFO", "STREAM", "s"); got != wantInfo {
		t.Errorf("XINFO STREAM after replaying the AOF = %s, want %s", got, wantInfo)
	}
}

// TestPipelineBatch_XAddWakesReader blocks a reader on a stream and then
// pipelines XADDs to it: the reader must be served, starting with the first
// entry added, as it is when the XADDs run one by one.
func TestPipelineBatch_XAddWakesReader(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c, reader := testutil.MustDial(t, addr), testutil.MustDial(t, addr)
	c.DoS("XADD", "s", "1-1", "f", "v")
	if err := reader.Send("XREAD", "BLOCK", "10000", "STREAMS", "s", "$"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the reader to block", func() bool {
		return strings.Contains(c.DoS("INFO", "clients"), "blocked_clients:1")
	})
	var cmds [][]string
	for i := range 16 {
		cmds = append(cmds, []string{"XADD", "s", fmt.Sprintf("2-%d", i), "n", fmt.Sprint(i)})
	}
	batchPipeline(t, c, cmds)
	v, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	// [[s, [[id, fields], ...]]]
	if len(v.Elems) != 1 || len(v.Elems[0].Elems) != 2 || len(v.Elems[0].Elems[1].Elems) == 0 {
		t.Fatalf("XREAD = %s", testutil.Render(v, false))
	}
	if first := string(v.Elems[0].Elems[1].Elems[0].Elems[0].Str); first != "2-0" {
		t.Errorf("the reader's first entry is %s, want 2-0", first)
	}
}

// TestXAdd_RewritesPropagate mixes commands that rewrite what they propagate
// once (XADD's ID, SET's relative expiry) or twice (XADD with a trim: the
// XADD, then an XTRIM), in pipeline batches, plain calls and MULTI/EXEC. The
// replica and a restart from the AOF must end with the master's data.
func TestXAdd_RewritesPropagate(t *testing.T) {
	dir := t.TempDir()
	conf := func(c *config.Config) {
		c.Dir = dir
		c.AppendOnly.Store(true)
	}
	srv, addr := testutil.StartServer(t, conf)
	_, raddr := testutil.StartServer(t, nil)
	m, r := testutil.MustDial(t, addr), testutil.MustDial(t, raddr)
	host, port, _ := net.SplitHostPort(addr)
	if got := r.DoS("REPLICAOF", host, port); got != "+OK" {
		t.Fatalf("REPLICAOF: %s", got)
	}
	waitFor(t, "the replica link", func() bool {
		return strings.Contains(r.DoS("INFO", "replication"), "master_link_status:up")
	})
	var cmds [][]string
	for i := range 40 {
		cmds = append(cmds, []string{"XADD", "capped", "MAXLEN", "5", "*", "n", fmt.Sprint(i)})
	}
	for i := range 20 {
		cmds = append(cmds, []string{"XADD", "approx", "MAXLEN", "~", "100", "*", "n", fmt.Sprint(i)})
	}
	batchPipeline(t, m, cmds)
	m.DoS("SET", "ttl", "v", "EX", "1000")
	m.DoS("XADD", "capped", "MINID", "0", "*", "n", "plain")
	m.DoS("MULTI")
	m.DoS("XADD", "capped", "MAXLEN", "3", "*", "n", "multi")
	m.DoS("SET", "ttl2", "v", "EX", "1000")
	m.DoS("XADD", "other", "*", "n", "multi")
	if got := m.DoS("EXEC"); !strings.HasPrefix(got, "*[") {
		t.Fatalf("EXEC = %s", got)
	}
	m.DoS("SET", "done", "1")

	reads := [][]string{
		{"XRANGE", "capped", "-", "+"}, {"XINFO", "STREAM", "capped"},
		{"XRANGE", "approx", "-", "+"}, {"XINFO", "STREAM", "approx"},
		{"XRANGE", "other", "-", "+"}, {"GET", "ttl"}, {"GET", "ttl2"},
	}
	want := make([]string, len(reads))
	for i, rd := range reads {
		want[i] = m.DoS(rd...)
	}
	if !strings.Contains(want[0], "multi") {
		t.Fatalf("XRANGE capped = %s", want[0])
	}
	check := func(who string, c *testutil.Client) {
		t.Helper()
		for i, rd := range reads {
			if got := c.DoS(rd...); got != want[i] {
				t.Errorf("%s: %v = %s, master %s", who, rd, got, want[i])
			}
		}
		if pttl := c.DoS("PTTL", "ttl"); !strings.HasPrefix(pttl, ":") || pttl == ":-1" || pttl == ":-2" {
			t.Errorf("%s: PTTL ttl = %s", who, pttl)
		}
	}
	waitFor(t, "the replica to catch up", func() bool { return r.DoS("GET", "done") == `"1"` })
	check("replica", r)
	if err := srv.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, addr = testutil.StartServer(t, conf)
	check("AOF replay", testutil.MustDial(t, addr))
}
