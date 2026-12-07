// Tests of the replica's apply loop (streamFromMaster): offsets stay exact
// when commands are applied and published in batches, a chained replica
// receives its master's bytes unchanged, GETACK in the middle of a read
// buffer reports the offset that ends at itself, and a snapshot cut on the
// replica (sub-replica full sync, AOF rewrite) never sees a half-published
// batch. BenchmarkApplySet measures the loop's cost per applied SET.

package server_test

import (
	"bufio"
	"bytes"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// mixedWorkload runs total write commands against addr from clients
// connections: SET, MULTI/EXEC, writes in database 3 after SELECT, EXPIRE
// and a script. It fails the test on any error reply.
func mixedWorkload(t *testing.T, addr string, clients, total int) {
	t.Helper()
	var wg sync.WaitGroup
	for w := 0; w < clients; w++ {
		c := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w; i < total; i += clients {
				k := strconv.Itoa(i % 512)
				var cmds [][]string
				switch i % 5 {
				case 0:
					cmds = [][]string{{"SET", "s:" + k, strconv.Itoa(i)}}
				case 1:
					cmds = [][]string{{"MULTI"}, {"INCR", "m:" + k}, {"SET", "t:" + k, strconv.Itoa(i)}, {"EXEC"}}
				case 2:
					cmds = [][]string{{"SELECT", "3"}, {"SET", "d3:" + k, strconv.Itoa(i)}, {"SELECT", "0"}}
				case 3:
					cmds = [][]string{{"SET", "x:" + k, "v"}, {"EXPIRE", "x:" + k, "1000"}}
				case 4:
					cmds = [][]string{{"EVAL", "return redis.call('INCR', KEYS[1])", "1", "e:" + k}}
				}
				for _, cmd := range cmds {
					v, err := c.Do(cmd...)
					if err != nil || v.Type == '-' {
						t.Errorf("writer %d %v: %v %s", w, cmd, err, v.Str)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
}

// waitOffsetsEqual polls until the master's master_repl_offset equals every
// replica's slave_repl_offset and returns that offset. The master may add a
// PING while it polls, so it compares fresh values on every round.
func waitOffsetsEqual(t *testing.T, m *testutil.Client, reps ...*testutil.Client) int64 {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		want := infoInt(t, m, "replication", "master_repl_offset")
		same := true
		var got []int64
		for _, r := range reps {
			off := infoInt(t, r, "replication", "slave_repl_offset")
			got = append(got, off)
			same = same && off == want
		}
		if same && infoInt(t, m, "replication", "master_repl_offset") == want {
			return want
		}
		if time.Now().After(deadline) {
			t.Fatalf("master_repl_offset %d, replica slave_repl_offset %v", want, got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestApply_OffsetMatchesMasterAfterMixedStream checks that after a mixed
// workload from 8 clients the replica's offset equals the master's exactly
// and the datasets match.
func TestApply_OffsetMatchesMasterAfterMixedStream(t *testing.T) {
	_, mAddr := testutil.StartServer(t, nil)
	_, rAddr := testutil.StartServer(t, nil)
	m, r := testutil.MustDial(t, mAddr), testutil.MustDial(t, rAddr)
	replicaOf(t, r, mAddr)
	waitInfoField(t, r, "replication", "master_link_status:up")
	mixedWorkload(t, mAddr, 8, 10000)
	if got := m.DoS("WAIT", "1", "5000"); got != ":1" {
		t.Fatalf("WAIT 1 5000 = %s, want :1", got)
	}
	waitOffsetsEqual(t, m, r)
	want := m.DoS("DEBUG", "DIGEST")
	if got := r.DoS("DEBUG", "DIGEST"); got != want {
		t.Fatalf("replica digest %s, master %s", got, want)
	}
}

// TestApply_ChainedReplicaGetsIdenticalBytes checks that a sub-replica B of
// replica A receives, from its full-sync offset on, exactly the bytes the
// master sent A.
func TestApply_ChainedReplicaGetsIdenticalBytes(t *testing.T) {
	_, mAddr := testutil.StartServer(t, nil)
	_, aAddr := testutil.StartServer(t, nil)
	m, a := testutil.MustDial(t, mAddr), testutil.MustDial(t, aAddr)
	mustOK(t, m, "SET", "seed", "1")
	// The master's own stream, as A receives it, from before A attaches.
	ms := recordStream(t, mAddr)
	replicaOf(t, a, mAddr)
	waitInfoField(t, a, "replication", "master_link_status:up")
	b := recordStream(t, aAddr)
	if b.Start < ms.Start {
		t.Fatalf("B starts at %d, before the master recording at %d", b.Start, ms.Start)
	}
	// Let A's 1 Hz cron run with B attached: a replica must not add PINGs
	// of its own to the stream it forwards.
	time.Sleep(1500 * time.Millisecond)
	mixedWorkload(t, mAddr, 8, 10000)
	if got := m.DoS("WAIT", "1", "5000"); got != ":1" {
		t.Fatalf("WAIT 1 5000 = %s, want :1", got)
	}
	end := waitOffsetsEqual(t, m, a)
	want := ms.ReadTo(t, end)[b.Start-ms.Start:]
	got := b.ReadTo(t, end)
	if !bytes.Equal(got, want) {
		n := 0
		for n < len(got) && n < len(want) && got[n] == want[n] {
			n++
		}
		t.Fatalf("B's stream (%d bytes) differs from the master's (%d bytes) at byte %d: got %q, want %q",
			len(got), len(want), n, got[n:min(n+64, len(got))], want[n:min(n+64, len(want))])
	}
}

// readAcks reads REPLCONF ACK commands from the replica on br and sends
// each offset on the returned channel until the connection fails.
func readAcks(br *bufio.Reader) <-chan int64 {
	ch := make(chan int64, 64)
	go func() {
		defer close(ch)
		rr := resp.NewReader(br, 4096)
		for {
			args, err := rr.ReadCommand()
			if err != nil {
				return
			}
			if len(args) == 3 && strings.EqualFold(string(args[0]), "replconf") && strings.EqualFold(string(args[1]), "ack") {
				n, _ := strconv.ParseInt(string(args[2]), 10, 64)
				ch <- n
			}
		}
	}()
	return ch
}

// TestApply_GetAckMidBatchExactOffset checks that a GETACK arriving in the
// same read as the commands around it is answered with the offset that ends
// at the GETACK, not at the end of the read buffer.
func TestApply_GetAckMidBatchExactOffset(t *testing.T) {
	_, rAddr := testutil.StartServer(t, nil)
	r := testutil.MustDial(t, rAddr)
	snap := emptySnapshot(t)
	setA := resp.AppendCommandStrings(nil, "SET", "a", "1")
	getack := resp.AppendCommandStrings(nil, "REPLCONF", "GETACK", "*")
	setB := resp.AppendCommandStrings(nil, "SET", "b", "2")
	const start = 1000
	acks := make(chan (<-chan int64), 1)
	release := make(chan struct{})
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		hdr := "+FULLRESYNC " + fakeReplID + " " + strconv.Itoa(start) + "\r\n$" + strconv.Itoa(len(snap)) + "\r\n"
		_, _ = conn.Write(append([]byte(hdr), snap...))
		// Let the replica load the snapshot and reach the stream first, so
		// the three commands arrive in one read.
		time.Sleep(200 * time.Millisecond)
		batch := append(append(append([]byte(nil), setA...), getack...), setB...)
		_, _ = conn.Write(batch)
		acks <- readAcks(br)
		<-release // keep the link open until the test ends
	})
	// Registered after fakeMaster's cleanup, so it runs first and lets the
	// script return before that cleanup waits for it.
	t.Cleanup(func() { close(release) })
	replicaOf(t, r, fm.addr)
	want := int64(start + len(setA) + len(getack))
	total := int64(start + len(setA) + len(getack) + len(setB))
	var ch <-chan int64
	select {
	case ch = <-acks:
	case <-time.After(10 * time.Second):
		t.Fatal("the fake master never sent the stream")
	}
	timeout := time.After(10 * time.Second)
	var seen []int64
	for {
		select {
		case off, ok := <-ch:
			if !ok {
				t.Fatalf("link closed; ACK offsets %v", seen)
			}
			seen = append(seen, off)
			if off == start {
				continue // a 1 Hz ACK before the batch
			}
			// The first ACK past start must be the GETACK's own.
			if !containsOffset(seen, want) {
				t.Fatalf("ACK offsets %v: want %d (through the GETACK) first", seen, want)
			}
			if off == total {
				return
			}
		case <-timeout:
			t.Fatalf("ACK offsets %v: want %d then %d", seen, want, total)
		}
	}
}

// containsOffset reports whether offs contains off.
func containsOffset(offs []int64, off int64) bool {
	for _, o := range offs {
		if o == off {
			return true
		}
	}
	return false
}

// counters returns GET c0..c63 on c.
func counters(c *testutil.Client) []string {
	out := make([]string, 64)
	for i := range out {
		out[i] = c.DoS("GET", "c"+strconv.Itoa(i))
	}
	return out
}

// TestApply_SubReplicaSyncDuringApplyNoDuplicates checks that snapshot cuts
// on a replica while it applies a busy stream (a sub-replica's full sync and
// an AOF rewrite) neither lose nor duplicate a command: every counter is the
// same on the master, the replica, its sub-replica and the replica's AOF
// after a restart.
func TestApply_SubReplicaSyncDuringApplyNoDuplicates(t *testing.T) {
	_, mAddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, mAddr)
	aDir := t.TempDir()
	// everysec, not always: with an fsync per command A would fall far
	// behind the master. Shutdown flushes and fsyncs the AOF.
	aofOn := func(c *config.Config) {
		c.Dir = aDir
		c.AppendOnly.Store(true)
	}
	as, aAddr := testutil.StartServer(t, aofOn)
	a := testutil.MustDial(t, aAddr)
	_, bAddr := testutil.StartServer(t, nil)
	b := testutil.MustDial(t, bAddr)
	replicaOf(t, a, mAddr)
	waitInfoField(t, a, "replication", "master_link_status:up")

	const writers = 16
	stop := time.Now().Add(2 * time.Second)
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		c := testutil.MustDial(t, mAddr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w; time.Now().Before(stop); i += writers {
				if v, err := c.Do("INCR", "c"+strconv.Itoa(i%64)); err != nil || v.Type == '-' {
					t.Errorf("writer %d: %v %s", w, err, v.Str)
					return
				}
			}
		}()
	}
	time.Sleep(500 * time.Millisecond)
	replicaOf(t, b, as.Addr())
	time.Sleep(300 * time.Millisecond)
	if got := a.DoS("BGREWRITEAOF"); strings.HasPrefix(got, "-") || strings.HasPrefix(got, "IOERR") {
		t.Fatalf("BGREWRITEAOF on A: %s", got)
	}
	wg.Wait()
	if got := m.DoS("WAIT", "1", "5000"); got != ":1" {
		t.Fatalf("WAIT 1 5000 = %s, want :1\nmaster: %s\nA: %s", got, m.DoS("INFO", "replication"), a.DoS("INFO", "replication"))
	}
	waitInfoField(t, b, "replication", "master_link_status:up")
	waitOffsetsEqual(t, a, b)
	waitInfoField(t, a, "persistence", "aof_rewrite_in_progress:0")
	want := counters(m)
	for name, c := range map[string]*testutil.Client{"A": a, "B": b} {
		if got := counters(c); !slicesEqual(got, want) {
			t.Fatalf("counters on %s %v, master %v", name, got, want)
		}
	}
	if err := as.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(aDir, config.Default().AppendFilename)); err != nil {
		t.Fatalf("A's AOF: %v", err)
	}
	_, raAddr := testutil.StartServer(t, aofOn)
	ra := testutil.MustDial(t, raAddr)
	if got := counters(ra); !slicesEqual(got, want) {
		t.Fatalf("counters from A's AOF %v, master %v", got, want)
	}
}

// slicesEqual reports whether a and b hold the same strings in order.
func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// BenchmarkApplySet measures the replica's apply loop: a fake master streams
// b.N pre-encoded SETs over loopback TCP to an in-process replica, then a
// GETACK, and the benchmark ends when the replica acknowledges the whole
// stream. ns/op and allocs/op are per applied SET.
func BenchmarkApplySet(b *testing.B) {
	const keys = 1 << 16
	var stream []byte
	ends := make([]int, keys) // ends[i]: length of the first i+1 commands
	for i := 0; i < keys; i++ {
		stream = resp.AppendCommandStrings(stream, "SET", "k"+strconv.Itoa(i), "v")
		ends[i] = len(stream)
	}
	getack := resp.AppendCommandStrings(nil, "REPLCONF", "GETACK", "*")
	_, rAddr := testutil.StartServer(b, nil)
	r := testutil.MustDial(b, rAddr)
	snap := emptySnapshot(b)
	type link struct {
		conn net.Conn
		acks <-chan int64
	}
	links := make(chan link, 1)
	release := make(chan struct{})
	fm := fakeMaster(b, func(conn net.Conn, br *bufio.Reader) {
		hdr := "+FULLRESYNC " + fakeReplID + " 0\r\n$" + strconv.Itoa(len(snap)) + "\r\n"
		_, _ = conn.Write(append([]byte(hdr), snap...))
		links <- link{conn, readAcks(br)}
		<-release
	})
	b.Cleanup(func() { close(release) }) // runs before fakeMaster's cleanup
	replicaOf(b, r, fm.addr)
	l := <-links
	waitInfoField(b, r, "replication", "master_link_status:up")
	b.ReportAllocs()
	b.ResetTimer()
	var sent int64
	for left := b.N; left > 0; {
		n := min(left, keys)
		if _, err := l.conn.Write(stream[:ends[n-1]]); err != nil {
			b.Fatal(err)
		}
		sent += int64(ends[n-1])
		left -= n
	}
	if _, err := l.conn.Write(getack); err != nil {
		b.Fatal(err)
	}
	sent += int64(len(getack))
	timeout := time.After(60 * time.Second)
	for {
		select {
		case off, ok := <-l.acks:
			if !ok {
				b.Fatal("link closed")
			}
			if off == sent {
				b.StopTimer()
				return
			}
		case <-timeout:
			b.Fatalf("no ACK for offset %d", sent)
		}
	}
}
