// Package gpuproto is the wire format between the DistCache server and the
// distcache-gpu helper process, which talk over a unix socket. It is the one
// definition of the frames both sides use, plus pure-Go reference copies of
// the vector set distances (dist.go) so the helper, a separate module that
// cannot import the server's internal packages, computes identical results.
//
// A frame is little-endian: uint32 bodyLen | uint8 kind | uint64 reqID | body.
// Decoders never panic on hostile input: every length is checked against the
// bytes that remain before anything is allocated.
package gpuproto

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

// ProtoVersion is the protocol version exchanged in Hello and HelloAck.
const ProtoVersion uint16 = 1

// MaxFrame is the largest accepted frame body in bytes.
const MaxFrame = 64 << 20

// headerLen is the size of the frame header: bodyLen, kind and reqID.
const headerLen = 4 + 1 + 8

// Kind identifies the message carried by a frame.
type Kind uint8

// Frame kinds.
const (
	KindHello Kind = iota + 1
	KindHelloAck
	KindMirrorCreate
	KindMirrorAck
	KindMirrorPut
	KindMirrorFree
	KindMirrorDrop
	KindSearch
	KindResults
	KindError
	KindStats
	KindStatsReply
)

// Quant is the storage format of a mirror's vectors.
type Quant uint8

// Quantization formats.
const (
	// QuantF32 stores each component as a little-endian float32.
	QuantF32 Quant = 0
	// QuantQ8 stores each component as an int8 with one float32 range per vector.
	QuantQ8 Quant = 1
)

// Error codes carried by Error.
const (
	// ErrNoMirror means the named mirror does not exist.
	ErrNoMirror uint16 = 1
	// ErrBusy means the helper cannot take the request now.
	ErrBusy uint16 = 2
	// ErrInternal means the helper failed unexpectedly.
	ErrInternal uint16 = 3
)

// ErrShort is returned when a body ends before its fields do.
var ErrShort = errors.New("gpuproto: short body")

// ErrTrailing is returned when a body has bytes left after its fields.
var ErrTrailing = errors.New("gpuproto: trailing bytes")

// ErrBadValue is returned when a field holds an impossible value.
var ErrBadValue = errors.New("gpuproto: bad value")

// Message is a frame body that can encode and decode itself.
type Message interface {
	// AppendTo appends the encoded body to b and returns the result.
	AppendTo(b []byte) []byte
	// Decode replaces the message with the one encoded in body.
	Decode(body []byte) error
}

// NewMessage returns an empty message of the given kind.
func NewMessage(k Kind) (Message, error) {
	switch k {
	case KindHello:
		return new(Hello), nil
	case KindHelloAck:
		return new(HelloAck), nil
	case KindMirrorCreate:
		return new(MirrorCreate), nil
	case KindMirrorAck:
		return new(MirrorAck), nil
	case KindMirrorPut:
		return new(MirrorPut), nil
	case KindMirrorFree:
		return new(MirrorFree), nil
	case KindMirrorDrop:
		return new(MirrorDrop), nil
	case KindSearch:
		return new(Search), nil
	case KindResults:
		return new(Results), nil
	case KindError:
		return new(Error), nil
	case KindStats:
		return new(Stats), nil
	case KindStatsReply:
		return new(StatsReply), nil
	}
	return nil, fmt.Errorf("gpuproto: unknown kind %d", k)
}

// AppendFrame appends a complete frame carrying msg to b.
func AppendFrame(b []byte, kind Kind, reqID uint64, msg interface{ AppendTo([]byte) []byte }) []byte {
	start := len(b)
	b = append(b, 0, 0, 0, 0, byte(kind))
	b = binary.LittleEndian.AppendUint64(b, reqID)
	b = msg.AppendTo(b)
	binary.LittleEndian.PutUint32(b[start:], uint32(len(b)-start-headerLen))
	return b
}

// ReadFrame reads one frame. The body is read into buf when it is large
// enough, else into a new slice, so it is valid only until buf is reused.
func ReadFrame(r *bufio.Reader, buf []byte) (kind Kind, reqID uint64, body []byte, err error) {
	var h [headerLen]byte
	if _, err = io.ReadFull(r, h[:]); err != nil {
		return 0, 0, nil, err
	}
	n := binary.LittleEndian.Uint32(h[:4])
	kind = Kind(h[4])
	reqID = binary.LittleEndian.Uint64(h[5:])
	if n > MaxFrame {
		return 0, 0, nil, fmt.Errorf("gpuproto: frame body %d exceeds %d", n, MaxFrame)
	}
	if kind < KindHello || kind > KindStatsReply {
		return 0, 0, nil, fmt.Errorf("gpuproto: unknown kind %d", kind)
	}
	if uint32(cap(buf)) >= n {
		body = buf[:n]
	} else {
		body = make([]byte, n)
	}
	if _, err = io.ReadFull(r, body); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return 0, 0, nil, err
	}
	return kind, reqID, body, nil
}

// dec reads fields from a body, remembering the first error.
type dec struct {
	b   []byte
	err error
}

// take returns the next n bytes, or nil and records ErrShort.
func (d *dec) take(n int) []byte {
	if d.err != nil {
		return nil
	}
	if n < 0 || n > len(d.b) {
		d.err = ErrShort
		return nil
	}
	p := d.b[:n:n]
	d.b = d.b[n:]
	return p
}

// u8 reads one byte.
func (d *dec) u8() uint8 {
	if p := d.take(1); p != nil {
		return p[0]
	}
	return 0
}

// u16 reads a little-endian uint16.
func (d *dec) u16() uint16 {
	if p := d.take(2); p != nil {
		return binary.LittleEndian.Uint16(p)
	}
	return 0
}

// u32 reads a little-endian uint32.
func (d *dec) u32() uint32 {
	if p := d.take(4); p != nil {
		return binary.LittleEndian.Uint32(p)
	}
	return 0
}

// u64 reads a little-endian uint64.
func (d *dec) u64() uint64 {
	if p := d.take(8); p != nil {
		return binary.LittleEndian.Uint64(p)
	}
	return 0
}

// f32 reads a little-endian float32.
func (d *dec) f32() float32 { return math.Float32frombits(d.u32()) }

// boolean reads a byte that must be 0 or 1.
func (d *dec) boolean() bool {
	v := d.u8()
	if v > 1 && d.err == nil {
		d.err = ErrBadValue
	}
	return v == 1
}

// count reads a uint32 element count and checks that count*size bytes remain.
func (d *dec) count(size int) int {
	n := d.u32()
	if d.err != nil {
		return 0
	}
	if uint64(n)*uint64(size) > uint64(len(d.b)) {
		d.err = ErrShort
		return 0
	}
	return int(n)
}

// bytes reads a length-prefixed byte string into a fresh slice.
func (d *dec) bytes() []byte {
	n := d.count(1)
	p := d.take(n)
	if p == nil {
		return nil
	}
	return append([]byte(nil), p...)
}

// str reads a length-prefixed string.
func (d *dec) str() string { return string(d.bytes()) }

// u32s reads a counted list of uint32.
func (d *dec) u32s() []uint32 {
	n := d.count(4)
	if n == 0 {
		return nil
	}
	out := make([]uint32, n)
	for i := range out {
		out[i] = d.u32()
	}
	return out
}

// f32s reads a counted list of float32.
func (d *dec) f32s() []float32 {
	n := d.count(4)
	if n == 0 {
		return nil
	}
	out := make([]float32, n)
	for i := range out {
		out[i] = d.f32()
	}
	return out
}

// finish returns the first error, or ErrTrailing if bytes are left over.
func (d *dec) finish() error {
	if d.err != nil {
		return d.err
	}
	if len(d.b) != 0 {
		return ErrTrailing
	}
	return nil
}

// appendBytes appends a length-prefixed byte string.
func appendBytes(b, p []byte) []byte {
	b = binary.LittleEndian.AppendUint32(b, uint32(len(p)))
	return append(b, p...)
}

// appendU32s appends a counted list of uint32.
func appendU32s(b []byte, v []uint32) []byte {
	b = binary.LittleEndian.AppendUint32(b, uint32(len(v)))
	for _, x := range v {
		b = binary.LittleEndian.AppendUint32(b, x)
	}
	return b
}

// appendF32s appends a counted list of float32.
func appendF32s(b []byte, v []float32) []byte {
	b = binary.LittleEndian.AppendUint32(b, uint32(len(v)))
	for _, x := range v {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(x))
	}
	return b
}

// appendBool appends a boolean as one byte.
func appendBool(b []byte, v bool) []byte {
	if v {
		return append(b, 1)
	}
	return append(b, 0)
}

// Hello opens a connection: the server's protocol version and run id.
type Hello struct {
	Proto uint16
	RunID [16]byte
}

// AppendTo implements Message.
func (m *Hello) AppendTo(b []byte) []byte {
	b = binary.LittleEndian.AppendUint16(b, m.Proto)
	return append(b, m.RunID[:]...)
}

// Decode implements Message.
func (m *Hello) Decode(body []byte) error {
	d := dec{b: body}
	*m = Hello{Proto: d.u16()}
	copy(m.RunID[:], d.take(16))
	return d.finish()
}

// HelloAck is the helper's reply to Hello, describing its device and memory.
type HelloAck struct {
	Proto    uint16
	Device   string
	CC       uint16
	MemTotal uint64
	MemLimit uint64
	MemUsed  uint64
}

// AppendTo implements Message.
func (m *HelloAck) AppendTo(b []byte) []byte {
	b = binary.LittleEndian.AppendUint16(b, m.Proto)
	b = appendBytes(b, []byte(m.Device))
	b = binary.LittleEndian.AppendUint16(b, m.CC)
	b = binary.LittleEndian.AppendUint64(b, m.MemTotal)
	b = binary.LittleEndian.AppendUint64(b, m.MemLimit)
	return binary.LittleEndian.AppendUint64(b, m.MemUsed)
}

// Decode implements Message.
func (m *HelloAck) Decode(body []byte) error {
	d := dec{b: body}
	*m = HelloAck{Proto: d.u16(), Device: d.str(), CC: d.u16(), MemTotal: d.u64(), MemLimit: d.u64(), MemUsed: d.u64()}
	return d.finish()
}

// MirrorCreate asks the helper to allocate a mirror of one vector set.
type MirrorCreate struct {
	Mirror   uint64
	Quant    Quant
	Dim      uint32
	Capacity uint32
}

// AppendTo implements Message.
func (m *MirrorCreate) AppendTo(b []byte) []byte {
	b = binary.LittleEndian.AppendUint64(b, m.Mirror)
	b = append(b, byte(m.Quant))
	b = binary.LittleEndian.AppendUint32(b, m.Dim)
	return binary.LittleEndian.AppendUint32(b, m.Capacity)
}

// Decode implements Message.
func (m *MirrorCreate) Decode(body []byte) error {
	d := dec{b: body}
	*m = MirrorCreate{Mirror: d.u64(), Quant: Quant(d.u8()), Dim: d.u32(), Capacity: d.u32()}
	if d.err == nil && m.Quant > QuantQ8 {
		d.err = ErrBadValue
	}
	return d.finish()
}

// MirrorAck reports whether a mirror was created.
type MirrorAck struct {
	Mirror uint64
	OK     bool
	Reason string
}

// AppendTo implements Message.
func (m *MirrorAck) AppendTo(b []byte) []byte {
	b = binary.LittleEndian.AppendUint64(b, m.Mirror)
	b = appendBool(b, m.OK)
	return appendBytes(b, []byte(m.Reason))
}

// Decode implements Message.
func (m *MirrorAck) Decode(body []byte) error {
	d := dec{b: body}
	*m = MirrorAck{Mirror: d.u64(), OK: d.boolean(), Reason: d.str()}
	return d.finish()
}

// MirrorPut writes vectors into explicit slots of a mirror. Upload chunks are
// consecutive slots and drained changes are scattered, so slots are always
// listed. Len(Live) equals len(Slots); Vecs holds len(Slots) vectors back to
// back; Ranges holds one range per slot and is present only for Q8.
type MirrorPut struct {
	Mirror uint64
	Slots  []uint32
	Live   []bool
	Vecs   []byte
	Ranges []float32
}

// AppendTo implements Message.
func (m *MirrorPut) AppendTo(b []byte) []byte {
	b = binary.LittleEndian.AppendUint64(b, m.Mirror)
	b = appendU32s(b, m.Slots)
	for _, l := range m.Live {
		b = appendBool(b, l)
	}
	b = appendBytes(b, m.Vecs)
	return appendF32s(b, m.Ranges)
}

// Decode implements Message. It requires one Live flag per slot.
func (m *MirrorPut) Decode(body []byte) error {
	d := dec{b: body}
	*m = MirrorPut{Mirror: d.u64(), Slots: d.u32s()}
	if n := len(m.Slots); n > 0 && d.err == nil {
		m.Live = make([]bool, n)
		for i := range m.Live {
			m.Live[i] = d.boolean()
		}
	}
	m.Vecs = d.bytes()
	m.Ranges = d.f32s()
	return d.finish()
}

// MirrorFree marks slots of a mirror as free.
type MirrorFree struct {
	Mirror uint64
	Slots  []uint32
}

// AppendTo implements Message.
func (m *MirrorFree) AppendTo(b []byte) []byte {
	b = binary.LittleEndian.AppendUint64(b, m.Mirror)
	return appendU32s(b, m.Slots)
}

// Decode implements Message.
func (m *MirrorFree) Decode(body []byte) error {
	d := dec{b: body}
	*m = MirrorFree{Mirror: d.u64(), Slots: d.u32s()}
	return d.finish()
}

// MirrorDrop releases a mirror.
type MirrorDrop struct {
	Mirror uint64
}

// AppendTo implements Message.
func (m *MirrorDrop) AppendTo(b []byte) []byte {
	return binary.LittleEndian.AppendUint64(b, m.Mirror)
}

// Decode implements Message.
func (m *MirrorDrop) Decode(body []byte) error {
	d := dec{b: body}
	*m = MirrorDrop{Mirror: d.u64()}
	return d.finish()
}

// Search asks for the K nearest slots to Query. Query is the quantized vector
// (Q8 bytes, or little-endian float32 components); QRange is its Q8 range.
type Search struct {
	Mirror uint64
	K      uint32
	Query  []byte
	QRange float32
}

// AppendTo implements Message.
func (m *Search) AppendTo(b []byte) []byte {
	b = binary.LittleEndian.AppendUint64(b, m.Mirror)
	b = binary.LittleEndian.AppendUint32(b, m.K)
	b = appendBytes(b, m.Query)
	return binary.LittleEndian.AppendUint32(b, math.Float32bits(m.QRange))
}

// Decode implements Message.
func (m *Search) Decode(body []byte) error {
	d := dec{b: body}
	*m = Search{Mirror: d.u64(), K: d.u32(), Query: d.bytes(), QRange: d.f32()}
	return d.finish()
}

// Results answers a Search with slots and distances, nearest first.
type Results struct {
	Slots []uint32
	Dists []float32
}

// AppendTo implements Message.
func (m *Results) AppendTo(b []byte) []byte {
	b = appendU32s(b, m.Slots)
	return appendF32s(b, m.Dists)
}

// Decode implements Message.
func (m *Results) Decode(body []byte) error {
	d := dec{b: body}
	*m = Results{Slots: d.u32s(), Dists: d.f32s()}
	if d.err == nil && len(m.Slots) != len(m.Dists) {
		d.err = ErrBadValue
	}
	return d.finish()
}

// Error reports a failed request.
type Error struct {
	Code uint16
	Text string
}

// AppendTo implements Message.
func (m *Error) AppendTo(b []byte) []byte {
	b = binary.LittleEndian.AppendUint16(b, m.Code)
	return appendBytes(b, []byte(m.Text))
}

// Decode implements Message.
func (m *Error) Decode(body []byte) error {
	d := dec{b: body}
	*m = Error{Code: d.u16(), Text: d.str()}
	return d.finish()
}

// Stats asks the helper for its counters. It has no fields.
type Stats struct{}

// AppendTo implements Message.
func (m *Stats) AppendTo(b []byte) []byte { return b }

// Decode implements Message.
func (m *Stats) Decode(body []byte) error {
	d := dec{b: body}
	return d.finish()
}

// StatsReply carries the helper's counters.
type StatsReply struct {
	Mirrors  uint32
	MemUsed  uint64
	Batches  uint64
	Queries  uint64
	GPUNanos uint64
}

// AppendTo implements Message.
func (m *StatsReply) AppendTo(b []byte) []byte {
	b = binary.LittleEndian.AppendUint32(b, m.Mirrors)
	b = binary.LittleEndian.AppendUint64(b, m.MemUsed)
	b = binary.LittleEndian.AppendUint64(b, m.Batches)
	b = binary.LittleEndian.AppendUint64(b, m.Queries)
	return binary.LittleEndian.AppendUint64(b, m.GPUNanos)
}

// Decode implements Message.
func (m *StatsReply) Decode(body []byte) error {
	d := dec{b: body}
	*m = StatsReply{Mirrors: d.u32(), MemUsed: d.u64(), Batches: d.u64(), Queries: d.u64(), GPUNanos: d.u64()}
	return d.finish()
}
