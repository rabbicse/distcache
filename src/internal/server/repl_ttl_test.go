// Tests for repl-backlog-ttl: expiring the replication stream when no
// replica is attached, what it keeps while the AOF or a rewrite needs the
// serialized path, and that a promotion restarts the ttl. The race with
// replicas attaching is in repl_ttl_race_test.go.

package server

import (
	"bytes"
	"io"
	"net"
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

// promotedServer returns a ttl-10 server whose last replica left at second
// 100, that then replicated from another master (a stream holding one PING)
// and was promoted. It returns the former master's id and the offset a
// sibling continues from.
func promotedServer(t *testing.T) (s *Server, oldID string, second int64) {
	t.Helper()
	s = ttlServer(t, "10")
	r, p := s.replication, s.propagator
	p.mu.Lock()
	p.appendReplicasLocked(pingFrame)
	p.mu.Unlock()
	r.replicaMode.Store(true)
	r.mu.Lock()
	oldID = r.replID
	r.mu.Unlock()
	r.promote(true, nil)
	return s, oldID, int64(len(pingFrame)) + 1
}

// TestBacklogTTL_PromotionRestartsTTL checks that a node promoted long after
// its last replica left keeps its backlog and replid2 through a cron tick,
// that a sibling still continues with the former master's id, and that the
// ttl then counts from the promotion (Redis replicationUnsetMaster).
func TestBacklogTTL_PromotionRestartsTTL(t *testing.T) {
	s, oldID, second := promotedServer(t)
	r, p := s.replication, s.propagator
	r.cron()
	p.mu.Lock()
	on := p.stream.on
	p.mu.Unlock()
	r.mu.Lock()
	id2, sec := r.replID2, r.secondOffset
	r.mu.Unlock()
	if !on || id2 != oldID || sec != second {
		t.Fatalf("after a cron tick: stream on=%v replid2=%q (want %q) second=%d (want %d)", on, id2, oldID, sec, second)
	}

	// A sibling of the promoted node asks to continue with the old id.
	local, far := net.Pipe()
	go func() { _, _ = io.Copy(io.Discard, far) }()
	c := &Client{s: s, conn: local}
	rc := newReplicaConn(c, &p.stream)
	c.replica = rc
	c.replicaLink.Store(rc)
	t.Cleanup(func() {
		rc.close()
		_ = far.Close() // best-effort: test cleanup
	})
	r.attachReplica(rc, oldID, second, true)
	if ok, full := s.stats.syncPartialOK.Load(), s.stats.syncFull.Load(); ok != 1 || full != 0 {
		t.Fatalf("sibling PSYNC %s %d: partial=%d full=%d, want a +CONTINUE", oldID, second, ok, full)
	}

	t.Run("ttl counts from the promotion", func(t *testing.T) {
		s, _, _ := promotedServer(t)
		p := s.propagator
		p.mu.Lock()
		since := p.noReplicasSince
		p.mu.Unlock()
		if s.replication.expireBacklog(since + 9) {
			t.Fatal("expired before ttl seconds after the promotion")
		}
		if !s.replication.expireBacklog(since + 10) {
			t.Fatal("did not expire ttl seconds after the promotion")
		}
	})
}
