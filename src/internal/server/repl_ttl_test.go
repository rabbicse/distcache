// Tests for repl-backlog-ttl: expiring the replication stream when no
// replica is attached, what it keeps while the AOF or a rewrite needs the
// serialized path, and a race with replicas attaching.

package server

import (
	"bytes"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
)

// ttlServer returns a server with the given repl-backlog-ttl and an active
// stream at 0 whose last replica left at second 100.
func ttlServer(t *testing.T, ttl string) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.Dir = t.TempDir()
	if err := cfg.Set("repl-backlog-ttl", ttl, false); err != nil {
		t.Fatal(err)
	}
	s := New(cfg, nil)
	p := s.propagator
	p.mu.Lock()
	p.everActive.Store(true)
	p.stream.reset(0)
	p.noReplicasSince = 100
	p.mu.Unlock()
	return s
}

// TestBacklogTTL_ClearsEverActive checks the stream is dropped exactly at the
// ttl, the replication IDs reset and writes stop being serialized.
func TestBacklogTTL_ClearsEverActive(t *testing.T) {
	s := ttlServer(t, "10")
	r, p := s.replication, s.propagator
	r.mu.Lock()
	r.replID2, r.secondOffset = "old", 5
	id := r.replID
	r.mu.Unlock()
	if r.expireBacklog(109) {
		t.Fatal("expired before the ttl")
	}
	p.mu.Lock()
	if !p.stream.on || !p.everActive.Load() {
		t.Fatal("state changed before the ttl")
	}
	p.mu.Unlock()
	if !r.expireBacklog(110) {
		t.Fatal("did not expire at the ttl")
	}
	p.mu.Lock()
	on, active := p.stream.on, p.everActive.Load()
	off := p.offset
	p.mu.Unlock()
	r.mu.Lock()
	same, id2, second := r.replID == id, r.replID2, r.secondOffset
	r.mu.Unlock()
	if on || active || same || id2 != "" || second != -1 {
		t.Fatalf("on=%v active=%v id same=%v id2=%q second=%d", on, active, same, id2, second)
	}
	if _, err := s.Exec("SET", "k", "v"); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	got := p.offset
	p.mu.Unlock()
	if got != off {
		t.Fatalf("offset moved %d -> %d after the stream went away", off, got)
	}
}

// TestBacklogTTL_KeepsWhenInUse checks the stream is kept with a replica,
// on a replica and with ttl 0, and that an open AOF or a rewrite keeps
// everActive.
func TestBacklogTTL_KeepsWhenInUse(t *testing.T) {
	t.Run("replica attached", func(t *testing.T) {
		s := ttlServer(t, "10")
		attachTestReplica(t, s, 0, "online")
		if s.replication.expireBacklog(1000) {
			t.Fatal("expired with a replica")
		}
	})
	t.Run("is replica", func(t *testing.T) {
		s := ttlServer(t, "10")
		s.replication.replicaMode.Store(true)
		if s.replication.expireBacklog(1000) {
			t.Fatal("expired on a replica")
		}
	})
	t.Run("ttl 0", func(t *testing.T) {
		s := ttlServer(t, "0")
		if s.replication.expireBacklog(1 << 40) {
			t.Fatal("expired with ttl 0")
		}
	})
	t.Run("aof open", func(t *testing.T) {
		s := ttlServer(t, "10")
		if err := s.propagator.openAOF(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { // stops the aofWriter goroutine (it exits on server done)
			s.propagator.closeAOF()
			_ = s.Shutdown(false) // best-effort: test cleanup
		})
		if !s.replication.expireBacklog(1000) {
			t.Fatal("stream not dropped")
		}
		if !s.propagator.everActive.Load() {
			t.Fatal("everActive cleared with the AOF open")
		}
	})
	t.Run("rewrite active", func(t *testing.T) {
		s := ttlServer(t, "10")
		s.propagator.mu.Lock()
		s.propagator.rewrite = &bytes.Buffer{}
		s.propagator.mu.Unlock()
		if !s.replication.expireBacklog(1000) {
			t.Fatal("stream not dropped")
		}
		if !s.propagator.everActive.Load() {
			t.Fatal("everActive cleared during a rewrite")
		}
	})
}
