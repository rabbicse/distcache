// Microbenchmarks for shard selection and keyspace reads and writes.
package storage

import (
	"io"
	"strconv"
	"testing"

	"github.com/rabbicse/distcache/src/internal/ds"
)

// benchKeys returns n distinct keys "key:<i>".
func benchKeys(n int) []string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = "key:" + strconv.Itoa(i)
	}
	return keys
}

// shardSink keeps the ShardOf result live so the call cannot be optimised away.
var shardSink int

func BenchmarkShardOf(b *testing.B) {
	ks := New(256, 1)
	keys := benchKeys(1024)
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		shardSink = ks.ShardOf(keys[i&1023])
	}
}

func BenchmarkLookup(b *testing.B) {
	ks := New(256, 1)
	db := writeDB(ks, baseMs)
	keys := benchKeys(10_000)
	ks.LockAll(true)
	for _, k := range keys {
		db.Add(k, []byte("v"))
	}
	ks.UnlockAll(true)
	read := &DB{KS: ks, Idx: 0, Now: baseMs}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		k := keys[i%len(keys)]
		sh := ks.ShardOf(k)
		ks.LockShard(sh, false)
		if read.Lookup(k) == nil {
			b.Fatalf("Lookup(%q) = nil", k)
		}
		ks.UnlockShard(sh, false)
	}
}

func BenchmarkSet(b *testing.B) {
	ks := New(256, 1)
	db := writeDB(ks, baseMs)
	keys := benchKeys(10_000)
	val := []byte("value")
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		k := keys[i%len(keys)]
		sh := ks.ShardOf(k)
		ks.LockShard(sh, true)
		db.SetValue(k, val, false)
		ks.UnlockShard(sh, true)
	}
}

// benchValues returns one value of every built-in collection type and a
// string, so the type switches in the codec and the accounting helpers see a
// realistic mix.
func benchValues() []any {
	l := ds.NewList()
	h := ds.NewHash()
	s := ds.NewSet()
	z := ds.NewZSet()
	for i := range 8 {
		m := "m" + strconv.Itoa(i)
		l.PushBack([]byte(m))
		h.SetKeepTTL(m, []byte("v"))
		s.Add(m)
		z.Add(m, float64(i))
	}
	return []any{[]byte("value"), l, h, s, z}
}

// BenchmarkSnapshotEncode encodes 10,000 keys of mixed built-in types into a
// snapshot stream, the path SAVE, BGSAVE, full sync and AOF rewrite take.
func BenchmarkSnapshotEncode(b *testing.B) {
	vals := benchValues()
	keys := benchKeys(10_000)
	ents := make([]*Entry, len(keys))
	for i := range ents {
		ents[i] = &Entry{Value: vals[i%len(vals)]}
	}
	b.ReportAllocs()
	for b.Loop() {
		enc := NewEncoder(io.Discard)
		for i, k := range keys {
			enc.WriteEntry(0, k, ents[i])
		}
		if err := enc.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

// typeSink and bytesSink keep TypeName and ValueBytes results live.
var (
	typeSink  string
	bytesSink int64
)

// BenchmarkTypeName measures the TYPE / SCAN TYPE classification of the
// built-in types.
func BenchmarkTypeName(b *testing.B) {
	vals := benchValues()
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		typeSink = TypeName(vals[i%len(vals)])
	}
}

// BenchmarkValueBytes measures the memory estimate taken after every write.
func BenchmarkValueBytes(b *testing.B) {
	vals := benchValues()
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		bytesSink = ValueBytes(vals[i%len(vals)])
	}
}
