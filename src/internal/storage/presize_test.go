// Tests for Keyspace.Presize, the expected-keys hint that sizes the maps of
// database 0 up front so inserts do not grow them on the request path.
package storage

import (
	"runtime"
	"testing"
)

// mallocs returns the heap allocations fn makes.
func mallocs(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.Mallocs - before.Mallocs
}

// TestPresizeAvoidsGrowth checks that a keyspace presized for n keys stores
// n keys in database 0 with one allocation each (the entry) and no map
// growth, that an unsized keyspace does allocate for growth, and that the
// hint survives FLUSHALL.
func TestPresizeAvoidsGrowth(t *testing.T) {
	const n = 16_000
	keys := benchKeys(n)
	fill := func(ks *Keyspace) uint64 {
		db := writeDB(ks, baseMs)
		ks.LockAll(true)
		defer ks.UnlockAll(true)
		return mallocs(func() {
			for _, k := range keys {
				db.Insert(k, nil, 0)
			}
		})
	}
	plain := New(8, 2)
	grown := fill(plain)
	sized := New(8, 2)
	// Twice the keys: shards get n/8 keys each only on average.
	sized.Presize(2 * n)
	if got := sized.ExpectedKeys(); got != 2*n {
		t.Fatalf("ExpectedKeys = %d, want %d", got, 2*n)
	}
	presized := fill(sized)
	if presized > n+16 {
		t.Errorf("presized: %d allocations for %d keys, want about one each", presized, n)
	}
	if grown <= presized {
		t.Errorf("unsized keyspace allocated %d times, presized %d: the test does not see growth", grown, presized)
	}
	if sized.DBSize(0) != n {
		t.Fatalf("DBSize = %d, want %d", sized.DBSize(0), n)
	}
	sized.LockAll(true)
	sized.FlushAll()
	sized.UnlockAll(true)
	if again := fill(sized); again > n+16 {
		t.Errorf("after FLUSHALL: %d allocations for %d keys, want about one each", again, n)
	}
}

// TestPresizeZeroIsDefault checks that a zero hint leaves the keyspace as New
// made it.
func TestPresizeZeroIsDefault(t *testing.T) {
	ks := New(8, 1)
	ks.Presize(0)
	if ks.ExpectedKeys() != 0 {
		t.Fatalf("ExpectedKeys = %d, want 0", ks.ExpectedKeys())
	}
	db := writeDB(ks, baseMs)
	withLock(ks, []string{"a"}, func() { db.Insert("a", []byte("1"), 0) })
	if ks.DBSize(0) != 1 {
		t.Fatalf("DBSize = %d, want 1", ks.DBSize(0))
	}
}
