// Tests of the replica's apply loop (streamFromMaster): offsets stay exact
// when commands are applied and published in batches, a chained replica
// receives its master's bytes unchanged, GETACK in the middle of a read
// buffer reports the offset that ends at itself, and a snapshot cut on the
// replica (sub-replica full sync, AOF rewrite) never sees a half-published
// batch. The pipeline tests check that a read error publishes exactly the
// commands parsed before it and that the reader and applier goroutines end
// with their link. The ParallelApply tests run the replica with
// replica-apply-workers above 1: the dataset still matches the master's
// after a mixed workload (also while the setting flips under load), per-key
// order holds, frequent SELECT barriers mixed with MOVE and COPY ... DB
// leave every database equal, a GETACK reports only applied commands, and a
// worker panic ends the link with the offset before the first unapplied
// command and makes the next sync a full resync. The master-switch tests
// check that REPLICAOF (another master or NO ONE) stops the old applier
// before the new link's PSYNC and before +OK, so nothing is applied twice or
// after the promotion. A sub-replica that attaches after the reader decided
// not to forward a batch still receives that batch's bytes. The command
// statistics the master-link clients gather and flush per batch add up
// exactly, with one worker and with four, and clients reading the replica
// while it applies (the link then takes shard locks without combining) see
// no counter go backwards and the master's final values.
// BenchmarkApplySet measures the loop's cost per applied SET, and
// BenchmarkApplySetWorkers the same with 1, 2 and 4 workers.

package server_test

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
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

// applyBatchLimit mirrors the server's replReadBufSize: a batch is published
// once it has consumed this many bytes.
const applyBatchLimit = 256 << 10

// TestApply_LongStreamPublishesBoundedBatches checks that a long stream is
// published in batches of about one read buffer even when no read ends
// exactly at a command boundary. The fake master writes several MiB of SETs
// and the first bytes of one more command in a single Write, then waits: the
// replica must count everything but the last batch's tail while the
// unfinished command keeps its reader blocked, and count the rest once the
// command and a GETACK complete.
func TestApply_LongStreamPublishesBoundedBatches(t *testing.T) {
	_, rAddr := testutil.StartServer(t, nil)
	r := testutil.MustDial(t, rAddr)
	snap := emptySnapshot(t)
	val := strings.Repeat("v", 200)
	var stream []byte
	cmdLen := 0
	for i := 0; len(stream) < 6<<20; i++ {
		n := len(stream)
		stream = resp.AppendCommandStrings(stream, "SET", "k"+strconv.Itoa(i), val)
		cmdLen = max(cmdLen, len(stream)-n)
	}
	last := resp.AppendCommandStrings(nil, "SET", "last", "1")
	split := len(last) / 2
	getack := resp.AppendCommandStrings(nil, "REPLCONF", "GETACK", "*")
	const start = 1000
	finish := make(chan struct{})
	release := make(chan struct{})
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		hdr := "+FULLRESYNC " + fakeReplID + " " + strconv.Itoa(start) + "\r\n$" + strconv.Itoa(len(snap)) + "\r\n"
		_, _ = conn.Write(append([]byte(hdr), snap...))
		go func() { _, _ = io.Copy(io.Discard, br) }() // drain the 1 Hz ACKs
		if _, err := conn.Write(append(append([]byte(nil), stream...), last[:split]...)); err != nil {
			return
		}
		select {
		case <-finish:
		case <-release:
			return
		}
		_, _ = conn.Write(append(append([]byte(nil), last[split:]...), getack...))
		<-release
	})
	t.Cleanup(func() { close(release) }) // runs before fakeMaster's cleanup
	replicaOf(t, r, fm.addr)
	end := int64(start + len(stream))
	low := end - int64(applyBatchLimit+cmdLen)
	deadline := time.Now().Add(20 * time.Second)
	for {
		off := infoInt(t, r, "replication", "slave_repl_offset")
		if off > end {
			t.Fatalf("slave_repl_offset %d counts the unfinished command (stream ends at %d)", off, end)
		}
		if off >= low {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slave_repl_offset %d: want at least %d (all but one batch of the %d-byte stream) while the last command is unfinished", off, low, len(stream))
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(finish)
	waitInfoField(t, r, "replication", "slave_repl_offset:"+strconv.FormatInt(end+int64(len(last)+len(getack)), 10))
	if got := r.DoS("GET", "last"); got != `"1"` {
		t.Fatalf("GET last: got %s, want \"1\"", got)
	}
}

// BenchmarkApplySet measures the replica's apply loop: a fake master streams
// b.N pre-encoded SETs over loopback TCP to an in-process replica, then a
// GETACK, and the benchmark ends when the replica acknowledges the whole
// stream. ns/op and allocs/op are per applied SET.
func BenchmarkApplySet(b *testing.B) { benchApplySet(b, 0) }

// BenchmarkApplySetWorkers is BenchmarkApplySet with replica-apply-workers
// set to 1, 2 and 4.
func BenchmarkApplySetWorkers(b *testing.B) {
	for _, n := range []int{1, 2, 4} {
		b.Run(strconv.Itoa(n), func(b *testing.B) { benchApplySet(b, n) })
	}
}

// benchApplySet runs the apply benchmark; workers > 0 sets
// replica-apply-workers on the replica first, 0 leaves the default.
func benchApplySet(b *testing.B, workers int) {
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
	if workers > 0 {
		setApplyWorkers(b, r, workers)
	}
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

// TestApply_StalledCommandKeepsLink checks that a master-stream command
// stalled longer than the link timeout (here by CLIENT PAUSE WRITE on the
// replica) does not drop a healthy link: after the pause the replica keeps
// reading the same connection and acknowledges what follows.
func TestApply_StalledCommandKeepsLink(t *testing.T) {
	const timeout = 2 * time.Second
	srv, rAddr := testutil.StartServer(t, nil)
	srv.SetReplReadTimeout(timeout)
	r := testutil.MustDial(t, rAddr)
	snap := emptySnapshot(t)
	setA := resp.AppendCommandStrings(nil, "SET", "a", "1")
	rest := append(resp.AppendCommandStrings(nil, "SET", "b", "2"), resp.AppendCommandStrings(nil, "REPLCONF", "GETACK", "*")...)
	const start = 1000
	acks := make(chan (<-chan int64), 1)
	sendA, sendRest, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var conns atomic.Int32
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		if conns.Add(1) > 1 {
			return // a reconnect: the test fails on the first link's ACKs
		}
		hdr := "+FULLRESYNC " + fakeReplID + " " + strconv.Itoa(start) + "\r\n$" + strconv.Itoa(len(snap)) + "\r\n"
		_, _ = conn.Write(append([]byte(hdr), snap...))
		acks <- readAcks(br)
		for _, step := range []struct {
			wait <-chan struct{}
			data []byte
		}{{sendA, setA}, {sendRest, rest}} {
			select {
			case <-step.wait:
			case <-release:
				return
			}
			if _, err := conn.Write(step.data); err != nil {
				return
			}
		}
		<-release
	})
	t.Cleanup(func() { close(release) }) // runs before fakeMaster's cleanup
	replicaOf(t, r, fm.addr)
	ch := <-acks
	waitInfoField(t, r, "replication", "master_link_status:up")
	pause := 2*timeout + time.Second
	if got := r.DoS("CLIENT", "PAUSE", strconv.FormatInt(pause.Milliseconds(), 10), "WRITE"); got != "+OK" {
		t.Fatalf("CLIENT PAUSE: got %s", got)
	}
	close(sendA)
	deadline := time.Now().Add(pause + 10*time.Second)
	for r.DoS("GET", "a") != `"1"` {
		if time.Now().After(deadline) {
			t.Fatal("SET a was never applied")
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(sendRest)
	want := int64(start + len(setA) + len(rest))
	ackTimeout := time.After(10 * time.Second)
	for {
		select {
		case off, ok := <-ch:
			if !ok {
				t.Fatalf("the replica dropped the link after a %v stall (timeout %v); PSYNCs %v", pause, timeout, fm.psyncs())
			}
			if off == want {
				if n := fm.psync.Load(); n != 1 {
					t.Fatalf("PSYNCs %v: want one", fm.psyncs())
				}
				return
			}
		case <-ackTimeout:
			t.Fatalf("no ACK for offset %d", want)
		}
	}
}

// TestApply_SilentMasterTimesOut checks that a master that stops sending in
// the middle of a command still makes the replica drop the link once the
// link timeout passes without input, and not much earlier.
func TestApply_SilentMasterTimesOut(t *testing.T) {
	const timeout = 2 * time.Second
	srv, rAddr := testutil.StartServer(t, nil)
	srv.SetReplReadTimeout(timeout)
	r := testutil.MustDial(t, rAddr)
	snap := emptySnapshot(t)
	half := resp.AppendCommandStrings(nil, "SET", "a", "1")
	half = half[:len(half)/2]
	sent := make(chan time.Time, 1)
	release := make(chan struct{})
	var conns atomic.Int32
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		if conns.Add(1) > 1 {
			<-release // the reconnect: stay open until the test ends
			return
		}
		go func() { _, _ = io.Copy(io.Discard, br) }() // drain the 1 Hz ACKs
		hdr := "+FULLRESYNC " + fakeReplID + " 1000\r\n$" + strconv.Itoa(len(snap)) + "\r\n"
		_, _ = conn.Write(append([]byte(hdr), snap...))
		time.Sleep(300 * time.Millisecond) // let the replica reach the stream
		_, _ = conn.Write(half)
		sent <- time.Now()
		<-release
	})
	t.Cleanup(func() { close(release) }) // runs before fakeMaster's cleanup
	replicaOf(t, r, fm.addr)
	t0 := <-sent
	deadline := time.Now().Add(timeout + 10*time.Second)
	for fm.psync.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("the replica kept a silent master's link for %v (timeout %v)", time.Since(t0), timeout)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if d := time.Since(t0); d < timeout*3/4 {
		t.Fatalf("the replica dropped the link %v after the last input, before the %v timeout", d, timeout)
	}
}

// TestApplyPipeline_ReadErrorPublishesParsed checks that when the master link
// fails in the middle of a command, every command parsed before it is
// applied and counted, and nothing of the unfinished one: the replica's
// offset, and the PSYNC it sends when it reconnects, end exactly after the
// last complete command. The commands and the unfinished one go out in one
// small Write, so they arrive in one read and the batch is still open (the
// read buffer is not empty after the last complete command) when the next
// read fails: the reader's error batch carries the commands.
func TestApplyPipeline_ReadErrorPublishesParsed(t *testing.T) {
	_, rAddr := testutil.StartServer(t, nil)
	r := testutil.MustDial(t, rAddr)
	snap := emptySnapshot(t)
	val := strings.Repeat("v", 200)
	const k = 20 // about 4.5 KiB: one read
	var stream []byte
	for i := 0; i < k; i++ {
		stream = resp.AppendCommandStrings(stream, "SET", "k"+strconv.Itoa(i), val)
	}
	tail := resp.AppendCommandStrings(nil, "SET", "partial", "1")
	tail = tail[:len(tail)-3]
	const start = 1000
	release := make(chan struct{})
	var conns atomic.Int32
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		if conns.Add(1) > 1 {
			<-release // the reconnect: leave its PSYNC unanswered
			return
		}
		hdr := "+FULLRESYNC " + fakeReplID + " " + strconv.Itoa(start) + "\r\n$" + strconv.Itoa(len(snap)) + "\r\n"
		_, _ = conn.Write(append([]byte(hdr), snap...))
		_, _ = conn.Write(append(append([]byte(nil), stream...), tail...))
	})
	t.Cleanup(func() { close(release) }) // runs before fakeMaster's cleanup
	replicaOf(t, r, fm.addr)
	end := int64(start + len(stream))
	want := fakeReplID + " " + strconv.FormatInt(end+1, 10)
	deadline := time.Now().Add(20 * time.Second)
	for fm.psync.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("the replica never reconnected; PSYNCs %v", fm.psyncs())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := fm.psyncs()[1]; got != want {
		t.Fatalf("PSYNC after the read error: got %q, want %q", got, want)
	}
	if off := infoInt(t, r, "replication", "master_repl_offset"); off != end {
		t.Fatalf("master_repl_offset %d, want %d", off, end)
	}
	if got := r.DoS("DBSIZE"); got != ":"+strconv.Itoa(k) {
		t.Fatalf("DBSIZE: got %s, want %d", got, k)
	}
	if got := r.DoS("EXISTS", "k0", "k"+strconv.Itoa(k-1), "partial"); got != ":2" {
		t.Fatalf("EXISTS first, last, partial: got %s, want 2", got)
	}
}

// TestApplyPipeline_NoGoroutineLeak drops a streaming master link 20 times
// (REPLICAOF to the same master closes the old link) and checks that once
// the replica is promoted the goroutine count is back to where it was before
// the first link: nothing the apply loop starts outlives its link.
func TestApplyPipeline_NoGoroutineLeak(t *testing.T) {
	_, rAddr := testutil.StartServer(t, nil)
	r := testutil.MustDial(t, rAddr)
	snap := emptySnapshot(t)
	var conns atomic.Int32
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		n := conns.Add(1)
		hdr := "+FULLRESYNC " + fakeReplID + " 1000\r\n$" + strconv.Itoa(len(snap)) + "\r\n"
		msg := append([]byte(hdr), snap...)
		msg = resp.AppendCommandStrings(msg, "SET", "n", strconv.Itoa(int(n)))
		if _, err := conn.Write(msg); err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, br) // until the replica drops the link
	})
	base := runtime.NumGoroutine()
	for i := 1; i <= 20; i++ {
		replicaOf(t, r, fm.addr)
		deadline := time.Now().Add(10 * time.Second)
		for r.DoS("GET", "n") != `"`+strconv.Itoa(i)+`"` {
			if time.Now().After(deadline) {
				t.Fatalf("link %d: the replica never applied its stream (GET n = %s)", i, r.DoS("GET", "n"))
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if got := r.DoS("REPLICAOF", "NO", "ONE"); got != "+OK" {
		t.Fatalf("REPLICAOF NO ONE: got %s", got)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		n := runtime.NumGoroutine()
		if n <= base+2 {
			return
		}
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<20)
			t.Fatalf("%d goroutines after 20 links, %d before:\n%s", n, base, buf[:runtime.Stack(buf, true)])
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// setApplyWorkers sets replica-apply-workers on c to n.
func setApplyWorkers(t testing.TB, c *testutil.Client, n int) {
	t.Helper()
	if got := c.DoS("CONFIG", "SET", "replica-apply-workers", strconv.Itoa(n)); got != "+OK" {
		t.Fatalf("CONFIG SET replica-apply-workers %d: %s", n, got)
	}
}

// parallelWorkload runs total commands on addr from clients connections
// across 10,000 keys: SET, INCR, APPEND, HSET, LPUSH, EXPIRE, MULTI/EXEC
// blocks and MSETs whose keys fall in different shards. Even clients write
// database 0, odd ones database 3. Once half the commands have been sent, a
// separate client runs FLUSHDB on database 3. Any error reply fails the test.
func parallelWorkload(t *testing.T, addr string, clients, total int) {
	t.Helper()
	const keys = 10000
	var sent atomic.Int64
	flushed := make(chan struct{})
	go func() {
		defer close(flushed)
		c, err := testutil.Dial(addr)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = c.Close() }()
		for sent.Load() < int64(total/2) {
			time.Sleep(time.Millisecond)
		}
		for _, cmd := range [][]string{{"SELECT", "3"}, {"FLUSHDB"}} {
			if v, err := c.Do(cmd...); err != nil || v.Type == '-' {
				t.Errorf("%v: %v %s", cmd, err, v.Str)
			}
		}
	}()
	var wg sync.WaitGroup
	for w := 0; w < clients; w++ {
		c := testutil.MustDial(t, addr)
		if w%2 == 1 {
			mustOK(t, c, "SELECT", "3")
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w; i < total; i += clients {
				k := strconv.Itoa(i * 7919 % keys)
				v := strconv.Itoa(i)
				var cmds [][]string
				switch i % 8 {
				case 0:
					cmds = [][]string{{"SET", "s:" + k, v}}
				case 1:
					cmds = [][]string{{"INCR", "n:" + k}}
				case 2:
					cmds = [][]string{{"APPEND", "a:" + k, v + ","}}
				case 3:
					cmds = [][]string{{"HSET", "h:" + k, "f" + strconv.Itoa(i%5), v}}
				case 4:
					cmds = [][]string{{"LPUSH", "l:" + k, v}}
				case 5:
					cmds = [][]string{{"SET", "s:" + k, v}, {"EXPIRE", "s:" + k, "1000"}}
				case 6:
					cmds = [][]string{{"MULTI"}, {"INCR", "n:" + k}, {"APPEND", "a:" + k, "m"}, {"HSET", "h:" + k, "m", v}, {"EXEC"}}
				case 7:
					k2 := strconv.Itoa((i*7919 + 1) % keys)
					cmds = [][]string{{"MSET", "s:" + k, v, "s:" + k2, v, "a:" + k2, v}}
				}
				for _, cmd := range cmds {
					v, err := c.Do(cmd...)
					if err != nil || v.Type == '-' {
						t.Errorf("writer %d %v: %v %s", w, cmd, err, v.Str)
						return
					}
				}
				sent.Add(1)
			}
		}()
	}
	wg.Wait()
	<-flushed
}

// keyspaceDump returns every key of database db on c with its type, value
// and whether it has a TTL. Hashes are rendered with sorted fields, so two
// servers holding the same data give equal dumps.
func keyspaceDump(t *testing.T, c *testutil.Client, db int) map[string]string {
	t.Helper()
	mustOK(t, c, "SELECT", strconv.Itoa(db))
	defer mustOK(t, c, "SELECT", "0")
	var keys []string
	cursor := "0"
	for {
		v, err := c.Do("SCAN", cursor, "COUNT", "1000")
		if err != nil || v.Type != '*' || len(v.Elems) != 2 {
			t.Fatalf("SCAN: %v %v", err, v)
		}
		for _, k := range v.Elems[1].Elems {
			keys = append(keys, string(k.Str))
		}
		if cursor = string(v.Elems[0].Str); cursor == "0" {
			break
		}
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		typ := c.DoS("TYPE", k)
		var val string
		switch typ {
		case "+string":
			val = c.DoS("GET", k)
		case "+hash":
			v, err := c.Do("HGETALL", k)
			if err != nil {
				t.Fatal(err)
			}
			val = testutil.Render(v, true)
		case "+list":
			val = c.DoS("LRANGE", k, "0", "-1")
		default:
			val = c.DoS("DUMP", k)
		}
		ttl := "persist"
		if v, err := c.Do("PTTL", k); err != nil {
			t.Fatal(err)
		} else if v.Int >= 0 {
			ttl = "ttl"
		}
		out[k] = typ + " " + ttl + " " + val
	}
	return out
}

// sameKeyspace fails the test unless master and replica hold the same keys
// with the same types, values and TTL presence in databases 0 and 3.
func sameKeyspace(t *testing.T, m, r *testutil.Client) {
	t.Helper()
	sameKeyspaceIn(t, m, r, 0, 3)
}

// sameKeyspaceIn is sameKeyspace for the databases dbs; the first must not
// be empty on the master.
func sameKeyspaceIn(t *testing.T, m, r *testutil.Client, dbs ...int) {
	t.Helper()
	for _, db := range dbs {
		want, got := keyspaceDump(t, m, db), keyspaceDump(t, r, db)
		if len(want) == 0 && db == dbs[0] {
			t.Fatal("the master's database 0 is empty")
		}
		bad := 0
		for k, w := range want {
			if g, ok := got[k]; !ok || g != w {
				if bad++; bad <= 5 {
					t.Errorf("db %d key %q: replica %q, master %q", db, k, g, w)
				}
			}
		}
		for k := range got {
			if _, ok := want[k]; !ok {
				if bad++; bad <= 5 {
					t.Errorf("db %d key %q only on the replica", db, k)
				}
			}
		}
		if bad > 0 {
			t.Fatalf("db %d: %d keys differ (master %d keys, replica %d)", db, bad, len(want), len(got))
		}
	}
}

// startParallelPair starts a master and a replica of it with
// replica-apply-workers set to workers, and returns clients for both.
func startParallelPair(t *testing.T, workers int) (m, r *testutil.Client, mAddr string) {
	t.Helper()
	_, mAddr = testutil.StartServer(t, nil)
	_, rAddr := testutil.StartServer(t, nil)
	m, r = testutil.MustDial(t, mAddr), testutil.MustDial(t, rAddr)
	setApplyWorkers(t, r, workers)
	replicaOf(t, r, mAddr)
	waitInfoField(t, r, "replication", "master_link_status:up")
	return m, r, mAddr
}

// TestParallelApply_DatasetMatchesMaster checks that a replica applying with
// 4 workers ends with exactly the master's dataset after a mixed workload
// from 50 clients in databases 0 and 3, with MULTI/EXEC, cross-shard MSETs
// and a FLUSHDB of database 3 in the middle.
func TestParallelApply_DatasetMatchesMaster(t *testing.T) {
	m, r, mAddr := startParallelPair(t, 4)
	parallelWorkload(t, mAddr, 50, 20000)
	if got := m.DoS("WAIT", "1", "0"); got != ":1" {
		t.Fatalf("WAIT 1 0 = %s, want :1", got)
	}
	waitOffsetsEqual(t, m, r)
	sameKeyspace(t, m, r)
}

// TestApply_CommandStatsExactAfterWait checks that the command statistics a
// replica's master-link clients gather and flush per batch add up exactly:
// after N SETs and M INCRs on the master and a WAIT, the replica's
// cmdstat_set and cmdstat_incr calls and its total_writes_processed have
// grown by exactly N, M and N+M, with 1 and with 4 apply workers.
func TestApply_CommandStatsExactAfterWait(t *testing.T) {
	for _, workers := range []int{1, 4} {
		t.Run(strconv.Itoa(workers), func(t *testing.T) {
			m, r, _ := startParallelPair(t, workers)
			calls := func(cmd string) int64 {
				info, err := r.Do("INFO", "commandstats")
				if err != nil {
					t.Fatalf("INFO commandstats: %v", err)
				}
				for _, line := range strings.Split(string(info.Str), "\r\n") {
					if v, ok := strings.CutPrefix(line, "cmdstat_"+cmd+":calls="); ok {
						n, _ := strconv.ParseInt(v[:strings.IndexByte(v, ',')], 10, 64)
						return n
					}
				}
				return 0
			}
			set0, incr0 := calls("set"), calls("incr")
			writes0 := infoInt(t, r, "stats", "total_writes_processed")
			const sets, incrs = 3000, 1000
			for i := range sets {
				mustOK(t, m, "SET", "k"+strconv.Itoa(i), "v")
				if i%3 == 0 {
					if v, err := m.Do("INCR", "n"+strconv.Itoa(i%50)); err != nil || v.Type == '-' {
						t.Fatalf("INCR: %v %s", err, v.Str)
					}
				}
			}
			if got := m.DoS("WAIT", "1", "5000"); got != ":1" {
				t.Fatalf("WAIT 1 5000 = %s, want :1", got)
			}
			waitOffsetsEqual(t, m, r)
			if d := calls("set") - set0; d != sets {
				t.Errorf("replica cmdstat_set calls grew by %d, want %d", d, sets)
			}
			if d := calls("incr") - incr0; d != incrs {
				t.Errorf("replica cmdstat_incr calls grew by %d, want %d", d, incrs)
			}
			if d := infoInt(t, r, "stats", "total_writes_processed") - writes0; d != sets+incrs {
				t.Errorf("replica total_writes_processed grew by %d, want %d", d, sets+incrs)
			}
		})
	}
}

// TestApply_ReadersDuringApply runs 8 clients reading the replica (GET and
// MGET on the keys being written) while 16 clients INCR 64 counters on the
// master, with 1 and 4 apply workers. On a read-only replica the master
// link takes its shards' write locks directly instead of combining; the
// readers' read locks must neither deadlock it nor see a counter go
// backwards, and the counters must end equal to the master's.
func TestApply_ReadersDuringApply(t *testing.T) {
	for _, workers := range []int{1, 4} {
		t.Run(strconv.Itoa(workers), func(t *testing.T) {
			_, mAddr := testutil.StartServer(t, nil)
			_, rAddr := testutil.StartServer(t, nil)
			m, r := testutil.MustDial(t, mAddr), testutil.MustDial(t, rAddr)
			setApplyWorkers(t, r, workers)
			replicaOf(t, r, mAddr)
			waitInfoField(t, r, "replication", "master_link_status:up")
			stop := time.Now().Add(1500 * time.Millisecond)
			var wg sync.WaitGroup
			for w := 0; w < 16; w++ {
				c := testutil.MustDial(t, mAddr)
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := w; time.Now().Before(stop); i += 16 {
						if v, err := c.Do("INCR", "c"+strconv.Itoa(i%64)); err != nil || v.Type == '-' {
							t.Errorf("INCR: %v %s", err, v.Str)
							return
						}
					}
				}()
			}
			for g := 0; g < 8; g++ {
				c := testutil.MustDial(t, rAddr)
				wg.Add(1)
				go func() {
					defer wg.Done()
					last := make([]int64, 64)
					for i := g; time.Now().Before(stop); i++ {
						k := i % 64
						v, err := c.Do("GET", "c"+strconv.Itoa(k))
						if err != nil || v.Type == '-' {
							t.Errorf("GET on the replica: %v %s", err, v.Str)
							return
						}
						n, _ := strconv.ParseInt(string(v.Str), 10, 64)
						if n < last[k] {
							t.Errorf("c%d went back from %d to %d on the replica", k, last[k], n)
							return
						}
						last[k] = n
						if i%10 == 0 {
							if v, err := c.Do("MGET", "c0", "c17", "c42", "c63"); err != nil || v.Type == '-' {
								t.Errorf("MGET on the replica: %v %s", err, v.Str)
								return
							}
						}
					}
				}()
			}
			wg.Wait()
			if got := m.DoS("WAIT", "1", "5000"); got != ":1" {
				t.Fatalf("WAIT 1 5000 = %s, want :1", got)
			}
			waitOffsetsEqual(t, m, r)
			if got, want := counters(r), counters(m); !slicesEqual(got, want) {
				t.Fatalf("counters on the replica %v, master %v", got, want)
			}
		})
	}
}

// TestParallelApply_PerKeyOrder checks that with 8 workers per-key order is
// the master's: INCR and APPEND sequences from 20 clients on 100 keys leave
// the replica with the master's exact values.
func TestParallelApply_PerKeyOrder(t *testing.T) {
	m, r, mAddr := startParallelPair(t, 8)
	var wg sync.WaitGroup
	for w := 0; w < 20; w++ {
		c := testutil.MustDial(t, mAddr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				k := strconv.Itoa((w + i) % 100)
				for _, cmd := range [][]string{{"INCR", "n:" + k}, {"APPEND", "a:" + k, strconv.Itoa(w) + "." + strconv.Itoa(i) + ","}} {
					if v, err := c.Do(cmd...); err != nil || v.Type == '-' {
						t.Errorf("%v: %v %s", cmd, err, v.Str)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	if got := m.DoS("WAIT", "1", "0"); got != ":1" {
		t.Fatalf("WAIT 1 0 = %s, want :1", got)
	}
	for i := 0; i < 100; i++ {
		for _, k := range []string{"n:" + strconv.Itoa(i), "a:" + strconv.Itoa(i)} {
			if got, want := r.DoS("GET", k), m.DoS("GET", k); got != want {
				t.Fatalf("GET %s: replica %.80s, master %.80s", k, got, want)
			}
		}
	}
}

// TestParallelApply_GetackCountsAppliedOnly feeds a replica with 4 workers
// rounds of 2,000 SETs, each followed by a GETACK in the same write, and
// checks that when the replica acknowledges a round's offset every SET of
// that round is already visible on it.
func TestParallelApply_GetackCountsAppliedOnly(t *testing.T) {
	const rounds, per = 20, 2000
	_, rAddr := testutil.StartServer(t, nil)
	r := testutil.MustDial(t, rAddr)
	setApplyWorkers(t, r, 4)
	snap := emptySnapshot(t)
	getack := resp.AppendCommandStrings(nil, "REPLCONF", "GETACK", "*")
	type link struct {
		conn net.Conn
		acks <-chan int64
	}
	links := make(chan link, 1)
	release := make(chan struct{})
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		hdr := "+FULLRESYNC " + fakeReplID + " 0\r\n$" + strconv.Itoa(len(snap)) + "\r\n"
		_, _ = conn.Write(append([]byte(hdr), snap...))
		links <- link{conn, readAcks(br)}
		<-release
	})
	t.Cleanup(func() { close(release) }) // runs before fakeMaster's cleanup
	replicaOf(t, r, fm.addr)
	l := <-links
	waitInfoField(t, r, "replication", "master_link_status:up")
	var sent int64
	for round := 0; round < rounds; round++ {
		var buf []byte
		for i := 0; i < per; i++ {
			buf = resp.AppendCommandStrings(buf, "SET", "r"+strconv.Itoa(round)+":"+strconv.Itoa(i), strconv.Itoa(i))
		}
		buf = append(buf, getack...)
		if _, err := l.conn.Write(buf); err != nil {
			t.Fatal(err)
		}
		sent += int64(len(buf))
		timeout := time.After(10 * time.Second)
	wait:
		for {
			select {
			case off, ok := <-l.acks:
				if !ok {
					t.Fatal("link closed")
				}
				if off > sent {
					t.Fatalf("ACK %d past the %d bytes sent", off, sent)
				}
				if off == sent {
					break wait
				}
			case <-timeout:
				t.Fatalf("round %d: no ACK for offset %d", round, sent)
			}
		}
		if got, want := r.DoS("DBSIZE"), ":"+strconv.Itoa((round+1)*per); got != want {
			t.Fatalf("round %d: DBSIZE %s right after the ACK, want %s", round, got, want)
		}
	}
}

// TestParallelApply_ConfigSwitchUnderLoad runs the dataset workload while
// replica-apply-workers flips between 1 and 8 every 50 ms on the replica,
// and checks that the datasets are still equal at the end.
func TestParallelApply_ConfigSwitchUnderLoad(t *testing.T) {
	m, r, mAddr := startParallelPair(t, 1)
	stop, flipped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(flipped)
		n := 8
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				if got := r.DoS("CONFIG", "SET", "replica-apply-workers", strconv.Itoa(n)); got != "+OK" {
					t.Errorf("CONFIG SET replica-apply-workers %d: %s", n, got)
					return
				}
				n = 9 - n // 8, 1, 8, ...
			}
		}
	}()
	parallelWorkload(t, mAddr, 50, 20000)
	close(stop)
	<-flipped
	if got := m.DoS("WAIT", "1", "0"); got != ":1" {
		t.Fatalf("WAIT 1 0 = %s, want :1", got)
	}
	waitOffsetsEqual(t, m, r)
	sameKeyspace(t, m, r)
}

// TestParallelApply_WorkerPanicEndsLink makes a worker panic on the 51st of
// 100 INCRs on distinct keys and checks that the link ends as for a panic
// in the applier, with the offset published up to the 50th INCR, the last
// command before which everything was applied. Other workers may already
// have applied INCRs after the 51st, so a partial resync from that offset
// would apply them twice: the replica must reconnect with PSYNC ? -1.
func TestParallelApply_WorkerPanicEndsLink(t *testing.T) {
	_, rAddr := testutil.StartServer(t, nil)
	r := testutil.MustDial(t, rAddr)
	setApplyWorkers(t, r, 4)
	snap := emptySnapshot(t)
	var stream []byte
	var mark int
	for i := 0; i < 100; i++ {
		if i == 50 {
			mark = len(stream)
		}
		stream = resp.AppendCommandStrings(stream, "INCR", "k"+strconv.Itoa(i))
	}
	var fired atomic.Bool
	server.SetApplyWorkerHook(func(args [][]byte) {
		if string(args[1]) == "k50" && fired.CompareAndSwap(false, true) {
			panic("boom from a test worker")
		}
	})
	t.Cleanup(func() { server.SetApplyWorkerHook(nil) })
	const start = 1000
	release := make(chan struct{})
	var conns atomic.Int32
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		if conns.Add(1) > 1 {
			<-release // the reconnect: leave its PSYNC unanswered
			return
		}
		hdr := "+FULLRESYNC " + fakeReplID + " " + strconv.Itoa(start) + "\r\n$" + strconv.Itoa(len(snap)) + "\r\n"
		_, _ = conn.Write(append([]byte(hdr), snap...))
		// Let the replica load the snapshot first, so the SETs arrive in
		// one read and form one batch.
		time.Sleep(200 * time.Millisecond)
		_, _ = conn.Write(stream)
		<-release
	})
	t.Cleanup(func() { close(release) }) // runs before fakeMaster's cleanup
	replicaOf(t, r, fm.addr)
	deadline := time.Now().Add(20 * time.Second)
	for fm.psync.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("the replica never reconnected; PSYNCs %v", fm.psyncs())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !fired.Load() {
		t.Fatal("the hook never ran on a worker")
	}
	if got := fm.psyncs()[1]; got != "? -1" {
		t.Fatalf("PSYNC after the worker panic: got %q, want a full resync (? -1)", got)
	}
	if off := infoInt(t, r, "replication", "master_repl_offset"); off != int64(start+mark) {
		t.Fatalf("master_repl_offset after the worker panic: %d, want %d", off, start+mark)
	}
	if got := r.DoS("EXISTS", "k0", "k49", "k50"); got != ":2" {
		t.Fatalf("EXISTS k0 k49 k50: got %s, want 2", got)
	}
}

// TestParallelApply_SelectMoveCopy runs a replica with 4 workers against
// 16 clients spread over databases 0 to 3 that write, MOVE keys to another
// database and COPY keys into another database, so the stream switches
// database often (a SELECT barrier each time) and has single-key commands
// that touch a second database. Every database must end equal to the
// master's.
func TestParallelApply_SelectMoveCopy(t *testing.T) {
	m, r, mAddr := startParallelPair(t, 4)
	var wg sync.WaitGroup
	for w := 0; w < 16; w++ {
		c := testutil.MustDial(t, mAddr)
		db := w % 4
		mustOK(t, c, "SELECT", strconv.Itoa(db))
		wg.Add(1)
		go func() {
			defer wg.Done()
			other := strconv.Itoa((db + 1) % 4)
			for i := 0; i < 400; i++ {
				k := strconv.Itoa((w*400 + i) % 1000)
				v := strconv.Itoa(i)
				var cmds [][]string
				switch i % 5 {
				case 0:
					cmds = [][]string{{"SET", "s:" + k, v}, {"MOVE", "s:" + k, other}}
				case 1:
					cmds = [][]string{{"INCR", "n:" + k}, {"COPY", "n:" + k, "n:" + k, "DB", other, "REPLACE"}}
				case 2:
					cmds = [][]string{{"APPEND", "a:" + k, v}, {"COPY", "a:" + k, "c:" + k, "DB", other, "REPLACE"}}
				case 3:
					cmds = [][]string{{"LPUSH", "l:" + k, v}, {"MOVE", "l:" + k, other}}
				case 4:
					cmds = [][]string{{"COPY", "s:" + k, "t:" + k, "REPLACE"}, {"DEL", "n:" + k}}
				}
				for _, cmd := range cmds {
					if v, err := c.Do(cmd...); err != nil || v.Type == '-' {
						t.Errorf("client %d %v: %v %s", w, cmd, err, v.Str)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	if got := m.DoS("WAIT", "1", "0"); got != ":1" {
		t.Fatalf("WAIT 1 0 = %s, want :1", got)
	}
	waitOffsetsEqual(t, m, r)
	sameKeyspaceIn(t, m, r, 0, 1, 2, 3)
}

// switchStream returns the stream a fake master sends in the master-switch
// tests: SET d 1, DEBUG SLEEP 1 and incrs INCR c, so the replica's applier
// is busy in DEBUG SLEEP while the reader has parsed many INCRs behind it.
func switchStream(incrs int) []byte {
	stream := resp.AppendCommandStrings(nil, "SET", "d", "1")
	stream = resp.AppendCommandStrings(stream, "DEBUG", "SLEEP", "1")
	for range incrs {
		stream = resp.AppendCommandStrings(stream, "INCR", "c")
	}
	return stream
}

// switchSetLen is the length of the SET d 1 that starts switchStream.
var switchSetLen = len(resp.AppendCommandStrings(nil, "SET", "d", "1"))

// startSwitchSource starts fake master A, which full-syncs the replica at
// offset 0, sends the SET d 1 that starts stream, and 100 ms later the rest
// in one write, so the SET is a batch of its own and is published before
// the DEBUG SLEEP starts. It returns A's address.
func startSwitchSource(t *testing.T, stream []byte) string {
	t.Helper()
	snap := emptySnapshot(t)
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		hdr := "+FULLRESYNC " + fakeReplID + " 0\r\n$" + strconv.Itoa(len(snap)) + "\r\n"
		_, _ = conn.Write(append([]byte(hdr), snap...))
		time.Sleep(200 * time.Millisecond) // let the replica load the snapshot
		_, _ = conn.Write(stream[:switchSetLen])
		time.Sleep(100 * time.Millisecond)
		_, _ = conn.Write(stream[switchSetLen:])
		_, _ = io.Copy(io.Discard, br) // until the replica drops the link
	})
	return fm.addr
}

// waitApplying waits until the replica has applied SET d 1 and then 300 ms
// more, so its applier is in the DEBUG SLEEP 1 that A sends 100 ms after
// the SET.
func waitApplying(t *testing.T, r *testutil.Client) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for r.DoS("GET", "d") != `"1"` {
		if time.Now().After(deadline) {
			t.Fatal("the replica never applied SET d 1")
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
}

// TestApply_MasterSwitchStopsOldApplier switches a replica from master A to
// master B while its applier sleeps in A's DEBUG SLEEP 1 with 40,000 INCRs
// of A parsed behind it. B has the same history and answers the PSYNC with
// +CONTINUE, sending A's stream from the requested offset. The old applier
// must stop before B's PSYNC reads the offset, so every INCR is applied
// exactly once, the offset ends at the stream's length, and no ACK on B's
// link reports an offset outside B's history.
func TestApply_MasterSwitchStopsOldApplier(t *testing.T) {
	for _, workers := range []int{1, 4} {
		t.Run("workers="+strconv.Itoa(workers), func(t *testing.T) {
			const incrs = 40000
			stream := switchStream(incrs)
			_, rAddr := testutil.StartServer(t, nil)
			r := testutil.MustDial(t, rAddr)
			setApplyWorkers(t, r, workers)
			aAddr := startSwitchSource(t, stream)

			var (
				fmB  atomic.Pointer[fakeMasterServer]
				mu   sync.Mutex
				acks []int64
			)
			b := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
				ps := fmB.Load().psyncs()
				f := strings.Fields(ps[len(ps)-1])
				off, err := strconv.ParseInt(f[1], 10, 64)
				if len(f) != 2 || f[0] != fakeReplID || err != nil || off < 1 || off-1 > int64(len(stream)) {
					_, _ = conn.Write([]byte("-ERR unexpected PSYNC\r\n"))
					return
				}
				_, _ = conn.Write(append([]byte("+CONTINUE\r\n"), stream[off-1:]...))
				rr := resp.NewReader(br, 4096)
				for {
					args, err := rr.ReadCommand()
					if err != nil {
						return
					}
					if len(args) == 3 && strings.EqualFold(string(args[1]), "ACK") {
						n, _ := strconv.ParseInt(string(args[2]), 10, 64)
						mu.Lock()
						acks = append(acks, n)
						mu.Unlock()
					}
				}
			})
			fmB.Store(b)

			replicaOf(t, r, aAddr)
			waitApplying(t, r)
			replicaOf(t, r, b.addr)

			deadline := time.Now().Add(20 * time.Second)
			for infoInt(t, r, "replication", "master_repl_offset") < int64(len(stream)) {
				if time.Now().After(deadline) {
					t.Fatalf("offset never reached %d; PSYNCs to B %v", len(stream), b.psyncs())
				}
				time.Sleep(10 * time.Millisecond)
			}
			time.Sleep(200 * time.Millisecond) // anything still applying lands
			if off := infoInt(t, r, "replication", "master_repl_offset"); off != int64(len(stream)) {
				t.Errorf("master_repl_offset: %d, want %d (PSYNCs to B %v)", off, len(stream), b.psyncs())
			}
			if got := r.DoS("GET", "c"); got != `"`+strconv.Itoa(incrs)+`"` {
				t.Errorf("GET c: %s, want %d (an INCR applied twice or lost; PSYNCs to B %v)", got, incrs, b.psyncs())
			}
			ps := b.psyncs()
			if len(ps) != 1 {
				t.Fatalf("PSYNCs to B: %v, want one", ps)
			}
			psyncOff, _ := strconv.ParseInt(strings.Fields(ps[0])[1], 10, 64)
			waitFor(t, "an ACK on B's link", func() bool {
				mu.Lock()
				defer mu.Unlock()
				return len(acks) > 0
			})
			mu.Lock()
			defer mu.Unlock()
			for _, a := range acks {
				if a < psyncOff-1 || a > int64(len(stream)) {
					t.Errorf("ACK %d on B's link, outside [%d, %d]", a, psyncOff-1, len(stream))
				}
			}
		})
	}
}

// TestApply_PromoteStopsOldApplier promotes a replica (REPLICAOF NO ONE)
// while its applier sleeps in its master's DEBUG SLEEP 1 with 40,000 INCRs
// parsed behind it. Once +OK is returned nothing from the old master may be
// applied: a local SET c right after it must not be overwritten, and the
// offset grows only by local writes.
func TestApply_PromoteStopsOldApplier(t *testing.T) {
	for _, workers := range []int{1, 4} {
		t.Run("workers="+strconv.Itoa(workers), func(t *testing.T) {
			stream := switchStream(40000)
			_, rAddr := testutil.StartServer(t, nil)
			r := testutil.MustDial(t, rAddr)
			setApplyWorkers(t, r, workers)
			replicaOf(t, r, startSwitchSource(t, stream))
			waitApplying(t, r)
			if got := r.DoS("REPLICAOF", "NO", "ONE"); got != "+OK" {
				t.Fatalf("REPLICAOF NO ONE: %s", got)
			}
			off := infoInt(t, r, "replication", "master_repl_offset")
			if got := r.DoS("SET", "c", "1000000"); got != "+OK" {
				t.Fatalf("SET c after promotion: %s", got)
			}
			time.Sleep(1500 * time.Millisecond) // past the old master's DEBUG SLEEP
			if got := r.DoS("GET", "c"); got != `"1000000"` {
				t.Errorf("GET c after promotion: %s, want \"1000000\" (old-master INCRs applied after +OK)", got)
			}
			if grew := infoInt(t, r, "replication", "master_repl_offset") - off; grew > 100 {
				t.Errorf("master_repl_offset grew by %d after +OK, want only the local SET", grew)
			}
		})
	}
}

// TestApply_ConsumerAfterReaderDecisionGetsBatch holds the replica's reader
// right after it decided not to forward a batch (no consumer yet), attaches
// a sub-replica meanwhile, then lets the batch through. The applier must
// re-encode the batch (replBatch.encode), so the sub-replica receives
// exactly the master's bytes from its full-sync offset on.
func TestApply_ConsumerAfterReaderDecisionGetsBatch(t *testing.T) {
	for _, workers := range []int{1, 4} {
		t.Run("workers="+strconv.Itoa(workers), func(t *testing.T) {
			_, rAddr := testutil.StartServer(t, nil)
			r := testutil.MustDial(t, rAddr)
			setApplyWorkers(t, r, workers)
			var stream []byte
			for i := range 200 {
				stream = resp.AppendCommandStrings(stream, "SET", "k"+strconv.Itoa(i), "v")
				stream = resp.AppendCommandStrings(stream, "INCR", "c")
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var fired atomic.Bool
			server.SetReaderBatchHook(func(forward bool) {
				if !forward && fired.CompareAndSwap(false, true) {
					close(entered)
					<-release
				}
			})
			t.Cleanup(func() { server.SetReaderBatchHook(nil) })
			snap := emptySnapshot(t)
			fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
				hdr := "+FULLRESYNC " + fakeReplID + " 0\r\n$" + strconv.Itoa(len(snap)) + "\r\n"
				_, _ = conn.Write(append([]byte(hdr), snap...))
				time.Sleep(200 * time.Millisecond) // let the replica load the snapshot
				_, _ = conn.Write(stream)
				_, _ = io.Copy(io.Discard, br)
			})
			replicaOf(t, r, fm.addr)
			select {
			case <-entered:
			case <-time.After(10 * time.Second):
				t.Fatal("the reader never started a batch without forwarding")
			}
			sub := recordStream(t, rAddr) // the first consumer
			if sub.Start != 0 {
				close(release)
				t.Fatalf("sub-replica starts at %d, want 0 (nothing applied yet)", sub.Start)
			}
			close(release)
			got := sub.ReadTo(t, int64(len(stream)))
			if !bytes.Equal(got, stream) {
				t.Fatalf("sub-replica stream (%d bytes) differs from the master's (%d bytes)", len(got), len(stream))
			}
			if got := r.DoS("GET", "c"); got != `"200"` {
				t.Fatalf("GET c on the replica: %s, want 200", got)
			}
		})
	}
}
