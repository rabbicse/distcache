// Tests for compressed string values: the accessors, memory accounting, the
// compression counters and the snapshot and DUMP encodings.
package storage

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc64"
	"testing"

	"github.com/rabbicse/distcache/src/internal/compress"
	"github.com/rabbicse/distcache/src/internal/ds"
)

// docValue returns n bytes of compressible text.
func docValue(n int) []byte {
	var b bytes.Buffer
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, `{"id":%d,"name":"item-%d","price":%d},`, i, i, i*13)
	}
	return b.Bytes()[:n]
}

// mustCompress returns v compressed with alg, failing when it does not pay.
func mustCompress(t testing.TB, alg compress.Algorithm, v []byte) *Compressed {
	t.Helper()
	z := CompressString(alg, v)
	if z == nil {
		t.Fatalf("%s did not compress %d bytes", alg, len(v))
	}
	return z
}

// compressedBody returns the typed body of a compressed value as snapshots
// write it (type 6), for the fuzz seeds.
func compressedBody() []byte {
	var buf bytes.Buffer
	e := &Encoder{crc: crc64.New(crcTable), db: -1, keepCompressed: true}
	e.w = bufio.NewWriter(&buf)
	writeValue(e, "", CompressString(compress.LZ4, docValue(500)), false)
	_ = e.w.Flush() // writing to a buffer cannot fail
	return buf.Bytes()
}

func TestCompressed_Accessors(t *testing.T) {
	v := docValue(4096)
	z := mustCompress(t, compress.LZ4, v)
	if b, ok := StringBytes(z); !ok || !bytes.Equal(b, v) {
		t.Fatalf("StringBytes of a compressed value")
	}
	if b, ok := StringBytes(v); !ok || &b[0] != &v[0] {
		t.Fatalf("StringBytes of a plain value must return it as stored")
	}
	if _, ok := StringBytes(ds.NewList()); ok {
		t.Fatal("StringBytes accepted a list")
	}
	if n, ok := StringLen(z); !ok || n != len(v) {
		t.Fatalf("StringLen = %d, %v", n, ok)
	}
	if n, ok := StringLen(v); !ok || n != len(v) {
		t.Fatalf("StringLen plain = %d, %v", n, ok)
	}
	if _, ok := StringLen(ds.NewSet()); ok {
		t.Fatal("StringLen accepted a set")
	}
	if !IsString(z) || !IsString(v) || IsString(ds.NewHash()) {
		t.Fatal("IsString")
	}
	if TypeName(z) != TypeString {
		t.Fatalf("TypeName = %q", TypeName(z))
	}
	if CompressionOf(z) != compress.LZ4 || CompressionOf(v) != compress.None {
		t.Fatal("CompressionOf")
	}
	if got := ValueBytes(z); got != int64(cap(z.Data))+compressedOverhead || got >= int64(len(v)) {
		t.Fatalf("ValueBytes = %d for %d original bytes", got, len(v))
	}
	if CloneValue(z) != any(z) {
		t.Fatal("CloneValue must share an immutable compressed value")
	}
	// Bytes returns a fresh copy each time, which callers may modify.
	a := z.Bytes()
	a[0] ^= 0xff
	if !bytes.Equal(z.Bytes(), v) {
		t.Fatal("modifying the result of Bytes changed the value")
	}
	if CompressString(compress.LZ4, []byte("short")) != nil {
		t.Fatal("a value that does not pay off was compressed")
	}
}

func TestCompressed_CountersAndMemory(t *testing.T) {
	ks := newKS(t)
	db := writeDB(ks, baseMs)
	v := docValue(8192)
	keys := []string{"a", "b", "c", "d"}
	withLock(ks, keys, func() {
		db.Add("a", mustCompress(t, compress.LZ4, v))
		db.Add("b", mustCompress(t, compress.Deflate, v))
		db.Add("c", v)
	})
	st := ks.CompressionStats()
	if st.Values != 2 || st.Original != 2*8192 || st.Stored <= 0 || st.Stored >= 8192 {
		t.Fatalf("after two compressed writes: %+v", st)
	}
	wantUsed := int64(0)
	for _, k := range []string{"a", "b", "c"} {
		withLock(ks, keys, func() { wantUsed += db.Peek(k).Mem })
	}
	if ks.UsedMemory() != wantUsed {
		t.Fatalf("used %d, entries %d", ks.UsedMemory(), wantUsed)
	}

	withLock(ks, keys, func() {
		// Overwrite a compressed value with a plain one, and a plain one
		// with a compressed one.
		db.Overwrite("a", db.Peek("a"), []byte("x"), false)
		db.Overwrite("c", db.Peek("c"), mustCompress(t, compress.LZ4, v), false)
	})
	if st := ks.CompressionStats(); st.Values != 2 {
		t.Fatalf("after overwrites: %+v", st)
	}
	withLock(ks, keys, func() {
		// ReplaceValue keeps the TTL and swaps the value.
		e := db.Peek("b")
		db.SetExpire("b", e, baseMs+1000)
		db.ReplaceValue("b", e, []byte("plain"))
		if e.ExpireAt != baseMs+1000 {
			t.Errorf("ReplaceValue dropped the TTL")
		}
		// Set over an existing key.
		db.Set("d", ks.NewEntry(mustCompress(t, compress.LZ4, v)))
		db.Set("d", ks.NewEntry(mustCompress(t, compress.LZ4, v)))
	})
	if st := ks.CompressionStats(); st.Values != 2 || st.Original != 2*8192 {
		t.Fatalf("after ReplaceValue and Set: %+v", st)
	}
	withLock(ks, keys, func() { db.Delete("c") })
	if st := ks.CompressionStats(); st.Values != 1 {
		t.Fatalf("after Delete: %+v", st)
	}
	ks.LockAll(true)
	ks.FlushAll()
	ks.UnlockAll(true)
	if st := ks.CompressionStats(); st != (CompressionStats{}) || ks.UsedMemory() != 0 {
		t.Fatalf("after FlushAll: %+v used %d", st, ks.UsedMemory())
	}
}

func TestCompressed_SnapshotRoundTrip(t *testing.T) {
	v := docValue(10_000)
	ents := map[string]*Entry{
		"lz4":     {Value: mustCompress(t, compress.LZ4, v)},
		"deflate": {Value: mustCompress(t, compress.Deflate, v), ExpireAt: baseMs + 5000},
		"plain":   {Value: v},
		"list":    {Value: buildAllTypes()["list"].Value},
	}
	for _, packed := range []bool{false, true} {
		var buf bytes.Buffer
		enc := NewEncoder(&buf)
		if packed {
			enc = NewCompressedEncoder(&buf)
		}
		for k, e := range ents {
			enc.WriteEntry(0, k, e)
		}
		if err := enc.Close(); err != nil {
			t.Fatal(err)
		}
		got := map[string]any{}
		expire := map[string]int64{}
		err := Decode(bufio.NewReader(&buf), func(_ int, key string, v any, at int64) error {
			got[key], expire[key] = v, at
			return nil
		})
		if err != nil {
			t.Fatalf("packed=%v: %v", packed, err)
		}
		for _, k := range []string{"lz4", "deflate"} {
			z, ok := got[k].(*Compressed)
			want := ents[k].Value.(*Compressed)
			if !ok || z.Algo != want.Algo || z.Len != want.Len || !bytes.Equal(z.Data, want.Data) {
				t.Errorf("packed=%v %s: got %T, want the stored compressed form", packed, k, got[k])
			}
		}
		if b, ok := got["plain"].([]byte); !ok || !bytes.Equal(b, v) {
			t.Errorf("packed=%v plain: %T", packed, got["plain"])
		}
		if expire["deflate"] != baseMs+5000 {
			t.Errorf("packed=%v: expiry %d", packed, expire["deflate"])
		}
	}
}

// TestCompressed_OldSnapshotLoads loads a snapshot built byte by byte in the
// format written before value compression existed.
func TestCompressed_OldSnapshotLoads(t *testing.T) {
	body := cat([]byte{opSelectDB, 0, tString}, rawStr("k"), rawStr("hello"),
		[]byte{tList}, rawStr("l"), []byte{2}, rawStr("a"), rawStr("b"))
	snap := snapshotOf(body)
	got := map[string]any{}
	if err := Decode(bufio.NewReader(bytes.NewReader(snap)), func(_ int, k string, v any, _ int64) error {
		got[k] = v
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if b, ok := got["k"].([]byte); !ok || string(b) != "hello" {
		t.Fatalf("k = %#v", got["k"])
	}
	if l, ok := got["l"].(*ds.List); !ok || l.Len() != 2 {
		t.Fatalf("l = %#v", got["l"])
	}
	// A snapshot without compressed values is byte for byte what the old
	// encoder wrote.
	var buf bytes.Buffer
	enc := NewEncoder(&buf)
	enc.WriteEntry(0, "k", &Entry{Value: []byte("hello")})
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if want := snapshotOf(cat([]byte{opSelectDB, 0, tString}, rawStr("k"), rawStr("hello"))); !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("encoding changed:\n got %x\nwant %x", buf.Bytes(), want)
	}
}

func TestCompressed_DumpIsUncompressed(t *testing.T) {
	v := docValue(4096)
	z := mustCompress(t, compress.LZ4, v)
	p := EncodeValue(z)
	if !bytes.Equal(p, EncodeValue(v)) {
		t.Fatal("DUMP of a compressed value differs from DUMP of its original bytes")
	}
	got, err := DecodeValue(p)
	if err != nil {
		t.Fatal(err)
	}
	if b, ok := got.([]byte); !ok || !bytes.Equal(b, v) {
		t.Fatalf("RESTORE gave %T", got)
	}
	if n, err := DumpSize(z); err != nil || n != int64(len(p)) {
		t.Fatalf("DumpSize = %d, %v; payload %d", n, err, len(p))
	}
}

// TestCompressed_DecodeChecksValues feeds forged type 6 values to the DUMP
// decoder: a valid one loads, every corrupt one is refused.
func TestCompressed_DecodeChecksValues(t *testing.T) {
	v := docValue(2000)
	z := mustCompress(t, compress.LZ4, v)
	body := func(alg byte, n uint64, data []byte) []byte {
		b := []byte{tCompressedString, alg}
		b = binary.AppendUvarint(b, n)
		b = binary.AppendUvarint(b, uint64(len(data)))
		return append(b, data...)
	}
	got, err := DecodeValue(forgeDump(body(byte(compress.LZ4), uint64(len(v)), z.Data)))
	if err != nil {
		t.Fatalf("a valid compressed payload: %v", err)
	}
	if c, ok := got.(*Compressed); !ok || !bytes.Equal(c.Bytes(), v) {
		t.Fatalf("decoded %T", got)
	}
	corrupt := bytes.Clone(z.Data)
	corrupt[len(corrupt)/2] ^= 0x5a
	for name, b := range map[string][]byte{
		"unknown algorithm":    body(9, uint64(len(v)), z.Data),
		"algorithm none":       body(0, uint64(len(v)), z.Data),
		"length too long":      body(byte(compress.LZ4), uint64(len(v)+1), z.Data),
		"length too short":     body(byte(compress.LZ4), uint64(len(v)-1), z.Data),
		"zero length":          body(byte(compress.LZ4), 0, z.Data),
		"implausible length":   body(byte(compress.LZ4), 1<<40, z.Data),
		"bomb length":          body(byte(compress.LZ4), uint64(len(z.Data))*compress.MaxExpansion+100, z.Data),
		"wrong algorithm":      body(byte(compress.Deflate), uint64(len(v)), z.Data),
		"truncated data":       body(byte(compress.LZ4), uint64(len(v)), z.Data[:len(z.Data)-3]),
		"flipped byte (maybe)": body(byte(compress.LZ4), uint64(len(v)), corrupt),
	} {
		got, err := DecodeValue(forgeDump(b))
		if name == "flipped byte (maybe)" {
			// A flipped literal byte still decodes, to different bytes; the
			// length check catches only structural damage.
			if err == nil {
				if c := got.(*Compressed); c.Len != len(v) {
					t.Errorf("%s: length %d", name, c.Len)
				}
			}
			continue
		}
		if !errors.Is(err, ErrInvalidValue) {
			t.Errorf("%s: got %v, want ErrInvalidValue", name, err)
		}
	}
}
