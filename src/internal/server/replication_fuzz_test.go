// Fuzzing and panic-recovery tests for the replica side of the replication
// link: whatever a master sends, syncOverConn returns an error or succeeds
// and never panics, and a panic in a sync attempt is recovered (audit M1).
package server

import (
	"bytes"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
)

// playMaster answers the replica handshake on conn by command name (AUTH,
// REPLCONF: +OK; PING: +PONG), and on PSYNC writes data and closes conn.
func playMaster(conn net.Conn, data []byte) {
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
			_, _ = conn.Write(data)
			return
		default:
			_, err = conn.Write([]byte("+OK\r\n"))
		}
		if err != nil {
			return
		}
	}
}

// FuzzReplicaSync feeds arbitrary bytes to a replica as the master's reply
// to PSYNC over net.Pipe. syncOverConn must return without panicking.
func FuzzReplicaSync(f *testing.F) {
	cfg := config.Default()
	cfg.Dir = f.TempDir()
	cfg.Save = nil
	s := New(cfg, nil)
	var snap bytes.Buffer
	if err := s.writeSnapshot(&snap, false, nil); err != nil {
		f.Fatal(err)
	}
	full := "+FULLRESYNC " + strings.Repeat("ab", 20) + " 0\r\n"
	f.Add([]byte(full + "$-5\r\n"))
	f.Add([]byte("$100000000000\r\n"))
	f.Add([]byte(full + "$" + strconv.Itoa(snap.Len()) + "\r\n" + snap.String()))
	f.Add([]byte("+CONTINUE\r\n*1\r\n$4\r\nPING\r\n"))
	var packed bytes.Buffer
	if err := s.writeSnapshot(&packed, true, nil); err != nil {
		f.Fatal(err)
	}
	f.Add([]byte(full + "$" + strconv.Itoa(packed.Len()) + "\r\n" + packed.String()))
	f.Fuzz(func(t *testing.T, data []byte) {
		replica, master := net.Pipe()
		stop := make(chan struct{})
		defer close(stop)
		played := make(chan struct{})
		go func() {
			defer close(played)
			playMaster(master, data)
		}()
		errCh := make(chan error, 1)
		go func() { errCh <- s.replication.syncOverConn(replica, stop) }()
		select {
		case err := <-errCh:
			_ = err // a hostile stream may end the sync with any error
		case <-time.After(10 * time.Second):
			t.Fatal("syncOverConn did not return")
		}
		<-played
	})
}

// TestSyncOnceRecoversPanic makes a sync attempt panic through syncHook and
// checks that syncOnce returns an error and logs the panic with its stack.
func TestSyncOnceRecoversPanic(t *testing.T) {
	var logs bytes.Buffer // syncOnce runs on this goroutine, so no lock is needed
	cfg := config.Default()
	cfg.Dir = t.TempDir()
	cfg.Save = nil
	s := New(cfg, slog.New(slog.NewTextHandler(&logs, nil)))
	syncHook = func() { panic("boom from a test master") }
	defer func() { syncHook = nil }()
	stop := make(chan struct{})
	defer close(stop)
	err := s.replication.syncOnce("127.0.0.1", "1", stop)
	if err == nil || !strings.Contains(err.Error(), "boom from a test master") {
		t.Fatalf("syncOnce: got %v, want an error carrying the panic", err)
	}
	out := logs.String()
	if !strings.Contains(out, "replication link panicked") || !strings.Contains(out, "syncOnce") {
		t.Errorf("log: want the panic and a stack naming syncOnce, got:\n%s", out)
	}
}
