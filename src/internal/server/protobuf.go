// The protobuf port (protobuf-port): a second listener whose clients send and
// receive the messages of proto/distcache.proto instead of RESP.

package server

import (
	"fmt"
	"net"

	"github.com/rabbicse/distcache/src/internal/pbwire"
	"github.com/rabbicse/distcache/src/internal/resp"
)

// Everything is translated at the edge of the connection: requests become RESP
// before the client's reader sees them, and the RESP replies become protobuf
// on their way to the socket. A protobuf client is therefore an ordinary
// Client, accepted by the same loop and served by the same code, so
// authentication, ACLs, protected mode, maxclients, the limits and the rest
// apply to it without a second copy, and the RESP port pays nothing.

// errProtobufReplication refuses SYNC and PSYNC: the replication stream that
// follows them is not made of replies.
const errProtobufReplication = "ERR SYNC and PSYNC are not available on the protobuf port"

// listenProtobuf opens the protobuf port on every bind address and returns
// lns with its listeners added; with the port off it returns lns. On failure
// it closes lns.
func (s *Server) listenProtobuf(lns []net.Listener) ([]net.Listener, error) {
	if s.cfg.ProtobufPort == 0 {
		return lns, nil
	}
	added, err := s.listenPort(s.cfg.ProtobufPort)
	if err != nil {
		for _, l := range lns {
			_ = l.Close() // best-effort: cleanup after failure
		}
		return nil, fmt.Errorf("protobuf-port %d: %w", s.cfg.ProtobufPort, err)
	}
	for _, l := range added {
		lns = append(lns, protoListener{Listener: l, s: s})
		s.log.Info("accepting protobuf connections", "addr", l.Addr().String())
	}
	return lns, nil
}

// protoListener accepts connections that speak protobuf.
type protoListener struct {
	net.Listener
	s *Server
}

// Accept waits for the next connection and wraps it.
func (l protoListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	p := &protoConn{Conn: conn, s: l.s}
	p.replies = pbwire.NewReplyWriter(writerFunc(p.writeWire), p.overLimit)
	return p, nil
}

// protoConn is a connection of the protobuf port. Write takes RESP and sends
// protobuf. Read is the socket's: requests are translated above it, between
// the client's socket source and its RESP reader (see bind). Addresses,
// deadlines and Close are those of the socket.
//
// Write is used only under the client's write mutex.
type protoConn struct {
	net.Conn
	s       *Server
	replies *pbwire.ReplyWriter
	// client is set by bind. It is nil while the connection is only being
	// turned away.
	client *Client
}

// bind ties the connection to the client created for it and makes the
// client's RESP reader read translated requests. It is called before the
// client is served.
//
// The translator sits above the client's socket source, not below it, because
// the server reads ahead on that source while a command blocks or an AUTH is
// paced. What is read ahead stays protobuf, and is decoded and held to the
// limits only when its turn comes, with the client authenticated or not as it
// then is.
func (p *protoConn) bind(c *Client) {
	p.client = c
	maxBulk := c.reader.MaxBulkLen
	c.reader = resp.NewReader(pbwire.NewRequestReader(c.in, p.limits), clientReadBuffer)
	c.reader.MaxBulkLen = maxBulk
	c.writer.Out = p
}

// Write implements net.Conn.
func (p *protoConn) Write(b []byte) (int, error) { return p.replies.Write(b) }

// writeWire writes protobuf to the socket. A large write counts as the
// client's output while it blocks, as a RESP reply does (see Client.Writing).
// The RESP writer has already counted the RESP it is flushing, so only what
// this write has beyond that is added: all of it for a reply that was held
// until complete, next to nothing for a large string.
func (p *protoConn) writeWire(b []byte) (int, error) {
	if c := p.client; c != nil && len(b) >= resp.MeteredWrite {
		if more := len(b) - int(c.replyBytes.Load()); more > 0 {
			c.Writing(more)
			defer c.Writing(-more)
		}
	}
	n, err := p.Conn.Write(b)
	p.s.hot.of(p.client).netOut.Add(int64(n))
	return n, err
}

// limits are the limits of the next request: the ones the client's RESP
// reader applies, with client-query-buffer-limit on the whole message.
func (p *protoConn) limits() pbwire.Limits {
	c := p.client
	return pbwire.Limits{
		MaxFrame:        p.s.cfg.ClientQueryBufLimit.Load(),
		MaxArg:          c.reader.MaxBulkLen,
		MaxArgs:         c.reader.MaxMultiBulk,
		Unauthenticated: c.reader.Unauthenticated,
	}
}

// overLimit applies the client's output buffer limit to a reply the
// translator is holding until it is complete.
func (p *protoConn) overLimit(held int) bool {
	return p.client != nil && p.client.Over(held)
}

// viaProtobuf reports whether the client connected to the protobuf port.
func (c *Client) viaProtobuf() bool {
	_, ok := c.conn.(*protoConn)
	return ok
}

// writerFunc is a function used as an io.Writer.
type writerFunc func([]byte) (int, error)

// Write calls f.
func (f writerFunc) Write(b []byte) (int, error) { return f(b) }
