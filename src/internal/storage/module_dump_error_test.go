package storage

import (
	"bytes"
	"testing"
)

// shortValue declares a size larger than it writes.
type shortValue struct{ *counterValue }

func (s shortValue) EncodedSize() int64 { return s.counterValue.EncodedSize() + 5 }

func TestDumpValueReportsEncodeFailure(t *testing.T) {
	good := &counterValue{n: []uint64{1, 2}}
	p, err := DumpValue(good)
	if err != nil || !bytes.Equal(p, EncodeValue(good)) {
		t.Fatalf("DumpValue on a good value: %v", err)
	}
	if p, err := DumpValue(shortValue{good}); err == nil || p != nil {
		t.Fatalf("size mismatch: payload %d bytes, err %v", len(p), err)
	}
	if EncodeValue(shortValue{good}) != nil {
		t.Fatal("EncodeValue returned bytes for a value that failed to encode")
	}
}
