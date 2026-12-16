package cluster

import (
	"bytes"
	"encoding/binary"
	"io"
	"reflect"
	"strings"
	"testing"
)

func sampleHeader() header {
	h := header{
		sender: strings.Repeat("a", idLen), shardID: strings.Repeat("b", idLen),
		primary: strings.Repeat("c", idLen), flags: FlagReplica | FlagNoFailover,
		mflags: mflagPaused, stateOK: true, currentEpoch: 7, configEpoch: 5,
		replOffset: 12345, port: 6379, busPort: 16379, ip: "10.0.0.1",
	}
	h.slots.set(0)
	h.slots.set(16383)
	return h
}

func TestMessageRoundTrip(t *testing.T) {
	var us slotBitmap
	us.set(42)
	msgs := []*message{
		{typ: msgPing, header: sampleHeader(), gossip: []gossip{
			{id: strings.Repeat("d", idLen), flags: FlagPrimary | FlagPFail, port: 1, busPort: 2, ip: "::1"},
			{id: strings.Repeat("e", idLen), flags: FlagReplica, port: 3, busPort: 4, ip: "host-1.example"},
		}},
		{typ: msgPong, header: sampleHeader()},
		{typ: msgMeet, header: sampleHeader()},
		{typ: msgFail, header: sampleHeader(), nodeID: strings.Repeat("f", idLen)},
		{typ: msgUpdate, header: sampleHeader(), nodeID: strings.Repeat("f", idLen), updateEpoch: 99, updateSlots: us},
		{typ: msgPublish, header: sampleHeader(), channel: []byte("ch"), body: []byte("payload\x00\xff")},
		{typ: msgPublishShard, header: sampleHeader(), channel: []byte{}, body: []byte{}},
		{typ: msgAuthRequest, header: sampleHeader()},
		{typ: msgAuthAck, header: sampleHeader()},
		{typ: msgMFStart, header: sampleHeader()},
	}
	for _, m := range msgs {
		payload, err := m.encode()
		if err != nil {
			t.Fatalf("%s: encode: %v", typeNames[m.typ], err)
		}
		got, err := decodeMessage(m.typ, payload)
		if err != nil {
			t.Fatalf("%s: decode: %v", typeNames[m.typ], err)
		}
		if len(m.gossip) == 0 {
			got.gossip = nil
		}
		if m.channel != nil && len(m.channel) == 0 {
			got.channel = []byte{}
		}
		if m.body != nil && len(m.body) == 0 {
			got.body = []byte{}
		}
		if !reflect.DeepEqual(got, m) {
			t.Errorf("%s: round trip differs:\n got %+v\nwant %+v", typeNames[m.typ], got, m)
		}
	}
}

func TestFrameErrors(t *testing.T) {
	good := appendFrame(nil, msgPong, mustEncode(t, &message{typ: msgPong, header: sampleHeader()}))
	var seq uint64
	if _, _, err := readFrame(bytes.NewReader(good), nil, &seq, MaxFrameSize); err != nil {
		t.Fatalf("good frame: %v", err)
	}

	mutate := func(f func(b []byte)) []byte {
		b := bytes.Clone(good)
		f(b)
		return b
	}
	cases := []struct {
		name string
		data []byte
		want error
	}{
		{"magic", mutate(func(b []byte) { b[0] = 'X' }), errBadMagic},
		{"version", mutate(func(b []byte) { b[5] = 9 }), errBadVersion},
		{"too large", mutate(func(b []byte) { binary.BigEndian.PutUint32(b[8:], MaxFrameSize+1) }), errTooLarge},
		{"truncated header", good[:5], io.ErrUnexpectedEOF},
		{"truncated payload", good[:len(good)-1], io.ErrUnexpectedEOF},
	}
	for _, tc := range cases {
		_, _, err := readFrame(bytes.NewReader(tc.data), nil, &seq, MaxFrameSize)
		if err != tc.want {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func mustEncode(t *testing.T, m *message) []byte {
	t.Helper()
	p, err := m.encode()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFrameMAC(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	payload := mustEncode(t, &message{typ: msgPing, header: sampleHeader()})
	frame := appendFrame(nil, msgPing, payload)
	wire := append(bytes.Clone(frame), frameMAC(key, 0, frame[:frameHeader], frame[frameHeader:])...)

	var seq uint64
	if _, _, err := readFrame(bytes.NewReader(wire), key, &seq, MaxFrameSize); err != nil || seq != 1 {
		t.Fatalf("valid MAC: err = %v, seq = %d", err, seq)
	}
	// Replayed with the wrong sequence number.
	if _, _, err := readFrame(bytes.NewReader(wire), key, &seq, MaxFrameSize); err != errBadMAC {
		t.Errorf("replay: err = %v, want bad MAC", err)
	}
	// A flipped payload bit.
	bad := bytes.Clone(wire)
	bad[frameHeader+3] ^= 1
	seq = 0
	if _, _, err := readFrame(bytes.NewReader(bad), key, &seq, MaxFrameSize); err != errBadMAC {
		t.Errorf("tampered: err = %v, want bad MAC", err)
	}
	// The wrong key.
	seq = 0
	if _, _, err := readFrame(bytes.NewReader(wire), []byte("another key"), &seq, MaxFrameSize); err != errBadMAC {
		t.Errorf("wrong key: err = %v, want bad MAC", err)
	}
}

// A frame that claims a 30 MiB payload and then ends costs no 30 MiB.
func TestFrameDeclaredSizeIsNotAllocated(t *testing.T) {
	hdr := appendFrame(nil, msgPublish, nil)
	binary.BigEndian.PutUint32(hdr[8:], 30<<20)
	if _, _, err := readFrame(bytes.NewReader(append(bytes.Clone(hdr), 1, 2, 3)), nil, nil, MaxFrameSize); err == nil {
		t.Fatal("expected an error")
	}
	var m runtimeMem
	m.measure(func() {
		_, _, _ = readFrame(bytes.NewReader(append(bytes.Clone(hdr), 1, 2, 3)), nil, nil, MaxFrameSize)
	})
	if m.bytes > 8<<20 {
		t.Errorf("reading a lying frame allocated %d bytes", m.bytes)
	}
}

func TestDecodeRejectsGarbage(t *testing.T) {
	good := mustEncode(t, &message{typ: msgPing, header: sampleHeader()})
	for n := 0; n < len(good); n += 37 {
		if _, err := decodeMessage(msgPing, good[:n]); err == nil {
			t.Errorf("a payload cut to %d bytes decoded", n)
		}
	}
	if _, err := decodeMessage(msgPing, append(bytes.Clone(good), 0)); err == nil {
		t.Error("trailing bytes accepted")
	}
	// A gossip count larger than the payload.
	big := bytes.Clone(good)
	binary.BigEndian.PutUint16(big[len(big)-2:], 4000)
	if _, err := decodeMessage(msgPing, big); err == nil {
		t.Error("gossip count beyond the payload accepted")
	}
	// A sender ID that is not hex.
	bad := bytes.Clone(good)
	bad[0] = '!'
	if _, err := decodeMessage(msgPing, bad); err == nil {
		t.Error("non-hex node ID accepted")
	}
	// A type outside the table.
	if _, err := decodeMessage(msgType(), nil); err == nil {
		t.Error("unknown type accepted")
	}
}

func msgType() messageType { return numMessageTypes + 3 }

// TestHeartbeatExtension checks the extension block: the other client port
// round-trips, a heartbeat without the block is byte for byte the format of
// nodes that predate it, unknown extensions are skipped and a malformed block
// is refused.
func TestHeartbeatExtension(t *testing.T) {
	h := sampleHeader()
	h.altPort = 6380
	for _, typ := range []messageType{msgPing, msgPong, msgMeet} {
		m := &message{typ: typ, header: h, ext: true}
		got, err := decodeMessage(typ, mustEncode(t, m))
		if err != nil {
			t.Fatalf("%s: decode: %v", typeNames[typ], err)
		}
		if !got.ext || got.altPort != 6380 {
			t.Errorf("%s: ext = %v, altPort = %d, want true, 6380", typeNames[typ], got.ext, got.altPort)
		}
	}

	old := mustEncode(t, &message{typ: msgPing, header: sampleHeader()})
	plain := mustEncode(t, &message{typ: msgPing, header: h})
	if !bytes.Equal(old, plain) {
		t.Error("a heartbeat without the extension block carries the other port")
	}
	if got, err := decodeMessage(msgPing, plain); err != nil || got.ext || got.altPort != 0 {
		t.Errorf("without the block: ext = %v, altPort = %d, err = %v", got.ext, got.altPort, err)
	}

	block := func(entries ...[]byte) []byte {
		b := binary.BigEndian.AppendUint16(bytes.Clone(old), uint16(len(entries)))
		for _, e := range entries {
			b = append(b, e...)
		}
		return b
	}
	entry := func(typ uint16, data ...byte) []byte {
		e := binary.BigEndian.AppendUint16(nil, typ)
		e = binary.BigEndian.AppendUint16(e, uint16(len(data)))
		return append(e, data...)
	}
	got, err := decodeMessage(msgPing, block(entry(999, 1, 2, 3), entry(extAltPort, 0x1a, 0x0b)))
	if err != nil || !got.ext || got.altPort != 0x1a0b {
		t.Errorf("unknown extension then the port: ext = %v, altPort = %d, err = %v", got.ext, got.altPort, err)
	}
	for name, p := range map[string][]byte{
		"short port":      block(entry(extAltPort, 1)),
		"truncated entry": block(entry(999, 1, 2, 3))[:len(old)+5],
		"missing entries": block(entry(extAltPort, 0, 1))[:len(old)+2],
		"odd byte":        append(bytes.Clone(old), 0),
	} {
		if _, err := decodeMessage(msgPing, p); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
}

func FuzzDecodeFrame(f *testing.F) {
	for _, m := range []*message{
		{typ: msgPing, header: sampleHeader(), gossip: []gossip{{id: strings.Repeat("d", idLen), flags: FlagPrimary, port: 1, busPort: 2, ip: "1.2.3.4"}}},
		{typ: msgFail, header: sampleHeader(), nodeID: strings.Repeat("f", idLen)},
		{typ: msgPublish, header: sampleHeader(), channel: []byte("c"), body: []byte("b")},
		{typ: msgUpdate, header: sampleHeader(), nodeID: strings.Repeat("f", idLen)},
	} {
		p, _ := m.encode()
		f.Add(appendFrame(nil, m.typ, p))
	}
	f.Add([]byte("DCBS"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		typ, payload, err := readFrame(bytes.NewReader(data), nil, nil, 1<<20)
		if err != nil {
			return
		}
		m, err := decodeMessage(typ, payload)
		if err != nil {
			return
		}
		// A message that decoded re-encodes to something that decodes to the
		// same message.
		p1, err := m.encode()
		if err != nil {
			t.Fatalf("re-encode: %v", err)
		}
		m2, err := decodeMessage(typ, p1)
		if err != nil {
			t.Fatalf("decode of re-encoded message: %v", err)
		}
		p2, err := m2.encode()
		if err != nil || !bytes.Equal(p1, p2) {
			t.Fatalf("re-encoding is not stable: %v", err)
		}
	})
}

func FuzzParseConfig(f *testing.F) {
	f.Add([]byte("07c37dfeb235213a872192d90877d0cd55635b91 127.0.0.1:30004@31004 myself,master - 0 0 1 connected 0-100 [5->-67ed2db8d677e59ec4a4cefb06858cf2a1a89fa1]\n" +
		"67ed2db8d677e59ec4a4cefb06858cf2a1a89fa1 127.0.0.1:30002@31002,,shard-id=e7d1eecce10fd6bb5eb35b9f99a514335d9ba9ca master - 0 0 2 connected 200-300\n" +
		"vars currentEpoch 2 lastVoteEpoch 0\n"))
	f.Add([]byte("vars"))
	f.Fuzz(func(t *testing.T, data []byte) {
		c := &Cluster{nodes: map[string]*node{}}
		_ = c.parseConfig(data) // must not panic
	})
}
