// The protobuf port (protobuf-port): a second listener whose clients send and
// receive the messages of proto/distcache.proto instead of RESP.

package server

import (
	"fmt"
	"net"
	"sync/atomic"

	"github.com/rabbicse/distcache/src/internal/pbwire"
	"github.com/rabbicse/distcache/src/internal/resp"
)

// Everything is translated at the connection: a protoConn reads like a RESP
// client and takes RESP replies. A protobuf client is therefore an ordinary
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
	p.requests = pbwire.NewRequestReader(readerFunc(p.readWire), p.limits)
	p.replies = pbwire.NewReplyWriter(writerFunc(p.writeWire), p.overLimit)
	return p, nil
}

// protoConn is a protobuf connection seen as a RESP one: Read returns the
// client's requests as RESP and Write takes RESP and sends protobuf.
// Addresses, deadlines and Close are those of the socket.
//
// Read is used by one goroutine at a time, like the client's reader, and
// Write only under the client's write mutex.
type protoConn struct {
	net.Conn
	s        *Server
	requests *pbwire.RequestReader
	replies  *pbwire.ReplyWriter
	// client is set by bind. It is nil while the connection is only being
	// turned away.
	client *Client
	// translated absorbs the client's own byte counts, which are of RESP;
	// INFO reports the bytes on the wire, counted here.
	translated atomic.Int64
}

// bind ties the connection to the client created for it. It is called before
// the client is served.
func (p *protoConn) bind(c *Client) {
	p.client = c
	c.in.n = &p.translated
	c.writer.Out = p
}

// Read implements net.Conn.
func (p *protoConn) Read(b []byte) (int, error) { return p.requests.Read(b) }

// Write implements net.Conn.
func (p *protoConn) Write(b []byte) (int, error) { return p.replies.Write(b) }

// readWire reads protobuf from the socket.
func (p *protoConn) readWire(b []byte) (int, error) {
	n, err := p.Conn.Read(b)
	p.s.stats.netInput.Add(int64(n))
	return n, err
}

// writeWire writes protobuf to the socket. A large write counts as the
// client's output while it blocks, as a RESP reply does (see Client.Writing).
func (p *protoConn) writeWire(b []byte) (int, error) {
	if c := p.client; c != nil && len(b) >= resp.MeteredWrite {
		c.Writing(len(b))
		defer c.Writing(-len(b))
	}
	n, err := p.Conn.Write(b)
	p.s.stats.netOutput.Add(int64(n))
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

// readerFunc is a function used as an io.Reader.
type readerFunc func([]byte) (int, error)

// Read calls f.
func (f readerFunc) Read(b []byte) (int, error) { return f(b) }

// writerFunc is a function used as an io.Writer.
type writerFunc func([]byte) (int, error)

// Write calls f.
func (f writerFunc) Write(b []byte) (int, error) { return f(b) }
