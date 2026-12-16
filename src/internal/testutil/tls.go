// TLS helpers for tests: a throwaway CA that issues server and client
// certificates as PEM files, TLS dialing for the RESP client, and free ports
// for tls-port and cluster-port.

package testutil

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
)

// TLSPKI is a test CA with a server and a client certificate, all written as
// PEM files under Dir.
type TLSPKI struct {
	// Dir holds the files.
	Dir string
	// CAFile is the CA certificate; CAPool holds it.
	CAFile string
	CAPool *x509.CertPool
	// ServerCert and ServerKey are a certificate (serial 2) for 127.0.0.1,
	// ::1 and localhost, usable as server and as client certificate, the
	// way Redis's test certificates are.
	ServerCert, ServerKey string
	// ClientCert and ClientKey are a client-only certificate (serial 3).
	ClientCert, ClientKey string

	ca    *x509.Certificate
	caKey *ecdsa.PrivateKey
}

// NewTLSPKI generates a CA and its server and client certificates in a
// temporary directory.
func NewTLSPKI(t testing.TB) *TLSPKI {
	t.Helper()
	p := &TLSPKI{Dir: t.TempDir(), CAPool: x509.NewCertPool()}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "DistCache test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	if p.ca, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	p.caKey = key
	p.CAPool.AddCert(p.ca)
	p.CAFile = writePEM(t, p.Dir, "ca.crt", "CERTIFICATE", der)
	p.ServerCert, p.ServerKey = p.Issue(t, "server", 2, x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth)
	p.ClientCert, p.ClientKey = p.Issue(t, "client", 3, x509.ExtKeyUsageClientAuth)
	return p
}

// Issue signs a certificate with the given serial number and extended key
// usages for 127.0.0.1, ::1 and localhost, writes it and its key as
// name.crt and name.key, and returns their paths.
func (p *TLSPKI) Issue(t testing.TB, name string, serial int64, usage ...x509.ExtKeyUsage) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  usage,
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.ca, &key.PublicKey, p.caKey)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return writePEM(t, p.Dir, name+".crt", "CERTIFICATE", der), writePEM(t, p.Dir, name+".key", "EC PRIVATE KEY", kder)
}

// writePEM writes one PEM block to dir/name and returns the path.
func writePEM(t testing.TB, dir, name, typ string, der []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Configure sets the startup tls-* parameters of c for a TLS listener on
// tlsPort with the server certificate and the CA. tls-auth-clients stays at
// its default, yes.
func (p *TLSPKI) Configure(t testing.TB, c *config.Config, tlsPort int) {
	t.Helper()
	for _, kv := range [][2]string{
		{"tls-port", strconv.Itoa(tlsPort)},
		{"tls-cert-file", p.ServerCert},
		{"tls-key-file", p.ServerKey},
		{"tls-ca-cert-file", p.CAFile},
	} {
		if err := c.Set(kv[0], kv[1], true); err != nil {
			t.Fatal(err)
		}
	}
}

// ClientConfig returns a client configuration that trusts the CA and, when
// withCert is set, presents the client certificate.
func (p *TLSPKI) ClientConfig(t testing.TB, withCert bool) *tls.Config {
	t.Helper()
	cfg := &tls.Config{RootCAs: p.CAPool, ServerName: "localhost", MinVersion: tls.VersionTLS12}
	if withCert {
		cert, err := tls.LoadX509KeyPair(p.ClientCert, p.ClientKey)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	return cfg
}

// NewClient returns a RESP client on an established connection.
func NewClient(conn net.Conn) *Client {
	r := resp.NewReader(conn, 64*1024)
	r.MaxBulkLen = 1 << 40
	return &Client{Conn: conn, r: r, w: bufio.NewWriter(conn)}
}

// DialTLS connects to addr with TLS and completes the handshake. With TLS
// 1.3 a server that refuses the client certificate is noticed only at the
// first read, so callers check the first reply too.
func DialTLS(addr string, cfg *tls.Config) (*Client, error) {
	d := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := tls.DialWithDialer(d, "tcp", addr, cfg)
	if err != nil {
		return nil, err
	}
	return NewClient(conn), nil
}

// FreePort returns a TCP port that was free on 127.0.0.1 a moment ago, for
// parameters that cannot take 0 (tls-port, cluster-port). Another process
// may take it before the server binds it; callers that care retry.
func FreePort(t testing.TB) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close() // best-effort: the port is only being reserved
	return port
}

// EncryptKeyFile writes the key of keyFile encrypted with pass in the legacy
// OpenSSL PEM format ("Proc-Type: 4,ENCRYPTED", AES-256-CBC), the form
// tls-key-file-pass decrypts, and returns the new file's path.
func EncryptKeyFile(t testing.TB, keyFile, pass string) string {
	t.Helper()
	data, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		t.Fatalf("%s: no PEM block", keyFile)
	}
	//nolint:staticcheck // SA1019: legacy PEM encryption is exactly what is under test.
	enc, err := x509.EncryptPEMBlock(rand.Reader, block.Type, block.Bytes, []byte(pass), x509.PEMCipherAES256)
	if err != nil {
		t.Fatal(err)
	}
	path := keyFile + ".enc"
	if err := os.WriteFile(path, pem.EncodeToMemory(enc), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
