// The single place an HTTP/3 implementation plugs in.
//
// No HTTP/3 server is compiled into this build. golang.org/x/net, the one
// outside module the gateway may use, publishes only a low-level QUIC
// package (golang.org/x/net/quic, marked "not ready for production"); its
// HTTP/3 code lived in golang.org/x/net/internal/http3, which other modules
// cannot import; the golang.org/x/net/http3 package of v0.55 to v0.59
// exports nothing (it only links test hooks into net/http), and both are
// gone from v0.60 on. Go 1.27's net/http reaches its vendored copy only
// through a hook reserved for its own tests. No WebTransport exists. So
// the gateway serves HTTP/2 and HTTP/1.1 over TLS, and an HTTP/3 server
// registers here, from a file of its own (for example one guarded by a
// build tag), by setting NewHTTP3Server and NewHTTP3Transport in an init
// function. Everything else (Alt-Svc, the --http3 flag, the benchmark's h3
// mode, the tests) already goes through these two variables.

package transport

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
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

// NewHTTP3Server, when set, binds addr over UDP and returns an HTTP/3
// server for h with tlsConf (whose NextProtos it sets to "h3"). nil means
// this build has no HTTP/3.
var NewHTTP3Server func(addr string, tlsConf *tls.Config, h http.Handler) (HTTP3Server, error)

// NewHTTP3Transport, when set, returns an HTTP/3 client transport using
// tlsConf. nil means this build has no HTTP/3 client.
var NewHTTP3Transport func(tlsConf *tls.Config) http.RoundTripper

// HTTP3Available reports whether an HTTP/3 server is compiled in.
func HTTP3Available() bool { return NewHTTP3Server != nil }
