// The client side of TLS: connections this server makes to its master
// (tls-replication), to cluster peers and to MIGRATE targets (tls-cluster).

package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"time"
)

// errTLSNotConfigured is returned when a TLS connection is wanted but no
// TLS configuration has been built.
var errTLSNotConfigured = errors.New("TLS is not configured")

// tlsClientConfig returns the configuration for connections this server
// makes, or nil when TLS is not configured.
func (s *Server) tlsClientConfig() *tls.Config {
	if st := s.tls.Load(); st != nil {
		return st.client
	}
	return nil
}

// dialTLS wraps conn, a connection this server dialed, in TLS with the
// client configuration and runs the handshake within timeout or until ctx
// ends. On failure conn is closed.
func (s *Server) dialTLS(ctx context.Context, conn net.Conn, timeout time.Duration) (net.Conn, error) {
	cfg := s.tlsClientConfig()
	if cfg == nil {
		_ = conn.Close() // best-effort: cannot use it
		return nil, errTLSNotConfigured
	}
	return handshakeTLS(ctx, conn, cfg, timeout)
}

// handshakeTLS runs a client TLS handshake with cfg on conn within timeout
// or until ctx ends, and returns the TLS connection. On failure conn is
// closed.
func handshakeTLS(ctx context.Context, conn net.Conn, cfg *tls.Config, timeout time.Duration) (net.Conn, error) {
	tc := tls.Client(conn, cfg)
	hctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := tc.HandshakeContext(hctx); err != nil {
		_ = conn.Close() // best-effort: failed handshake
		return nil, fmt.Errorf("TLS handshake: %w", err)
	}
	return tc, nil
}

// migrateTLS returns the configuration MIGRATE dials its target with: the
// client configuration with tls-cluster yes (Redis's choice too), else nil
// for a plain connection.
func (s *Server) migrateTLS() *tls.Config {
	if s.cfg.TLS().Cluster {
		return s.tlsClientConfig()
	}
	return nil
}

// tlsBusServerConfig returns the configuration for incoming cluster bus
// connections, or nil when TLS is not configured.
func (s *Server) tlsBusServerConfig() *tls.Config {
	if st := s.tls.Load(); st != nil {
		return st.bus
	}
	return nil
}
