// Package tlsconf holds the TLS helpers shared by the server's tls-* settings
// and distcache-cli's --tls options: OpenSSL cipher names, the tls-protocols
// list, CA bundles and hashed CA directories, key pairs whose key may be
// encrypted, and the chain-only peer verification Redis (OpenSSL) does.
// It depends on the standard library only.
package tlsconf

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// opensslCiphers maps OpenSSL cipher names (what redis.conf's tls-ciphers
// and redis-cli's --tls-ciphers take) to the suites crypto/tls can negotiate
// for TLS 1.2 and below.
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

// tls13Suites are the TLS 1.3 suite names a ciphersuites list may hold.
var tls13Suites = map[string]bool{
	"TLS_AES_128_GCM_SHA256":       true,
	"TLS_AES_256_GCM_SHA384":       true,
	"TLS_CHACHA20_POLY1305_SHA256": true,
}

// UnknownNameError reports a cipher or suite name that is not known.
type UnknownNameError struct {
	// Name is the name as it was given.
	Name string
}

// Error returns "unknown name 'X'".
func (e *UnknownNameError) Error() string { return "unknown name '" + e.Name + "'" }

// ErrNoCipher is returned by ParseCiphers for a list that names no cipher.
var ErrNoCipher = errors.New("the list names no cipher")

// ParseCiphers resolves a colon-separated TLS 1.2 cipher list. Both OpenSSL
// names and the IANA names crypto/tls uses are accepted. An unknown name is
// an *UnknownNameError; an empty list is ErrNoCipher.
func ParseCiphers(list string) ([]uint16, error) {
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
			return nil, &UnknownNameError{Name: name}
		}
	}
	if len(ids) == 0 {
		return nil, ErrNoCipher
	}
	return ids, nil
}

// CheckCipherSuites validates a colon-separated TLS 1.3 suite list. crypto/tls
// always offers its three TLS 1.3 suites and cannot restrict them, so the
// list is only checked. An unknown name is an *UnknownNameError.
func CheckCipherSuites(list string) error {
	for _, name := range strings.Split(list, ":") {
		if name = strings.TrimSpace(name); name != "" && !tls13Suites[name] {
			return &UnknownNameError{Name: name}
		}
	}
	return nil
}

// ParseProtocols parses a tls-protocols value, a space-separated list of
// TLSv1, TLSv1.1, TLSv1.2 and TLSv1.3 (case-insensitive), into the lowest and
// highest version to allow. An empty list means TLS 1.2 and 1.3, Redis's
// default. TLSv1 and TLSv1.1 are refused: crypto/tls offers them only as
// clients, and they are broken.
func ParseProtocols(list string) (minVersion, maxVersion uint16, err error) {
	for _, p := range strings.Fields(list) {
		var v uint16
		switch strings.ToLower(p) {
		case "tlsv1.2":
			v = tls.VersionTLS12
		case "tlsv1.3":
			v = tls.VersionTLS13
		case "tlsv1", "tlsv1.1":
			return 0, 0, fmt.Errorf("%s is not supported: DistCache offers TLSv1.2 and TLSv1.3 only", p)
		default:
			return 0, 0, fmt.Errorf("invalid protocol '%s': use TLSv1.2 and/or TLSv1.3", p)
		}
		if minVersion == 0 || v < minVersion {
			minVersion = v
		}
		if v > maxVersion {
			maxVersion = v
		}
	}
	if minVersion == 0 {
		return tls.VersionTLS12, tls.VersionTLS13, nil
	}
	return minVersion, maxVersion, nil
}

// ErrNoCertificate is returned by AppendCAFile for a file that holds no PEM
// certificate.
var ErrNoCertificate = errors.New("no certificate found")

// AppendCAFile adds the PEM certificates of path to pool. A read failure is
// returned as it is; a file without a certificate is ErrNoCertificate.
func AppendCAFile(pool *x509.CertPool, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !pool.AppendCertsFromPEM(data) {
		return ErrNoCertificate
	}
	return nil
}

// AppendCADir adds the certificates of every readable file in dir to pool.
// Like OpenSSL's hashed directories (c_rehash), any file holding a PEM
// certificate counts and others are skipped. Only a failure to list dir is
// an error.
func AppendCADir(pool *x509.CertPool, dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if data, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil {
			pool.AppendCertsFromPEM(data)
		}
	}
	return nil
}

// LoadCAPool returns a pool with the certificates of file and of the files in
// dir; either may be empty, not both.
func LoadCAPool(file, dir string) (*x509.CertPool, error) {
	if file == "" && dir == "" {
		return nil, errors.New("no CA certificate file or directory")
	}
	pool := x509.NewCertPool()
	if file != "" {
		if err := AppendCAFile(pool, file); err != nil {
			return nil, fmt.Errorf("CA certificate file '%s': %w", file, err)
		}
	}
	if dir != "" {
		if err := AppendCADir(pool, dir); err != nil {
			return nil, fmt.Errorf("CA certificate directory '%s': %w", dir, err)
		}
	}
	return pool, nil
}

// LoadKeyPair reads a PEM certificate (chain) and its private key. pass
// decrypts a key in the legacy OpenSSL PEM encryption ("Proc-Type:
// 4,ENCRYPTED", what "openssl rsa -aes256 -traditional" writes); it is
// ignored for an unencrypted key. A PKCS#8-encrypted key ("ENCRYPTED PRIVATE
// KEY", OpenSSL 3's default) is refused with an explanation: the standard
// library cannot decrypt it.
func LoadKeyPair(certFile, keyFile, pass string) (tls.Certificate, error) {
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("certificate '%s': %w", certFile, err)
	}
	keyPEM, err := os.ReadFile(keyFile)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("private key '%s': %w", keyFile, err)
	}
	keyPEM, err = decryptKeyPEM(keyPEM, pass)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("private key '%s': %w", keyFile, err)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("certificate '%s' and key '%s': %w", certFile, keyFile, err)
	}
	return cert, nil
}

// decryptKeyPEM returns data with its legacy-encrypted PEM blocks decrypted
// with pass, or data unchanged when no block is encrypted.
func decryptKeyPEM(data []byte, pass string) ([]byte, error) {
	var out []byte
	changed := false
	for rest := data; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		switch {
		case block.Type == "ENCRYPTED PRIVATE KEY":
			return nil, errors.New("PKCS#8-encrypted keys are not supported; " +
				"convert the key to the legacy PEM encryption (for example " +
				"'openssl rsa -aes256 -traditional' or 'openssl ec -aes256') or store it unencrypted with mode 0600")
		case strings.Contains(block.Headers["Proc-Type"], "ENCRYPTED"):
			if pass == "" {
				return nil, errors.New("the key is encrypted and no passphrase is configured")
			}
			//nolint:staticcheck // SA1019: the only stdlib way to read legacy-encrypted PEM keys, which Redis accepts.
			der, err := x509.DecryptPEMBlock(block, []byte(pass))
			if err != nil {
				return nil, fmt.Errorf("cannot decrypt the key: %w", err)
			}
			block = &pem.Block{Type: block.Type, Bytes: der}
			changed = true
		}
		out = append(out, pem.EncodeToMemory(block)...)
	}
	if !changed {
		return data, nil
	}
	return out, nil
}

// VerifyChain returns a tls.Config VerifyConnection function that checks the
// peer's certificate chain against roots for usage, without checking its
// name. Redis verifies its masters and cluster peers this way (OpenSSL with
// SSL_VERIFY_PEER and no host check): nodes are addressed by IP and often
// carry one certificate for the whole deployment. Use it with
// InsecureSkipVerify, which turns off only crypto/tls's own check, name
// included; this function then does the chain part.
func VerifyChain(roots *x509.CertPool, usage x509.ExtKeyUsage) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return errors.New("tls: the peer sent no certificate")
		}
		opts := x509.VerifyOptions{
			Roots:         roots,
			Intermediates: x509.NewCertPool(),
			KeyUsages:     []x509.ExtKeyUsage{usage},
		}
		for _, c := range cs.PeerCertificates[1:] {
			opts.Intermediates.AddCert(c)
		}
		if _, err := cs.PeerCertificates[0].Verify(opts); err != nil {
			return fmt.Errorf("tls: peer certificate: %w", err)
		}
		return nil
	}
}
