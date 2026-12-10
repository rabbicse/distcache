// Memory cost of holding and loading a sketch.

package topk

import (
	"bytes"
	"encoding/binary"
	"io"
	"runtime"
	"runtime/metrics"
	"strconv"
	"testing"
)

// scannedHeap returns the bytes of heap the garbage collector has to scan.
func scannedHeap() uint64 {
	runtime.GC()
	s := []metrics.Sample{{Name: "/gc/scan/heap:bytes"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

// TestHeapIsNotScanned checks that a large k adds nothing for the garbage
// collector to scan: the heap slots hold no pointers.
func TestHeapIsNotScanned(t *testing.T) {
	const k = 4 << 20
	before := scannedHeap()
	s := mustNew(t, k, 1, 1, 0.9)
	after := scannedHeap()
	runtime.KeepAlive(s)
	if after > before+4<<20 {
		t.Fatalf("an empty sketch of k=%d added %d bytes to scan", k, after-before)
	}
}

// TestStreamDecodeAllocatesOnce checks that decoding from a reader that does
// not report its length allocates little more than the sketch itself, for the
// buckets and for a full heap.
func TestStreamDecodeAllocatesOnce(t *testing.T) {
	wide := mustNew(t, 1, 4<<20, 2, 0.9) // 64 MiB of buckets
	wide.Add([]byte("a"), 1)
	// A full heap, written by hand: filling one with Add takes a scan of the
	// heap per item.
	const k = 200000
	le := binary.LittleEndian
	full := append(header(k, 1, 1, 0.9, 0), make([]byte, bucketBytes)...)
	for i := range k {
		item := "item-number-" + strconv.Itoa(i)
		full = le.AppendUint32(append(full, 1), uint32(i))
		full = append(le.AppendUint32(full, uint32(len(item))), item...)
	}
	for _, v := range []struct {
		name string
		p    []byte
		// tenths is the allocation allowed, in tenths of MemUsage. The
		// heap case also grows the item list, and the race detector adds to
		// its per-item allocations.
		tenths int64
	}{{"buckets", encoded(t, wide), 13}, {"heap", full, 18}} {
		before := allocated()
		g, err := DecodeFrom(struct{ io.Reader }{bytes.NewReader(v.p)}, int64(len(v.p)))
		got := allocated() - before
		if err != nil || !bytes.Equal(encoded(t, g), v.p) {
			t.Fatal(v.name, " not read back: ", err)
		}
		if limit := uint64(g.MemUsage() * v.tenths / 10); got > limit {
			t.Errorf("%s: allocated %d bytes for a sketch of %d, limit %d", v.name, got, g.MemUsage(), limit)
		}
	}
}
