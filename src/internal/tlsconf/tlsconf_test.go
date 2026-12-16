// Unit tests for the TLS helpers: protocol and cipher lists, CA files and
// directories, key pairs with legacy-encrypted and PKCS#8-encrypted keys,
// and chain-only peer verification.

package tlsconf

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testCA is a CA that signs leaf certificates for the tests.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	der  []byte
}

// newTestCA generates a self-signed CA.
func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return &testCA{cert: cert, key: key, der: der}
}

// leaf issues a certificate with the given usage (no names) and returns it
// with its key.
func (ca *testCA) leaf(t *testing.T, usage x509.ExtKeyUsage) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "node"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return cert, key
}

// writePEM writes blocks to dir/name and returns the path.
func writePEM(t *testing.T, dir, name string, blocks ...*pem.Block) string {
	t.Helper()
	var b []byte
	for _, bl := range blocks {
		b = append(b, pem.EncodeToMemory(bl)...)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseProtocols(t *testing.T) {
	for _, tc := range []struct {
		in       string
		min, max uint16
		err      string
	}{
		{"", tls.VersionTLS12, tls.VersionTLS13, ""},
		{"TLSv1.2", tls.VersionTLS12, tls.VersionTLS12, ""},
		{"tlsv1.3", tls.VersionTLS13, tls.VersionTLS13, ""},
		{"TLSv1.3 TLSv1.2", tls.VersionTLS12, tls.VersionTLS13, ""},
		{"TLSv1", 0, 0, "not supported"},
		{"TLSv1.2 TLSv1.1", 0, 0, "not supported"},
		{"SSLv3", 0, 0, "invalid protocol"},
	} {
		lo, hi, err := ParseProtocols(tc.in)
		switch {
		case tc.err != "":
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%q: got %v, want %q", tc.in, err, tc.err)
			}
		case err != nil || lo != tc.min || hi != tc.max:
			t.Errorf("%q: got %x %x %v", tc.in, lo, hi, err)
		}
	}
}

func TestParseCiphers(t *testing.T) {
	ids, err := ParseCiphers("ECDHE-RSA-AES128-GCM-SHA256: ecdhe-ecdsa-aes256-gcm-sha384 :TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256")
	if err != nil || len(ids) != 3 || ids[0] != tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256 ||
		ids[2] != tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256 {
		t.Fatalf("got %v %v", ids, err)
	}
	var unknown *UnknownNameError
	if _, err := ParseCiphers("AES128-SHA:NOPE"); !errors.As(err, &unknown) || unknown.Name != "NOPE" {
		t.Errorf("unknown: %v", err)
	}
	if _, err := ParseCiphers(" : "); !errors.Is(err, ErrNoCipher) {
		t.Errorf("empty: %v", err)
	}
	if err := CheckCipherSuites("TLS_AES_128_GCM_SHA256:TLS_AES_256_GCM_SHA384"); err != nil {
		t.Errorf("suites: %v", err)
	}
	if err := CheckCipherSuites("TLS_AES_128_CCM_SHA256"); !errors.As(err, &unknown) {
		t.Errorf("unknown suite: %v", err)
	}
}

func TestLoadCAPool(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCA(t)
	file := writePEM(t, dir, "ca.crt", &pem.Block{Type: "CERTIFICATE", Bytes: ca.der})
	if _, err := LoadCAPool(file, ""); err != nil {
		t.Errorf("file: %v", err)
	}
	cadir := filepath.Join(dir, "cadir")
	if err := os.Mkdir(cadir, 0o700); err != nil {
		t.Fatal(err)
	}
	writePEM(t, cadir, "a1b2c3d4.0", &pem.Block{Type: "CERTIFICATE", Bytes: ca.der})
	if err := os.WriteFile(filepath.Join(cadir, "README"), []byte("not a cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	pool, err := LoadCAPool("", cadir)
	if err != nil {
		t.Fatalf("dir: %v", err)
	}
	leaf, _ := ca.leaf(t, x509.ExtKeyUsageServerAuth)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool}); err != nil {
		t.Errorf("a leaf of the CA in the directory does not verify: %v", err)
	}
	notCert := writePEM(t, dir, "empty.pem", &pem.Block{Type: "NOTHING", Bytes: []byte{1}})
	if _, err := LoadCAPool(notCert, ""); !errors.Is(err, ErrNoCertificate) {
		t.Errorf("no certificate: %v", err)
	}
	if _, err := LoadCAPool(filepath.Join(dir, "missing"), ""); err == nil {
		t.Error("missing file accepted")
	}
	if _, err := LoadCAPool("", ""); err == nil {
		t.Error("no file and no directory accepted")
	}
}

func TestLoadKeyPair(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCA(t)
	leaf, key := ca.leaf(t, x509.ExtKeyUsageServerAuth)
	certFile := writePEM(t, dir, "s.crt", &pem.Block{Type: "CERTIFICATE", Bytes: leaf.Raw})
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	plain := writePEM(t, dir, "s.key", &pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})
	if _, err := LoadKeyPair(certFile, plain, ""); err != nil {
		t.Errorf("plain key: %v", err)
	}
	if _, err := LoadKeyPair(certFile, plain, "ignored"); err != nil {
		t.Errorf("plain key with a passphrase: %v", err)
	}

	//nolint:staticcheck // SA1019: legacy PEM encryption is what is under test.
	enc, err := x509.EncryptPEMBlock(rand.Reader, "EC PRIVATE KEY", kder, []byte("pw"), x509.PEMCipherAES256)
	if err != nil {
		t.Fatal(err)
	}
	encFile := writePEM(t, dir, "enc.key", enc)
	if _, err := LoadKeyPair(certFile, encFile, "pw"); err != nil {
		t.Errorf("legacy-encrypted key: %v", err)
	}
	if _, err := LoadKeyPair(certFile, encFile, ""); err == nil || !strings.Contains(err.Error(), "no passphrase") {
		t.Errorf("legacy-encrypted key without a passphrase: %v", err)
	}
	if _, err := LoadKeyPair(certFile, encFile, "wrong"); err == nil {
		t.Error("wrong passphrase accepted")
	}

	pkcs8 := writePEM(t, dir, "p8.key", &pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: []byte{0x30, 0}})
	if _, err := LoadKeyPair(certFile, pkcs8, "pw"); err == nil || !strings.Contains(err.Error(), "PKCS#8") {
		t.Errorf("PKCS#8-encrypted key: %v", err)
	}
	if _, err := LoadKeyPair(filepath.Join(dir, "missing.crt"), plain, ""); err == nil || !strings.Contains(err.Error(), "missing.crt") {
		t.Errorf("missing certificate: %v", err)
	}
}

func TestVerifyChain(t *testing.T) {
	ca, other := newTestCA(t), newTestCA(t)
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	verify := VerifyChain(roots, x509.ExtKeyUsageServerAuth)

	server, _ := ca.leaf(t, x509.ExtKeyUsageServerAuth)
	// No names on the certificate: only the chain is checked.
	if err := verify(tls.ConnectionState{PeerCertificates: []*x509.Certificate{server}}); err != nil {
		t.Errorf("CA-signed certificate without names: %v", err)
	}
	foreign, _ := other.leaf(t, x509.ExtKeyUsageServerAuth)
	if err := verify(tls.ConnectionState{PeerCertificates: []*x509.Certificate{foreign}}); err == nil {
		t.Error("certificate of another CA accepted")
	}
	clientOnly, _ := ca.leaf(t, x509.ExtKeyUsageClientAuth)
	if err := verify(tls.ConnectionState{PeerCertificates: []*x509.Certificate{clientOnly}}); err == nil {
		t.Error("client-only certificate accepted as a server")
	}
	if err := verify(tls.ConnectionState{}); err == nil {
		t.Error("no certificate accepted")
	}
}
