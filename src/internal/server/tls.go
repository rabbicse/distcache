// TLS: the tls-port listener, the configurations built from the tls-*
// settings (for clients of tls-port, the cluster bus, and this server's own
// connections to its master, cluster peers and MIGRATE targets), and their
// reload after CONFIG SET.
//
// TLS connections never reach the event loops: acceptTLSLoop serves each on
// its own goroutine, which runs the handshake and then serveClient. The plain
// port's accept loop and command path are untouched.

package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/tlsconf"
)

// tlsHandshakeTimeout bounds a TLS handshake on tls-port. The handshake runs
// on the connection's own goroutine, so a slow or silent peer holds only that
// goroutine, never the accept loop.
const tlsHandshakeTimeout = 10 * time.Second

// tlsState is the TLS configuration built from the tls-* settings. It is
// immutable: CONFIG SET builds a new one and swaps the pointer, so new
// connections use the new certificates and established ones keep theirs.
type tlsState struct {
	// server is for clients of tls-port; its ClientAuth follows
	// tls-auth-clients.
	server *tls.Config
	// bus is for incoming cluster bus connections: like server, but a
	// client certificate is always required, as in Redis.
	bus *tls.Config
	// client is for connections this server makes: to its master, to
	// cluster peers and to MIGRATE targets. It presents the client
	// certificate and verifies the peer's chain against the CA, not its
	// name (see tlsconf.VerifyChain).
	client *tls.Config
}

// tlsListener marks a tls-port listener. Its Accept returns the plain TCP
// connection; acceptTLSLoop wraps it.
type tlsListener struct{ net.Listener }

// buildTLS loads the certificates and CAs the settings name and returns the
// configurations, or an error naming what is wrong. t must have TLS enabled.
func buildTLS(t config.TLSSettings) (*tlsState, error) {
	if err := t.Check(); err != nil {
		return nil, err
	}
	minVersion, maxVersion, err := tlsconf.ParseProtocols(t.Protocols)
	if err != nil {
		return nil, fmt.Errorf("tls-protocols: %w", err)
	}
	var ciphers []uint16
	if t.Ciphers != "" {
		if ciphers, err = tlsconf.ParseCiphers(t.Ciphers); err != nil {
			return nil, fmt.Errorf("tls-ciphers: %w", err)
		}
	}
	cert, err := tlsconf.LoadKeyPair(t.CertFile, t.KeyFile, t.KeyFilePass)
	if err != nil {
		return nil, fmt.Errorf("tls-cert-file/tls-key-file: %w", err)
	}
	// Like Redis, the server certificate doubles as the client certificate
	// unless tls-client-cert-file names another.
	clientCert := cert
	if t.ClientCertFile != "" {
		key := t.ClientKeyFile
		if key == "" {
			key = t.ClientCertFile // a combined PEM
		}
		if clientCert, err = tlsconf.LoadKeyPair(t.ClientCertFile, key, t.ClientKeyFilePass); err != nil {
			return nil, fmt.Errorf("tls-client-cert-file/tls-client-key-file: %w", err)
		}
	}
	var pool *x509.CertPool
	if t.CACertFile != "" || t.CACertDir != "" {
		if pool, err = tlsconf.LoadCAPool(t.CACertFile, t.CACertDir); err != nil {
			return nil, fmt.Errorf("tls-ca-cert-file/tls-ca-cert-dir: %w", err)
		}
	}
	base := &tls.Config{
		MinVersion:   minVersion,
		MaxVersion:   maxVersion,
		CipherSuites: ciphers,
		// Go resumes sessions with tickets, which need no server-side
		// cache; tls-session-caching no turns them off.
		SessionTicketsDisabled: !t.SessionCaching,
	}
	srv := base.Clone()
	srv.Certificates = []tls.Certificate{cert}
	srv.ClientCAs = pool
	switch t.AuthClients {
	case config.TLSAuthClientsNo:
		srv.ClientAuth = tls.NoClientCert
	case config.TLSAuthClientsOptional:
		srv.ClientAuth = tls.VerifyClientCertIfGiven
	default:
		srv.ClientAuth = tls.RequireAndVerifyClientCert
	}
	bus := srv.Clone()
	bus.ClientAuth = tls.RequireAndVerifyClientCert
	cl := base.Clone()
	cl.Certificates = []tls.Certificate{clientCert}
	// Redis checks a master's or a peer's chain, not its name: nodes are
	// reached by IP and often share one certificate. InsecureSkipVerify
	// turns off crypto/tls's own check, name included, and
	// VerifyConnection puts the chain check back.
	cl.InsecureSkipVerify = true //nolint:gosec // the chain is verified by VerifyConnection
	cl.VerifyConnection = tlsconf.VerifyChain(pool, x509.ExtKeyUsageServerAuth)
	if pool == nil {
		// Only reachable with tls-port alone and tls-auth-clients no,
		// where client is never used; refuse rather than trust the
		// system roots should that change.
		cl.VerifyConnection = func(tls.ConnectionState) error {
			return errors.New("tls: no tls-ca-cert-file or tls-ca-cert-dir to verify the peer")
		}
	}
	return &tlsState{server: srv, bus: bus, client: cl}, nil
}

// initTLS builds the TLS configuration at startup when any part of the
// server uses TLS. A missing or unusable certificate fails the start.
func (s *Server) initTLS() error {
	t := s.cfg.TLS()
	if !t.Enabled() {
		return nil
	}
	st, err := buildTLS(t)
	if err != nil {
		return fmt.Errorf("TLS configuration: %w", err)
	}
	s.warnTLSIgnored(t)
	s.tls.Store(st)
	return nil
}

// reloadTLS rebuilds the TLS configuration after CONFIG SET changed a tls-*
// parameter. On failure the configuration in use stays as it was and the
// error says why; new connections use the new one from the next accept.
func (s *Server) reloadTLS() error {
	t := s.cfg.TLS()
	if !t.Enabled() {
		s.tls.Store(nil)
		return nil
	}
	st, err := buildTLS(t)
	if err != nil {
		s.log.Warn("TLS configuration not updated", "err", err)
		return err
	}
	s.warnTLSIgnored(t)
	s.tls.Store(st)
	s.log.Info("TLS configuration updated for new connections")
	return nil
}

// warnTLSIgnored logs, once per process, that tls-ciphersuites cannot
// restrict crypto/tls's TLS 1.3 suites.
func (s *Server) warnTLSIgnored(t config.TLSSettings) {
	if t.CipherSuites != "" && !s.tlsSuitesWarned.Swap(true) {
		s.log.Warn("tls-ciphersuites has no effect: Go always offers its three TLS 1.3 suites (AES-128-GCM, AES-256-GCM, ChaCha20-Poly1305)",
			"tls-ciphersuites", t.CipherSuites)
	}
}

// TLSAddr returns the address of the first tls-port listener once Start has
// bound it, or "" when tls-port is 0.
func (s *Server) TLSAddr() string {
	if v, ok := s.tlsAddr.Load().(string); ok {
		return v
	}
	return ""
}

// listenTLS opens tls-port on every bind address and returns lns with those
// listeners added; with tls-port 0 it returns lns. On failure it closes lns.
func (s *Server) listenTLS(lns []net.Listener) ([]net.Listener, error) {
	port := s.cfg.TLS().Port
	if port == 0 {
		return lns, nil
	}
	added, err := s.listenPort(port)
	if err != nil {
		for _, l := range lns {
			_ = l.Close() // best-effort: cleanup after failure
		}
		return nil, fmt.Errorf("tls-port %d: %w", port, err)
	}
	for _, l := range added {
		lns = append(lns, tlsListener{Listener: l})
		s.log.Info("accepting TLS connections", "addr", l.Addr().String())
	}
	if len(added) > 0 {
		s.tlsAddr.Store(added[0].Addr().String())
	}
	return lns, nil
}

// serve runs the accept loop that suits ln.
func (s *Server) serve(ln net.Listener) error {
	if tl, ok := ln.(tlsListener); ok {
		return s.acceptTLSLoop(tl.Listener)
	}
	return s.acceptLoop(ln)
}

// acceptTLSLoop accepts connections on a tls-port listener and serves each
// on its own goroutine (serveTLSConn) until the listener fails or the server
// is closing. Nothing here waits for the peer.
func (s *Server) acceptTLSLoop(ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if s.closing.Load() {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(5 * time.Millisecond)
				continue
			}
			return err
		}
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.SetNoDelay(true)
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.serveTLSConn(conn)
		}()
	}
}

// serveTLSConn runs the TLS handshake on raw, bounded by tlsHandshakeTimeout
// and by shutdown, then applies the plain port's admission checks
// (protected mode, maxclients) over TLS and serves the client. A failed
// handshake closes raw and is logged at debug level only: it is neither a
// client nor a received connection.
func (s *Server) serveTLSConn(raw net.Conn) {
	st := s.tls.Load()
	if st == nil {
		_ = raw.Close() // best-effort: TLS turned off
		return
	}
	conn := tls.Server(raw, st.server)
	ctx, cancel := context.WithTimeout(context.Background(), tlsHandshakeTimeout)
	go func() {
		select {
		case <-s.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	err := conn.HandshakeContext(ctx)
	cancel()
	if err != nil {
		s.log.Debug("TLS handshake failed", "peer", raw.RemoteAddr().String(), "err", err)
		_ = raw.Close() // best-effort: failed handshake
		return
	}
	s.stats.connections.Add(1)
	if s.rejectProtected(conn) {
		return
	}
	s.clientsMu.RLock()
	n := int64(len(s.clients))
	s.clientsMu.RUnlock()
	if n >= s.cfg.MaxClients.Load() {
		s.stats.rejected.Add(1)
		_, _ = conn.Write([]byte("-ERR max number of clients reached\r\n"))
		_ = conn.Close() // best-effort: cleanup after rejection
		return
	}
	if s.closing.Load() {
		_ = conn.Close() // best-effort: shutting down
		return
	}
	s.serveClient(s.newClient(conn))
}

// isTLSConn reports whether conn is a tls-port client connection.
func isTLSConn(conn net.Conn) bool {
	_, ok := conn.(*tls.Conn)
	return ok
}

// overTLS reports whether the command's client is connected over TLS; false
// for a command without a client.
func (c *Ctx) overTLS() bool { return c.client != nil && c.client.overTLS }
