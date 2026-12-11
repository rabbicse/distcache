// The connection handshake that proves both ends know requirepass.
//
// The dialing end sends HELLO with a random nonce, the accepting end answers
// with its own nonce, the dialer sends HMAC(password, "client", both nonces)
// and only if that is right does the acceptor answer with
// HMAC(password, "server", both nonces). An acceptor therefore reveals
// nothing to a peer that does not know the password, and each end has proved
// itself before any message is read. Every later frame in each direction
// carries a MAC under a key derived from the password and both nonces, and a
// sequence number, so frames cannot be replayed, dropped or reordered.

package cluster

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"time"
)

const nonceLen = 32

var errAuthFailed = errors.New("cluster bus: authentication failed")

// authKeys holds the per-direction MAC keys of an authenticated connection.
type authKeys struct {
	send, recv []byte
}

// derive returns HMAC-SHA256(password, label || a || b).
func derive(password, label string, a, b []byte) []byte {
	h := hmac.New(sha256.New, []byte(password))
	h.Write([]byte(label))
	h.Write(a)
	h.Write(b)
	return h.Sum(nil)
}

// writeAuthFrame writes a handshake frame.
func writeAuthFrame(w io.Writer, t messageType, payload []byte) error {
	_, err := w.Write(appendFrame(nil, t, payload))
	return err
}

// readAuthFrame reads a handshake frame of type want.
func readAuthFrame(r io.Reader, want messageType, size int) ([]byte, error) {
	t, p, err := readFrame(r, nil, nil, maxAuthPayload)
	if err != nil {
		return nil, err
	}
	if t != want || len(p) != size {
		return nil, errAuthFailed
	}
	return p, nil
}

// clientHandshake runs the dialing end of the handshake on conn. It returns
// nil keys if password is empty, in which case nothing is exchanged.
func clientHandshake(conn net.Conn, password string) (*authKeys, error) {
	if password == "" {
		return nil, nil
	}
	nc := make([]byte, nonceLen)
	if _, err := rand.Read(nc); err != nil {
		return nil, err
	}
	if err := writeAuthFrame(conn, frameAuthHello, nc); err != nil {
		return nil, err
	}
	ns, err := readAuthFrame(conn, frameAuthChallenge, nonceLen)
	if err != nil {
		return nil, err
	}
	if err := writeAuthFrame(conn, frameAuthProof, derive(password, "distcache-bus client", nc, ns)); err != nil {
		return nil, err
	}
	proof, err := readAuthFrame(conn, frameAuthProof, macLen)
	if err != nil {
		return nil, err
	}
	if !hmac.Equal(proof, derive(password, "distcache-bus server", nc, ns)) {
		return nil, errAuthFailed
	}
	return &authKeys{
		send: derive(password, "distcache-bus c2s", nc, ns),
		recv: derive(password, "distcache-bus s2c", nc, ns),
	}, nil
}

// serverHandshake runs the accepting end of the handshake. With an empty
// password it reads nothing and returns nil keys; a peer that then sends a
// HELLO fails to decode as a message and is dropped.
func serverHandshake(conn net.Conn, password string) (*authKeys, error) {
	if password == "" {
		return nil, nil
	}
	nc, err := readAuthFrame(conn, frameAuthHello, nonceLen)
	if err != nil {
		return nil, err
	}
	ns := make([]byte, nonceLen)
	if _, err := rand.Read(ns); err != nil {
		return nil, err
	}
	if err := writeAuthFrame(conn, frameAuthChallenge, ns); err != nil {
		return nil, err
	}
	proof, err := readAuthFrame(conn, frameAuthProof, macLen)
	if err != nil {
		return nil, err
	}
	if !hmac.Equal(proof, derive(password, "distcache-bus client", nc, ns)) {
		return nil, errAuthFailed
	}
	if err := writeAuthFrame(conn, frameAuthProof, derive(password, "distcache-bus server", nc, ns)); err != nil {
		return nil, err
	}
	return &authKeys{
		send: derive(password, "distcache-bus s2c", nc, ns),
		recv: derive(password, "distcache-bus c2s", nc, ns),
	}, nil
}

// password returns the current requirepass.
func (c *Cluster) password() string {
	if c.cfg.Password == nil {
		return ""
	}
	return c.cfg.Password()
}

// handshakeTimeout bounds the time a new connection has to authenticate.
func (c *Cluster) handshakeTimeout() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return max(c.nodeTimeout, c.timing.MinHandshakeTimeout)
}
