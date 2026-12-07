// Tests that a malicious or broken master cannot crash or exhaust a replica:
// full-sync lengths are bounded, payloads are streamed to a temp file that is
// removed on failure, a garbage snapshot leaves the replica up, and the
// stream phase enforces proto-max-bulk-len (audit finding M1).
package server_test

import (
	"bufio"
	"crypto/rand"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// fakeReplID is a 40-character replication ID the fake master announces.
const fakeReplID = "0123456789abcdef0123456789abcdef01234567"

// fakeMasterServer is a scripted master: it answers the replica handshake by
// command name and hands each connection to script once PSYNC arrives.
type fakeMasterServer struct {
	addr  string
	psync atomic.Int32 // PSYNC commands received so far

	mu        sync.Mutex
	psyncArgs []string // arguments of every PSYNC, as "id off"
}

// psyncs returns the arguments of every PSYNC received so far.
func (fm *fakeMasterServer) psyncs() []string {
	fm.mu.Lock()
	defer fm.mu.Unlock()
	return append([]string(nil), fm.psyncArgs...)
}

// fakeMaster listens on 127.0.0.1 and plays a master for every connection: it
// answers AUTH, PING and REPLCONF with +OK/+PONG, and when PSYNC arrives it
// runs script with the connection and its buffered reader. Connections and
// the listener are closed on cleanup.
func fakeMaster(t testing.TB, script func(conn net.Conn, br *bufio.Reader)) *fakeMasterServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fm := &fakeMasterServer{addr: ln.Addr().String()}
	var (
		mu    sync.Mutex
		conns []net.Conn
		wg    sync.WaitGroup
	)
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		_ = ln.Close() // best-effort: teardown
		mu.Lock()
		for _, c := range conns {
			_ = c.Close() // best-effort: teardown
		}
		mu.Unlock()
		wg.Wait()
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			select {
			case <-done:
				mu.Unlock()
				_ = conn.Close() // best-effort: teardown
				return
			default:
			}
			conns = append(conns, conn)
			wg.Add(1)
			mu.Unlock()
			go func() {
				defer wg.Done()
				defer func() { _ = conn.Close() }() // best-effort: teardown
				rr := resp.NewReader(conn, 4096)
				for {
					args, err := rr.ReadCommand()
					if err != nil {
						return
					}
					if args == nil {
						continue
					}
					switch strings.ToUpper(string(args[0])) {
					case "PING":
						_, err = conn.Write([]byte("+PONG\r\n"))
					case "PSYNC":
						var a []string
						for _, x := range args[1:] {
							a = append(a, string(x))
						}
						fm.mu.Lock()
						fm.psyncArgs = append(fm.psyncArgs, strings.Join(a, " "))
						fm.mu.Unlock()
						fm.psync.Add(1)
						script(conn, rr.Underlying())
						return
					default: // AUTH, REPLCONF
						_, err = conn.Write([]byte("+OK\r\n"))
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	return fm
}

// replicaOf points c at addr with REPLICAOF.
func replicaOf(t testing.TB, c *testutil.Client, addr string) {
	t.Helper()
	host, port, _ := net.SplitHostPort(addr)
	if got := c.DoS("REPLICAOF", host, port); got != "+OK" {
		t.Fatalf("REPLICAOF: got %s, want +OK", got)
	}
}

// startLoggedServer starts a server whose log lines go into the returned
// buffer, and returns its config directory and a client.
func startLoggedServer(t *testing.T) (*testutil.LogBuffer, string, *testutil.Client) {
	t.Helper()
	var logs testutil.LogBuffer
	var dir string
	_, addr := testutil.StartServerOpts(t, testutil.Options{
		Log:    logs.Logger(),
		Mutate: func(c *config.Config) { dir = c.Dir },
	})
	return &logs, dir, testutil.MustDial(t, addr)
}

// waitFor polls cond every 10ms until it holds, failing with what after 10s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// writeScript returns a fake-master script that writes s and closes.
func writeScript(s string) func(net.Conn, *bufio.Reader) {
	return func(conn net.Conn, _ *bufio.Reader) { _, _ = conn.Write([]byte(s)) }
}

// syncFiles returns the temp full-sync files in dir.
func syncFiles(t *testing.T, dir string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, "temp-replsync-*"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestReplicaRejectsNegativeLength(t *testing.T) {
	logs, _, c := startLoggedServer(t)
	fm := fakeMaster(t, writeScript("+FULLRESYNC "+fakeReplID+" 0\r\n$-5\r\n"))
	replicaOf(t, c, fm.addr)
	time.Sleep(2 * time.Second)
	if got := c.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING after a negative sync length: got %s, want +PONG", got)
	}
	if !strings.Contains(logs.String(), "bad full sync length") {
		t.Errorf("log: want %q, got:\n%s", "bad full sync length", logs.String())
	}
}

func TestReplicaRejectsHugeLength(t *testing.T) {
	logs, dir, c := startLoggedServer(t)
	fm := fakeMaster(t, writeScript("+FULLRESYNC "+fakeReplID+" 0\r\n$100000000000000\r\n"))
	replicaOf(t, c, fm.addr)
	time.Sleep(2 * time.Second)
	if got := c.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING after a huge sync length: got %s, want +PONG", got)
	}
	if !strings.Contains(logs.String(), "bad full sync length") {
		t.Errorf("log: want %q, got:\n%s", "bad full sync length", logs.String())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && !e.IsDir() && info.Size() > 0 {
			t.Errorf("file %s in dir has %d bytes, want none written", e.Name(), info.Size())
		}
	}
}

func TestReplicaSyncTruncatedPayloadCleansUp(t *testing.T) {
	_, dir, c := startLoggedServer(t)
	var calls atomic.Int32
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		if calls.Add(1) == 1 {
			_, _ = conn.Write([]byte("+FULLRESYNC " + fakeReplID + " 0\r\n$1000\r\n0123456789"))
			return
		}
		// Later attempts stay in the handshake until cleanup closes the
		// connection, so no temp file is in flight when the test looks.
		_, _ = io.Copy(io.Discard, br)
	})
	replicaOf(t, c, fm.addr)
	waitFor(t, "the replica to retry", func() bool { return fm.psync.Load() >= 2 })
	if m := syncFiles(t, dir); len(m) != 0 {
		t.Errorf("temp sync files after a truncated payload: got %v, want none", m)
	}
}

func TestReplicaSurvivesGarbageSnapshot(t *testing.T) {
	_, dir, c := startLoggedServer(t)
	garbage := make([]byte, 64)
	_, _ = rand.Read(garbage)
	var calls atomic.Int32
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		if calls.Add(1) == 1 {
			_, _ = conn.Write([]byte("+FULLRESYNC " + fakeReplID + " 0\r\n$64\r\n" + string(garbage)))
			return
		}
		_, _ = io.Copy(io.Discard, br) // hold later attempts in the handshake
	})
	replicaOf(t, c, fm.addr)
	waitFor(t, "a second sync attempt", func() bool { return fm.psync.Load() >= 2 })
	if got := c.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING after a garbage snapshot: got %s, want +PONG", got)
	}
	if info := c.DoS("INFO", "replication"); !strings.Contains(info, "master_link_status:down") {
		t.Errorf("INFO replication: want master_link_status:down, got %s", info)
	}
	if m := syncFiles(t, dir); len(m) != 0 {
		t.Errorf("temp sync files after a garbage snapshot: got %v, want none", m)
	}

	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	m.DoS("SET", "a", "1")
	m.DoS("SET", "b", "2")
	replicaOf(t, c, maddr)
	waitDBSize(t, c, 2)
	waitFor(t, "master_link_status:up", func() bool {
		return strings.Contains(c.DoS("INFO", "replication"), "master_link_status:up")
	})
}

// emptySnapshot returns a valid full-sync payload taken from a fresh server.
func emptySnapshot(t testing.TB) []byte {
	t.Helper()
	_, addr := testutil.StartServer(t, nil)
	sc := testutil.MustDial(t, addr)
	if err := sc.Send("SYNC"); err != nil {
		t.Fatal(err)
	}
	payload, err := sc.ReadSnapshot()
	if err != nil {
		t.Fatalf("SYNC: %v", err)
	}
	return payload
}

func TestReplicaStreamBulkLimit(t *testing.T) {
	logs, _, c := startLoggedServer(t)
	snap := emptySnapshot(t)
	fm := fakeMaster(t, func(conn net.Conn, _ *bufio.Reader) {
		msg := "+FULLRESYNC " + fakeReplID + " 0\r\n$" + strconv.Itoa(len(snap)) + "\r\n" + string(snap)
		msg += "*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$600000000\r\n"
		_, _ = conn.Write([]byte(msg))
		time.Sleep(5 * time.Second) // keep the link open: the replica must drop it
	})
	replicaOf(t, c, fm.addr)
	waitFor(t, "the protocol error in the log", func() bool {
		return strings.Contains(logs.String(), "invalid bulk length")
	})
	if !strings.Contains(logs.String(), "sync: finished with success") {
		t.Errorf("log: want the full sync to have succeeded first, got:\n%s", logs.String())
	}
	if got := c.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING after an oversized stream bulk: got %s, want +PONG", got)
	}
}

// TestReplicaMasterBlockingCommandDoesNotStall checks that a blocking command
// on the master stream runs as non-blocking (as inside MULTI), so the
// commands after it are still applied. Redis 8.4 asserts and aborts here.
func TestReplicaMasterBlockingCommandDoesNotStall(t *testing.T) {
	_, _, c := startLoggedServer(t)
	snap := emptySnapshot(t)
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		msg := "+FULLRESYNC " + fakeReplID + " 0\r\n$" + strconv.Itoa(len(snap)) + "\r\n" + string(snap)
		msg += "*3\r\n$5\r\nBLPOP\r\n$1\r\nk\r\n$1\r\n0\r\n"
		msg += "*3\r\n$3\r\nSET\r\n$1\r\na\r\n$1\r\n1\r\n"
		_, _ = conn.Write([]byte(msg))
		_, _ = io.Copy(io.Discard, br) // keep the link open until cleanup
	})
	replicaOf(t, c, fm.addr)
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := c.DoS("GET", "a")
		if got == `"1"` {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET a on the replica: got %s, want \"1\" (stream stalled behind BLPOP)", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestReplicaFailedLoadDiscardsHistory checks that a full sync whose payload
// fails to load discards the replica's replication history first, as Redis
// does: sub-replicas are disconnected, a PSYNC with the old ID gets a full
// resync instead of +CONTINUE, the replica's own retry asks for a full sync
// (PSYNC ? -1), and WATCHed keys are invalidated by the flush.
func TestReplicaFailedLoadDiscardsHistory(t *testing.T) {
	_, _, c := startLoggedServer(t)
	snap := emptySnapshot(t)
	garbage := make([]byte, 64)
	_, _ = rand.Read(garbage)
	proceed := make(chan struct{})
	var calls atomic.Int32
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		switch calls.Add(1) {
		case 1: // a good full sync at offset 100, then hold until the test proceeds
			_, _ = conn.Write([]byte("+FULLRESYNC " + fakeReplID + " 100\r\n$" + strconv.Itoa(len(snap)) + "\r\n" + string(snap)))
			select {
			case <-proceed:
			case <-time.After(10 * time.Second):
			}
		case 2: // a full sync whose payload does not load
			_, _ = conn.Write([]byte("+FULLRESYNC " + fakeReplID + " 200\r\n$64\r\n" + string(garbage)))
		default: // hold later attempts in the handshake
			_, _ = io.Copy(io.Discard, br)
		}
	})
	replicaOf(t, c, fm.addr)
	waitFor(t, "master_link_status:up", func() bool {
		return strings.Contains(c.DoS("INFO", "replication"), "master_link_status:up")
	})

	// A sub-replica attaches to the replica with a full sync.
	sub := testutil.MustDial(t, c.Conn.RemoteAddr().String())
	if err := sub.Send("PSYNC", "?", "-1"); err != nil {
		t.Fatal(err)
	}
	if v, err := sub.Read(); err != nil || !strings.HasPrefix(string(v.Str), "FULLRESYNC "+fakeReplID+" 100") {
		t.Fatalf("sub-replica PSYNC: got %q, %v, want FULLRESYNC %s 100", v.Str, err, fakeReplID)
	}
	if _, err := sub.ReadSnapshot(); err != nil {
		t.Fatalf("sub-replica snapshot: %v", err)
	}
	// A client watches a key across the failed sync.
	w := testutil.MustDial(t, c.Conn.RemoteAddr().String())
	if got := w.DoS("WATCH", "a"); got != "+OK" {
		t.Fatalf("WATCH: got %s", got)
	}

	close(proceed)
	waitFor(t, "the retry after the failed load", func() bool { return fm.psync.Load() >= 3 })

	if got := fm.psyncs(); got[2] != "? -1" {
		t.Errorf("PSYNC after a failed load: got %q, want \"? -1\" (all: %q)", got[2], got)
	}
	_ = sub.Conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 4096)
	for {
		if _, err := sub.Conn.Read(buf); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Errorf("sub-replica: still connected after the failed load, want it disconnected")
			}
			break
		}
	}
	old := testutil.MustDial(t, c.Conn.RemoteAddr().String())
	if err := old.Send("PSYNC", fakeReplID, "101"); err != nil {
		t.Fatal(err)
	}
	if v, err := old.Read(); err != nil || !strings.HasPrefix(string(v.Str), "FULLRESYNC ") || strings.Contains(string(v.Str), fakeReplID) {
		t.Errorf("PSYNC with the old ID: got %q, %v, want FULLRESYNC with a new ID", v.Str, err)
	}
	if got := w.DoS("MULTI"); got != "+OK" {
		t.Fatalf("MULTI: got %s", got)
	}
	w.DoS("PING")
	if got := w.DoS("EXEC"); got != "(nil-array)" {
		t.Errorf("EXEC after the flush of a WATCHed key: got %s, want (nil-array)", got)
	}
}

// TestReplicaSyncRemovesTempFileWhileLinkUp checks that the temp file of a
// successful full sync is removed once the load finishes, not when the link
// later drops: it holds a full copy of the dataset.
func TestReplicaSyncRemovesTempFileWhileLinkUp(t *testing.T) {
	_, dir, c := startLoggedServer(t)
	snap := emptySnapshot(t)
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		_, _ = conn.Write([]byte("+FULLRESYNC " + fakeReplID + " 0\r\n$" + strconv.Itoa(len(snap)) + "\r\n" + string(snap)))
		_, _ = io.Copy(io.Discard, br) // keep the link up until cleanup
	})
	replicaOf(t, c, fm.addr)
	waitFor(t, "master_link_status:up", func() bool {
		return strings.Contains(c.DoS("INFO", "replication"), "master_link_status:up")
	})
	if m := syncFiles(t, dir); len(m) != 0 {
		t.Errorf("temp sync files while the link is up: got %v, want none", m)
	}
	if got := fm.psync.Load(); got != 1 {
		t.Errorf("PSYNC count: got %d, want 1 (the link must still be up)", got)
	}
}
