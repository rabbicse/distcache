// Tests for the TLS client options against an in-test TLS listener that
// forwards to a plain DistCache, the way stunnel would.

package cli

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testPKI is a CA with a server certificate and a client certificate, all
// written as PEM files under dir.
type testPKI struct {
	dir                   string
	caFile                string
	serverCert            tls.Certificate
	clientCert, clientKey string
	caPool                *x509.CertPool
}

// pemFile writes a PEM block and returns its path.
func pemFile(t *testing.T, dir, name, typ string, der []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// newTestPKI generates the certificates. The server certificate is valid
// for 127.0.0.1 and the name cache.test.
func newTestPKI(t *testing.T) *testPKI {
	t.Helper()
	dir := t.TempDir()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "distcache test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	pki := &testPKI{dir: dir, caPool: x509.NewCertPool()}
	pki.caPool.AddCert(ca)
	pki.caFile = pemFile(t, dir, "ca.pem", "CERTIFICATE", caDER)

	issue := func(serial int64, cn string, usage x509.ExtKeyUsage) (der []byte, key *ecdsa.PrivateKey) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{usage},
			DNSNames:     []string{"cache.test"},
			IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		}
		der, err = x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		return der, key
	}
	sder, skey := issue(2, "server", x509.ExtKeyUsageServerAuth)
	pki.serverCert = tls.Certificate{Certificate: [][]byte{sder}, PrivateKey: skey}
	cder, ckey := issue(3, "client", x509.ExtKeyUsageClientAuth)
	kder, err := x509.MarshalECPrivateKey(ckey)
	if err != nil {
		t.Fatal(err)
	}
	pki.clientCert = pemFile(t, dir, "client.pem", "CERTIFICATE", cder)
	pki.clientKey = pemFile(t, dir, "client.key", "EC PRIVATE KEY", kder)
	return pki
}

// tlsProxy accepts TLS connections with cfg and forwards them to backend.
func tlsProxy(t *testing.T, cfg *tls.Config, backend string) (host string, port string) {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				b, err := net.Dial("tcp", backend)
				if err != nil {
					return
				}
				defer func() { _ = b.Close() }()
				go func() { _, _ = io.Copy(b, c) }()
				_, _ = io.Copy(c, b)
			}()
		}
	}()
	host, port, _ = net.SplitHostPort(ln.Addr().String())
	return host, port
}

func TestTLSOptions(t *testing.T) {
	pki := newTestPKI(t)
	backend, _ := startServer(t, nil)
	host, port := tlsProxy(t, &tls.Config{Certificates: []tls.Certificate{pki.serverCert}}, backend)
	base := []string{"-h", host, "-p", port, "--tls"}

	run := func(extra ...string) result {
		return runCLIEnv(t, Env{}, append(append(append([]string(nil), base...), extra...), "PING")...)
	}
	if r := run("--cacert", pki.caFile); r.status != 0 || r.stdout != "PONG\n" {
		t.Errorf("--cacert: %+v", r)
	}
	if r := run("--insecure"); r.status != 0 || r.stdout != "PONG\n" {
		t.Errorf("--insecure: %+v", r)
	}
	// Without a trusted CA the handshake must fail and say so.
	if r := run(); r.status == 0 || !strings.Contains(r.stderr, "Could not connect to DistCache") {
		t.Errorf("untrusted CA: %+v", r)
	}
	// A directory of CA files; a stray non-PEM file is ignored.
	caDir := t.TempDir()
	data, _ := os.ReadFile(pki.caFile)
	_ = os.WriteFile(filepath.Join(caDir, "0a1b2c3d.0"), data, 0o600)
	_ = os.WriteFile(filepath.Join(caDir, "README"), []byte("not a certificate"), 0o600)
	if r := run("--cacertdir", caDir); r.status != 0 || r.stdout != "PONG\n" {
		t.Errorf("--cacertdir: %+v", r)
	}
	// SNI: a name the certificate holds verifies; another one does not.
	if r := run("--cacert", pki.caFile, "--sni", "cache.test"); r.status != 0 {
		t.Errorf("--sni cache.test: %+v", r)
	}
	if r := run("--cacert", pki.caFile, "--sni", "other.test"); r.status == 0 {
		t.Errorf("--sni other.test accepted: %+v", r)
	}
	// rediss:// turns TLS on.
	u := url.URL{Scheme: "rediss", Host: net.JoinHostPort(host, port)}
	r := runCLIEnv(t, Env{}, "-u", u.String(), "--cacert", pki.caFile, "PING")
	if r.status != 0 || r.stdout != "PONG\n" {
		t.Errorf("rediss://: %+v", r)
	}
	// Bad files are reported.
	if r := run("--cacert", filepath.Join(pki.dir, "missing.pem")); r.status == 0 || !strings.Contains(r.stderr, "CA certificate") {
		t.Errorf("missing CA: %+v", r)
	}
}

func TestTLSClientCertificate(t *testing.T) {
	pki := newTestPKI(t)
	backend, _ := startServer(t, nil)
	host, port := tlsProxy(t, &tls.Config{
		Certificates: []tls.Certificate{pki.serverCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pki.caPool,
	}, backend)
	args := []string{"-h", host, "-p", port, "--tls", "--cacert", pki.caFile}
	ok := runCLIEnv(t, Env{}, append(append([]string(nil), args...), "--cert", pki.clientCert, "--key", pki.clientKey, "PING")...)
	if ok.status != 0 || ok.stdout != "PONG\n" {
		t.Errorf("with client cert: %+v", ok)
	}
	// The server demands a certificate after the handshake in TLS 1.3, so
	// the failure shows when the command is sent.
	bad := runCLIEnv(t, Env{}, append(append([]string(nil), args...), "PING")...)
	if bad.status == 0 {
		t.Errorf("without client cert: %+v", bad)
	}
}

func TestTLSCiphers(t *testing.T) {
	pki := newTestPKI(t)
	backend, _ := startServer(t, nil)
	host, port := tlsProxy(t, &tls.Config{
		Certificates: []tls.Certificate{pki.serverCert},
		MaxVersion:   tls.VersionTLS12,
		CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256, tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384},
	}, backend)
	args := []string{"-h", host, "-p", port, "--tls", "--cacert", pki.caFile}
	run := func(extra ...string) result {
		return runCLIEnv(t, Env{}, append(append(append([]string(nil), args...), extra...), "PING")...)
	}
	if r := run("--tls-ciphers", "ECDHE-ECDSA-AES128-GCM-SHA256:ECDHE-ECDSA-AES256-GCM-SHA384"); r.status != 0 || r.stdout != "PONG\n" {
		t.Errorf("matching ciphers: %+v", r)
	}
	if r := run("--tls-ciphers", "ECDHE-RSA-AES128-GCM-SHA256"); r.status == 0 {
		t.Errorf("non-matching cipher accepted: %+v", r)
	}
	if r := run("--tls-ciphers", "NO-SUCH-CIPHER"); r.status == 0 || !strings.Contains(r.stderr, "unknown cipher") {
		t.Errorf("unknown cipher: %+v", r)
	}
	if r := run("--tls-ciphersuites", "TLS_AES_128_GCM_SHA256"); r.status != 0 {
		t.Errorf("TLS 1.3 suite list: %+v", r)
	}
	if r := run("--tls-ciphersuites", "TLS_NOPE"); r.status == 0 || !strings.Contains(r.stderr, "unknown suite") {
		t.Errorf("unknown suite: %+v", r)
	}
}
