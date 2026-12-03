// Tests for the minimal WebSocket client the capture tool uses to drive the
// browser over the DevTools protocol: client frames are masked and survive an
// encode/decode round trip at every payload-length encoding.

package main

import (
	"bytes"
	"testing"
)

// TestFrameRoundTrip checks that a masked client text frame decodes to the
// payload it was built from, across the three length encodings (7-bit,
// 16-bit and 64-bit) and the boundaries between them.
func TestFrameRoundTrip(t *testing.T) {
	key := [4]byte{0x12, 0x34, 0x56, 0x78}
	for _, n := range []int{0, 125, 126, 70000} {
		payload := make([]byte, n)
		for i := range payload {
			payload[i] = byte('a' + i%26)
		}
		frame := encodeFrame(opText, payload, key)
		if frame[1]&0x80 == 0 {
			t.Fatalf("len %d: client frame is not masked", n)
		}
		if n > 0 && bytes.Contains(frame, payload) {
			t.Fatalf("len %d: payload appears unmasked in the frame", n)
		}
		op, got, err := readFrame(bytes.NewReader(frame))
		if err != nil {
			t.Fatalf("len %d: %v", n, err)
		}
		if op != opText || !bytes.Equal(got, payload) {
			t.Fatalf("len %d: decoded opcode %d, %d bytes; payload differs", n, op, len(got))
		}
	}
}
