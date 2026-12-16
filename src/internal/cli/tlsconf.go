// TLS client configuration: turning --tls, --sni, --cacert, --cacertdir,
// --insecure, --cert, --key, --tls-ciphers and --tls-ciphersuites into a
// crypto/tls configuration, and wrapping a dialed connection in it.

package cli

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/rabbicse/distcache/src/internal/tlsconf"
)

// parseCiphers resolves a colon-separated --tls-ciphers list (OpenSSL or
// IANA names, see tlsconf.ParseCiphers) with redis-cli's error text.
func parseCiphers(list string) ([]uint16, error) {
	ids, err := tlsconf.ParseCiphers(list)
	var unknown *tlsconf.UnknownNameError
	switch {
	case errors.As(err, &unknown):
		return nil, fmt.Errorf("Failed to configure TLS: unknown cipher '%s' in --tls-ciphers", unknown.Name)
	case err != nil:
		return nil, errors.New("Failed to configure TLS: --tls-ciphers names no cipher")
	}
	return ids, nil
}

// checkCipherSuites validates a --tls-ciphersuites list. crypto/tls always
// offers its three TLS 1.3 suites and cannot restrict them, so the list is
// checked and otherwise has no effect.
func checkCipherSuites(list string) error {
	var unknown *tlsconf.UnknownNameError
	if err := tlsconf.CheckCipherSuites(list); errors.As(err, &unknown) {
		return fmt.Errorf("Failed to configure TLS: unknown suite '%s' in --tls-ciphersuites", unknown.Name)
	}
	return nil
}

// tlsConfig builds the client configuration for a connection to host.
func (o *Options) tlsConfig(host string) (*tls.Config, error) {
	cfg := &tls.Config{
		ServerName:         host,
		InsecureSkipVerify: o.TLSInsecure, //nolint:gosec // explicit --insecure
		MinVersion:         tls.VersionTLS12,
	}
	if o.TLSSNI != "" {
		cfg.ServerName = o.TLSSNI
	}
	if o.TLSCACert != "" || o.TLSCACertDir != "" {
		pool := x509.NewCertPool()
		if o.TLSCACert != "" {
			err := tlsconf.AppendCAFile(pool, o.TLSCACert)
			if errors.Is(err, tlsconf.ErrNoCertificate) {
				return nil, fmt.Errorf("Failed to load CA certificate file '%s': no certificate found", o.TLSCACert)
			}
			if err != nil {
				return nil, fmt.Errorf("Failed to load CA certificate file '%s': %s", o.TLSCACert, describeNetError(err))
			}
		}
		if o.TLSCACertDir != "" {
			if err := tlsconf.AppendCADir(pool, o.TLSCACertDir); err != nil {
				return nil, fmt.Errorf("Failed to load CA certificate directory '%s': %s", o.TLSCACertDir, describeNetError(err))
			}
		}
		cfg.RootCAs = pool
	}
	if o.TLSCert != "" || o.TLSKey != "" {
		certFile, keyFile := o.TLSCert, o.TLSKey
		if keyFile == "" {
			keyFile = certFile // a combined PEM
		} else if certFile == "" {
			certFile = keyFile
		}
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, fmt.Errorf("Failed to load client certificate '%s' and key '%s': %s", certFile, keyFile, err)
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	if o.TLSCiphers != "" {
		ids, err := parseCiphers(o.TLSCiphers)
		if err != nil {
			return nil, err
		}
		cfg.CipherSuites = ids
	}
	if o.TLSCipherSuites != "" {
		if err := checkCipherSuites(o.TLSCipherSuites); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

// startTLS runs the TLS handshake on netc, bounded by the connect timeout.
func (o *Options) startTLS(netc net.Conn, host string) (net.Conn, error) {
	cfg, err := o.tlsConfig(host)
	if err != nil {
		return nil, err
	}
	tc := tls.Client(netc, cfg)
	if o.ConnectTimeout > 0 {
		_ = netc.SetDeadline(time.Now().Add(o.ConnectTimeout))
	}
	if err := tc.Handshake(); err != nil {
		return nil, &ConnectError{Addr: o.Address(), Err: err}
	}
	_ = netc.SetDeadline(time.Time{})
	return tc, nil
}
