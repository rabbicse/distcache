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
	"os"
	"path/filepath"
	"strings"
	"time"
)

// opensslCiphers maps OpenSSL cipher names (what --tls-ciphers takes, as in
// redis-cli) to the suites crypto/tls can negotiate for TLS 1.2 and below.
var opensslCiphers = map[string]uint16{
	"ECDHE-ECDSA-AES128-GCM-SHA256": tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
	"ECDHE-RSA-AES128-GCM-SHA256":   tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
	"ECDHE-ECDSA-AES256-GCM-SHA384": tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
	"ECDHE-RSA-AES256-GCM-SHA384":   tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
	"ECDHE-ECDSA-CHACHA20-POLY1305": tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
	"ECDHE-RSA-CHACHA20-POLY1305":   tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
	"ECDHE-ECDSA-AES128-SHA256":     tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA256,
	"ECDHE-RSA-AES128-SHA256":       tls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA256,
	"ECDHE-ECDSA-AES128-SHA":        tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA,
	"ECDHE-RSA-AES128-SHA":          tls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA,
	"ECDHE-ECDSA-AES256-SHA":        tls.TLS_ECDHE_ECDSA_WITH_AES_256_CBC_SHA,
	"ECDHE-RSA-AES256-SHA":          tls.TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA,
	"AES128-GCM-SHA256":             tls.TLS_RSA_WITH_AES_128_GCM_SHA256,
	"AES256-GCM-SHA384":             tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
	"AES128-SHA256":                 tls.TLS_RSA_WITH_AES_128_CBC_SHA256,
	"AES128-SHA":                    tls.TLS_RSA_WITH_AES_128_CBC_SHA,
	"AES256-SHA":                    tls.TLS_RSA_WITH_AES_256_CBC_SHA,
	"DES-CBC3-SHA":                  tls.TLS_RSA_WITH_3DES_EDE_CBC_SHA,
	"ECDHE-RSA-DES-CBC3-SHA":        tls.TLS_ECDHE_RSA_WITH_3DES_EDE_CBC_SHA,
}

// tls13Suites are the TLS 1.3 suite names --tls-ciphersuites accepts.
var tls13Suites = map[string]bool{
	"TLS_AES_128_GCM_SHA256":       true,
	"TLS_AES_256_GCM_SHA384":       true,
	"TLS_CHACHA20_POLY1305_SHA256": true,
}

// parseCiphers resolves a colon-separated cipher list. Both OpenSSL names
// and the IANA names crypto/tls uses are accepted.
func parseCiphers(list string) ([]uint16, error) {
	var ids []uint16
	for _, name := range strings.Split(list, ":") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if id, ok := opensslCiphers[strings.ToUpper(name)]; ok {
			ids = append(ids, id)
			continue
		}
		found := false
		for _, cs := range append(tls.CipherSuites(), tls.InsecureCipherSuites()...) {
			if cs.Name == name {
				ids, found = append(ids, cs.ID), true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("Failed to configure TLS: unknown cipher '%s' in --tls-ciphers", name)
		}
	}
	if len(ids) == 0 {
		return nil, errors.New("Failed to configure TLS: --tls-ciphers names no cipher")
	}
	return ids, nil
}

// checkCipherSuites validates a --tls-ciphersuites list. crypto/tls always
// offers its three TLS 1.3 suites and cannot restrict them, so the list is
// checked and otherwise has no effect.
func checkCipherSuites(list string) error {
	for _, name := range strings.Split(list, ":") {
		if name = strings.TrimSpace(name); name != "" && !tls13Suites[name] {
			return fmt.Errorf("Failed to configure TLS: unknown suite '%s' in --tls-ciphersuites", name)
		}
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
			pem, err := os.ReadFile(o.TLSCACert)
			if err != nil {
				return nil, fmt.Errorf("Failed to load CA certificate file '%s': %s", o.TLSCACert, describeNetError(err))
			}
			if !pool.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("Failed to load CA certificate file '%s': no certificate found", o.TLSCACert)
			}
		}
		if o.TLSCACertDir != "" {
			entries, err := os.ReadDir(o.TLSCACertDir)
			if err != nil {
				return nil, fmt.Errorf("Failed to load CA certificate directory '%s': %s", o.TLSCACertDir, describeNetError(err))
			}
			for _, e := range entries {
				// Like OpenSSL's hashed directories, every readable file
				// holding a certificate counts; others are skipped.
				if pem, err := os.ReadFile(filepath.Join(o.TLSCACertDir, e.Name())); err == nil {
					pool.AppendCertsFromPEM(pem)
				}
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
