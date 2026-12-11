// Memory cost of loading a sketch.

package cms

import (
	"bytes"
	"io"
	"slices"
	"testing"
)

// TestStreamDecodeAllocatesOnce checks that decoding from a reader that does
// not report its length, as a snapshot file or a replication link may be,
// allocates little more than the sketch itself.
func TestStreamDecodeAllocatesOnce(t *testing.T) {
	const cells = 16 << 20 // 64 MiB
	s := mustNew(t, cells, 1)
	s.cells[0], s.cells[cells/2], s.cells[cells-1] = 1, 2, 3
	p := encoded(t, s)
	before := allocated()
	g, err := DecodeFrom(struct{ io.Reader }{bytes.NewReader(p)}, int64(len(p)))
	got := allocated() - before
	if err != nil || !slices.Equal(g.cells, s.cells) {
		t.Fatal("not read back", err)
	}
	if limit := uint64(cells * cellBytes * 13 / 10); got > limit {
		t.Fatalf("allocated %d bytes for a sketch of %d, limit %d", got, cells*cellBytes, limit)
	}
}
