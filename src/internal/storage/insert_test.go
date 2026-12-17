// Tests for DB.Insert, the one-probe store of a key the caller's lookup found
// missing.
package storage

import (
	"strconv"
	"testing"

	"github.com/rabbicse/distcache/src/internal/compress"
)

// keyspaceState is everything a store changes that callers can observe
// without reading the entry: the counters and the expiry index.
type keyspaceState struct {
	size, expires, used int64
	volatile            int
	compression         CompressionStats
}

// stateOf returns the keyspaceState of db 0 of ks.
func stateOf(ks *Keyspace) keyspaceState {
	st := keyspaceState{
		size:        ks.DBSize(0),
		expires:     ks.ExpiresCount(0),
		used:        ks.UsedMemory(),
		compression: ks.CompressionStats(),
	}
	for i := range ks.NumShards() {
		st.volatile += ks.VolatileLen(i, 0)
	}
	return st
}

// TestInsertMatchesSetValue checks that Insert leaves the keyspace exactly as
// the two-probe path it replaces (SetValue, then SetExpire for a TTL) does,
// for plain, compressed and collection values, with and without a TTL.
func TestInsertMatchesSetValue(t *testing.T) {
	cases := []struct {
		name string
		val  func(t *testing.T) any
		at   int64
	}{
		{name: "string", val: func(*testing.T) any { return []byte("value") }},
		{name: "string with TTL", val: func(*testing.T) any { return []byte("value") }, at: baseMs + 5000},
		{name: "empty string", val: func(*testing.T) any { return []byte{} }},
		{name: "compressed", val: func(t *testing.T) any { return mustCompress(t, compress.LZ4, docValue(600)) }},
		{name: "compressed with TTL", val: func(t *testing.T) any { return mustCompress(t, compress.LZ4, docValue(600)) }, at: baseMs + 1},
		{name: "list", val: func(*testing.T) any { return benchValues()[1] }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := tc.val(t)
			want := newKS(t)
			wdb := writeDB(want, baseMs)
			withLock(want, []string{"k"}, func() {
				e := wdb.SetValue("k", v, false)
				if tc.at != 0 {
					wdb.SetExpire("k", e, tc.at)
				}
			})
			got := newKS(t)
			gdb := writeDB(got, baseMs)
			var e *Entry
			withLock(got, []string{"k"}, func() {
				if gdb.Lookup("k") != nil {
					t.Fatal("setup: key exists")
				}
				e = gdb.Insert("k", v, tc.at)
			})
			if s, w := stateOf(got), stateOf(want); s != w {
				t.Fatalf("after Insert: %+v, after SetValue: %+v", s, w)
			}
			if p := gdb.Peek("k"); p != e {
				t.Fatal("Insert must store and return the same entry")
			}
			if e.ExpireAt != tc.at {
				t.Errorf("ExpireAt = %d, want %d", e.ExpireAt, tc.at)
			}
			if m := EntryOverhead + int64(len("k")) + ValueBytes(v); e.Mem != m {
				t.Errorf("Mem = %d, want %d", e.Mem, m)
			}
			fresh := got.NewEntry(nil)
			if e.LRU() != fresh.LRU() || e.LFUValue() != fresh.LFUValue() {
				t.Errorf("access data lru=%d lfu=%#x, want a new entry's lru=%d lfu=%#x",
					e.LRU(), e.LFUValue(), fresh.LRU(), fresh.LFUValue())
			}
		})
	}
}

// TestInsertAfterExpiredLookup: on a writable primary the write lookup of an
// expired key deletes it, so Insert stores into a free slot and the old
// value, TTL and memory are gone from the counters.
func TestInsertAfterExpiredLookup(t *testing.T) {
	ks := newKS(t)
	old := writeDB(ks, baseMs)
	withLock(ks, []string{"k"}, func() {
		e := old.Add("k", make([]byte, 400))
		old.SetExpire("k", e, baseMs+10)
	})
	var expired []string
	db := writeDB(ks, baseMs+10)
	db.OnExpire = func(_ int, key string) { expired = append(expired, key) }
	withLock(ks, []string{"k"}, func() {
		if db.Lookup("k") != nil {
			t.Fatal("Lookup returned an expired key")
		}
		db.Insert("k", []byte("v"), 0)
	})
	if len(expired) != 1 {
		t.Errorf("expiry announced %d times, want 1", len(expired))
	}
	want := keyspaceState{size: 1, used: EntryOverhead + 1 + ValueBytes([]byte("v"))}
	if s := stateOf(ks); s != want {
		t.Fatalf("state = %+v, want %+v", s, want)
	}
}

// TestInsertKeepsCountersWhenKeyStillPresent covers the views in which a
// lookup returns nil for a key that is still stored: a replica (expired keys
// wait for the master's DEL) and a read view. Insert must then replace the
// stored entry as Set does instead of counting the key twice.
func TestInsertKeepsCountersWhenKeyStillPresent(t *testing.T) {
	for _, view := range []struct {
		name string
		db   func(ks *Keyspace) *DB
	}{
		{"replica", func(ks *Keyspace) *DB { return &DB{KS: ks, Now: baseMs + 10, Write: true, ReplicaMode: true} }},
		{"read view", func(ks *Keyspace) *DB { return &DB{KS: ks, Now: baseMs + 10} }},
	} {
		for _, at := range []int64{0, baseMs + 99_000} {
			t.Run(view.name+"/at="+strconv.FormatInt(at, 10), func(t *testing.T) {
				ks := newKS(t)
				old := writeDB(ks, baseMs)
				z := mustCompress(t, compress.LZ4, docValue(600))
				withLock(ks, []string{"k"}, func() {
					e := old.Add("k", z)
					old.SetExpire("k", e, baseMs+10)
				})
				db := view.db(ks)
				withLock(ks, []string{"k"}, func() {
					if db.Lookup("k") != nil {
						t.Fatal("Lookup returned an expired key")
					}
					db.Insert("k", []byte("v"), at)
				})
				want := keyspaceState{size: 1, used: EntryOverhead + 1 + ValueBytes([]byte("v"))}
				if at != 0 {
					want.expires, want.volatile = 1, 1
				}
				if s := stateOf(ks); s != want {
					t.Fatalf("state = %+v, want %+v", s, want)
				}
			})
		}
	}
}

// TestInsertOnLiveKeyKeepsCounts: Insert's contract is a missing key, but a
// caller that breaks it must not leave DBSIZE or the expiry index wrong.
func TestInsertOnLiveKeyKeepsCounts(t *testing.T) {
	ks := newKS(t)
	db := writeDB(ks, baseMs)
	withLock(ks, []string{"k"}, func() {
		e := db.Add("k", []byte("old"))
		db.SetExpire("k", e, baseMs+99_000)
		db.Insert("k", []byte("new"), 0)
	})
	if n := ks.DBSize(0); n != 1 {
		t.Errorf("DBSize = %d, want 1", n)
	}
	st := stateOf(ks)
	if st.expires != 0 || st.volatile != 0 {
		t.Errorf("expires = %d, volatile = %d, want 0 and 0", st.expires, st.volatile)
	}
	if e := db.Peek("k"); e == nil || string(e.Value.([]byte)) != "new" {
		t.Errorf("Peek = %v, want the inserted value", e)
	}
}
