// Tests for the --replica-apply mode: apply rate against DistCache and Redis,
// and the empty snapshot payloads.

package main

import (
	"bufio"
	"bytes"
	"os"
	"testing"

	"github.com/rabbicse/distcache/src/internal/storage"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// checkApplied asserts the target holds the burst and is a master again.
func checkApplied(t *testing.T, addr string, res ReplicaApplyResult) {
	t.Helper()
	if res.Commands != 20000 {
		t.Errorf("Commands = %d, want 20000", res.Commands)
	}
	if res.CommandsPerSec <= 0 || res.Bytes <= 0 {
		t.Errorf("CommandsPerSec = %v, Bytes = %d, want both > 0", res.CommandsPerSec, res.Bytes)
	}
	c := testutil.MustDial(t, addr)
	defer func() { _ = c.Close() }()
	if got := c.DoS("DBSIZE"); got != ":1000" {
		t.Errorf("DBSIZE = %q, want :1000", got)
	}
	if got := c.DoS("GET", "key:999"); got != `"xxx"` {
		t.Errorf("GET key:999 = %q, want \"xxx\"", got)
	}
	if info := c.DoS("INFO", "replication"); !bytes.Contains([]byte(info), []byte("role:master")) {
		t.Errorf("INFO replication lacks role:master:\n%s", info)
	}
}

// TestReplicaApply_DistCache checks that --replica-apply's commands all land
// on an in-process DistCache server.
func TestReplicaApply_DistCache(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	res, err := RunReplicaApply(ReplicaApplyConfig{Addr: addr, Commands: 20000, KeySpace: 1000, DataSize: 3, Format: "auto"})
	if err != nil {
		t.Fatalf("RunReplicaApply: %v", err)
	}
	checkApplied(t, addr, res)
}

// TestReplicaApply_Redis needs a Redis used only by this test, because
// REPLICAOF flushes it and makes it read-only.
func TestReplicaApply_Redis(t *testing.T) {
	addr := os.Getenv("REPLICA_APPLY_REDIS_ADDR")
	if addr == "" {
		t.Skip("set REPLICA_APPLY_REDIS_ADDR to a Redis used only by this test")
	}
	t.Cleanup(func() {
		c, err := testutil.Dial(addr)
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		c.DoS("REPLICAOF", "NO", "ONE")
	})
	res, err := RunReplicaApply(ReplicaApplyConfig{Addr: addr, Commands: 20000, KeySpace: 1000, DataSize: 3, Format: "auto"})
	if err != nil {
		t.Fatalf("RunReplicaApply: %v", err)
	}
	checkApplied(t, addr, res)
}

// TestReplicaApply_EmptyPayloads checks the empty snapshot payloads: a DCSNAP
// with no keys, the exact empty RDB, and an error for an unknown format.
func TestReplicaApply_EmptyPayloads(t *testing.T) {
	p, err := emptySnapshot("dcsnap")
	if err != nil {
		t.Fatal(err)
	}
	keys := 0
	err = storage.DecodeWithAux(bufio.NewReader(bytes.NewReader(p)), func(int, string, any, int64) error {
		keys++
		return nil
	}, nil)
	if err != nil || keys != 0 {
		t.Errorf("decode dcsnap: keys = %d, err = %v, want 0, nil", keys, err)
	}
	p, err = emptySnapshot("rdb")
	if err != nil {
		t.Fatal(err)
	}
	if want := "REDIS0009\xff\x00\x00\x00\x00\x00\x00\x00\x00"; string(p) != want {
		t.Errorf("rdb payload = %q, want %q", p, want)
	}
	if _, err := emptySnapshot("bogus"); err == nil {
		t.Error("emptySnapshot(bogus) succeeded, want error")
	}
}
