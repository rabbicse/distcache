// Tests that RESTORE rejects payloads whose checksum is valid but whose value
// breaks a type's invariants with Redis's "Bad data format" reply, and keeps
// the "version or checksum" reply for a payload whose checksum is wrong; and
// that a replica refuses a full sync carrying such a value.
package server_test

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"hash/crc64"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rabbicse/distcache/src/internal/storage"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// reseal recomputes the trailing CRC64 of a DUMP payload or snapshot after its
// body was patched, the way storage/codec.go computes it.
func reseal(p []byte) []byte {
	body := p[:len(p)-8]
	out := bytes.Clone(body)
	return binary.LittleEndian.AppendUint64(out, crc64.Checksum(body, crc64.MakeTable(crc64.ECMA)))
}

// dumpOf runs DUMP key and returns the payload.
func dumpOf(t *testing.T, c *testutil.Client, key string) []byte {
	t.Helper()
	v, err := c.Do("DUMP", key)
	if err != nil || v.Type != '$' {
		t.Fatalf("DUMP %s: got %s (err %v), want a bulk payload", key, testutil.Render(v, false), err)
	}
	return bytes.Clone(v.Str)
}

func TestRestoreRejectsInvalid(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	if got := c.DoS("ZADD", "z", "1", "m"); got != ":1" {
		t.Fatalf("ZADD: got %s", got)
	}
	for _, id := range []string{"5-1", "6-1"} {
		if got := c.DoS("XADD", "s", id, "f", "v"); strings.HasPrefix(got, "-") {
			t.Fatalf("XADD %s: got %s", id, got)
		}
	}

	zset := dumpOf(t, c, "z")
	// The payload ends with the 8-byte score, the 2-byte version and the
	// 8-byte CRC.
	nan := bytes.Clone(zset)
	binary.LittleEndian.PutUint64(nan[len(nan)-18:], 0x7ff8000000000001)

	stream := dumpOf(t, c, "s")
	// Each entry is ms, seq, field count 2, "f", "v": move the second entry's
	// ms from 6 below the first entry's 5.
	second := []byte{6, 1, 2, 1, 'f', 1, 'v'}
	i := bytes.Index(stream, second)
	if i < 0 {
		t.Fatalf("second stream entry not found in DUMP payload %q", stream)
	}
	backwards := bytes.Clone(stream)
	backwards[i] = 1

	badCRC := bytes.Clone(zset)
	badCRC[len(badCRC)-1] ^= 0x01

	const badFormat = "-ERR Bad data format"
	const badChecksum = "-ERR DUMP payload version or checksum are wrong"
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "RESTORE", "z2", "0", string(zset)),
		testutil.S("+OK", "RESTORE", "s2", "0", string(stream)),
		testutil.S(badFormat, "RESTORE", "znan", "0", string(reseal(nan))),
		testutil.S(badFormat, "RESTORE", "sback", "0", string(reseal(backwards))),
		testutil.S(badChecksum, "RESTORE", "zcrc", "0", string(badCRC)),
		testutil.S(":0", "EXISTS", "znan", "sback", "zcrc"),
	})

	// An empty list (1), set (2), zset (3) or hash (4): type, count 0, the
	// version and a CRC. Redis 8.4 refuses these too; an empty stream is
	// valid and is covered by the storage tests.
	for _, typ := range []byte{1, 2, 3, 4} {
		empty := reseal(append([]byte{typ, 0, 1, 0}, make([]byte, 8)...))
		testutil.RunScript(t, c, []testutil.Step{
			testutil.S(badFormat, "RESTORE", "empty", "0", string(empty)),
			testutil.S(":0", "EXISTS", "empty"),
		})
	}
}

// TestReplicaRejectsInvalidValueSnapshot sends a replica a full sync whose
// header and checksum are valid but whose one zset has a NaN score: the load
// must fail on value validation, leave the dataset empty and the link down,
// and the replica must stay up.
func TestReplicaRejectsInvalidValueSnapshot(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	if got := m.DoS("ZADD", "z", "1", "m"); got != ":1" {
		t.Fatalf("ZADD: got %s", got)
	}
	if err := m.Send("SYNC"); err != nil {
		t.Fatal(err)
	}
	snap, err := m.ReadSnapshot()
	if err != nil {
		t.Fatalf("SYNC: %v", err)
	}
	// Member "m" is followed by its score 1.0 as eight little-endian bytes.
	score := binary.LittleEndian.AppendUint64([]byte{1, 'm'}, math.Float64bits(1))
	i := bytes.Index(snap, score)
	if i < 0 {
		t.Fatalf("zset member not found in snapshot %q", snap)
	}
	binary.LittleEndian.PutUint64(snap[i+2:], 0x7ff8000000000001)
	snap = reseal(snap)

	logs, dir, c := startLoggedServer(t)
	c.DoS("SET", "old", "1")
	var calls atomic.Int32
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		if calls.Add(1) == 1 {
			_, _ = conn.Write([]byte("+FULLRESYNC " + fakeReplID + " 0\r\n$" + strconv.Itoa(len(snap)) + "\r\n" + string(snap)))
			return
		}
		_, _ = io.Copy(io.Discard, br) // hold later attempts in the handshake
	})
	replicaOf(t, c, fm.addr)
	waitFor(t, "a second sync attempt", func() bool { return fm.psync.Load() >= 2 })
	if !strings.Contains(logs.String(), storage.ErrInvalidValue.Error()) {
		t.Errorf("log: want the load to fail with %q, got:\n%s", storage.ErrInvalidValue, logs.String())
	}
	if got := c.DoS("DBSIZE"); got != ":0" {
		t.Errorf("DBSIZE after a rejected full sync: got %s, want :0", got)
	}
	if info := c.DoS("INFO", "replication"); !strings.Contains(info, "master_link_status:down") {
		t.Errorf("INFO replication: want master_link_status:down, got %s", info)
	}
	if m := syncFiles(t, dir); len(m) != 0 {
		t.Errorf("temp sync files after a rejected full sync: got %v, want none", m)
	}
}

// TestStreamPELAboveLastDeliveredSurvives builds the two states DistCache
// produces with pending entries above a group's last-delivered ID (XGROUP
// SETID back to 0 after a read, and XCLAIM FORCE of an entry the group never
// read) and checks
// that they survive DUMP and RESTORE and a snapshot save and load (DEBUG
// RELOAD), as they do in Redis.
func TestStreamPELAboveLastDeliveredSurvives(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	for _, cmd := range [][]string{
		{"XADD", "s", "1-0", "f", "v"},
		{"XADD", "s", "2-0", "f", "v"},
		{"XGROUP", "CREATE", "s", "g", "0"},
		{"XREADGROUP", "GROUP", "g", "c", "STREAMS", "s", ">"},
		{"XGROUP", "SETID", "s", "g", "0"},
		{"XADD", "t", "5-0", "f", "v"},
		{"XGROUP", "CREATE", "t", "g2", "0"},
		{"XCLAIM", "t", "g2", "c2", "0", "5-0", "FORCE", "JUSTID"},
	} {
		if got := c.DoS(cmd...); strings.HasPrefix(got, "-") {
			t.Fatalf("%v: got %s", cmd, got)
		}
	}
	pending := map[string][]string{"s": {"XPENDING", "s", "g"}, "t": {"XPENDING", "t", "g2"}}
	want := map[string]string{}
	for key, cmd := range pending {
		want[key] = c.DoS(cmd...)
		if !strings.HasPrefix(want[key], "*[") || strings.HasPrefix(want[key], "*[:0") {
			t.Fatalf("XPENDING %s before: got %s, want pending entries", key, want[key])
		}
		payload := dumpOf(t, c, key)
		if got := c.DoS("RESTORE", key+"-copy", "0", string(payload)); got != "+OK" {
			t.Fatalf("RESTORE of %s: got %s, want +OK", key, got)
		}
	}
	if got := c.DoS("DEBUG", "RELOAD"); got != "+OK" {
		t.Fatalf("DEBUG RELOAD: got %s, want +OK", got)
	}
	for key, cmd := range pending {
		if got := c.DoS(cmd...); got != want[key] {
			t.Errorf("XPENDING %s after reload: got %s, want %s", key, got, want[key])
		}
		copyCmd := append([]string{cmd[0], key + "-copy"}, cmd[2:]...)
		if got := c.DoS(copyCmd...); got != want[key] {
			t.Errorf("XPENDING %s-copy after reload: got %s, want %s", key, got, want[key])
		}
	}
}
