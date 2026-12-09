// Package moduletest holds checks every module data type's tests share.
//
// A module value's encoding is hashed by DEBUG DIGEST, written to snapshots
// and AOF preambles, compared between a master and its replicas, and sent by
// DUMP, so it must be canonical: the same value always gives the same bytes.
// A type that walks a Go map, hashes a pointer or leaves padding
// uninitialised breaks that silently. CheckEncoding is the one test each type
// adds to catch it; docs/internals/module-types.md lists it in the checklist
// for a new family.
package moduletest

import (
	"bytes"
	"fmt"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// repeats is how many extra times each encoding is repeated.
const repeats = 15

// T is the part of testing.TB the checks use, so the checks themselves can be
// tested with a recorder.
type T interface {
	Helper()
	Errorf(format string, args ...any)
}

// CheckEncoding checks that v's encoding is deterministic and survives a
// round trip, on every path a value takes:
//
//   - WriteEncoded called repeatedly writes identical bytes, as many as
//     EncodedSize says;
//   - a CloneModule encodes to the same bytes;
//   - encode, decode and encode again gives the first bytes back, and the
//     decoded value is of the same type;
//   - the same holds through the DUMP payload (storage.EncodeValue and
//     DecodeValue), which is the framing snapshots and replication use.
//
// Call it on values of several shapes: empty, small, grown, and one built by
// different operation orders that should compare equal.
func CheckEncoding(t T, v storage.ModuleValue) {
	t.Helper()
	typ := v.ModuleType()
	first, err := storage.EncodeModule(v)
	if err != nil {
		t.Errorf("%s: first encode: %v", typ.Name, err)
		return
	}
	// Several encodes: with a handful of map entries a random order repeats
	// by chance, so two would miss it half the time.
	for range repeats {
		again, err := storage.EncodeModule(v)
		if err != nil || !bytes.Equal(first, again) {
			t.Errorf("%s: encoding the same value again gave different bytes (%s)", typ.Name, diff(first, again, err))
			return
		}
	}
	if n := storage.EncodedSize(v); n != int64(len(first)) {
		t.Errorf("%s: EncodedSize = %d but WriteEncoded wrote %d bytes", typ.Name, n, len(first))
	}
	if c, err := storage.EncodeModule(v.CloneModule()); err != nil || !bytes.Equal(first, c) {
		t.Errorf("%s: a clone encodes differently (%s)", typ.Name, diff(first, c, err))
	}
	dec, err := storage.DecodeModule(typ, first)
	if err != nil {
		t.Errorf("%s: decoding its own encoding failed: %v", typ.Name, err)
		return
	}
	if dec.ModuleType() != typ {
		t.Errorf("%s: decoded a value of type %s", typ.Name, dec.ModuleType().Name)
		return
	}
	third, err := storage.EncodeModule(dec)
	if err != nil || !bytes.Equal(first, third) {
		t.Errorf("%s: encode, decode, encode changed the bytes (%s)", typ.Name, diff(first, third, err))
	}
	// Through the DUMP framing.
	d1 := storage.EncodeValue(v)
	for range repeats {
		if d2 := storage.EncodeValue(v); !bytes.Equal(d1, d2) {
			t.Errorf("%s: DUMP payloads of the same value differ (%s)", typ.Name, diff(d1, d2, nil))
			return
		}
	}
	back, err := storage.DecodeValue(d1)
	if err != nil {
		t.Errorf("%s: RESTORE of its own DUMP failed: %v", typ.Name, err)
		return
	}
	if d3 := storage.EncodeValue(back); !bytes.Equal(d1, d3) {
		t.Errorf("%s: DUMP, RESTORE, DUMP changed the payload (%s)", typ.Name, diff(d1, d3, nil))
	}
}

// diff describes the first difference between two encodings.
func diff(a, b []byte, err error) string {
	if err != nil {
		return err.Error()
	}
	if len(a) != len(b) {
		return fmt.Sprintf("lengths %d and %d", len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			return fmt.Sprintf("first difference at byte %d of %d", i, len(a))
		}
	}
	return "identical"
}
