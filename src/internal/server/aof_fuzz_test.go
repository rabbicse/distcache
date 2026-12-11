// Fuzz target for the append-only file loader, and tests that every loader
// (snapshot, AOF preamble, replica full sync) treats a value that fails
// validation as fatal (audit finding M2, spec 6.6).
package server

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc64"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// aofFuzzDenied lists command names a fuzz input may not contain: they reach
// outside the process (REPLICAOF dials, SAVE and CONFIG touch files), start
// goroutines, or can run forever (scripts, audit I2), none of which a
// loader-robustness target should exercise.
var aofFuzzDenied = [][]byte{
	[]byte("replicaof"), []byte("slaveof"), []byte("save"), []byte("rewrite"),
	[]byte("config"), []byte("debug"), []byte("shutdown"), []byte("failover"),
	[]byte("eval"), []byte("fcall"), []byte("function"), []byte("script"),
	[]byte("client"), []byte("wait"), []byte("sync"), []byte("monitor"),
}

// fuzzServer returns a server that never listens, with its files under dir.
func fuzzServer(dir string) *Server {
	cfg := config.Default()
	cfg.Dir = dir
	cfg.Save = nil
	cfg.Shards = 4
	return New(cfg, nil)
}

// zsetNaNSnapshot returns a snapshot with a valid header and checksum whose
// only key, "z", is a one-member zset with a NaN score.
func zsetNaNSnapshot() []byte {
	out := []byte("DCSNAP\x01")
	out = append(out, 3, 1, 'z', 1, 1, 'm') // zset, key "z", one member "m"
	out = binary.LittleEndian.AppendUint64(out, math.Float64bits(math.NaN()))
	out = append(out, 0xFF)
	return binary.LittleEndian.AppendUint64(out, crc64.Checksum(out, crc64.MakeTable(crc64.ECMA)))
}

// FuzzLoadAOF writes each input to a temp AOF and loads it with loadAOF on a
// fresh server that never listens; the load must return without panicking.
func FuzzLoadAOF(f *testing.F) {
	dir := f.TempDir()
	path := filepath.Join(dir, "fuzz.aof")
	f.Add([]byte("*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$1\r\nv\r\n"))
	f.Add([]byte("*1\r\n$5\r\nMULTI\r\n*3\r\n$4\r\nSADD\r\n$1\r\ns\r\n$1\r\nm\r\n*1\r\n$4\r\nEXEC\r\n"))
	f.Add([]byte("*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$1"))
	f.Add([]byte("*-1\r\n$100000000000\r\n"))
	f.Add(zsetNaNSnapshot())
	f.Add(append(zsetNaNSnapshot(), "*2\r\n$3\r\nDEL\r\n$1\r\nz\r\n"...))
	var snap bytes.Buffer
	if err := fuzzServer(dir).writeSnapshot(&snap, false, nil); err != nil {
		f.Fatal(err)
	}
	f.Add(append(snap.Bytes(), "*2\r\n$4\r\nINCR\r\n$1\r\nn\r\n"...))
	var packed bytes.Buffer
	if err := fuzzServer(dir).writeSnapshot(&packed, true, nil); err != nil {
		f.Fatal(err)
	}
	f.Add(append(packed.Bytes(), "*2\r\n$4\r\nINCR\r\n$1\r\nn\r\n"...))
	f.Fuzz(func(t *testing.T, data []byte) {
		lower := bytes.ToLower(data)
		for _, name := range aofFuzzDenied {
			if bytes.Contains(lower, name) {
				return
			}
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		_ = fuzzServer(dir).loadAOF(path)
	})
}

// TestLoadersRejectInvalidValue checks that a snapshot whose checksum is valid
// but whose value fails validation is fatal for the snapshot loader, the AOF
// preamble loader and a replica's full sync, with ErrInvalidValue.
func TestLoadersRejectInvalidValue(t *testing.T) {
	dir := t.TempDir()
	snap := zsetNaNSnapshot()

	t.Run("snapshot", func(t *testing.T) {
		s := fuzzServer(dir)
		if err := os.WriteFile(s.snapshotPath(), snap, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.loadData(); !errors.Is(err, storage.ErrInvalidValue) {
			t.Fatalf("loadData: got %v, want ErrInvalidValue", err)
		}
		_ = os.Remove(s.snapshotPath()) // best-effort: the next subtest uses the AOF
	})
	t.Run("aof preamble", func(t *testing.T) {
		path := filepath.Join(dir, "preamble.aof")
		if err := os.WriteFile(path, snap, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := fuzzServer(dir).loadAOF(path); !errors.Is(err, storage.ErrInvalidValue) {
			t.Fatalf("loadAOF: got %v, want ErrInvalidValue", err)
		}
	})
	t.Run("full sync", func(t *testing.T) {
		s := fuzzServer(dir)
		s.loadKey(0, "old", []byte("v"), 0)
		path := filepath.Join(dir, "fullsync.tmp")
		if err := os.WriteFile(path, snap, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.replication.loadFromMasterFile(path); !errors.Is(err, storage.ErrInvalidValue) {
			t.Fatalf("loadFromMasterFile: got %v, want ErrInvalidValue", err)
		}
		if n := s.keyspace.DBSize(0); n != 0 {
			t.Errorf("keys after a rejected full sync: got %d, want 0", n)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("full sync temp file: got %v, want it removed", err)
		}
	})
}
