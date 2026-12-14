// Memory per stream entry: packed nodes against the flat layout they
// replaced, for a million small entries.

package ds

import (
	"runtime"
	"strconv"
	"testing"
)

// memEntries is how many entries the memory benchmarks add.
const memEntries = 1_000_000

// heapInUse returns the live heap after a full collection.
func heapInUse() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// smallEntry returns the items of entry i: one field and a short value, as
// XADD key * f <n> adds.
func smallEntry(i int) [][]byte {
	return [][]byte{[]byte("f"), strconv.AppendInt(nil, int64(i%1000), 10)}
}

// smallID returns the ID of entry i: about ten entries per millisecond, as
// XADD * gives under load.
func smallID(i int) StreamID { return StreamID{1_700_000_000_000 + uint64(i/10), uint64(i % 10)} }

// BenchmarkStreamMemoryPerEntry adds memEntries small entries to a stream
// and reports the live heap per entry (heap-B/entry) and what Bytes, so
// MEMORY USAGE, counts per entry (est-B/entry). Run it with -benchtime=1x.
func BenchmarkStreamMemoryPerEntry(b *testing.B) {
	for range b.N {
		before := heapInUse()
		s := NewStream()
		for i := range memEntries {
			s.Append(smallID(i), smallEntry(i))
		}
		after := heapInUse()
		b.ReportMetric(float64(after-before)/memEntries, "heap-B/entry")
		b.ReportMetric(float64(s.Bytes())/memEntries, "est-B/entry")
		runtime.KeepAlive(s)
	}
}

// flatEntry is the layout before packed nodes: an ID and a slice of items,
// each item its own allocation, as XADD's copied arguments were.
type flatEntry struct {
	ID     StreamID
	Fields [][]byte
}

// BenchmarkStreamMemoryPerEntryFlat measures the same entries in the flat
// layout, the baseline for BenchmarkStreamMemoryPerEntry. Run it with
// -benchtime=1x.
func BenchmarkStreamMemoryPerEntryFlat(b *testing.B) {
	for range b.N {
		before := heapInUse()
		var entries []flatEntry
		for i := range memEntries {
			items := smallEntry(i)
			fields := make([][]byte, len(items))
			for j, it := range items {
				fields[j] = append([]byte(nil), it...)
			}
			entries = append(entries, flatEntry{smallID(i), fields})
		}
		after := heapInUse()
		b.ReportMetric(float64(after-before)/memEntries, "heap-B/entry")
		runtime.KeepAlive(entries)
	}
}

// BenchmarkStreamAppend measures adding one small entry.
func BenchmarkStreamAppend(b *testing.B) {
	s := NewStream()
	items := smallEntry(7)
	b.ReportAllocs()
	for i := range b.N {
		s.Append(smallID(i), items)
	}
}

// BenchmarkStreamRangeTail measures reading the ten newest entries of a
// stream of memEntries, as XREAD or XREVRANGE + - COUNT 10 does.
func BenchmarkStreamRangeTail(b *testing.B) {
	s := NewStream()
	for i := range memEntries {
		s.Append(smallID(i), smallEntry(i))
	}
	start := smallID(memEntries - 10)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		n := 0
		s.Range(start, MaxStreamID, false, func(_ StreamID, f Fields) bool {
			it := f.Iter()
			for _, ok := it.Next(); ok; _, ok = it.Next() {
				n++
			}
			return true
		})
		if n != 20 {
			b.Fatalf("%d items", n)
		}
	}
}

// BenchmarkStreamGet measures looking up a random entry, as XCLAIM and
// XREADGROUP history do.
func BenchmarkStreamGet(b *testing.B) {
	s := NewStream()
	for i := range memEntries {
		s.Append(smallID(i), smallEntry(i))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		if _, ok := s.Get(smallID(i * 7919 % memEntries)); !ok {
			b.Fatal("missing")
		}
	}
}

// BenchmarkStreamCappedAdd measures an add followed by a one-entry trim, as
// XADD ... MAXLEN 1000 does once the stream is full.
func BenchmarkStreamCappedAdd(b *testing.B) {
	s := NewStream()
	items := smallEntry(7)
	for i := range 1000 {
		s.Append(smallID(i), items)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		s.Append(smallID(1000+i), items)
		s.TrimHead(1)
	}
}
