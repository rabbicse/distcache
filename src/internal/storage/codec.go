// DCSNAP binary encoding of entries for snapshots, full sync and DUMP/RESTORE.

package storage

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"hash/crc64"
	"io"
	"math"
	"slices"

	"github.com/rabbicse/distcache/src/internal/compress"
	"github.com/rabbicse/distcache/src/internal/ds"
)

// Binary snapshot format ("DCSNAP"). It is used for point-in-time snapshots
// (SAVE/BGSAVE), the AOF preamble, replication full syncs and DUMP/RESTORE.
//
//	file   := "DCSNAP" 0x01 { record } 0xFF crc64:u64le
//	record := 0xFE db:uvarint            -- select database
//	        | [0xFD expire_ms:varint] type:u8 key:bytes value
//	bytes  := len:uvarint data
//
// Version 2 is the same record stream, compressed (rdbcompression yes; see
// codec_compress.go):
//
//	file   := "DCSNAP" 0x02 { block } 0x00 crc64:u64le
//	block  := rawLen:uvarint storedLen:uvarint data[storedLen]
//
// The blocks, joined after decompression, are { record } 0xFF. In both
// versions the checksum covers the header and the uncompressed record stream,
// and a reader consumes nothing past it. DUMP payloads are never compressed.
//
// A string stored compressed (value compression, compressed.go) has its own
// type byte in snapshots, the AOF preamble and full syncs:
//
//	type 6 value := algo:u8 origLen:uvarint data:bytes
//
// algo is a compress.Algorithm (1 LZ4 block, 2 raw DEFLATE). Files without
// such values are byte for byte what older versions wrote, and every older
// file loads; a server that predates value compression refuses a file that
// holds a compressed value (an invalid value of unknown type 6). DUMP never
// writes type 6: it emits the original bytes as type 0, so its payload
// restores on any server, with or without compression. The decoder accepts
// type 6 in a payload too, checking that it decodes to exactly origLen
// bytes.
//
// A module data type (module.go) has the type byte of its registered Tag,
// and its value is one bytes field holding the type's WriteEncoded output.
// The encoder streams that field (length first, from ModuleValue sizing) and
// the decoder hands the type a reader limited to it, so a large module value
// is never held twice. The framing is unchanged since the first module type,
// so snapshots written before streaming load as they are.

const (
	snapMagic   = "DCSNAP"
	snapVersion = 1
	opSelectDB  = 0xFE
	opAux       = 0xFC
	opExpire    = 0xFD
	opEOF       = 0xFF

	tString = 0
	tList   = 1
	tSet    = 2
	tZSet   = 3
	tHash   = 4
	tStream = 5
	// tCompressedString is a string stored compressed. DUMP payloads never
	// carry it (see keepCompressed).
	tCompressedString = 6
)

var crcTable = crc64.MakeTable(crc64.ECMA)

// Encoder writes a snapshot stream.
type Encoder struct {
	w   *bufio.Writer
	crc hash.Hash64
	n   int64
	db  int
	tmp [binary.MaxVarintLen64]byte
	err error
	// blocks compresses what w flushes, for a version 2 snapshot; nil
	// otherwise.
	blocks *blockWriter
	// keepCompressed writes compressed strings as they are stored (type 6).
	// Snapshot encoders set it; DUMP payloads and digests leave it off and
	// get the original bytes, which any server reads.
	keepCompressed bool
}

// NewEncoder writes the header of an uncompressed snapshot to w.
func NewEncoder(w io.Writer) *Encoder {
	e := &Encoder{crc: crc64.New(crcTable), db: -1, keepCompressed: true}
	e.w = bufio.NewWriterSize(w, 64*1024)
	e.raw([]byte(snapMagic))
	e.raw([]byte{snapVersion})
	return e
}

func (e *Encoder) raw(b []byte) {
	if e.err == nil {
		_, e.err = e.w.Write(b)
		e.crc.Write(b)
		e.n += int64(len(b))
	}
}

// Written returns the number of bytes encoded so far, before any
// compression.
func (e *Encoder) Written() int64 { return e.n }

// Err returns the first error encountered.
func (e *Encoder) Err() error   { return e.err }
func (e *Encoder) byte1(b byte) { e.raw([]byte{b}) }
func (e *Encoder) uvarint(v uint64) {
	n := binary.PutUvarint(e.tmp[:], v)
	e.raw(e.tmp[:n])
}
func (e *Encoder) varint(v int64) {
	n := binary.PutVarint(e.tmp[:], v)
	e.raw(e.tmp[:n])
}
func (e *Encoder) bytes(b []byte) { e.uvarint(uint64(len(b))); e.raw(b) }
func (e *Encoder) str(s string)   { e.uvarint(uint64(len(s))); e.raw([]byte(s)) }
func (e *Encoder) f64(f float64) {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], math.Float64bits(f))
	e.raw(b[:])
}

// WriteEntry appends one key.
func (e *Encoder) WriteEntry(db int, key string, ent *Entry) {
	if db != e.db {
		e.byte1(opSelectDB)
		e.uvarint(uint64(db))
		e.db = db
	}
	if ent.ExpireAt != 0 {
		e.byte1(opExpire)
		e.varint(ent.ExpireAt)
	}
	writeValue(e, key, ent.Value, true)
}

func writeValue(e *Encoder, key string, v any, withKey bool) {
	t := typeCode(v)
	z, compressed := v.(*Compressed)
	if compressed && e.keepCompressed {
		t = tCompressedString
	}
	e.byte1(t)
	if withKey {
		e.str(key)
	}
	if compressed {
		if e.keepCompressed {
			e.byte1(byte(z.Algo))
			e.uvarint(uint64(z.Len))
			e.bytes(z.Data)
		} else {
			e.bytes(z.Bytes())
		}
		return
	}
	switch x := v.(type) {
	case []byte:
		e.bytes(x)
	case *ds.List:
		e.uvarint(uint64(x.Len()))
		for i := 0; i < x.Len(); i++ {
			e.bytes(x.Index(i))
		}
	case *ds.Set:
		e.uvarint(uint64(x.Len()))
		x.ForEach(func(m string) bool { e.str(m); return true })
	case *ds.ZSet:
		e.uvarint(uint64(x.Len()))
		x.ForEach(func(m string, s float64) bool { e.str(m); e.f64(s); return true })
	case *ds.Hash:
		e.uvarint(uint64(x.RawLen()))
		x.ForEach(math.MinInt64, func(f string, val []byte) bool {
			e.str(f)
			e.bytes(val)
			at, _ := x.TTL(f, math.MinInt64)
			e.varint(at)
			return true
		})
	case *ds.Stream:
		writeStream(e, x)
	case ModuleValue:
		writeModule(e, x)
	}
}

// Write makes the Encoder an io.Writer over the snapshot stream (counted and
// checksummed like every other field), which is how module values stream.
func (e *Encoder) Write(p []byte) (int, error) {
	if e.err != nil {
		return 0, e.err
	}
	e.raw(p)
	return len(p), e.err
}

// writeModule writes one module value as a length-prefixed field, streaming
// the body from the value. A value whose body does not match its declared
// size fails the encoder: the file would be unreadable.
func writeModule(e *Encoder, v ModuleValue) {
	n := EncodedSize(v)
	e.uvarint(uint64(n))
	start := e.n
	if err := v.WriteEncoded(e); err != nil && e.err == nil {
		e.err = err
	}
	if e.err == nil && e.n-start != n {
		e.err = fmt.Errorf("module value %s wrote %d bytes, declared %d", v.ModuleType().Name, e.n-start, n)
	}
}

func writeID(e *Encoder, id ds.StreamID) { e.uvarint(id.Ms); e.uvarint(id.Seq) }

// writeStream encodes a stream. The layout predates packed stream nodes and
// does not depend on them: the entry count, then each entry's ID, item count
// and items, then the stream's IDs and counters and its groups.
func writeStream(e *Encoder, s *ds.Stream) {
	e.uvarint(uint64(s.Len()))
	s.Range(ds.StreamID{}, ds.MaxStreamID, false, func(id ds.StreamID, f ds.Fields) bool {
		writeID(e, id)
		e.uvarint(uint64(f.Len()))
		it := f.Iter()
		for b, ok := it.Next(); ok; b, ok = it.Next() {
			e.bytes(b)
		}
		return true
	})
	writeID(e, s.LastID)
	writeID(e, s.MaxDeletedID)
	e.uvarint(s.EntriesAdded)
	names := s.GroupNames()
	e.uvarint(uint64(len(names)))
	for _, n := range names {
		g := s.Groups[n]
		e.str(n)
		writeID(e, g.LastID)
		e.varint(g.EntriesRead)
		cn := g.ConsumerNames()
		e.uvarint(uint64(len(cn)))
		for _, c := range cn {
			con := g.Consumers[c]
			e.str(c)
			e.varint(con.SeenTime)
			e.varint(con.ActiveTime)
		}
		ids := g.PendingIDs()
		e.uvarint(uint64(len(ids)))
		for _, id := range ids {
			pe := g.PEL[id]
			writeID(e, id)
			e.str(pe.Consumer.Name)
			e.varint(pe.DeliveryTime)
			e.varint(pe.DeliveryCount)
		}
	}
}

func typeCode(v any) byte {
	switch x := v.(type) {
	case *ds.List:
		return tList
	case *ds.Set:
		return tSet
	case *ds.ZSet:
		return tZSet
	case *ds.Hash:
		return tHash
	case *ds.Stream:
		return tStream
	case ModuleValue:
		return x.ModuleType().Tag
	}
	return tString
}

// WriteAux writes an auxiliary record (e.g. function libraries).
func (e *Encoder) WriteAux(name string, data []byte) {
	e.byte1(opAux)
	e.str(name)
	e.bytes(data)
}

// Close writes the trailer and flushes.
func (e *Encoder) Close() error {
	e.byte1(opEOF)
	if e.err != nil {
		return e.err
	}
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], e.crc.Sum64())
	if e.blocks != nil {
		// The checksum follows the last block, uncompressed.
		if err := e.w.Flush(); err != nil {
			return err
		}
		return e.blocks.finish(b[:])
	}
	if _, err := e.w.Write(b[:]); err != nil {
		return err
	}
	return e.w.Flush()
}

// DumpVersion is embedded in DUMP payloads.
const DumpVersion = 1

// EncodeValue serialises a single value for DUMP: type+value, a 2 byte
// version and a CRC64 of everything before it. It returns nil when the value
// cannot be encoded (a module value whose WriteEncoded fails or disagrees
// with its EncodedSize); callers that can report that use DumpValue.
func EncodeValue(v any) []byte {
	p, _ := DumpValue(v)
	return p
}

// DumpValue is EncodeValue with the error: a module value is encoded straight
// into a buffer sized for it, with no intermediate copy, and a payload is
// returned only if it is complete and carries its checksum.
func DumpValue(v any) ([]byte, error) {
	var buf bytesBuffer
	if m, ok := v.(ModuleValue); ok {
		buf.b = make([]byte, 0, min(EncodedSize(m), 1<<40)+32)
	}
	if err := EncodeValueTo(&buf, v); err != nil {
		return nil, err
	}
	return buf.b, nil
}

// EncodeValueTo streams the DUMP payload of v to w, as EncodeValue returns
// it. Memory use is the bufio buffer plus whatever the value's WriteEncoded
// needs, so a large module value can go to a file or socket without a copy.
func EncodeValueTo(w io.Writer, v any) error {
	e := &Encoder{crc: crc64.New(crcTable), db: -1}
	e.w = bufio.NewWriter(w)
	writeValue(e, "", v, false)
	e.raw([]byte{DumpVersion, 0})
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], e.crc.Sum64())
	if e.err == nil {
		_, e.err = e.w.Write(b[:])
	}
	if e.err == nil {
		e.err = e.w.Flush()
	}
	return e.err
}

// DumpSize returns len(EncodeValue(v)) without building the payload, or the
// error that encoding v fails with.
func DumpSize(v any) (int64, error) {
	var c countWriter
	err := EncodeValueTo(&c, v)
	return c.n, err
}

// DecodeValue parses a DUMP payload. It returns ErrBadSnapshot when the
// payload is too short or its version or checksum is wrong, and
// ErrInvalidValue when the checksum is fine but the value is truncated,
// breaks an invariant of its type (see codec_validate.go), or is an empty
// list, set, zset or hash, which Redis's RESTORE also refuses.
func DecodeValue(p []byte) (any, error) {
	if len(p) < 11 {
		return nil, ErrBadSnapshot
	}
	body := p[:len(p)-8]
	if crc64.Checksum(body, crcTable) != binary.LittleEndian.Uint64(p[len(p)-8:]) {
		return nil, ErrBadSnapshot
	}
	if body[len(body)-2] != DumpVersion {
		return nil, ErrBadSnapshot
	}
	data := body[:len(body)-2]
	src := &bytesReader{b: data}
	br := &byteReader{r: bufio.NewReader(src), crc: crc64.New(crcTable), src: src}
	t := br.byte1()
	v := readValue(br, t)
	if br.err != nil || v == nil || emptyCollection(v) {
		return nil, ErrInvalidValue
	}
	return v, nil
}

type bytesBuffer struct{ b []byte }

func (w *bytesBuffer) Write(p []byte) (int, error) { w.b = append(w.b, p...); return len(p), nil }

type bytesReader struct {
	b []byte
	i int
}

func (r *bytesReader) Read(p []byte) (int, error) {
	if r.i >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.i:])
	r.i += n
	return n, nil
}

// ---- decoding ----

// Decoder reads a snapshot stream.
type Decoder struct {
	r   *bufio.Reader
	crc hash.Hash64
}

type byteReader struct {
	r   *bufio.Reader
	crc hash.Hash64
	err error
	// src is the in-memory payload behind r when decoding a DUMP, so declared
	// lengths can be checked against the bytes left; nil for streamed input.
	src *bytesReader
}

// readChunk bounds each allocation when reading a streamed length-prefixed
// value, so a forged length costs no more memory than the bytes that exist.
const readChunk = 1 << 20

// remaining reports the bytes left in an in-memory payload, or -1 when the
// input is a stream of unknown length.
func (b *byteReader) remaining() int64 {
	if b.src == nil {
		return -1
	}
	return int64(len(b.src.b)-b.src.i) + int64(b.r.Buffered())
}

// fits reports whether n more items of at least one byte each can still be
// present in the input, recording ErrBadSnapshot when they cannot.
func (b *byteReader) fits(n uint64) bool {
	if b.err != nil {
		return false
	}
	if r := b.remaining(); r >= 0 && n > uint64(r) {
		b.err = ErrBadSnapshot
		return false
	}
	return true
}

func (b *byteReader) ReadByte() (byte, error) {
	c, err := b.r.ReadByte()
	if err == nil {
		b.crc.Write([]byte{c})
	}
	return c, err
}

func (b *byteReader) read(n uint64) []byte { return b.readMax(n, 1<<32) }

// maxModulePayload bounds one module value's encoded size. It is far above
// the 4 GiB bound of other fields because a module value (a large Bloom
// filter, say) is one field. The decoder streams it, and checks the length
// against the payload when that is in memory (RESTORE).
const maxModulePayload = 1 << 40

// readMax reads an n-byte field, failing when n exceeds limit.
func (b *byteReader) readMax(n, limit uint64) []byte {
	if b.err != nil {
		return nil
	}
	if n > limit {
		b.err = errors.New("snapshot: length too large")
		return nil
	}
	if !b.fits(n) {
		return nil
	}
	// Grow in bounded chunks so a declared length the stream cannot satisfy
	// never turns into one large allocation.
	buf := make([]byte, 0, min(n, readChunk))
	for uint64(len(buf)) < n {
		k := min(n-uint64(len(buf)), readChunk)
		buf = slices.Grow(buf, int(k))
		chunk := buf[len(buf) : len(buf)+int(k)]
		if _, err := io.ReadFull(b.r, chunk); err != nil {
			b.err = err
			return nil
		}
		buf = buf[:len(buf)+int(k)]
	}
	b.crc.Write(buf)
	return buf
}

func (b *byteReader) byte1() byte {
	if b.err != nil {
		return 0
	}
	c, err := b.ReadByte()
	if err != nil {
		b.err = err
	}
	return c
}

func (b *byteReader) uvarint() uint64 {
	if b.err != nil {
		return 0
	}
	v, err := binary.ReadUvarint(b)
	if err != nil {
		b.err = err
	}
	return v
}

func (b *byteReader) varint() int64 {
	if b.err != nil {
		return 0
	}
	v, err := binary.ReadVarint(b)
	if err != nil {
		b.err = err
	}
	return v
}

func (b *byteReader) bytes() []byte { return b.read(b.uvarint()) }
func (b *byteReader) str() string   { return string(b.bytes()) }
func (b *byteReader) f64() float64 {
	buf := b.read(8)
	if buf == nil {
		return 0
	}
	return math.Float64frombits(binary.LittleEndian.Uint64(buf))
}
func (b *byteReader) id() ds.StreamID { return ds.StreamID{Ms: b.uvarint(), Seq: b.uvarint()} }

// ErrBadSnapshot reports a corrupt or foreign file.
var ErrBadSnapshot = errors.New("snapshot: bad format or checksum")

// LoadFunc receives each decoded key.
type LoadFunc func(db int, key string, value any, expireAt int64) error

// Decode reads a full snapshot (header included) from r, calling fn for every
// key. It verifies the trailing checksum.
func Decode(r *bufio.Reader, fn LoadFunc) error { return DecodeWithAux(r, fn, nil) }

// AuxFunc receives auxiliary records.
type AuxFunc func(name string, data []byte) error

// readHeader reads and checks the magic and version that start a snapshot.
// For a compressed snapshot it leaves br reading the decompressed record
// stream; the checksum that follows the last block is still read from the
// reader br started with.
func readHeader(br *byteReader) error {
	hdr := br.read(uint64(len(snapMagic) + 1))
	if br.err != nil {
		return br.err
	}
	if string(hdr[:len(snapMagic)]) != snapMagic {
		return ErrBadSnapshot
	}
	switch hdr[len(snapMagic)] {
	case snapVersion:
	case snapVersionCompressed:
		br.r = bufio.NewReaderSize(&blockReader{src: br.r}, 64*1024)
	default:
		return fmt.Errorf("snapshot: unsupported version %d", hdr[len(snapMagic)])
	}
	return nil
}

// ScanAux reads a snapshot from r up to its first key, calling aux for every
// auxiliary record on the way, so a caller can refuse a snapshot before it
// loads any of it. Records after a key are not reported, and the checksum is
// not verified.
func ScanAux(r *bufio.Reader, aux AuxFunc) error {
	br := &byteReader{r: r, crc: crc64.New(crcTable)}
	if err := readHeader(br); err != nil {
		return err
	}
	for {
		switch br.byte1() {
		case opSelectDB:
			br.uvarint()
		case opAux:
			name := br.str()
			data := br.bytes()
			if br.err != nil {
				return br.err
			}
			if err := aux(name, data); err != nil {
				return err
			}
		default:
			return br.err
		}
		if br.err != nil {
			return br.err
		}
	}
}

// DecodeWithAux is Decode with an auxiliary record callback.
func DecodeWithAux(r *bufio.Reader, fn LoadFunc, aux AuxFunc) error {
	br := &byteReader{r: r, crc: crc64.New(crcTable)}
	if err := readHeader(br); err != nil {
		return err
	}
	compressed := br.r != r
	db := 0
	for {
		op := br.byte1()
		if br.err != nil {
			return br.err
		}
		var expire int64
		switch op {
		case opEOF:
			sum := br.crc.Sum64()
			if compressed {
				if err := endOfBlocks(br.r); err != nil {
					return err
				}
			}
			var tail [8]byte
			if _, err := io.ReadFull(r, tail[:]); err != nil {
				return err
			}
			if binary.LittleEndian.Uint64(tail[:]) != sum {
				return ErrBadSnapshot
			}
			return nil
		case opSelectDB:
			db = int(br.uvarint())
			continue
		case opAux:
			name := br.str()
			data := br.bytes()
			if br.err != nil {
				return br.err
			}
			if aux != nil {
				if err := aux(name, data); err != nil {
					return err
				}
			}
			continue
		case opExpire:
			expire = br.varint()
			op = br.byte1()
		}
		key := br.str()
		v := readValue(br, op)
		if br.err != nil {
			return br.err
		}
		if v == nil {
			return ErrInvalidValue
		}
		if emptyCollection(v) {
			// Redis skips an empty key in an RDB file instead of failing
			// the whole load (RDB_LOAD_ERR_EMPTY_KEY); so does DistCache.
			continue
		}
		if err := fn(db, key, v, expire); err != nil {
			return err
		}
	}
}

// readValue decodes one value of type t. It returns nil, with br.err set,
// when the input ends early or the value fails validation (ErrInvalidValue):
// an unknown type, a NaN zset score, a duplicate set or zset member, a
// duplicate hash field or a negative field expiry, or a stream that fails
// validateStream.
func readValue(br *byteReader, t byte) any {
	switch t {
	case tString:
		return br.bytes()
	case tCompressedString:
		return readCompressed(br)
	case tList:
		l := ds.NewList()
		n := br.uvarint()
		for i := uint64(0); i < n && br.err == nil; i++ {
			l.PushBack(br.bytes())
		}
		return l
	case tSet:
		s := ds.NewSet()
		n := br.uvarint()
		for i := uint64(0); i < n && br.err == nil; i++ {
			m := br.str()
			if br.err == nil && !s.Add(m) {
				br.err = ErrInvalidValue
			}
		}
		return s
	case tZSet:
		z := ds.NewZSet()
		n := br.uvarint()
		for i := uint64(0); i < n && br.err == nil; i++ {
			m := br.str()
			score := br.f64()
			if br.err != nil {
				break
			}
			if math.IsNaN(score) {
				br.err = ErrInvalidValue
				break
			}
			if added, _ := z.Add(m, score); !added {
				br.err = ErrInvalidValue
			}
		}
		return z
	case tHash:
		h := ds.NewHash()
		n := br.uvarint()
		for i := uint64(0); i < n && br.err == nil; i++ {
			f := br.str()
			v := br.bytes()
			at := br.varint()
			if br.err != nil {
				break
			}
			before := h.RawLen()
			h.SetKeepTTL(f, v)
			if h.RawLen() == before || at < 0 {
				br.err = ErrInvalidValue
				break
			}
			if at != 0 {
				h.SetTTL(f, at)
			}
		}
		return h
	case tStream:
		if s := readStream(br); s != nil {
			return s
		}
		return nil
	}
	if mt := ModuleTypeByTag(t); mt != nil {
		return readModule(br, mt)
	}
	if br.err == nil {
		br.err = ErrInvalidValue
	}
	return nil
}

// readCompressed decodes a compressed string and checks that it decompresses
// to its declared length, so a corrupt or forged value is refused at load
// rather than when it is read. The declared length must be one the
// compressed bytes could produce, which bounds the check's allocation by the
// input actually read.
func readCompressed(br *byteReader) any {
	alg := compress.Algorithm(br.byte1())
	n := br.uvarint()
	data := br.bytes()
	if br.err != nil {
		return nil
	}
	if !alg.Valid() || n > math.MaxInt32 || !compress.PlausibleLen(len(data), int(n)) ||
		compress.Check(alg, data, int(n)) != nil {
		br.err = ErrInvalidValue
		return nil
	}
	return &Compressed{Data: data, Len: int(n), Algo: alg}
}

// readStream decodes a stream. Groups, consumers and PEL entries are first
// collected as decodedGroup values and checked by validateStream; only then
// are they added to the ds.Stream, so CreateGroup and Consumer only ever see
// unique names. It returns nil, with br.err set, on truncated or invalid
// input.
func readStream(br *byteReader) *ds.Stream {
	s := ds.NewStream()
	n := br.uvarint()
	var f [][]byte // reused: Append copies the bytes
	for i := uint64(0); i < n && br.err == nil; i++ {
		id := br.id()
		nf := br.uvarint()
		// The entries go into packed nodes as they are read, which needs
		// IDs above 0-0 and increasing and an even, non-zero field count,
		// so those are checked here rather than in validateStream.
		if nf > 1<<24 || nf == 0 || nf%2 != 0 || id.IsZero() || (i > 0 && id.Cmp(s.LastID) <= 0) {
			br.err = ErrInvalidValue
			return nil
		}
		if !br.fits(nf) {
			return nil
		}
		f = f[:0]
		for j := uint64(0); j < nf && br.err == nil; j++ {
			f = append(f, br.bytes())
		}
		if br.err != nil {
			return nil
		}
		s.Append(id, f)
	}
	s.LastID = br.id()
	s.MaxDeletedID = br.id()
	s.EntriesAdded = br.uvarint()
	ng := br.uvarint()
	var groups []decodedGroup
	for i := uint64(0); i < ng && br.err == nil; i++ {
		g := decodedGroup{name: br.str()}
		g.lastID = br.id()
		g.entriesRead = br.varint()
		nc := br.uvarint()
		for j := uint64(0); j < nc && br.err == nil; j++ {
			c := decodedConsumer{name: br.str()}
			c.seen = br.varint()
			c.active = br.varint()
			g.consumers = append(g.consumers, c)
		}
		np := br.uvarint()
		for j := uint64(0); j < np && br.err == nil; j++ {
			p := decodedPending{id: br.id()}
			p.consumer = br.str()
			p.deliveryTime = br.varint()
			p.deliveryCount = br.varint()
			g.pending = append(g.pending, p)
		}
		groups = append(groups, g)
	}
	if br.err != nil {
		return nil
	}
	if err := validateStream(s, groups); err != nil {
		br.err = err
		return nil
	}
	buildGroups(s, groups)
	return s
}

// moduleReader hands a module decoder the n bytes of its field, checksummed
// like the rest of the stream, and nothing past them.
type moduleReader struct {
	b    *byteReader
	left int64
	err  error // first read error: truncated or failing input
}

// Len reports how many more bytes of the field are known to be present: all
// of them for an in-memory DUMP payload, which fits was checked against, and
// 0 for a stream, whose declared length is only a claim. Decoders use it to
// decide whether a length they read may be allocated up front.
func (m *moduleReader) Len() int {
	if r := m.b.remaining(); r >= 0 {
		return int(min(m.left, r))
	}
	return 0
}

func (m *moduleReader) Read(p []byte) (int, error) {
	if m.left == 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > m.left {
		p = p[:m.left]
	}
	n, err := m.b.r.Read(p)
	m.b.crc.Write(p[:n])
	m.left -= int64(n)
	if err == io.EOF && m.left > 0 {
		err = io.ErrUnexpectedEOF
	}
	if err != nil && m.err == nil && m.left > 0 {
		m.err = err
	}
	return n, err
}

// readModule decodes one value of the module type mt: a length-prefixed
// field streamed to mt.Decode. It returns nil, with br.err set, on truncated
// input, when Decode rejects the payload or when Decode leaves part of it
// unread.
func readModule(br *byteReader, mt *ModuleType) any {
	n := br.uvarint()
	if br.err != nil {
		return nil
	}
	if n > maxModulePayload {
		br.err = errors.New("snapshot: length too large")
		return nil
	}
	if !br.fits(n) {
		return nil
	}
	mr := &moduleReader{b: br, left: int64(n)}
	v, err := mt.Decode(mr, int64(n))
	if err != nil && mr.err != nil {
		// Truncated or unreadable input, reported as the snapshot path
		// always has (io.ErrUnexpectedEOF), not as an invalid value.
		br.err = mr.err
		return nil
	}
	if err != nil || v == nil || v.ModuleType() != mt || mr.left != 0 {
		br.err = ErrInvalidValue
		return nil
	}
	return v
}
