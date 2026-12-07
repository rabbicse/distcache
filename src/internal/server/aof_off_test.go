// Tests that turning the AOF off with no replication stream puts writes back
// on propagate's lock-free early return, and that turning it on again
// propagates to the new AOF.

package server

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
)

// aofOnServer returns a server, not listening, with the AOF open as at
// startup with appendonly yes.
func aofOnServer(t *testing.T) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.Dir = t.TempDir()
	if err := cfg.Set("appendonly", "yes", false); err != nil {
		t.Fatal(err)
	}
	s := New(cfg, nil)
	if err := s.propagator.openAOF(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(false) }) // best-effort: test cleanup
	return s
}

// TestAOFOff_ClearsEverActive checks that CONFIG SET appendonly no with no
// replicas clears everActive, so the next write returns before taking p.mu,
// and that CONFIG SET appendonly yes sets it again and later writes reach
// the new AOF.
func TestAOFOff_ClearsEverActive(t *testing.T) {
	s := aofOnServer(t)
	p := s.propagator
	ss := s.NewSession()
	defer ss.Close()
	mustExec(t, ss, "SET", "a", "1")
	mustExec(t, ss, "CONFIG", "SET", "appendonly", "no")
	if p.everActive.Load() {
		t.Fatal("everActive still set with the AOF off and no stream")
	}

	// A write on the early-return path never takes p.mu, so it completes
	// while the test holds it.
	p.mu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.Exec("SET", "b", "2") // checked below, after mu is released
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		p.mu.Unlock()
		<-done
		t.Fatal("a write with the AOF off waited for p.mu")
	}
	p.mu.Unlock()

	mustExec(t, ss, "CONFIG", "SET", "appendonly", "yes")
	deadline := time.Now().Add(10 * time.Second)
	for {
		p.mu.Lock()
		open := p.aofFile != nil && p.rewrite == nil
		p.mu.Unlock()
		if open && !s.aofRewriting.Load() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("AOF not reopened after CONFIG SET appendonly yes")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !p.everActive.Load() {
		t.Fatal("everActive not set again with the AOF on")
	}
	mustExec(t, ss, "SET", "after", "on")
	want := []byte("$5\r\nafter\r\n$2\r\non\r\n")
	for {
		b, err := os.ReadFile(p.aofPath())
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, want) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("SET after the AOF came back is not in it (%d bytes)", len(b))
		}
		time.Sleep(5 * time.Millisecond)
	}
	if v, err := s.Exec("GET", "b"); err != nil || string(v.Str) != "2" {
		t.Fatalf("GET b: %v %q", err, v.Str)
	}
}

// TestAOFOff_KeepsEverActiveWithStream checks that turning the AOF off keeps
// everActive while the replication stream is on.
func TestAOFOff_KeepsEverActiveWithStream(t *testing.T) {
	s := aofOnServer(t)
	p := s.propagator
	ss := s.NewSession()
	defer ss.Close()
	p.mu.Lock()
	p.stream.reset(p.offset)
	p.mu.Unlock()
	mustExec(t, ss, "CONFIG", "SET", "appendonly", "no")
	if !p.everActive.Load() {
		t.Fatal("everActive cleared with the replication stream on")
	}
}
