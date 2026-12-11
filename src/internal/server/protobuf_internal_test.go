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
	"github.com/rabbicse/distcache/src/internal/resp"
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

// meterConn records, for each large write, how many reply bytes the client
// reports as being written (omem) while it is under way.
type meterConn struct {
	net.Conn
	client *Client
	writes []struct{ size, counted int }
}

func (m *meterConn) Write(b []byte) (int, error) {
	if len(b) >= resp.MeteredWrite {
		m.writes = append(m.writes, struct{ size, counted int }{len(b), int(m.client.replyBytes.Load())})
	}
	return len(b), nil
}

// A large reply counts once towards omem and mem_clients_normal: the RESP
// writer and the protobuf connection must not both add it.
func TestProtobuf_LargeWriteCountedOnce(t *testing.T) {
	const size = 1 << 20
	for name, reply := range map[string]func(w *resp.Writer){
		// Counted by the writer as it flushes the RESP.
		"bulk string": func(w *resp.Writer) { w.WriteBulk(make([]byte, size)) },
		// Held by the translator, then written while the writer flushes only
		// the last few bytes of RESP.
		"array": func(w *resp.Writer) {
			w.WriteArrayLen(1024)
			for range 1024 {
				w.WriteBulk(make([]byte, size/1024))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := New(config.Default(), nil)
			near, far := net.Pipe()
			defer func() { _ = near.Close(); _ = far.Close() }()
			m := &meterConn{Conn: near}
			l := oneConnListener{conns: make(chan net.Conn, 1)}
			l.conns <- m
			conn, err := protoListener{Listener: l, s: s}.Accept()
			if err != nil {
				t.Fatal(err)
			}
			c := s.newClient(conn)
			conn.(*protoConn).bind(c)
			m.client = c
			reply(c.writer)
			if err := c.flush(); err != nil {
				t.Fatal(err)
			}
			if len(m.writes) == 0 {
				t.Fatal("no large write")
			}
			for _, w := range m.writes {
				// All of it, and no more than the RESP it stands for.
				if w.counted < w.size || w.counted > w.size+resp.MeteredWrite {
					t.Errorf("writing %d bytes, counted %d", w.size, w.counted)
				}
			}
			if got := c.replyBytes.Load(); got != 0 {
				t.Errorf("%d bytes still counted afterwards", got)
			}
		})
	}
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
