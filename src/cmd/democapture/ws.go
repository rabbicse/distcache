// This file is a minimal WebSocket client (RFC 6455): the opening handshake
// and text frames, with no extensions and no TLS. It is just enough to talk
// to Chrome's DevTools endpoint on the loopback interface.
package main

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
)

// WebSocket opcodes used by the client.
const (
	opContinuation byte = 0x0
	opText         byte = 0x1
	opClose        byte = 0x8
	opPing         byte = 0x9
	opPong         byte = 0xA
)

// wsGUID is the constant the server mixes into Sec-WebSocket-Accept.
const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// encodeFrame builds one final, masked client frame. Client frames must be
// masked, so key is the 4-byte masking key.
func encodeFrame(opcode byte, payload []byte, key [4]byte) []byte {
	n := len(payload)
	frame := make([]byte, 0, n+14)
	frame = append(frame, 0x80|opcode)
	switch {
	case n <= 125:
		frame = append(frame, 0x80|byte(n))
	case n <= 0xFFFF:
		frame = append(frame, 0x80|126)
		frame = binary.BigEndian.AppendUint16(frame, uint16(n))
	default:
		frame = append(frame, 0x80|127)
		frame = binary.BigEndian.AppendUint64(frame, uint64(n))
	}
	frame = append(frame, key[:]...)
	for i, b := range payload {
		frame = append(frame, b^key[i%4])
	}
	return frame
}

// readFrame reads one frame from r and returns its opcode and unmasked
// payload. It does not report the FIN bit; wsConn.read uses readFrameFin to
// join fragments.
func readFrame(r io.Reader) (opcode byte, payload []byte, err error) {
	_, opcode, payload, err = readFrameFin(r)
	return opcode, payload, err
}

// readFrameFin is readFrame that also reports whether the frame is the last
// fragment of its message.
func readFrameFin(r io.Reader) (fin bool, opcode byte, payload []byte, err error) {
	var head [2]byte
	if _, err = io.ReadFull(r, head[:]); err != nil {
		return false, 0, nil, err
	}
	fin = head[0]&0x80 != 0
	opcode = head[0] & 0x0F
	masked := head[1]&0x80 != 0
	n := uint64(head[1] & 0x7F)
	switch n {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(r, b[:]); err != nil {
			return false, 0, nil, err
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(r, b[:]); err != nil {
			return false, 0, nil, err
		}
		n = binary.BigEndian.Uint64(b[:])
	}
	var key [4]byte
	if masked {
		if _, err = io.ReadFull(r, key[:]); err != nil {
			return false, 0, nil, err
		}
	}
	if n > 1<<28 {
		return false, 0, nil, fmt.Errorf("websocket frame of %d bytes is too large", n)
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(r, payload); err != nil {
		return false, 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= key[i%4]
		}
	}
	return fin, opcode, payload, nil
}

// wsConn is a client connection after the handshake. write is safe for
// concurrent use; read must be called from one goroutine.
type wsConn struct {
	conn net.Conn
	br   *bufio.Reader
	mu   sync.Mutex
}

// dialWS connects to a ws:// URL and completes the opening handshake.
func dialWS(rawURL string) (*wsConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "ws" {
		return nil, fmt.Errorf("unsupported websocket scheme %q", u.Scheme)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		return nil, err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		_ = conn.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(nonce[:])
	req := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		u.RequestURI(), u.Host, key)
	if _, err := io.WriteString(conn, req); err != nil {
		_ = conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	sum := sha1.Sum([]byte(key + wsGUID))
	if resp.StatusCode != http.StatusSwitchingProtocols ||
		resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(sum[:]) {
		_ = conn.Close()
		return nil, fmt.Errorf("websocket handshake failed: %s", resp.Status)
	}
	return &wsConn{conn: conn, br: br}, nil
}

// write sends one masked frame.
func (w *wsConn) write(opcode byte, payload []byte) error {
	var key [4]byte
	if _, err := rand.Read(key[:]); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err := w.conn.Write(encodeFrame(opcode, payload, key))
	return err
}

// read returns the next complete text message. It joins fragments, answers
// pings and reports a close frame as io.EOF.
func (w *wsConn) read() ([]byte, error) {
	var msg []byte
	for {
		fin, op, p, err := readFrameFin(w.br)
		if err != nil {
			return nil, err
		}
		switch op {
		case opPing:
			if err := w.write(opPong, p); err != nil {
				return nil, err
			}
		case opClose:
			return nil, io.EOF
		case opText, opContinuation:
			msg = append(msg, p...)
			if fin {
				return msg, nil
			}
		}
	}
}

// close closes the connection.
func (w *wsConn) close() error { return w.conn.Close() }
