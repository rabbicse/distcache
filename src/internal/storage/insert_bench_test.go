// Microbenchmarks for storing new keys into a growing keyspace: the
// two-probe SetValue path SET used for a new key, against Insert, and Insert
// into a keyspace presized with the expected-keys hint.
package storage

import "testing"

// growKeyCount is how many keys a growing-keyspace benchmark stores before
// it starts again on a fresh keyspace, so every run measures growth from
// empty to this size whatever b.N is.
const growKeyCount = 1 << 20

// benchGrow stores a new key per iteration into a keyspace that grows to
// growKeyCount keys and is then replaced (outside the timer) by a fresh one
// from newKS. store runs under the key's shard write lock after the write
// lookup that misses, as SET does.
func benchGrow(b *testing.B, newKS func() *Keyspace, store func(db *DB, key string, v []byte)) {
	keys := benchKeys(growKeyCount)
	val := []byte("value")
	var ks *Keyspace
	var db *DB
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		n := i % growKeyCount
		if n == 0 {
			b.StopTimer()
			ks = newKS()
			db = writeDB(ks, baseMs)
			b.StartTimer()
		}
		k := keys[n]
		sh := ks.ShardOf(k)
		ks.LockShard(sh, true)
		if db.Lookup(k) != nil {
			b.Fatalf("key %q exists", k)
		}
		store(db, k, val)
		ks.UnlockShard(sh, true)
	}
}

// unsized returns a keyspace as the server makes it by default.
func unsized() *Keyspace { return New(256, 16) }

// BenchmarkNewKeySetValue is the new-key store SET made before Insert: a
// missing lookup, then SetValue, which looks the key up again and inserts.
func BenchmarkNewKeySetValue(b *testing.B) {
	benchGrow(b, unsized, func(db *DB, k string, v []byte) { db.SetValue(k, v, false) })
}

// BenchmarkNewKeyInsert is the same store through Insert: one map write
// after the missing lookup.
func BenchmarkNewKeyInsert(b *testing.B) {
	benchGrow(b, unsized, func(db *DB, k string, v []byte) { db.Insert(k, v, 0) })
}

// BenchmarkNewKeySetValueTTL is BenchmarkNewKeySetValue for SET ... PX: the
// old path then called SetExpire, which found the shard again.
func BenchmarkNewKeySetValueTTL(b *testing.B) {
	benchGrow(b, unsized, func(db *DB, k string, v []byte) {
		e := db.SetValue(k, v, false)
		db.SetExpire(k, e, baseMs+60_000)
	})
}

// BenchmarkNewKeyInsertTTL is BenchmarkNewKeyInsert with a TTL.
func BenchmarkNewKeyInsertTTL(b *testing.B) {
	benchGrow(b, unsized, func(db *DB, k string, v []byte) { db.Insert(k, v, baseMs+60_000) })
}

// BenchmarkNewKeyInsertPresized is BenchmarkNewKeyInsert on a keyspace
// presized for the keys it will hold, so no insert grows a map.
func BenchmarkNewKeyInsertPresized(b *testing.B) {
	presized := func() *Keyspace {
		ks := unsized()
		ks.Presize(growKeyCount)
		return ks
	}
	benchGrow(b, presized, func(db *DB, k string, v []byte) { db.Insert(k, v, 0) })
}
