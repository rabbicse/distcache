// Tests for the one-probe new-key path of SET, SETNX and GETSET (DB.Insert):
// every SET option on a key that does not exist yet, checked against the
// keyspace counters, the expiry index, memory accounting, access data and a
// point-in-time snapshot taken while the key is created.

package server

import (
	"strconv"
	"testing"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// insertState is what a new-key write changes in db 0, read back for checks.
type insertState struct {
	size, expires int64
	volatile      int
}

// insertStateOf returns the counters and expiry index size of db 0.
func insertStateOf(ks *storage.Keyspace) insertState {
	st := insertState{size: ks.DBSize(0), expires: ks.ExpiresCount(0)}
	for i := range ks.NumShards() {
		st.volatile += ks.VolatileLen(i, 0)
	}
	return st
}

// replyString renders a reply compactly for comparisons: +OK, :1, $value,
// (nil) or -error.
func replyString(v resp.Value) string {
	switch {
	case v.Null:
		return "(nil)"
	case v.Type == ':':
		return ":" + strconv.FormatInt(v.Int, 10)
	case v.Type == '$':
		return "$" + string(v.Str)
	}
	return string(v.Type) + string(v.Str)
}

// TestInsert_NewKeyOptions runs every SET option, SETNX and GETSET on a key
// that does not exist and checks the reply, whether the key was created,
// its TTL, the DBSIZE and expires counters, the expiry index, the entry's
// memory against a recount and that a created key starts with a new key's
// access data.
func TestInsert_NewKeyOptions(t *testing.T) {
	future := strconv.FormatInt(1<<40, 10)   // an EXAT far ahead, in seconds
	futureMs := strconv.FormatInt(1<<50, 10) // a PXAT far ahead, in milliseconds
	cases := []struct {
		name    string
		cmd     []string
		reply   string
		created bool
		ttl     bool
	}{
		{"plain", []string{"SET", "k", "v"}, "+OK", true, false},
		{"EX", []string{"SET", "k", "v", "EX", "100"}, "+OK", true, true},
		{"PX", []string{"SET", "k", "v", "PX", "100000"}, "+OK", true, true},
		{"EXAT", []string{"SET", "k", "v", "EXAT", future}, "+OK", true, true},
		{"PXAT", []string{"SET", "k", "v", "PXAT", futureMs}, "+OK", true, true},
		{"EXAT in the past", []string{"SET", "k", "v", "EXAT", "1"}, "+OK", false, false},
		{"KEEPTTL", []string{"SET", "k", "v", "KEEPTTL"}, "+OK", true, false},
		{"NX", []string{"SET", "k", "v", "NX"}, "+OK", true, false},
		{"NX EX", []string{"SET", "k", "v", "NX", "EX", "100"}, "+OK", true, true},
		{"XX", []string{"SET", "k", "v", "XX"}, "(nil)", false, false},
		{"GET", []string{"SET", "k", "v", "GET"}, "(nil)", true, false},
		{"GET EX", []string{"SET", "k", "v", "GET", "EX", "100"}, "(nil)", true, true},
		{"NX GET", []string{"SET", "k", "v", "NX", "GET"}, "(nil)", true, false},
		{"XX GET", []string{"SET", "k", "v", "XX", "GET"}, "(nil)", false, false},
		{"IFEQ", []string{"SET", "k", "v", "IFEQ", "v"}, "(nil)", false, false},
		{"IFNE", []string{"SET", "k", "v", "IFNE", "x"}, "+OK", true, false},
		{"IFDEQ", []string{"SET", "k", "v", "IFDEQ", "0123456789abcdef"}, "(nil)", false, false},
		{"IFDNE", []string{"SET", "k", "v", "IFDNE", "0123456789abcdef"}, "+OK", true, false},
		{"COMPRESS", []string{"SET", "k", "v", "COMPRESS"}, "+OK", true, false},
		{"NOCOMPRESS PX", []string{"SET", "k", "v", "NOCOMPRESS", "PX", "100000"}, "+OK", true, true},
		{"SETNX", []string{"SETNX", "k", "v"}, ":1", true, false},
		{"GETSET", []string{"GETSET", "k", "v"}, "(nil)", true, false},
		{"SETEX", []string{"SETEX", "k", "100", "v"}, "+OK", true, true},
		{"PSETEX", []string{"PSETEX", "k", "100000", "v"}, "+OK", true, true},
	}
	for _, policy := range []string{"noeviction", "allkeys-lfu"} {
		for _, tc := range cases {
			t.Run(policy+"/"+tc.name, func(t *testing.T) {
				s := newExecServer(t)
				if _, err := s.Exec("CONFIG", "SET", "maxmemory-policy", policy); err != nil {
					t.Fatal(err)
				}
				ks := s.keyspace
				v, err := s.Exec(tc.cmd...)
				if err != nil {
					t.Fatal(err)
				}
				if got := replyString(v); got != tc.reply {
					t.Fatalf("reply %s, want %s", got, tc.reply)
				}
				want := insertState{}
				if tc.created {
					want.size = 1
				}
				if tc.ttl {
					want.expires, want.volatile = 1, 1
				}
				if got := insertStateOf(ks); got != want {
					t.Fatalf("state %+v, want %+v", got, want)
				}
				db := &storage.DB{KS: ks, Idx: 0, IgnoreExpiry: true}
				e := db.Peek("k")
				if (e != nil) != tc.created {
					t.Fatalf("entry %v, created %v", e, tc.created)
				}
				if e == nil {
					if used := ks.UsedMemory(); used != 0 {
						t.Fatalf("used memory %d with no key", used)
					}
					return
				}
				if (e.ExpireAt != 0) != tc.ttl {
					t.Fatalf("ExpireAt %d, want a TTL: %v", e.ExpireAt, tc.ttl)
				}
				if m := storage.EntryOverhead + int64(len("k")) + storage.ValueBytes(e.Value); e.Mem != m || ks.UsedMemory() != m {
					t.Fatalf("Mem %d, used %d, recount %d", e.Mem, ks.UsedMemory(), m)
				}
				if b, ok := storage.StringBytes(e.Value); !ok || string(b) != "v" {
					t.Fatalf("value %v", e.Value)
				}
				fresh := ks.NewEntry(nil)
				if e.LFUValue() != fresh.LFUValue() {
					t.Errorf("LFU word %#x, want a new key's %#x", e.LFUValue(), fresh.LFUValue())
				}
			})
		}
	}
}

// TestInsert_OverExpiredKey creates a key over an expired one with each SET
// form: the expired value, its TTL and its memory must leave the counters.
func TestInsert_OverExpiredKey(t *testing.T) {
	for _, cmd := range [][]string{
		{"SET", "k", "v"},
		{"SET", "k", "v", "KEEPTTL"},
		{"SET", "k", "v", "NX"},
		{"SET", "k", "v", "GET"},
		{"SET", "k", "v", "EX", "100"},
		{"SETNX", "k", "v"},
		{"GETSET", "k", "v"},
	} {
		t.Run(cmd[len(cmd)-1], func(t *testing.T) {
			s := newExecServer(t)
			ks := s.keyspace
			db := &storage.DB{KS: ks, Idx: 0, Write: true, Now: 1000}
			ks.LockAll(true)
			e := db.Add("k", make([]byte, 500))
			db.SetExpire("k", e, 2000) // long past at the real clock
			ks.UnlockAll(true)
			if _, err := s.Exec(cmd...); err != nil {
				t.Fatal(err)
			}
			want := insertState{size: 1}
			if len(cmd) == 5 {
				want.expires, want.volatile = 1, 1
			}
			if got := insertStateOf(ks); got != want {
				t.Fatalf("state %+v, want %+v", got, want)
			}
			// Count the stored value's own capacity: the parser's buffer is
			// rounded up to an allocation size class, so a literal "v" differs.
			e = (&storage.DB{KS: ks, Idx: 0, IgnoreExpiry: true}).Peek("k")
			if e == nil {
				t.Fatal("no entry for k")
			}
			if m := storage.EntryOverhead + 1 + storage.ValueBytes(e.Value); ks.UsedMemory() != m {
				t.Fatalf("used %d, want %d (the expired value's memory must be gone)", ks.UsedMemory(), m)
			}
		})
	}
}

// TestInsert_SnapshotSeesNoNewKey creates keys while a point-in-time
// snapshot is open: the snapshot must not contain them, while the live
// keyspace does.
func TestInsert_SnapshotSeesNoNewKey(t *testing.T) {
	s := newExecServer(t)
	ks := s.keyspace
	if _, err := s.Exec("SET", "before", "1"); err != nil {
		t.Fatal(err)
	}
	ks.BeginSnapshot(nil)
	for _, cmd := range [][]string{
		{"SET", "new1", "v"},
		{"SET", "new2", "v", "EX", "100"},
		{"SETNX", "new3", "v"},
		{"GETSET", "new4", "v"},
	} {
		if _, err := s.Exec(cmd...); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for i := range ks.NumShards() {
		ks.SnapshotShard(i, func(_ int, key string, _ *storage.Entry) { seen[key] = true })
	}
	ks.EndSnapshot()
	if !seen["before"] || len(seen) != 1 {
		t.Fatalf("snapshot keys %v, want only \"before\"", seen)
	}
	if n := ks.DBSize(0); n != 5 {
		t.Fatalf("DBSIZE %d, want 5", n)
	}
}

// TestInsert_WatchSeesNewKey: creating a watched key aborts the transaction.
func TestInsert_WatchSeesNewKey(t *testing.T) {
	for _, cmd := range [][]string{
		{"SET", "w", "v"},
		{"SET", "w", "v", "PX", "100000"},
		{"SETNX", "w", "v"},
		{"GETSET", "w", "v"},
	} {
		t.Run(cmd[0]+strconv.Itoa(len(cmd)), func(t *testing.T) {
			s := newExecServer(t)
			watcher := s.NewSession()
			defer watcher.Close()
			writer := s.NewSession()
			defer writer.Close()
			mustExec(t, watcher, "WATCH", "w")
			mustExec(t, writer, cmd...)
			mustExec(t, watcher, "MULTI")
			mustExec(t, watcher, "SET", "other", "1")
			if v := mustExec(t, watcher, "EXEC"); !v.Null {
				t.Fatalf("EXEC after the watched key was created: %v, want nil", v)
			}
		})
	}
}
