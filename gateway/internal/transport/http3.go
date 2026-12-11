// HTTP/3 over QUIC, from github.com/quic-go/quic-go (the gateway module's one
// outside dependency; golang.org/x/net publishes no usable HTTP/3 server).
// The server shares the TCP listener's certificate (GetCertificate, so a
// reload reaches both), handler and port number, on UDP. NewHTTP3Server and
// NewHTTP3Transport are the one place HTTP/3 plugs in; Alt-Svc, --http3,
// the benchmark's h3 mode and the tests all go through them.

package transport

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

// HTTP3Server is an HTTP/3 server on a UDP socket.
type HTTP3Server interface {
	// Serve serves until Shutdown or a fatal error.
	Serve() error
	// Shutdown stops accepting and waits for requests to finish or ctx.
	Shutdown(ctx context.Context) error
	// Addr is the UDP address served.
	Addr() net.Addr
}

// NewHTTP3Server binds addr over UDP and returns an HTTP/3 server for h
// with tlsConf (its NextProtos is set to "h3"). nil would mean the build
// has no HTTP/3.
var NewHTTP3Server = newQUICServer

// NewHTTP3Transport returns an HTTP/3 client transport using tlsConf. nil
// would mean the build has no HTTP/3 client.
var NewHTTP3Transport = newQUICTransport

// HTTP3Available reports whether an HTTP/3 server is compiled in.
func HTTP3Available() bool { return NewHTTP3Server != nil }

// QUIC limits of the server. Streams: as many concurrent requests per
// connection as Go's HTTP/2 server allows (250). Idle: a connection with no
// packets for a minute is closed (an open event stream sends a keep-alive
// every 15 s, so it stays up).
const (
	quicMaxIncomingStreams = 250
	quicMaxIdleTimeout     = 60 * time.Second
	quicHandshakeTimeout   = 10 * time.Second
)

// quicServer adapts http3.Server to HTTP3Server.
type quicServer struct {
	srv *http3.Server
	pc  net.PacketConn
}

func newQUICServer(addr string, tlsConf *tls.Config, h http.Handler) (HTTP3Server, error) {
	udpAddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}
	pc, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return nil, err
	}
	srv := &http3.Server{
		TLSConfig: http3.ConfigureTLSConfig(tlsConf),
		QUICConfig: &quic.Config{
			HandshakeIdleTimeout: quicHandshakeTimeout,
			MaxIdleTimeout:       quicMaxIdleTimeout,
			MaxIncomingStreams:   quicMaxIncomingStreams,
		},
		Handler:           h,
		MaxHeaderBytes:    16 << 10,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	return &quicServer{srv: srv, pc: pc}, nil
}

// Serve serves until Shutdown; it returns nil then.
func (s *quicServer) Serve() error {
	err := s.srv.Serve(s.pc)
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// Shutdown sends GOAWAY, waits for requests in flight up to ctx, and
// closes the UDP socket.
func (s *quicServer) Shutdown(ctx context.Context) error {
	err := s.srv.Shutdown(ctx)
	if err != nil {
		_ = s.srv.Close() // ctx ended first: force the rest closed
	}
	return errors.Join(err, s.pc.Close())
}

// Addr is the UDP address.
func (s *quicServer) Addr() net.Addr { return s.pc.LocalAddr() }

func newQUICTransport(tlsConf *tls.Config) http.RoundTripper {
	return &http3.Transport{
		TLSClientConfig: tlsConf,
		QUICConfig: &quic.Config{
			HandshakeIdleTimeout: quicHandshakeTimeout,
			MaxIdleTimeout:       quicMaxIdleTimeout,
			KeepAlivePeriod:      15 * time.Second,
		},
	}
}
