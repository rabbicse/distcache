// The tls-* settings: the TLS port, certificates, client authentication and
// TLS for replication and the cluster bus, with Redis 8.4's names, defaults
// and checks.

package config

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/tlsconf"
)

// Values of tls-auth-clients.
const (
	TLSAuthClientsYes      = "yes"
	TLSAuthClientsNo       = "no"
	TLSAuthClientsOptional = "optional"
)

// TLSSettings holds the tls-* directives. Config's mutex guards them; read a
// consistent copy with Config.TLS. Port and Cluster are fixed at startup,
// the others change through CONFIG SET, after which the server rebuilds its
// TLS configuration for new connections.
type TLSSettings struct {
	// Port is tls-port: 0 means no TLS listener.
	Port int
	// CertFile and KeyFile are tls-cert-file and tls-key-file, the
	// certificate the server presents to clients (and, without a client
	// certificate, to masters and cluster peers). KeyFilePass is
	// tls-key-file-pass.
	CertFile, KeyFile, KeyFilePass string
	// ClientCertFile, ClientKeyFile and ClientKeyFilePass are the
	// tls-client-* directives: the certificate presented when this server is
	// the client (replication, cluster bus, MIGRATE). Empty means CertFile.
	ClientCertFile, ClientKeyFile, ClientKeyFilePass string
	// CACertFile and CACertDir are tls-ca-cert-file and tls-ca-cert-dir: the
	// CAs that verify clients, masters and cluster peers.
	CACertFile, CACertDir string
	// DHParamsFile is tls-dh-params-file. It is accepted and has no effect:
	// crypto/tls negotiates ECDHE only.
	DHParamsFile string
	// Protocols is tls-protocols as given; "" means TLSv1.2 and TLSv1.3.
	Protocols string
	// Ciphers is tls-ciphers, the TLS 1.2 cipher list; "" means Go's
	// default.
	Ciphers string
	// CipherSuites is tls-ciphersuites, the TLS 1.3 suites. crypto/tls
	// cannot restrict them: the names are checked and otherwise ignored.
	CipherSuites string
	// PreferServerCiphers is tls-prefer-server-ciphers. crypto/tls picks
	// the order itself, so it has no effect.
	PreferServerCiphers bool
	// SessionCaching is tls-session-caching: resumption with session
	// tickets. Default yes.
	SessionCaching bool
	// SessionCacheSize and SessionCacheTimeout are tls-session-cache-size
	// and tls-session-cache-timeout. Go's server keeps no session cache (it
	// resumes with tickets), so they are accepted and have no effect.
	SessionCacheSize, SessionCacheTimeout int64
	// AuthClients is tls-auth-clients: TLSAuthClientsYes (the default),
	// TLSAuthClientsNo or TLSAuthClientsOptional.
	AuthClients string
	// Replication is tls-replication: a replica connects to its master
	// with TLS.
	Replication bool
	// Cluster is tls-cluster: the cluster bus and MIGRATE use TLS, and the
	// node announces its TLS port to clients.
	Cluster bool
}

// Enabled reports whether any part of the server uses TLS, which is when
// the certificate settings must be complete.
func (t *TLSSettings) Enabled() bool { return t.Port != 0 || t.Replication || t.Cluster }

// Check runs the startup checks Redis's tlsConfigure makes: with TLS in use
// a certificate and key are required, and a CA is required when clients,
// masters or cluster peers are verified. It reads no file.
func (t *TLSSettings) Check() error {
	if !t.Enabled() {
		return nil
	}
	if t.CertFile == "" {
		return errors.New("TLS is enabled (tls-port, tls-replication or tls-cluster) but no tls-cert-file is configured")
	}
	if t.KeyFile == "" {
		return errors.New("TLS is enabled (tls-port, tls-replication or tls-cluster) but no tls-key-file is configured")
	}
	if (t.AuthClients != TLSAuthClientsNo || t.Cluster || t.Replication) && t.CACertFile == "" && t.CACertDir == "" {
		return errors.New("Either tls-ca-cert-file or tls-ca-cert-dir must be specified when tls-cluster, tls-replication or tls-auth-clients are enabled!")
	}
	return nil
}

// TLS returns a copy of the tls-* settings.
func (c *Config) TLS() TLSSettings {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.tls
}

// TLSReloadParams are the parameters whose CONFIG SET makes the server
// rebuild its TLS configuration for new connections.
var TLSReloadParams = []string{
	"tls-cert-file", "tls-key-file", "tls-key-file-pass",
	"tls-client-cert-file", "tls-client-key-file", "tls-client-key-file-pass",
	"tls-ca-cert-file", "tls-ca-cert-dir", "tls-protocols", "tls-ciphers",
	"tls-ciphersuites", "tls-prefer-server-ciphers", "tls-session-caching",
	"tls-auth-clients", "tls-replication", "tls-dh-params-file",
	"tls-session-cache-size", "tls-session-cache-timeout",
}

// IsTLSReloadParam reports whether name is one of TLSReloadParams.
func IsTLSReloadParam(name string) bool {
	name = strings.ToLower(name)
	for _, n := range TLSReloadParams {
		if n == name {
			return true
		}
	}
	return false
}

// registerTLSParams registers the tls-* parameters with Redis's defaults.
func (c *Config) registerTLSParams() {
	c.tls.SessionCaching = true
	c.tls.SessionCacheSize = 20 * 1024
	c.tls.SessionCacheTimeout = 300
	c.tls.AuthClients = TLSAuthClientsYes

	c.add("tls-port", false, func(c *Config) string { return strconv.Itoa(c.tls.Port) },
		func(c *Config, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 65535 {
				return errors.New("argument must be between 0 and 65535 inclusive")
			}
			c.tls.Port = n
			return nil
		})
	t := &c.tls
	for _, p := range []struct {
		name string
		v    *string
	}{
		{"tls-cert-file", &t.CertFile}, {"tls-key-file", &t.KeyFile}, {"tls-key-file-pass", &t.KeyFilePass},
		{"tls-client-cert-file", &t.ClientCertFile}, {"tls-client-key-file", &t.ClientKeyFile},
		{"tls-client-key-file-pass", &t.ClientKeyFilePass},
		{"tls-ca-cert-file", &t.CACertFile}, {"tls-ca-cert-dir", &t.CACertDir},
		{"tls-dh-params-file", &t.DHParamsFile},
	} {
		c.strParam(p.name, true, p.v)
	}
	c.add("tls-protocols", true, func(c *Config) string { return c.tls.Protocols },
		func(c *Config, v string) error {
			if _, _, err := tlsconf.ParseProtocols(v); err != nil {
				return err
			}
			c.tls.Protocols = v
			return nil
		})
	c.add("tls-ciphers", true, func(c *Config) string { return c.tls.Ciphers },
		func(c *Config, v string) error {
			if v != "" {
				if _, err := tlsconf.ParseCiphers(v); err != nil {
					return fmt.Errorf("invalid tls-ciphers: %w", err)
				}
			}
			c.tls.Ciphers = v
			return nil
		})
	c.add("tls-ciphersuites", true, func(c *Config) string { return c.tls.CipherSuites },
		func(c *Config, v string) error {
			if err := tlsconf.CheckCipherSuites(v); err != nil {
				return fmt.Errorf("invalid tls-ciphersuites: %w", err)
			}
			c.tls.CipherSuites = v
			return nil
		})
	c.add("tls-auth-clients", true, func(c *Config) string { return c.tls.AuthClients },
		func(c *Config, v string) error {
			switch v = strings.ToLower(v); v {
			case TLSAuthClientsYes, TLSAuthClientsNo, TLSAuthClientsOptional:
				c.tls.AuthClients = v
				return nil
			}
			return errors.New("argument(s) must be one of the following: no, yes, optional")
		})
	c.tlsBoolParam("tls-prefer-server-ciphers", true, &t.PreferServerCiphers)
	c.tlsBoolParam("tls-session-caching", true, &t.SessionCaching)
	c.tlsBoolParam("tls-replication", true, &t.Replication)
	// tls-cluster is fixed at startup: the bus listeners and the port this
	// node announces to clients are chosen when cluster mode starts.
	c.tlsBoolParam("tls-cluster", false, &t.Cluster)
	c.tlsIntParam("tls-session-cache-size", &t.SessionCacheSize)
	c.tlsIntParam("tls-session-cache-timeout", &t.SessionCacheTimeout)
	// Accepted for redis.conf compatibility; crypto/tls has no equivalent.
	for _, n := range []string{"tls-dh-params-file", "tls-prefer-server-ciphers",
		"tls-session-cache-size", "tls-session-cache-timeout"} {
		c.params[n].ignored = true
	}
}

// tlsBoolParam registers a yes/no tls-* parameter stored in *p.
func (c *Config) tlsBoolParam(name string, mutable bool, p *bool) {
	c.add(name, mutable, func(c *Config) string { return yesno(*p) },
		func(c *Config, v string) error {
			b, err := parseYesNo(v)
			if err != nil {
				return err
			}
			*p = b
			return nil
		})
	c.params[name].kind = KindBool
}

// tlsIntParam registers a non-negative integer tls-* parameter stored in *p.
func (c *Config) tlsIntParam(name string, p *int64) {
	c.add(name, true, func(c *Config) string { return strconv.FormatInt(*p, 10) },
		func(c *Config, v string) error {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 || n > math.MaxInt32 {
				return fmt.Errorf("argument must be between 0 and %d inclusive", math.MaxInt32)
			}
			*p = n
			return nil
		})
	pp := c.params[name]
	pp.kind, pp.min, pp.max = KindInt, 0, math.MaxInt32
}
