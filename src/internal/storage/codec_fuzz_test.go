// Fuzz targets for the DUMP payload and snapshot decoders: any input must
// decode or return an error, never panic, and a value that decodes must
// survive an encode/decode round trip unchanged.
package storage

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"hash/crc64"
	"reflect"
	"testing"
)

// validValueBodies returns one typed DUMP body per value type, taken from
// the encoder so the seeds follow the current format.
func validValueBodies() [][]byte {
	var out [][]byte
	for _, e := range buildAllTypes() {
		p := EncodeValue(e.Value)
		out = append(out, p[:len(p)-10]) // drop the version and checksum
	}
	return out
}

// FuzzDecodeValue feeds DUMP bodies with a correct version and checksum to
// DecodeValue, so the fuzzer reaches the value decoder. Each input is tried
// as a typed body and behind every type code. Whatever decodes must encode
// and decode again to an equal value; the comparison is semantic because
// sets and other map-backed types encode in no fixed order.
func FuzzDecodeValue(f *testing.F) {
	for _, b := range validValueBodies() {
		f.Add(b)
		f.Add(b[1:])
	}
	for _, tc := range rejectCases() {
		f.Add(tc.body)
	}
	f.Add([]byte(auditStreamBody))
	f.Add(compressedBody())
	f.Fuzz(func(t *testing.T, body []byte) {
		payloads := [][]byte{forgeDump(body)}
		for typ := byte(tString); typ <= tCompressedString+1; typ++ {
			payloads = append(payloads, forgeDump(append([]byte{typ}, body...)))
		}
		for _, p := range payloads {
			v, err := DecodeValue(p)
			if err != nil {
				continue
			}
			again, err := DecodeValue(EncodeValue(v))
			if err != nil {
				t.Fatalf("re-decoding an encoded %T: %v", v, err)
			}
			if !reflect.DeepEqual(normalize(v), normalize(again)) {
				t.Fatalf("round trip of %T changed the value:\n got %#v\nwant %#v", v, normalize(again), normalize(v))
			}
		}
	})
}

// snapshotOf wraps body in a snapshot header, an EOF marker and a correct
// trailing checksum.
func snapshotOf(body []byte) []byte {
	out := cat([]byte(snapMagic), []byte{snapVersion}, body, []byte{opEOF})
	return binary.LittleEndian.AppendUint64(out, crc64.Checksum(out, crcTable))
}

// compressedSnapshotOf is snapshotOf in the compressed format.
func compressedSnapshotOf(body []byte) []byte {
	var out bytes.Buffer
	e := NewCompressedEncoder(&out)
	e.raw(body)
	_ = e.Close() // writing to a buffer cannot fail
	return out.Bytes()
}

// FuzzDecode feeds each input through Decode with a no-op LoadFunc three
// ways: as the records of a snapshot with a valid header and checksum, as the
// records of a compressed one, and as whatever follows a compressed header
// (the block framing and trailer). It must return without panicking, and the
// two formats must agree on whether the records load.
func FuzzDecode(f *testing.F) {
	data := encodeAll(f, buildAllTypes())
	records := data[len(snapMagic)+1 : len(data)-9]
	f.Add(records) // records only
	f.Add(compressedSnapshotOf(records)[len(snapMagic)+1:])
	f.Add(compressedSnapshotOf(bytes.Repeat(records, 50))[len(snapMagic)+1:])
	for _, tc := range rejectCases() {
		f.Add(cat([]byte{tc.body[0]}, rawStr("k"), tc.body[1:]))
	}
	f.Add(cat([]byte{tStream}, rawStr("k"), []byte(auditStreamBody)[1:]))
	noop := func(int, string, any, int64) error { return nil }
	decode := func(p []byte) error { return Decode(bufio.NewReader(bytes.NewReader(p)), noop) }
	f.Fuzz(func(t *testing.T, body []byte) {
		plain := decode(snapshotOf(body))
		packed := decode(compressedSnapshotOf(body))
		// A body with an end record of its own leaves bytes after it, which
		// only the compressed format can notice.
		if plain != nil && packed == nil {
			t.Fatalf("compressed records loaded, uncompressed did not: %v", plain)
		}
		_ = decode(cat([]byte(snapMagic), []byte{snapVersionCompressed}, body))
	})
}
