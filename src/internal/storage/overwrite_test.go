// Tests for DB.Overwrite, the in-place replacement of a key's value.
package storage

import "testing"

// TestOverwriteMatchesSetValue checks that overwriting in place leaves the
// keyspace exactly as storing a fresh entry would: value, TTL, the expiry
// index and memory accounting.
func TestOverwriteMatchesSetValue(t *testing.T) {
	cases := []struct {
		name    string
		old     any
		ttl     int64
		keepTTL bool
		wantTTL int64
	}{
		{name: "persistent", old: []byte("a")},
		{name: "drops TTL", old: []byte("a"), ttl: baseMs + 1000},
		{name: "keeps TTL", old: []byte("a"), ttl: baseMs + 1000, keepTTL: true, wantTTL: baseMs + 1000},
		{name: "keeps no TTL", old: []byte("a"), keepTTL: true},
		{name: "replaces a longer value", old: make([]byte, 500)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ks := newKS(t)
			db := writeDB(ks, baseMs)
			withLock(ks, []string{"k"}, func() {
				e := db.Add("k", tc.old)
				if tc.ttl != 0 {
					db.SetExpire("k", e, tc.ttl)
				}
				db.Overwrite("k", e, []byte("new value"), tc.keepTTL)
				got := db.Lookup("k")
				if got != e {
					t.Fatal("Overwrite must keep the entry")
				}
				if v := string(got.Value.([]byte)); v != "new value" {
					t.Fatalf("value = %q", v)
				}
				if got.ExpireAt != tc.wantTTL {
					t.Fatalf("ExpireAt = %d, want %d", got.ExpireAt, tc.wantTTL)
				}
			})
			wantExpires := int64(0)
			if tc.wantTTL != 0 {
				wantExpires = 1
			}
			if n := ks.ExpiresCount(0); n != wantExpires {
				t.Fatalf("ExpiresCount = %d, want %d", n, wantExpires)
			}
			want := EntryOverhead + int64(len("k")) + ValueBytes([]byte("new value"))
			if got := ks.UsedMemory(); got != want {
				t.Fatalf("UsedMemory = %d, want %d", got, want)
			}
			if n := ks.DBSize(0); n != 1 {
				t.Fatalf("DBSize = %d, want 1", n)
			}
		})
	}
}

// TestOverwriteResetsAccessData checks that an overwritten key looks newly
// stored to eviction, as it did when SET stored a new entry.
func TestOverwriteResetsAccessData(t *testing.T) {
	ks := newKS(t)
	db := writeDB(ks, baseMs)
	withLock(ks, []string{"k"}, func() {
		e := db.Add("k", []byte("a"))
		fresh := ks.NewEntry([]byte("x"))
		e.SetLRU(1)
		e.SetLFU(200)
		db.Overwrite("k", e, []byte("b"), false)
		if e.LRU() != fresh.LRU() || e.LFUValue() != fresh.LFUValue() {
			t.Fatalf("lru, lfu = %d, %d, want %d, %d", e.LRU(), e.LFUValue(), fresh.LRU(), fresh.LFUValue())
		}
	})
}
