// Tests for replicas reading the shared replication stream: partial resync
// at the edges of the retained window, PSYNC with replid2 after a promotion,
// partial resyncs that never read, GETACK accounting, and dataset digests
// under concurrent writes.

package server_test

import (
	"bytes"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// infoStr returns the string value of field in INFO section, failing the
// test when it is missing.
func infoStr(t *testing.T, c *testutil.Client, section, field string) string {
	t.Helper()
	v, err := c.Do("INFO", section)
	if err != nil {
		t.Fatalf("INFO %s: %v", section, err)
	}
	for _, line := range strings.Split(string(v.Str), "\r\n") {
		if val, ok := strings.CutPrefix(line, field+":"); ok {
			return val
		}
	}
	t.Fatalf("INFO %s has no %s", section, field)
	return ""
}

// psyncReply dials addr, sends PSYNC id off and returns the client and the
// status line of the reply.
func psyncReply(t *testing.T, addr, id string, off int64) (*testutil.Client, string) {
	t.Helper()
	c := testutil.MustDial(t, addr)
	if err := c.Send("PSYNC", id, strconv.FormatInt(off, 10)); err != nil {
		t.Fatalf("PSYNC: %v", err)
	}
	v, err := c.Read()
	if err != nil {
		t.Fatalf("PSYNC %s %d reply: %v", id, off, err)
	}
	return c, string(v.Str)
}

// TestPsync_ContinueAtWindowBoundaries checks partial resyncs at the first
// retained byte, inside the window and at its end, a full resync just before
// it, and that shrinking repl-backlog-size moves the window.
func TestPsync_ContinueAtWindowBoundaries(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	ctl := testutil.MustDial(t, addr)
	mustOK(t, ctl, "CONFIG", "SET", "repl-backlog-size", "16384")
	r := recordStream(t, addr)
	val := strings.Repeat("v", 1024)
	for i := 0; i < 300; i++ {
		mustOK(t, ctl, "SET", "k"+strconv.Itoa(i), val)
	}
	id := infoStr(t, ctl, "replication", "master_replid")
	first := infoInt(t, ctl, "replication", "repl_backlog_first_byte_offset")
	hist := infoInt(t, ctl, "replication", "repl_backlog_histlen")
	end := infoInt(t, ctl, "replication", "master_repl_offset")
	if id != r.ID {
		t.Fatalf("master_replid %s, recorder saw %s", id, r.ID)
	}
	if first+hist != end+1 {
		t.Fatalf("first %d + histlen %d != master_repl_offset %d + 1", first, hist, end)
	}
	if first <= r.Start+1 {
		t.Fatalf("first byte offset %d: the 16 KiB window was never trimmed (stream start %d, end %d)", first, r.Start, end)
	}
	full := r.ReadTo(t, end)

	cont := func(t *testing.T, off int64) *testutil.Client {
		t.Helper()
		c, line := psyncReply(t, addr, id, off)
		if line != "CONTINUE "+id {
			t.Fatalf("PSYNC %d: got %q, want CONTINUE %s (window %d..%d)", off, line, id, first, end)
		}
		n := end - (off - 1)
		got, err := c.ReadRaw(n)
		if err != nil {
			t.Fatalf("reading %d bytes after +CONTINUE: %v", n, err)
		}
		if want := full[(off-1)-r.Start:]; !bytes.Equal(got, want) {
			t.Fatalf("PSYNC %d: %d bytes differ from the recorded stream (%d bytes)", off, len(got), len(want))
		}
		return c
	}
	t.Run("first", func(t *testing.T) { cont(t, first) })
	t.Run("inside", func(t *testing.T) { cont(t, first+hist/2) })
	t.Run("at_end", func(t *testing.T) {
		c := cont(t, first+hist)
		mustOK(t, ctl, "SET", "after", "end")
		want := "*3\r\n$3\r\nSET\r\n$5\r\nafter\r\n$3\r\nend\r\n"
		got, err := c.ReadRaw(int64(len(want)))
		if err != nil || string(got) != want {
			t.Fatalf("after +CONTINUE at the end: got %q (%v), want %q", got, err, want)
		}
	})
	t.Run("before_window", func(t *testing.T) {
		if _, line := psyncReply(t, addr, id, first-1); !strings.HasPrefix(line, "FULLRESYNC") {
			t.Fatalf("PSYNC %d (window starts at %d): got %q, want FULLRESYNC", first-1, first, line)
		}
	})
	t.Run("after_shrink", func(t *testing.T) {
		mustOK(t, ctl, "CONFIG", "SET", "repl-backlog-size", "1mb")
		big := strings.Repeat("b", 64<<10)
		for i := 0; i < 32; i++ {
			mustOK(t, ctl, "SET", "big"+strconv.Itoa(i), big)
		}
		if h := infoInt(t, ctl, "replication", "repl_backlog_histlen"); h < 1<<20 {
			t.Fatalf("histlen %d with a 1mb backlog after 2 MiB, want at least 1 MiB", h)
		}
		mustOK(t, ctl, "CONFIG", "SET", "repl-backlog-size", "16384")
		mustOK(t, ctl, "SET", "trim", "now")
		h := infoInt(t, ctl, "replication", "repl_backlog_histlen")
		if h >= 1<<20 {
			t.Fatalf("histlen %d after shrinking to 16 KiB and one write, want under 1 MiB", h)
		}
		f := infoInt(t, ctl, "replication", "repl_backlog_first_byte_offset")
		if _, line := psyncReply(t, addr, id, f); line != "CONTINUE "+id {
			t.Fatalf("PSYNC %d (new first): got %q, want CONTINUE", f, line)
		}
		if _, line := psyncReply(t, addr, id, f-1); !strings.HasPrefix(line, "FULLRESYNC") {
			t.Fatalf("PSYNC %d (before new first %d): got %q, want FULLRESYNC", f-1, f, line)
		}
	})
}

// TestPsync_ContinueWithReplID2AfterPromotion checks that a promoted replica
// accepts its former master's id up to second_repl_offset and no further.
func TestPsync_ContinueWithReplID2AfterPromotion(t *testing.T) {
	_, mAddr := testutil.StartServer(t, nil)
	_, nAddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, mAddr)
	n := testutil.MustDial(t, nAddr)
	replicaOf(t, n, mAddr)
	waitInfoField(t, n, "replication", "master_link_status:up")
	recordStream(t, nAddr) // gives N a stream
	for i := 0; i < 50; i++ {
		mustOK(t, m, "SET", "k"+strconv.Itoa(i), "v")
	}
	mID := infoStr(t, m, "replication", "master_replid")
	mOff := infoInt(t, m, "replication", "master_repl_offset")
	waitFor(t, "N to catch up", func() bool {
		return infoInt(t, n, "replication", "master_repl_offset") == mOff
	})
	mustOK(t, n, "REPLICAOF", "NO", "ONE")
	nID := infoStr(t, n, "replication", "master_replid")
	if id2 := infoStr(t, n, "replication", "master_replid2"); id2 != mID {
		t.Fatalf("N master_replid2 %s, want M's id %s", id2, mID)
	}
	second := infoInt(t, n, "replication", "second_repl_offset")
	if _, line := psyncReply(t, nAddr, mID, second); line != "CONTINUE "+nID {
		t.Fatalf("PSYNC <M id> %d: got %q, want CONTINUE %s", second, line, nID)
	}
	if _, line := psyncReply(t, nAddr, mID, second+1); !strings.HasPrefix(line, "FULLRESYNC") {
		t.Fatalf("PSYNC <M id> %d: got %q, want FULLRESYNC", second+1, line)
	}
}

// TestPsync_PartialResyncDoesNotStallWriters checks that partial resyncs of
// a large window to replicas that never read do not stall writers.
func TestPsync_PartialResyncDoesNotStallWriters(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	ctl := testutil.MustDial(t, addr)
	mustOK(t, ctl, "CONFIG", "SET", "repl-backlog-size", "64mb")
	r := recordStream(t, addr)
	go func() { _, _ = io.Copy(io.Discard, r.c.Conn) }() // best-effort: drains until the test ends
	big := strings.Repeat("x", 64<<10)
	for i := 0; i < 512; i++ {
		mustOK(t, ctl, "SET", "fill"+strconv.Itoa(i%64), big)
	}
	id := infoStr(t, ctl, "replication", "master_replid")
	first := infoInt(t, ctl, "replication", "repl_backlog_first_byte_offset")
	if end := infoInt(t, ctl, "replication", "master_repl_offset"); end-first < 32<<20 {
		t.Fatalf("window %d..%d holds less than 32 MiB", first, end)
	}

	const writers, run, window = 50, 2 * time.Second, 100 * time.Millisecond
	start := time.Now()
	lat := make([][]time.Duration, writers)
	done := make([][]time.Duration, writers) // completion times since start
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		c := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := "w" + strconv.Itoa(w)
			for time.Since(start) < run {
				t0 := time.Now()
				if got := c.DoS("SET", key, "v"); got != "+OK" {
					t.Errorf("writer %d SET: %s", w, got)
					return
				}
				lat[w] = append(lat[w], time.Since(t0))
				done[w] = append(done[w], time.Since(start))
			}
		}()
	}
	for i := 0; i < 20; i++ {
		c := testutil.MustDial(t, addr)
		if err := c.Send("PSYNC", id, strconv.FormatInt(first, 10)); err != nil {
			t.Fatalf("PSYNC: %v", err)
		}
		time.Sleep(run / 40)
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	// In every build: no global stall, a sliding 100 ms window (10 ms
	// steps) in which more than half the writers made no progress. That is
	// the signature of a lock every writer needs being held, as p.mu was
	// while a partial resync copied the backlog.
	for win := time.Duration(0); win+window <= run; win += 10 * time.Millisecond {
		idle := 0
		for w := 0; w < writers; w++ {
			if !slices.ContainsFunc(done[w], func(d time.Duration) bool { return d >= win && d < win+window }) {
				idle++
			}
		}
		if idle > writers/2 {
			t.Fatalf("global stall: %d of %d writers completed no SET in [%v, %v)", idle, writers, win, win+window)
		}
	}
	// Per-writer progress and the latency bound are timing-sensitive, so
	// they are checked only without the race detector.
	if !raceEnabled {
		var all []time.Duration
		for w := 0; w < writers; w++ {
			all = append(all, lat[w]...)
			for win := time.Duration(0); win+window <= run; win += window {
				ok := slices.ContainsFunc(done[w], func(d time.Duration) bool { return d >= win && d < win+window })
				if !ok {
					t.Fatalf("writer %d completed no SET in [%v, %v) (%d SETs in all)", w, win, win+window, len(done[w]))
				}
			}
		}
		slices.Sort(all)
		p99 := all[len(all)*99/100]
		if p99 > 20*time.Millisecond {
			t.Fatalf("writer p99 latency %v over %d SETs, want at most 20ms (max %v)", p99, len(all), all[len(all)-1])
		}
	}
	if n := infoInt(t, ctl, "replication", "connected_slaves"); n < 21 {
		t.Fatalf("connected_slaves %d, want the recorder and 20 partial resyncs", n)
	}
}

// getackFrame is REPLCONF GETACK *, as WAIT appends it to the stream.
const getackFrame = "*3\r\n$8\r\nREPLCONF\r\n$6\r\nGETACK\r\n$1\r\n*\r\n"

// TestReplication_GetackAppendedOnce checks that one WAIT appends one GETACK
// to the shared stream and every replica receives it at the same offset.
func TestReplication_GetackAppendedOnce(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	ctl := testutil.MustDial(t, addr)
	recs := make([]*streamRecorder, 4)
	for i := range recs {
		recs[i] = recordStream(t, addr)
	}
	mustOK(t, ctl, "SET", "k", "v")
	x := infoInt(t, ctl, "replication", "master_repl_offset")
	if got := ctl.DoS("WAIT", "0", "0"); got != ":0" {
		t.Fatalf("WAIT 0 0 = %s, want :0", got)
	}
	if got := infoInt(t, ctl, "replication", "master_repl_offset"); got != x+int64(len(getackFrame)) {
		t.Fatalf("master_repl_offset %d after WAIT, want %d + %d", got, x, len(getackFrame))
	}
	for i, r := range recs {
		r.ReadTo(t, x)
		if got := r.ReadTo(t, x+int64(len(getackFrame))); string(got) != getackFrame {
			t.Fatalf("recorder %d at offset %d: got %q, want GETACK", i, x, got)
		}
	}
}

// TestReplication_DigestsMatchUnderConcurrentWrites checks that in-process
// replicas end with the master's dataset after concurrent mixed writes.
func TestReplication_DigestsMatchUnderConcurrentWrites(t *testing.T) {
	for _, nrep := range []int{1, 4} {
		t.Run(strconv.Itoa(nrep), func(t *testing.T) {
			_, mAddr := testutil.StartServer(t, nil)
			m := testutil.MustDial(t, mAddr)
			reps := make([]*testutil.Client, nrep)
			for i := range reps {
				_, rAddr := testutil.StartServer(t, nil)
				reps[i] = testutil.MustDial(t, rAddr)
				replicaOf(t, reps[i], mAddr)
				waitInfoField(t, reps[i], "replication", "master_link_status:up")
			}
			const writers, keys = 16, 64
			stop := time.Now().Add(time.Second)
			var wg sync.WaitGroup
			for w := 0; w < writers; w++ {
				c := testutil.MustDial(t, mAddr)
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := w; time.Now().Before(stop); i++ {
						k := strconv.Itoa(i % keys)
						var err error
						switch i % 6 {
						case 0:
							_, err = c.Do("INCR", "n:"+k)
						case 1:
							_, err = c.Do("LPUSH", "l:"+k, strconv.Itoa(i))
						case 2:
							_, err = c.Do("HSET", "h:"+k, "f"+strconv.Itoa(i%8), strconv.Itoa(i))
						case 3:
							_, err = c.Do("DEL", "l:"+k, "h:"+k)
						case 4:
							for _, cmd := range [][]string{{"MULTI"}, {"INCR", "n:" + k}, {"INCR", "t:" + k}, {"EXEC"}} {
								if _, err = c.Do(cmd...); err != nil {
									break
								}
							}
						case 5:
							_, err = c.Do("EVAL", "return redis.call('INCR', KEYS[1])", "1", "e:"+k)
						}
						if err != nil {
							t.Errorf("writer %d: %v", w, err)
							return
						}
					}
				}()
			}
			wg.Wait()
			if got := m.DoS("WAIT", strconv.Itoa(nrep), "5000"); got != ":"+strconv.Itoa(nrep) {
				t.Fatalf("WAIT %d 5000 = %s", nrep, got)
			}
			want := m.DoS("DEBUG", "DIGEST")
			for i, r := range reps {
				if got := r.DoS("DEBUG", "DIGEST"); got != want {
					t.Fatalf("replica %d digest %s, master %s", i, got, want)
				}
			}
			if strings.Contains(want, strings.Repeat("0", 40)) {
				t.Fatalf("master digest %s is the empty dataset's", want)
			}
		})
	}
}

// TestReplBuffers_ReturnToWindowAfterReplicasLeave checks that once every
// replica, including one that never read, has gone, the stream memory falls
// back to the backlog window and mem_clients_slaves to zero.
func TestReplBuffers_ReturnToWindowAfterReplicasLeave(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	ctl := testutil.MustDial(t, addr)
	recs := make([]*streamRecorder, 3)
	for i := range recs {
		recs[i] = recordStream(t, addr)
	}
	payload := strings.Repeat("x", 256<<10)
	for i := 0; i < 32; i++ {
		mustOK(t, ctl, "SET", "k"+strconv.Itoa(i%4), payload)
	}
	for _, r := range recs {
		_ = r.c.Close()
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		total := infoInt(t, ctl, "memory", "mem_total_replication_buffers")
		hist := infoInt(t, ctl, "replication", "repl_backlog_histlen")
		lag := infoInt(t, ctl, "memory", "mem_clients_slaves")
		if total == hist && lag == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("total %d histlen %d mem_clients_slaves %d, want total == histlen and 0", total, hist, lag)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
