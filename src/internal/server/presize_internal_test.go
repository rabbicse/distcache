// Tests that the expected-keys setting reaches the keyspace.

package server

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
)

// TestExpectedKeysPresizesKeyspace checks that New passes expected-keys to
// the keyspace, and that the default leaves it unsized.
func TestExpectedKeysPresizesKeyspace(t *testing.T) {
	if n := New(config.Default(), nil).keyspace.ExpectedKeys(); n != 0 {
		t.Fatalf("default: keyspace presized for %d keys, want 0", n)
	}
	cfg := config.Default()
	if err := cfg.Set("expected-keys", "100000", true); err != nil {
		t.Fatal(err)
	}
	s := New(cfg, nil)
	if n := s.keyspace.ExpectedKeys(); n != 100_000 {
		t.Fatalf("keyspace presized for %d keys, want 100000", n)
	}
	if _, err := s.Exec("SET", "k", "v"); err != nil {
		t.Fatal(err)
	}
	if n := s.keyspace.DBSize(0); n != 1 {
		t.Fatalf("DBSIZE %d, want 1", n)
	}
}
