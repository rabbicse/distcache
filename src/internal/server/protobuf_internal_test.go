// Tests that protected mode turns away a remote client of the protobuf port.
// A remote peer cannot be had over loopback, so a listener that reports one is
// given to the accept loop.
package server

import (
	"bufio"
	"net"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/pbwire"
)

// remoteConn is a connection that claims to come from another host.
type remoteConn struct{ net.Conn }

func (remoteConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP("192.0.2.7"), Port: 40000}
}

// oneConnListener accepts one connection, then fails.
type oneConnListener struct {
	net.Listener
	conns chan net.Conn
}

func (l oneConnListener) Accept() (net.Conn, error) {
	if c, ok := <-l.conns; ok {
		return c, nil
	}
	return nil, net.ErrClosed
}

func TestProtobuf_ProtectedModeRefusesRemotePeer(t *testing.T) {
	s := New(config.Default(), nil)
	client, srv := net.Pipe()
	defer func() { _ = client.Close() }()
	l := oneConnListener{conns: make(chan net.Conn, 1)}
	l.conns <- remoteConn{srv}
	close(l.conns)
	go func() { _ = s.acceptLoop(protoListener{Listener: l, s: s}) }()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(client)
	v, err := pbwire.ReadReply(br)
	if err != nil {
		t.Fatal(err)
	}
	if v.Type != '-' || string(v.Str[:7]) != "DENIED " {
		t.Fatalf("got %c %s, want -DENIED", v.Type, v.Str)
	}
	if _, err := br.ReadByte(); err == nil {
		t.Fatal("connection left open")
	}
	if n := s.clientCount(); n != 0 {
		t.Fatalf("%d clients registered", n)
	}
}
