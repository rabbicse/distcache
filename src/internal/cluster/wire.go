// The bus wire format: frames and messages.
//
// A frame is
//
//	magic "DCBS" (4) | version (2) | type (2) | payload length (4) | payload
//
// all integers big endian, followed, on an authenticated connection, by a
// 32 byte HMAC-SHA256 that covers a per-direction sequence number, the header
// and the payload. A bad magic, version, type, length or MAC closes the
// connection.
//
// Every message payload starts with the sender's header (see header) and then
// carries a part that depends on the type.
//
// A PING, PONG or MEET may end in an extension block, after the gossip:
//
//	count (2) | count × ( type (2) | length (2) | data )
//
// Nodes that predate the block reject a payload with trailing bytes, so a
// node appends it only on a link whose peer has set mflagExt, which says the
// peer reads the block. Unknown extension types are skipped.

package cluster

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	frameMagic   = "DCBS"
	frameVersion = 1
	frameHeader  = 12
	macLen       = sha256.Size

	// MaxFrameSize is the largest payload a frame may carry; a PUBLISH
	// bigger than that is not sent.
	MaxFrameSize = 32 << 20
	// maxAuthPayload bounds the payload of a handshake frame.
	maxAuthPayload = 64
	// maxGossip bounds the gossip entries of one heartbeat; it is far above
	// what a sender emits.
	maxGossip = 4096
	// chunkSize is how much of a large payload is read before the memory for
	// the rest is committed: a peer must send what it claims.
	chunkSize = 64 << 10
)

// messageType identifies a bus message.
type messageType uint16

// The message types. The numbers are part of the wire format. The auth types
// carry the connection handshake and are not messages.
const (
	msgPing messageType = iota
	msgPong
	msgMeet
	msgFail
	msgPublish
	msgAuthRequest
	msgAuthAck
	msgUpdate
	msgMFStart
	msgPublishShard
	numMessageTypes
)

const (
	frameAuthHello     messageType = 100
	frameAuthChallenge messageType = 101
	frameAuthProof     messageType = 102
)

// typeNames are the names CLUSTER INFO prints for the message counters.
var typeNames = [numMessageTypes]string{
	"ping", "pong", "meet", "fail", "publish", "auth-req", "auth-ack",
	"update", "mfstart", "publishshard",
}

// Message flags (header.mflags).
const (
	// mflagPaused: the sender is a primary that has paused its writes for a
	// manual failover.
	mflagPaused = 1 << iota
	// mflagForceAck: voters grant the vote even though the primary is up.
	mflagForceAck
	// mflagExt: the sender reads the extension block of a heartbeat. Nodes
	// that predate it ignore the flag.
	mflagExt
)

// The extension types of the heartbeat extension block. The numbers are part
// of the wire format.
const (
	// extAltPort carries the sender's client port of the other kind than
	// header.port (2 bytes): its plain port when the bus is TLS, else its
	// TLS port; 0 when it has none. Redis's PING header carries the same
	// in pport.
	extAltPort uint16 = 1
)

// maxExtensions bounds the entries of an extension block.
const maxExtensions = 64

var (
	errBadMagic   = errors.New("cluster bus: bad magic")
	errBadVersion = errors.New("cluster bus: unsupported version")
	errTooLarge   = errors.New("cluster bus: frame too large")
	errBadMAC     = errors.New("cluster bus: bad frame authentication")
	errMalformed  = errors.New("cluster bus: malformed message")
)

// frameMAC returns the authenticator of a frame.
func frameMAC(key []byte, seq uint64, header, payload []byte) []byte {
	h := hmac.New(sha256.New, key)
	var s [8]byte
	binary.BigEndian.PutUint64(s[:], seq)
	h.Write(s[:])
	h.Write(header)
	h.Write(payload)
	return h.Sum(nil)
}

// appendFrame appends the frame of type t with payload to b (without MAC).
func appendFrame(b []byte, t messageType, payload []byte) []byte {
	b = append(b, frameMagic...)
	b = binary.BigEndian.AppendUint16(b, frameVersion)
	b = binary.BigEndian.AppendUint16(b, uint16(t))
	b = binary.BigEndian.AppendUint32(b, uint32(len(payload)))
	return append(b, payload...)
}

// readFrame reads one frame from r. If key is not nil the frame must carry a
// valid MAC for sequence number seq, which it then increments. limit bounds
// the payload size. The memory used grows only as fast as the peer sends.
func readFrame(r io.Reader, key []byte, seq *uint64, limit int) (messageType, []byte, error) {
	var h [frameHeader]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	if string(h[:4]) != frameMagic {
		return 0, nil, errBadMagic
	}
	if binary.BigEndian.Uint16(h[4:]) != frameVersion {
		return 0, nil, errBadVersion
	}
	t := messageType(binary.BigEndian.Uint16(h[6:]))
	n := binary.BigEndian.Uint32(h[8:])
	if uint64(n) > uint64(limit) {
		return 0, nil, errTooLarge
	}
	var payload []byte
	if n <= chunkSize {
		payload = make([]byte, n)
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	} else {
		var buf bytes.Buffer
		if _, err := io.CopyN(&buf, r, int64(n)); err != nil {
			return 0, nil, err
		}
		payload = buf.Bytes()
	}
	if key != nil {
		var mac [macLen]byte
		if _, err := io.ReadFull(r, mac[:]); err != nil {
			return 0, nil, err
		}
		want := frameMAC(key, *seq, h[:], payload)
		if !hmac.Equal(mac[:], want) {
			return 0, nil, errBadMAC
		}
		*seq++
	}
	return t, payload, nil
}

// header is the sender description that starts every message.
type header struct {
	sender       string
	shardID      string
	primary      string // "" for a primary
	flags        Flags
	mflags       uint8
	stateOK      bool
	currentEpoch uint64
	configEpoch  uint64
	replOffset   int64
	port         int
	busPort      int
	ip           string
	slots        slotBitmap
	// altPort is the sender's client port of the other kind (extAltPort).
	// It is sent and read only in a heartbeat's extension block.
	altPort int
}

// gossip is what a heartbeat says about a third node.
type gossip struct {
	id      string
	flags   Flags
	port    int
	busPort int
	ip      string
}

// message is a decoded bus message.
type message struct {
	typ messageType
	header
	gossip []gossip // ping, pong, meet
	// ext says a heartbeat carries (or is to carry) the extension block.
	ext bool
	// fail and update
	nodeID string
	// update
	updateEpoch uint64
	updateSlots slotBitmap
	// publish
	channel, body []byte
}

// writer builds a payload.
type writer struct{ b []byte }

func (w *writer) u8(v uint8)    { w.b = append(w.b, v) }
func (w *writer) u16(v uint16)  { w.b = binary.BigEndian.AppendUint16(w.b, v) }
func (w *writer) u32(v uint32)  { w.b = binary.BigEndian.AppendUint32(w.b, v) }
func (w *writer) u64(v uint64)  { w.b = binary.BigEndian.AppendUint64(w.b, v) }
func (w *writer) raw(p []byte)  { w.b = append(w.b, p...) }
func (w *writer) str8(s string) { w.u8(uint8(len(s))); w.b = append(w.b, s...) }

// id writes an ID as 40 bytes; the empty ID is forty zero bytes.
func (w *writer) id(s string) {
	if s == "" {
		w.b = append(w.b, make([]byte, idLen)...)
		return
	}
	w.b = append(w.b, s...)
}

// reader parses a payload; the first failure sticks and later reads return
// zero values.
type reader struct {
	b   []byte
	err error
}

// take returns the next n bytes.
func (r *reader) take(n int) []byte {
	if r.err != nil || n < 0 || n > len(r.b) {
		r.err = errMalformed
		return nil
	}
	p := r.b[:n:n]
	r.b = r.b[n:]
	return p
}

func (r *reader) u8() uint8 {
	if p := r.take(1); p != nil {
		return p[0]
	}
	return 0
}

func (r *reader) u16() uint16 {
	if p := r.take(2); p != nil {
		return binary.BigEndian.Uint16(p)
	}
	return 0
}

func (r *reader) u32() uint32 {
	if p := r.take(4); p != nil {
		return binary.BigEndian.Uint32(p)
	}
	return 0
}

func (r *reader) u64() uint64 {
	if p := r.take(8); p != nil {
		return binary.BigEndian.Uint64(p)
	}
	return 0
}

// id reads an ID; zero bytes mean empty if optional.
func (r *reader) id(optional bool) string {
	p := r.take(idLen)
	if p == nil {
		return ""
	}
	if optional && bytes.Count(p, []byte{0}) == idLen {
		return ""
	}
	s := string(p)
	if !validID(s) {
		r.err = errMalformed
		return ""
	}
	return s
}

// host reads a length-prefixed address, which must be valid.
func (r *reader) host() string {
	p := r.take(int(r.u8()))
	s := string(p)
	if !validHost(s) {
		r.err = errMalformed
		return ""
	}
	return s
}

// port reads a port number.
func (r *reader) port() int { return int(r.u16()) }

// extensions reads a heartbeat's extension block into m.
func (r *reader) extensions(m *message) {
	n := int(r.u16())
	if n > maxExtensions {
		r.err = errMalformed
		return
	}
	m.ext = true
	for range n {
		typ := r.u16()
		data := r.take(int(r.u16()))
		if r.err != nil {
			return
		}
		switch typ {
		case extAltPort:
			if len(data) != 2 {
				r.err = errMalformed
				return
			}
			m.altPort = int(binary.BigEndian.Uint16(data))
		}
	}
}

// encodeHeader writes h.
func (w *writer) header(h *header) {
	w.id(h.sender)
	w.id(h.shardID)
	w.id(h.primary)
	w.u16(uint16(h.flags &^ flagMeet))
	w.u8(h.mflags)
	if h.stateOK {
		w.u8(1)
	} else {
		w.u8(0)
	}
	w.u64(h.currentEpoch)
	w.u64(h.configEpoch)
	w.u64(uint64(h.replOffset))
	w.u16(uint16(h.port))
	w.u16(uint16(h.busPort))
	w.str8(h.ip)
	w.raw(h.slots[:])
}

// header reads a header.
func (r *reader) header(h *header) {
	h.sender = r.id(false)
	h.shardID = r.id(false)
	h.primary = r.id(true)
	h.flags = Flags(r.u16()) &^ flagMeet
	h.mflags = r.u8()
	h.stateOK = r.u8() == 1
	h.currentEpoch = r.u64()
	h.configEpoch = r.u64()
	h.replOffset = int64(r.u64())
	h.port = r.port()
	h.busPort = r.port()
	h.ip = r.host()
	copy(h.slots[:], r.take(len(h.slots)))
}

// encode returns the payload of m.
func (m *message) encode() ([]byte, error) {
	w := &writer{b: make([]byte, 0, 2400)}
	w.header(&m.header)
	switch m.typ {
	case msgPing, msgPong, msgMeet:
		w.u16(uint16(len(m.gossip)))
		for _, g := range m.gossip {
			w.id(g.id)
			w.u16(uint16(g.flags &^ flagMeet))
			w.u16(uint16(g.port))
			w.u16(uint16(g.busPort))
			w.str8(g.ip)
		}
		if m.ext {
			w.u16(1)
			w.u16(extAltPort)
			w.u16(2)
			w.u16(uint16(m.altPort))
		}
	case msgFail:
		w.id(m.nodeID)
	case msgUpdate:
		w.id(m.nodeID)
		w.u64(m.updateEpoch)
		w.raw(m.updateSlots[:])
	case msgPublish, msgPublishShard:
		if len(m.channel)+len(m.body)+8 > MaxFrameSize-len(w.b) {
			return nil, errTooLarge
		}
		w.u32(uint32(len(m.channel)))
		w.raw(m.channel)
		w.u32(uint32(len(m.body)))
		w.raw(m.body)
	case msgAuthRequest, msgAuthAck, msgMFStart:
	default:
		return nil, fmt.Errorf("cluster bus: cannot encode type %d", m.typ)
	}
	return w.b, nil
}

// decodeMessage parses the payload of a frame of type t. It never panics and
// allocates in proportion to the payload it is given.
func decodeMessage(t messageType, payload []byte) (*message, error) {
	if t >= numMessageTypes {
		return nil, errMalformed
	}
	r := &reader{b: payload}
	m := &message{typ: t}
	r.header(&m.header)
	switch t {
	case msgPing, msgPong, msgMeet:
		n := int(r.u16())
		if n > maxGossip {
			return nil, errMalformed
		}
		// Each entry is at least 47 bytes; do not trust n for allocation.
		m.gossip = make([]gossip, 0, min(n, len(r.b)/47))
		for range n {
			var g gossip
			g.id = r.id(false)
			g.flags = Flags(r.u16()) &^ flagMeet
			g.port = r.port()
			g.busPort = r.port()
			g.ip = r.host()
			if r.err != nil {
				break
			}
			m.gossip = append(m.gossip, g)
		}
		if r.err == nil && len(r.b) > 0 {
			r.extensions(m)
		}
	case msgFail:
		m.nodeID = r.id(false)
	case msgUpdate:
		m.nodeID = r.id(false)
		m.updateEpoch = r.u64()
		copy(m.updateSlots[:], r.take(len(m.updateSlots)))
	case msgPublish, msgPublishShard:
		m.channel = bytes.Clone(r.take(int(min(r.u32(), 1<<31-1))))
		m.body = bytes.Clone(r.take(int(min(r.u32(), 1<<31-1))))
	}
	if r.err != nil {
		return nil, r.err
	}
	if len(r.b) != 0 {
		return nil, errMalformed
	}
	return m, nil
}
