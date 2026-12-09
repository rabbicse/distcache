package storage

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc64"
	"io"
	"slices"
	"testing"
)

// testModuleTag is the tag of the fake module type below. It is the last
// module tag, which no real type uses, so it cannot clash with one.
const testModuleTag = lastModuleTag

// counterValue is a minimal module type for the registry tests: a list of
// uint64 counters with a one-byte format version.
type counterValue struct{ n []uint64 }

var counterType = &ModuleType{
	Tag:          testModuleTag,
	Name:         "TestCnt-T",
	Display:      "Test counter",
	CountCommand: "TC.LEN",
	Decode:       decodeCounter,
}

func init() { RegisterModuleType(counterType) }

func (c *counterValue) ModuleType() *ModuleType { return counterType }
func (c *counterValue) MemUsage() int64         { return 24 + 8*int64(cap(c.n)) }
func (c *counterValue) CloneModule() ModuleValue {
	return &counterValue{n: slices.Clone(c.n)}
}
func (c *counterValue) EncodedSize() int64 {
	return 1 + int64(binary.PutUvarint(make([]byte, binary.MaxVarintLen64), uint64(len(c.n)))) + 8*int64(len(c.n))
}

func (c *counterValue) WriteEncoded(w io.Writer) error {
	b := binary.AppendUvarint([]byte{1}, uint64(len(c.n)))
	for _, v := range c.n {
		b = binary.LittleEndian.AppendUint64(b, v)
	}
	_, err := w.Write(b)
	return err
}

var errBadCounter = errors.New("bad counter")

func decodeCounter(r io.Reader, n int64) (ModuleValue, error) {
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return nil, err
	}
	if len(p) < 1 || p[0] != 1 {
		return nil, errBadCounter
	}
	cnt, k := binary.Uvarint(p[1:])
	p = p[1+max(k, 0):]
	if k <= 0 || cnt != uint64(len(p))/8 || len(p)%8 != 0 {
		return nil, errBadCounter
	}
	c := &counterValue{n: make([]uint64, cnt)}
	for i := range c.n {
		c.n[i] = binary.LittleEndian.Uint64(p[8*i:])
	}
	return c, nil
}

func TestModuleTypeRegistry(t *testing.T) {
	if ModuleTypeByTag(testModuleTag) != counterType {
		t.Fatal("ModuleTypeByTag did not find the registered type")
	}
	if ModuleTypeByName("testcnt-t") != counterType || ModuleTypeByName("TESTCNT-T") != counterType {
		t.Fatal("ModuleTypeByName must ignore case")
	}
	if ModuleTypeByName("string") != nil || ModuleTypeByTag(tString) != nil {
		t.Fatal("built-in types are not module types")
	}
	if counterType.Encoding != "raw" {
		t.Fatalf("default Encoding = %q, want raw", counterType.Encoding)
	}
	if !slices.Contains(ModuleTypes(), counterType) {
		t.Fatal("ModuleTypes misses the registered type")
	}
	if !IsModuleTag(TagBloom) || !IsModuleTag(TagVectorSet) || IsModuleTag(tStream) || IsModuleTag(opEOF) {
		t.Fatal("IsModuleTag range wrong")
	}
}

func TestModuleTagsAreDistinct(t *testing.T) {
	tags := []byte{TagBloom, TagCuckoo, TagCMS, TagTopK, TagTDigest, TagJSON, TagTimeSeries, TagVectorSet}
	seen := map[byte]bool{}
	for _, tag := range tags {
		if seen[tag] || !IsModuleTag(tag) || tag == testModuleTag {
			t.Fatalf("tag %#x duplicated or out of range", tag)
		}
		seen[tag] = true
	}
}

func TestRegisterModuleTypeRejectsBadTypes(t *testing.T) {
	dec := func(io.Reader, int64) (ModuleValue, error) { return nil, nil }
	for name, mt := range map[string]*ModuleType{
		"nil decode":   {Tag: 0x30, Name: "x"},
		"no name":      {Tag: 0x30, Decode: dec},
		"built-in tag": {Tag: tHash, Name: "x", Decode: dec},
		"opcode tag":   {Tag: opEOF, Name: "x", Decode: dec},
		"reused tag":   {Tag: testModuleTag, Name: "other", Decode: dec},
		"reused name":  {Tag: 0x30, Name: "testcnt-T", Decode: dec},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: RegisterModuleType did not panic", name)
				}
			}()
			RegisterModuleType(mt)
		}()
	}
	if ModuleTypeByTag(0x30) != nil {
		t.Fatal("a rejected type was registered")
	}
}

func TestModuleValueHelpers(t *testing.T) {
	v := &counterValue{n: []uint64{1, 2, 3}}
	if got := TypeName(v); got != "TestCnt-T" {
		t.Fatalf("TypeName = %q", got)
	}
	if got := ValueBytes(v); got != v.MemUsage() {
		t.Fatalf("ValueBytes = %d, want %d", got, v.MemUsage())
	}
	c, ok := CloneValue(v).(*counterValue)
	if !ok || !slices.Equal(c.n, v.n) {
		t.Fatalf("CloneValue = %#v", c)
	}
	c.n[0] = 99
	if v.n[0] != 1 {
		t.Fatal("CloneValue shares memory with the original")
	}
	e := &Entry{Value: v, ExpireAt: 5}
	if ce := e.Clone(); ce.Value.(*counterValue) == v {
		t.Fatal("Entry.Clone did not deep-copy the module value")
	}
}

func TestModuleValueSnapshotRoundTrip(t *testing.T) {
	v := &counterValue{n: []uint64{7, 1 << 40, 0}}
	var buf bytes.Buffer
	enc := NewEncoder(&buf)
	enc.WriteEntry(2, "cnt", &Entry{Value: v, ExpireAt: baseMs})
	enc.WriteEntry(2, "s", &Entry{Value: []byte("x")})
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	got := map[string]decoded{}
	err := Decode(bufio.NewReader(&buf), func(db int, key string, val any, exp int64) error {
		got[key] = decoded{db, val, exp}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	d := got["cnt"]
	cv, ok := d.val.(*counterValue)
	if !ok || d.db != 2 || d.exp != baseMs || !slices.Equal(cv.n, v.n) {
		t.Fatalf("decoded %+v", d)
	}
	if string(got["s"].val.([]byte)) != "x" {
		t.Fatal("string after module value lost")
	}
}

func TestModuleValueDumpRoundTrip(t *testing.T) {
	v := &counterValue{n: []uint64{4, 5}}
	p := EncodeValue(v)
	if p[0] != testModuleTag {
		t.Fatalf("DUMP type byte = %#x", p[0])
	}
	got, err := DecodeValue(p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.(*counterValue).n, v.n) {
		t.Fatalf("got %v", got)
	}
	// DEBUG DIGEST hashes this encoding, so it must not vary between calls,
	// clones or a decode/encode round trip.
	if !bytes.Equal(EncodeValue(v), p) || !bytes.Equal(EncodeValue(CloneValue(v)), p) || !bytes.Equal(EncodeValue(got), p) {
		t.Fatal("module value encoding is not deterministic")
	}
}

// reseal recomputes the DUMP trailer (version and CRC) after body is edited,
// so the test reaches the value decoder rather than the checksum check.
func reseal(body []byte) []byte {
	out := append(slices.Clone(body), DumpVersion, 0)
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], crc64.Checksum(out, crcTable))
	return append(out, b[:]...)
}

func TestModuleValueDecodeRejectsBadPayload(t *testing.T) {
	good := EncodeValue(&counterValue{n: []uint64{4}})
	body := good[:len(good)-10]
	bad := slices.Clone(body)
	bad[2] = 9 // format version byte of the payload
	if _, err := DecodeValue(reseal(bad)); !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("bad payload: err = %v, want ErrInvalidValue", err)
	}
	unknown := slices.Clone(body)
	unknown[0] = 0x31 // an unregistered module tag
	if _, err := DecodeValue(reseal(unknown)); !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("unknown tag: err = %v, want ErrInvalidValue", err)
	}
}

func TestModuleValueSnapshotCopyOnWrite(t *testing.T) {
	ks := newKS(t)
	db := writeDB(ks, baseMs)
	withLock(ks, []string{"c"}, func() { db.Add("c", &counterValue{n: []uint64{1}}) })
	ks.BeginSnapshot(nil)
	withLock(ks, []string{"c"}, func() {
		db.Preserve("c")
		db.Lookup("c").Value.(*counterValue).n[0] = 2
		db.Updated("c")
	})
	var frozen uint64
	for i := range ks.NumShards() {
		ks.SnapshotShard(i, func(_ int, key string, e *Entry) {
			if key == "c" {
				frozen = e.Value.(*counterValue).n[0]
			}
		})
	}
	ks.EndSnapshot()
	if frozen != 1 {
		t.Fatalf("snapshot saw %d, want the pre-write value 1", frozen)
	}
}
