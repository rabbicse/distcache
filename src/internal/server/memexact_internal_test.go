// Tests that the string writes which skip DB.Updated (Ctx.memExact) leave
// memory accounting exactly as a full recount would.

package server

import (
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// TestMemExact_StringWritesAccountExactly runs SET in each of its store paths
// (new key, overwrite growing and shrinking, EX, KEEPTTL, GET, NX, XX),
// SETNX, SETEX and PSETEX, mixed with writes that still go through
// DB.Updated, and after each one checks every entry's Mem and the keyspace
// total against a recount.
func TestMemExact_StringWritesAccountExactly(t *testing.T) {
	s := newExecServer(t)
	keys := []string{"k", "k2", "k3", "k4", "k5", "l"}
	check := func(after string) {
		t.Helper()
		db := &storage.DB{KS: s.keyspace, Idx: 0, IgnoreExpiry: true}
		var want int64
		for _, k := range keys {
			e := db.Peek(k)
			if e == nil {
				continue
			}
			m := storage.EntryOverhead + int64(len(k)) + storage.ValueBytes(e.Value)
			if e.Mem != m {
				t.Fatalf("after %s: %q Mem %d, recount %d", after, k, e.Mem, m)
			}
			want += m
		}
		if got := s.keyspace.UsedMemory(); got != want {
			t.Fatalf("after %s: used memory %d, recount %d", after, got, want)
		}
	}
	big := strings.Repeat("x", 300)
	steps := [][]string{
		{"SET", "k", "v"},
		{"SET", "k", big},
		{"SET", "k", "short", "EX", "100"},
		{"SET", "k", big + big, "KEEPTTL"},
		{"SET", "k", "g", "GET"},
		{"SET", "k", big, "XX"},
		{"SET", "k2", "nx", "NX"},
		{"SET", "k2", "ignored", "NX"},
		{"SETNX", "k3", big},
		{"SETNX", "k3", "ignored"},
		{"SETEX", "k4", "100", big},
		{"PSETEX", "k4", "100000", "p"},
		{"APPEND", "k4", big},
		{"SETRANGE", "k3", "500", "z"},
		{"RPUSH", "l", "a", big},
		{"SET", "l", "replaces a list"},
		{"SET", "k5", "gone", "PX", "1"},
		{"DEL", "k2"},
		{"SET", "k2", big, "EXAT", "1"},
	}
	for _, args := range steps {
		if _, err := s.Exec(args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		check(strings.Join(args, " "))
	}
}
