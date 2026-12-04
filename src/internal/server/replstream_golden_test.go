// Golden recording of the replication stream. TestReplicationStream_Golden
// replays a fixed workload against a server with an injected clock and
// compares the bytes a replica receives (minus cron PINGs) with
// testdata/replstream.golden, so any change to how the master encodes or
// buffers the stream shows up as a diff. Run with -update-golden to rewrite
// the file after an intended change.

package server_test

import (
	"bytes"
	"flag"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// updateGolden rewrites testdata/replstream.golden instead of comparing.
var updateGolden = flag.Bool("update-golden", false, "rewrite testdata/replstream.golden")

// streamRecorder is a fake replica connection past its full-sync snapshot.
type streamRecorder struct {
	// ID is the replication id from +FULLRESYNC.
	ID string
	// Start is the master offset the stream starts at.
	Start int64

	c    *testutil.Client
	read int64
}

// recordStream connects to addr, performs PSYNC ? -1 and consumes the
// snapshot, leaving the connection positioned at the first stream byte.
func recordStream(t *testing.T, addr string) *streamRecorder {
	t.Helper()
	c := testutil.MustDial(t, addr)
	if err := c.Send("PSYNC", "?", "-1"); err != nil {
		t.Fatalf("PSYNC: %v", err)
	}
	v, err := c.Read()
	if err != nil {
		t.Fatalf("PSYNC reply: %v", err)
	}
	f := strings.Fields(string(v.Str))
	if len(f) != 3 || f[0] != "FULLRESYNC" {
		t.Fatalf("PSYNC reply %q, want +FULLRESYNC <id> <offset>", v.Str)
	}
	off, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil {
		t.Fatalf("FULLRESYNC offset %q: %v", f[2], err)
	}
	if _, err := c.ReadSnapshot(); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	return &streamRecorder{ID: f[1], Start: off, c: c}
}

// ReadTo reads the stream up to master offset end and returns every byte
// read since Start.
func (r *streamRecorder) ReadTo(t *testing.T, end int64) []byte {
	t.Helper()
	n := end - r.Start - r.read
	if n < 0 {
		t.Fatalf("ReadTo(%d): already past it (start %d, read %d)", end, r.Start, r.read)
	}
	b, err := r.c.ReadRaw(n)
	if err != nil {
		t.Fatalf("reading stream to offset %d: %v", end, err)
	}
	r.read += n
	return b
}

// splitFrames splits a stream into top-level "*N" multibulk frames and fails
// the test on anything else.
func splitFrames(t *testing.T, b []byte) [][]byte {
	t.Helper()
	var frames [][]byte
	for pos := 0; pos < len(b); {
		start := pos
		line := func() string {
			i := bytes.Index(b[pos:], []byte("\r\n"))
			if i < 0 {
				t.Fatalf("frame at %d: unterminated line in %q", start, b[start:])
			}
			s := string(b[pos : pos+i])
			pos += i + 2
			return s
		}
		head := line()
		if !strings.HasPrefix(head, "*") {
			t.Fatalf("frame at %d: want *N, got %q", start, head)
		}
		n, err := strconv.Atoi(head[1:])
		if err != nil || n < 0 {
			t.Fatalf("frame at %d: bad count %q", start, head)
		}
		for i := 0; i < n; i++ {
			h := line()
			if !strings.HasPrefix(h, "$") {
				t.Fatalf("frame at %d: want $len, got %q", start, h)
			}
			l, err := strconv.Atoi(h[1:])
			if err != nil || l < 0 || pos+l+2 > len(b) || string(b[pos+l:pos+l+2]) != "\r\n" {
				t.Fatalf("frame at %d: bad bulk %q", start, h)
			}
			pos += l + 2
		}
		frames = append(frames, b[start:pos])
	}
	return frames
}

// pingFrame is the PING the master's cron injects into the stream.
var pingFrame = []byte("*1\r\n$4\r\nPING\r\n")

// dropPings returns frames without the cron PINGs, whose position in the
// stream depends on timing.
func dropPings(frames [][]byte) [][]byte {
	out := make([][]byte, 0, len(frames))
	for _, f := range frames {
		if !bytes.Equal(f, pingFrame) {
			out = append(out, f)
		}
	}
	return out
}

// mustOK runs a command and fails the test on an error reply.
func mustOK(t *testing.T, c *testutil.Client, args ...string) {
	t.Helper()
	if got := c.DoS(args...); strings.HasPrefix(got, "-") || strings.HasPrefix(got, "IOERR") {
		t.Fatalf("%v: %s", args, got)
	}
}

// TestReplicationStream_Golden records the stream for a fixed workload and
// compares it with the golden file.
func TestReplicationStream_Golden(t *testing.T) {
	var clock atomic.Int64
	clock.Store(1_767_225_600_000)
	_, addr := testutil.StartServerOpts(t, testutil.Options{
		Mutate: func(c *config.Config) { c.Databases = 64 },
		Clock:  func() time.Time { return time.UnixMilli(clock.Load()) },
	})
	c := testutil.MustDial(t, addr)
	mustOK(t, c, "DEBUG", "SET-ACTIVE-EXPIRE", "0")
	rec := recordStream(t, addr)

	run := func(args ...string) { mustOK(t, c, args...) }
	run("SET", "a", "1")
	run("SET", "b", "2")
	run("SELECT", "3")
	run("SET", "c", "3")
	run("INCR", "c")
	run("SELECT", "0")
	run("DEL", "a")
	run("SET", "e", "v", "EX", "100")
	run("EXPIRE", "b", "50")
	run("SET", "p", "v", "PX", "1")
	clock.Add(10_000)
	// A read-only GET leaves an expired key in place; a write command is what
	// deletes it lazily and propagates the DEL.
	run("GETDEL", "p")
	run("LPUSH", "l", "a", "b", "c")
	run("RPOP", "l")
	run("LMOVE", "l", "l2", "LEFT", "RIGHT")
	run("HSET", "h", "f", "v", "f2", "v2")
	run("HDEL", "h", "f")
	run("SADD", "s", "x", "y")
	run("SREM", "s", "x")
	run("ZADD", "z", "1", "a", "2", "b")
	run("ZINCRBY", "z", "5", "a")
	run("XADD", "st", "1-1", "f", "v")
	run("XADD", "st", "*", "f", "v")
	run("XTRIM", "st", "MAXLEN", "1")
	run("SETBIT", "bm", "7", "1")
	run("PFADD", "hll", "a", "b", "c")
	run("GEOADD", "g", "13.361389", "38.115556", "Palermo")
	run("APPEND", "a", "xyz")
	run("SETRANGE", "a", "1", "Q")
	run("GETDEL", "c")
	run("SET", "big", strings.Repeat("x", 300<<10))
	run("MULTI")
	run("SET", "m1", "1")
	run("SELECT", "5")
	run("INCR", "m1")
	run("EXEC")
	run("SELECT", "0")
	run("EVAL", "redis.call('SET',KEYS[1],ARGV[1]) redis.call('INCR',KEYS[2])", "2", "ek1", "ek2", "v")
	run("FUNCTION", "LOAD", "#!lua name=golib\nredis.register_function('gset', function(keys, args) return redis.call('SET', keys[1], args[1]) end)")
	run("FCALL", "gset", "1", "fk", "fv")
	run("PUBLISH", "ch", "msg")
	run("SELECT", "15")
	run("SET", "hi", "1")
	run("SELECT", "63")
	run("SET", "top", "1")
	run("SELECT", "0")
	run("SWAPDB", "0", "1")
	run("WAIT", "0", "0")
	run("FLUSHDB")
	run("FLUSHALL")
	run("SET", "last", "1")

	end := infoInt(t, c, "replication", "master_repl_offset")
	frames := dropPings(splitFrames(t, rec.ReadTo(t, end)))
	got := bytes.Join(frames, nil)

	const path = "testdata/replstream.golden"
	if *updateGolden {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(got, want) {
		return
	}
	wf := splitFrames(t, want)
	for i := 0; i < len(frames) || i < len(wf); i++ {
		var g, w []byte
		if i < len(frames) {
			g = frames[i]
		}
		if i < len(wf) {
			w = wf[i]
		}
		if !bytes.Equal(g, w) {
			t.Fatalf("stream differs at frame %d:\n got  %q\n want %q", i, g, w)
		}
	}
	t.Fatalf("stream differs (%d vs %d bytes) but frames are equal", len(got), len(want))
}

// TestReplicationStream_SelectStructureMatchesRedis checks that the SELECT
// placement and MULTI/EXEC framing match a real Redis for the same commands.
// It uses a shared Redis, so it is not parallel.
func TestReplicationStream_SelectStructureMatchesRedis(t *testing.T) {
	raddr, ok := testutil.StartRedis(t)
	if !ok {
		t.Skip("no redis-server available")
	}
	_, daddr := testutil.StartServer(t, nil)
	drive := func(addr string) (*streamRecorder, *testutil.Client) {
		return recordStream(t, addr), testutil.MustDial(t, addr)
	}
	rr, rc := drive(raddr)
	dr, dc := drive(daddr)
	cmds := [][]string{
		{"SET", "a", "1"}, {"SELECT", "3"}, {"SET", "c", "3"}, {"INCR", "c"},
		{"SELECT", "0"}, {"DEL", "a"},
		{"MULTI"}, {"SET", "m", "1"}, {"INCR", "m"}, {"EXEC"},
	}
	for _, cmd := range cmds {
		mustOK(t, rc, cmd...)
		mustOK(t, dc, cmd...)
	}
	rend := infoInt(t, rc, "replication", "master_repl_offset")
	dend := infoInt(t, dc, "replication", "master_repl_offset")
	rf := dropPings(splitFrames(t, rr.ReadTo(t, rend)))
	df := dropPings(splitFrames(t, dr.ReadTo(t, dend)))
	if len(rf) != len(df) {
		t.Fatalf("frame count: redis %d, distcache %d\n redis %q\n dc    %q", len(rf), len(df), rf, df)
	}
	for i := range rf {
		if !bytes.Equal(rf[i], df[i]) {
			t.Fatalf("frame %d: redis %q, distcache %q", i, rf[i], df[i])
		}
	}
}
