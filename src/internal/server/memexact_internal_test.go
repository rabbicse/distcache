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
// SETNX, SETEX, PSETEX, MSET, MSETNX, INCR, DECR, INCRBY, DECRBY,
// INCRBYFLOAT, APPEND, SETRANGE, DEL and UNLINK, mixed with writes that
// still go through DB.Updated, and after each one checks every entry's Mem and the keyspace
// total against a recount.
func TestMemExact_StringWritesAccountExactly(t *testing.T) {
	s := newExecServer(t)
	keys := []string{"k", "k2", "k3", "k4", "k5", "l", "m1", "m2", "m3", "n", "n2", "f", "a", "r"}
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
		// MSET and MSETNX, new keys and overwrites, growing and shrinking.
		{"MSET", "m1", "a", "m2", big},
		{"MSET", "m1", big, "m2", "b", "m3", big + big},
		{"MSETNX", "m1", "ignored", "n", "x"},
		{"MSETNX", "n", "ignored"},
		{"DEL", "n"},
		{"MSETNX", "n", big},
		// The INCR family: new key, growing digits, shrinking digits.
		{"INCR", "n2"},
		{"DEL", "n"},
		{"INCR", "n"},
		{"INCRBY", "n", "123456789012"},
		{"DECRBY", "n", "123456789000"},
		{"DECR", "n"},
		{"INCRBYFLOAT", "f", "1.5"},
		{"INCRBYFLOAT", "f", "1000000.123456"},
		{"INCRBYFLOAT", "f", "-1000000"},
		// APPEND and SETRANGE: new key, growth, overwrite inside, an empty value.
		{"APPEND", "a", "x"},
		{"APPEND", "a", big},
		{"APPEND", "a", ""},
		{"SETRANGE", "r", "10", "y"},
		{"SETRANGE", "r", "2", "zz"},
		{"SETRANGE", "r", "700", big},
		{"SETRANGE", "r", "0", ""},
		// DEL and UNLINK of present, missing and several keys.
		{"DEL", "m1", "missing"},
		{"UNLINK", "m2", "m3", "missing"},
		{"UNLINK", "a"},
		{"DEL", "missing"},
	}
	for _, args := range steps {
		if _, err := s.Exec(args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		check(strings.Join(args, " "))
	}
}
