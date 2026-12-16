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

// TestOverwriteKeepsAccessData checks that an overwritten key keeps the LRU
// clock and LFU word its lookup left, as Redis's dbSetValue copies old->lru
// to the new value.
func TestOverwriteKeepsAccessData(t *testing.T) {
	ks := newKS(t)
	db := writeDB(ks, baseMs)
	withLock(ks, []string{"k"}, func() {
		e := db.Add("k", []byte("a"))
		e.SetLRU(1)
		e.SetLFU(200)
		db.Overwrite("k", e, []byte("b"), false)
		if e.LRU() != 1 || e.LFUValue() != 200 {
			t.Fatalf("lru, lfu = %d, %d, want 1, 200", e.LRU(), e.LFUValue())
		}
	})
}

// TestPutMatchesSetValue checks that Put leaves the keyspace as
// SetValue(key, v, false) does, for a missing key, a persistent key, a key
// with a TTL and a key that expired but was not reclaimed yet (dropped, then
// stored in a new entry): value, entry reuse, TTL, the expiry index, key
// count and memory accounting.
func TestPutMatchesSetValue(t *testing.T) {
	cases := []struct {
		name   string
		old    any
		ttl    int64
		reused bool
	}{
		{name: "missing key"},
		{name: "persistent", old: []byte("a"), reused: true},
		{name: "drops TTL", old: []byte("a"), ttl: baseMs + 1000, reused: true},
		{name: "expired, not reclaimed", old: []byte("a"), ttl: baseMs - 1000},
		{name: "replaces a longer value", old: make([]byte, 500), reused: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			put, set := newKS(t), newKS(t)
			for _, ks := range []*Keyspace{put, set} {
				db := writeDB(ks, baseMs)
				withLock(ks, []string{"k", "other"}, func() {
					db.Add("other", []byte("unrelated"))
					if tc.old != nil {
						e := db.Add("k", tc.old)
						if tc.ttl != 0 {
							db.SetExpire("k", e, tc.ttl)
						}
					}
				})
			}
			pdb, sdb := writeDB(put, baseMs), writeDB(set, baseMs)
			withLock(put, []string{"k"}, func() {
				before := pdb.Peek("k")
				pdb.Put("k", []byte("new value"), false)
				if got := pdb.Peek("k"); (before != nil && got == before) != tc.reused {
					t.Fatalf("entry reused = %v, want %v", got == before, tc.reused)
				}
			})
			withLock(set, []string{"k"}, func() { sdb.SetValue("k", []byte("new value"), false) })
			withLock(put, []string{"k"}, func() {
				e := pdb.Lookup("k")
				if e == nil || string(e.Value.([]byte)) != "new value" || e.ExpireAt != 0 {
					t.Fatalf("after Put: %+v", e)
				}
				want := EntryOverhead + int64(len("k")) + ValueBytes([]byte("new value"))
				if e.Mem != want {
					t.Fatalf("Mem = %d, want %d", e.Mem, want)
				}
			})
			if put.UsedMemory() != set.UsedMemory() || put.DBSize(0) != set.DBSize(0) ||
				put.ExpiresCount(0) != set.ExpiresCount(0) {
				t.Fatalf("Put: mem=%d size=%d expires=%d; SetValue: mem=%d size=%d expires=%d",
					put.UsedMemory(), put.DBSize(0), put.ExpiresCount(0),
					set.UsedMemory(), set.DBSize(0), set.ExpiresCount(0))
			}
		})
	}
}

// TestPut checks Put against Redis's setKey: a live key is touched once and
// overwritten in place with its counter carried over, a missing or expired
// key gets a new entry with fresh access data, and NoTouch skips the touch.
func TestPut(t *testing.T) {
	ks := newKS(t)
	ks.Clock.Store(100)
	db := writeDB(ks, baseMs)
	minute := uint32(baseMs/1000/60) & 65535
	withLock(ks, []string{"k", "gone", "new"}, func() {
		e := db.Add("k", []byte("a"))
		e.SetLRU(1)
		e.SetLFU(minute<<8 | lfuInitVal)
		if got := db.Put("k", []byte("b"), false); got != e {
			t.Fatal("Put must overwrite the live entry in place")
		}
		// One touch from LFU_INIT_VAL always increments (p = 1).
		if e.LRU() != 100 || ks.LFUCounter(e) != lfuInitVal+1 {
			t.Fatalf("after Put: lru %d counter %d, want 100 %d", e.LRU(), ks.LFUCounter(e), lfuInitVal+1)
		}

		db.NoTouch = true
		e.SetLRU(1)
		db.Put("k", []byte("c"), false)
		if e.LRU() != 1 || ks.LFUCounter(e) != lfuInitVal+1 {
			t.Fatalf("NoTouch Put: lru %d counter %d, want 1 %d", e.LRU(), ks.LFUCounter(e), lfuInitVal+1)
		}
		db.NoTouch = false

		g := db.Add("gone", []byte("a"))
		db.SetExpire("gone", g, baseMs-1)
		g.SetLFU(minute<<8 | 200)
		if ng := db.Put("gone", []byte("b"), true); ng == g || ng.ExpireAt != 0 || ks.LFUCounter(ng) != lfuInitVal {
			t.Fatalf("expired key: new entry %v, ExpireAt %d, counter %d", ng != g, ng.ExpireAt, ks.LFUCounter(ng))
		}
		if n := db.Put("new", []byte("v"), false); ks.LFUCounter(n) != lfuInitVal || n.LRU() != 100 {
			t.Fatalf("new key: counter %d lru %d", ks.LFUCounter(n), n.LRU())
		}
	})
}

// TestTouchHonoursNoTouch checks Touch and TouchLRU against NoTouch.
func TestTouchHonoursNoTouch(t *testing.T) {
	ks := newKS(t)
	ks.Clock.Store(100)
	db := writeDB(ks, baseMs)
	e := ks.NewEntry([]byte("a"))
	e.SetLRU(1)
	db.NoTouch = true
	db.Touch(e)
	db.TouchLRU(e)
	if e.LRU() != 1 {
		t.Fatalf("NoTouch: lru %d, want 1", e.LRU())
	}
	db.NoTouch = false
	lfu := e.LFUValue()
	db.TouchLRU(e)
	if e.LRU() != 100 || e.LFUValue() != lfu {
		t.Fatalf("TouchLRU: lru %d lfu %d, want 100 %d", e.LRU(), e.LFUValue(), lfu)
	}
	e.SetLRU(1)
	db.Touch(e)
	if e.LRU() != 100 || ks.LFUCounter(e) != lfuInitVal+1 {
		t.Fatalf("Touch: lru %d counter %d", e.LRU(), ks.LFUCounter(e))
	}
}
