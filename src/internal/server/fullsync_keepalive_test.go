// Tests that a full sync longer than the replica's link timeout finishes: the
// master sends blank-line keepalives while it builds the snapshot, and the
// replica's deadline moves forward whenever anything arrives.
package server_test

import (
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// syncTestTimeout is the replica's link timeout in these tests, long enough
// that a loaded machine does not hit it between keepalives.
const syncTestTimeout = time.Second

// TestFullSync_SlowSnapshotKeepsLinkAlive: building the snapshot takes several
// link timeouts, and the replica still syncs on its first attempt.
func TestFullSync_SlowSnapshotKeepsLinkAlive(t *testing.T) {
	for _, compress := range []bool{true, false} {
		t.Run("rdbcompression="+strconv.FormatBool(compress), func(t *testing.T) {
			m, mc := startCompression(t, t.TempDir(), compress, false)
			m.SetReplKeepalive(50 * time.Millisecond)
			mc.DoS("SET", "k", "v")
			r, rc := startCompression(t, t.TempDir(), false, false)
			r.SetReplReadTimeout(syncTestTimeout)

			release := m.HoldSnapshots()
			_, port, _ := net.SplitHostPort(m.Addr())
			rc.DoS("REPLICAOF", "127.0.0.1", port)
			time.Sleep(5 * syncTestTimeout / 2)
			release()

			waitInfoField(t, rc, "replication", "master_link_status:up")
			if got := rc.DoS("GET", "k"); got != `"v"` {
				t.Errorf("replica GET k: got %s", got)
			}
			// A second attempt would mean the first one timed out.
			waitInfoField(t, mc, "stats", "sync_full:1")
		})
	}
}

// TestFullSync_KeepaliveOnlyWithCapability: an older replica reads a blank
// line as a bad reply, so only a replica that announced the capability gets
// keepalives.
func TestFullSync_KeepaliveOnlyWithCapability(t *testing.T) {
	for _, tc := range []struct {
		capas []string
		first string
	}{
		{[]string{"REPLCONF", "capa", "eof", "capa", "psync2"}, "+"},
		{[]string{"REPLCONF", "capa", "eof", "capa", "psync2", "capa", "dcsnap-compression"}, "\n"},
	} {
		m, addr := testutil.StartServer(t, func(*config.Config) {})
		m.SetReplKeepalive(20 * time.Millisecond)
		c := testutil.MustDial(t, addr)
		if got := c.DoS(tc.capas...); got != "+OK" {
			t.Fatalf("%v: got %s", tc.capas, got)
		}
		release := m.HoldSnapshots()
		if err := c.Send("PSYNC", "?", "-1"); err != nil {
			release()
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
		release()
		got, err := c.ReadRaw(1)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.first {
			t.Errorf("%v: first byte after PSYNC is %q, want %q", tc.capas, got, tc.first)
		}
	}
}

// slowMaster answers one replica's handshake and then a full resync of
// payload, with blank lines before the reply and before the length, and the
// payload in pieces separated by gap.
func slowMaster(conn net.Conn, payload []byte, pieces int, gap time.Duration) {
	defer func() { _ = conn.Close() }()
	rr := resp.NewReader(conn, 4096)
	for {
		args, err := rr.ReadCommand()
		if err != nil {
			return
		}
		if len(args) == 0 {
			continue
		}
		if !strings.EqualFold(string(args[0]), "PSYNC") {
			if _, err := conn.Write([]byte("+OK\r\n")); err != nil {
				return
			}
			continue
		}
		break
	}
	send := func(s string) bool {
		time.Sleep(gap)
		_, err := conn.Write([]byte(s))
		return err == nil
	}
	for _, s := range []string{
		"\n", "\n", "\n", "\n", "\n",
		"+FULLRESYNC " + strings.Repeat("ab", 20) + " 0\r\n",
		"\n", "\n", "\n", "\n", "\n",
		"$" + strconv.Itoa(len(payload)) + "\r\n",
	} {
		if !send(s) {
			return
		}
	}
	size := len(payload)/pieces + 1
	for p := payload; len(p) > 0; {
		n := min(size, len(p))
		if !send(string(p[:n])) {
			return
		}
		p = p[n:]
	}
	// Hold the link open until the replica closes it.
	for {
		if _, err := rr.ReadCommand(); err != nil {
			return
		}
	}
}

// TestFullSync_SlowTransferKeepsLinkAlive: the keepalives and the payload each
// take longer in total than the link timeout, with every gap well inside it.
func TestFullSync_SlowTransferKeepsLinkAlive(t *testing.T) {
	_, addr := testutil.StartServer(t, func(*config.Config) {})
	src := testutil.MustDial(t, addr)
	src.DoS("SET", "k", strings.Repeat("v", 1000))
	src.DoS("PSYNC", "?", "-1")
	payload, err := src.ReadSnapshot()
	if err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		// One attempt only: a retry after a timeout is never answered.
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		slowMaster(conn, payload, 10, syncTestTimeout/4)
	}()

	r, rc := startCompression(t, t.TempDir(), false, false)
	r.SetReplReadTimeout(syncTestTimeout)
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	rc.DoS("REPLICAOF", "127.0.0.1", port)
	waitFor(t, "the key from the slow full sync", func() bool { return rc.DoS("STRLEN", "k") == ":1000" })
	rc.DoS("REPLICAOF", "NO", "ONE")
}
