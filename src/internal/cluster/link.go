// Bus connections: the listener, outgoing links and their goroutines.

package cluster

import (
	"bufio"
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"time"
)

// errNoTLSConfig refuses an outgoing bus connection when tls-cluster is on
// but no TLS configuration is available.
var errNoTLSConfig = errors.New("cluster bus: no TLS configuration")

// maxQueuedBytes is how much a link may have queued for a peer that does not
// read before the link is dropped.
const maxQueuedBytes = 64 << 20

// link is one bus connection. Outgoing links (dialed by this node) carry our
// pings and every message we originate; the answers come back on them.
// Incoming links carry the peer's messages and our replies.
type link struct {
	c       *Cluster
	conn    net.Conn
	inbound bool
	created time.Time
	keys    *authKeys

	// node is the peer of an outgoing link; peerID the sender last heard on
	// an incoming one. Guarded by Cluster.mu.
	node   *node
	peerID string
	// peerExt says the peer set mflagExt in the last message it sent on
	// this link, so the heartbeats sent on it may carry the extension
	// block. Guarded by Cluster.mu.
	peerExt bool

	mu     sync.Mutex
	queue  [][]byte
	queued int
	closed bool
	wake   chan struct{}
	done   chan struct{}
}

// newLink returns a link over conn.
func (c *Cluster) newLink(conn net.Conn, inbound bool, keys *authKeys) *link {
	return &link{
		c: c, conn: conn, inbound: inbound, keys: keys, created: time.Now(),
		wake: make(chan struct{}, 1), done: make(chan struct{}),
	}
}

// send queues a frame without blocking. A peer that does not keep up loses
// its link.
func (l *link) send(frame []byte) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	if l.queued+len(frame) > maxQueuedBytes {
		l.mu.Unlock()
		l.c.linksOverflow.Add(1)
		l.close()
		return
	}
	l.queue = append(l.queue, frame)
	l.queued += len(frame)
	l.mu.Unlock()
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// close shuts the connection; it is safe to call more than once and with
// Cluster.mu held.
func (l *link) close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	close(l.done)
	l.mu.Unlock()
	_ = l.conn.Close() // best-effort: teardown
}

// queuedBytes returns the bytes waiting to be written.
func (l *link) queuedBytes() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.queued
}

// writeLoop writes queued frames, adding the MAC on authenticated links.
func (l *link) writeLoop() {
	defer l.c.wg.Done()
	w := bufio.NewWriterSize(l.conn, 16<<10)
	var seq uint64
	timeout := max(l.c.handshakeTimeout(), 2*time.Second)
	for {
		select {
		case <-l.done:
			return
		case <-l.wake:
		}
		l.mu.Lock()
		batch := l.queue
		l.queue = nil
		l.mu.Unlock()
		_ = l.conn.SetWriteDeadline(time.Now().Add(timeout))
		for _, f := range batch {
			if _, err := w.Write(f); err != nil {
				l.close()
				return
			}
			if l.keys != nil {
				mac := frameMAC(l.keys.send, seq, f[:frameHeader], f[frameHeader:])
				seq++
				if _, err := w.Write(mac); err != nil {
					l.close()
					return
				}
			}
		}
		if err := w.Flush(); err != nil {
			l.close()
			return
		}
		l.mu.Lock()
		for _, f := range batch {
			l.queued -= len(f)
		}
		l.mu.Unlock()
	}
}

// readLoop reads frames until the connection fails or a frame is bad, then
// drops the link. Called on the goroutine that owns the connection.
func (l *link) readLoop() {
	c := l.c
	defer c.dropLink(l)
	br := bufio.NewReaderSize(l.conn, 16<<10)
	var key []byte
	if l.keys != nil {
		key = l.keys.recv
	}
	var seq uint64
	for {
		t, payload, err := readFrame(br, key, &seq, MaxFrameSize)
		if err != nil {
			return
		}
		m, err := decodeMessage(t, payload)
		if err != nil {
			c.log.Debug("dropping bus connection", "peer", l.conn.RemoteAddr(), "err", err)
			return
		}
		c.handle(l, m)
	}
}

// dropLink forgets l after its connection ended.
func (c *Cluster) dropLink(l *link) {
	l.close()
	c.lock()
	delete(c.links, l)
	delete(c.conns, l.conn)
	if l.node != nil && l.node.link == l {
		l.node.link = nil
	}
	c.unlock()
}

// registerLinkLocked adds l to the table and starts its writer. It reports
// false, after closing l, if the cluster is closed.
func (c *Cluster) registerLinkLocked(l *link) bool {
	if c.closed {
		l.close()
		return false
	}
	c.links[l] = struct{}{}
	c.wg.Add(1)
	go l.writeLoop()
	return true
}

// acceptLoop accepts bus connections on ln until it is closed.
func (c *Cluster) acceptLoop(ln net.Listener) {
	defer c.wg.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-c.ctx.Done():
				return
			default:
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			c.log.Warn("cluster bus accept failed", "err", err)
			return
		}
		if f := c.cfg.ServerTLS; f != nil {
			// tls-cluster: the handshake runs on the first read of
			// serveInbound, under its handshake deadline.
			cfg := f()
			if cfg == nil {
				_ = conn.Close() // best-effort: no TLS configuration to accept with
				continue
			}
			conn = tls.Server(conn, cfg)
		}
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			_ = conn.Close() // best-effort: teardown
			return
		}
		c.conns[conn] = struct{}{}
		c.wg.Add(1)
		c.mu.Unlock()
		go c.serveInbound(conn)
	}
}

// serveInbound authenticates an incoming connection and reads from it.
func (c *Cluster) serveInbound(conn net.Conn) {
	defer c.wg.Done()
	_ = conn.SetDeadline(time.Now().Add(c.handshakeTimeout()))
	keys, err := serverHandshake(conn, c.password())
	if err != nil {
		c.log.Debug("bus handshake failed", "peer", conn.RemoteAddr(), "err", err)
		c.mu.Lock()
		delete(c.conns, conn)
		c.mu.Unlock()
		_ = conn.Close() // best-effort: rejected peer
		return
	}
	_ = conn.SetDeadline(time.Time{})
	l := c.newLink(conn, true, keys)
	c.mu.Lock()
	ok := c.registerLinkLocked(l)
	c.mu.Unlock()
	if !ok {
		return
	}
	l.readLoop()
}

// dialNode connects to n, which has n.dialing set, and starts its link. addr
// is the address n had when the attempt started.
func (c *Cluster) dialNode(n *node, addr string) {
	defer c.wg.Done()
	d := net.Dialer{Timeout: max(c.handshakeTimeout(), time.Second)}
	conn, err := d.DialContext(c.ctx, "tcp", addr)
	if err == nil && c.cfg.ClientTLS != nil {
		// tls-cluster: the handshake runs on the first write of
		// clientHandshake, under its handshake deadline.
		if cfg := c.cfg.ClientTLS(); cfg != nil {
			conn = tls.Client(conn, cfg)
		} else {
			_ = conn.Close() // best-effort: no TLS configuration to dial with
			conn, err = nil, errNoTLSConfig
		}
	}
	var keys *authKeys
	if err == nil {
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			_ = conn.Close() // best-effort: teardown
			return
		}
		c.conns[conn] = struct{}{}
		c.mu.Unlock()
		_ = conn.SetDeadline(time.Now().Add(c.handshakeTimeout()))
		keys, err = clientHandshake(conn, c.password())
		if err == nil {
			_ = conn.SetDeadline(time.Time{})
		}
	}
	c.lock()
	n.dialing = false
	now := time.Now()
	if err != nil {
		if conn != nil {
			delete(c.conns, conn)
			_ = conn.Close() // best-effort: failed handshake
		}
		if n.pingSent.IsZero() {
			n.pingSent = now
		}
		c.unlock()
		return
	}
	if c.closed || c.nodes[n.id] != n || n.link != nil || addr != nodeBusAddr(n) {
		delete(c.conns, conn)
		_ = conn.Close() // best-effort: no longer wanted
		c.unlock()
		return
	}
	l := c.newLink(conn, false, keys)
	l.node = n
	if !c.registerLinkLocked(l) {
		c.unlock()
		return
	}
	n.link = l
	if n.flags.Has(flagMeet) {
		c.pingLocked(n, msgMeet, now)
	} else {
		c.pingLocked(n, msgPing, now)
	}
	c.unlock()
	l.readLoop()
}

// nodeBusAddr returns the bus address of n.
func nodeBusAddr(n *node) string {
	return net.JoinHostPort(n.ip, itoa(n.busPort))
}
