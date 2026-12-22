// Tests of the tls-port listener against in-process servers: client
// certificate policies (tls-auth-clients), the plain port alongside, a
// TLS-only server, startup refusals, CONFIG SET reloading the certificate for
// new connections (and refusing an unusable one), maxclients over TLS, and a
// peer that is not speaking TLS.

package server_test

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// startTLSServer starts a server with a plain port and a tls-port, both
// free ports, configured with pki; mutate, when not nil, runs after the TLS
// settings. It returns the server and its plain and TLS addresses.
func startTLSServer(t *testing.T, pki *testutil.TLSPKI, mutate func(c *config.Config)) (*server.Server, string, string) {
	t.Helper()
	s, addr := testutil.StartServer(t, func(c *config.Config) {
		c.Port = testutil.FreePort(t)
		pki.Configure(t, c, testutil.FreePort(t))
		if mutate != nil {
			mutate(c)
		}
	})
	if s.TLSAddr() == "" {
		t.Fatal("TLSAddr is empty")
	}
	return s, addr, s.TLSAddr()
}

// tlsPing dials addr with cfg and sends PING, returning the reply or the
// error, whichever comes first.
func tlsPing(addr string, cfg *tls.Config) (string, error) {
	c, err := testutil.DialTLS(addr, cfg)
	if err != nil {
		return "", err
	}
	defer func() { _ = c.Close() }()
	_ = c.Conn.SetDeadline(time.Now().Add(5 * time.Second))
	v, err := c.Do("PING")
	if err != nil {
		return "", err
	}
	return testutil.Render(v, false), nil
}

// peerSerial returns the serial number of the certificate the server at addr
// presents.
func peerSerial(t *testing.T, addr string, cfg *tls.Config) string {
	t.Helper()
	c, err := testutil.DialTLS(addr, cfg)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer func() { _ = c.Close() }()
	cs := c.Conn.(*tls.Conn).ConnectionState()
	if len(cs.PeerCertificates) == 0 {
		t.Fatal("no peer certificate")
	}
	return cs.PeerCertificates[0].SerialNumber.String()
}

// TestTLS_PingAndPlainPort checks a TLS client with a certificate is served
// on tls-port while the plain port keeps working, and that TLS clients show
// in CLIENT LIST like any other.
func TestTLS_PingAndPlainPort(t *testing.T) {
	pki := testutil.NewTLSPKI(t)
	_, addr, tlsAddr := startTLSServer(t, pki, nil)
	if got, err := tlsPing(tlsAddr, pki.ClientConfig(t, true)); err != nil || got != "+PONG" {
		t.Fatalf("PING over TLS: %q %v", got, err)
	}
	plain := testutil.MustDial(t, addr)
	if got := plain.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING on the plain port: %s", got)
	}

	c, err := testutil.DialTLS(tlsAddr, pki.ClientConfig(t, true))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if got := c.DoS("SET", "k", "over-tls"); got != "+OK" {
		t.Fatalf("SET over TLS: %s", got)
	}
	if got := plain.DoS("GET", "k"); got != `"over-tls"` {
		t.Errorf("GET on the plain port: %s", got)
	}
	_, tlsPort, _ := strings.Cut(tlsAddr, ":")
	if list := plain.DoS("CLIENT", "LIST"); !strings.Contains(list, "laddr=127.0.0.1:"+tlsPort) {
		t.Errorf("CLIENT LIST has no client on the TLS port: %s", list)
	}
	if got := plain.DoS("CONFIG", "GET", "tls-port"); !strings.Contains(got, tlsPort) {
		t.Errorf("CONFIG GET tls-port: %s", got)
	}
}

// TestTLS_AuthClients checks tls-auth-clients: yes refuses a client without
// a certificate, optional accepts one without but refuses a certificate the
// CA did not sign, no accepts any client.
func TestTLS_AuthClients(t *testing.T) {
	pki := testutil.NewTLSPKI(t)
	other := testutil.NewTLSPKI(t) // a CA the server does not trust
	foreign := pki.ClientConfig(t, false)
	cert, err := tls.LoadX509KeyPair(other.ClientCert, other.ClientKey)
	if err != nil {
		t.Fatal(err)
	}
	foreign.Certificates = []tls.Certificate{cert}

	for _, tc := range []struct {
		mode                      string
		noCert, withCert, foreign bool // whether each is served
	}{
		{"yes", false, true, false},
		{"optional", true, true, false},
		{"no", true, true, true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			_, _, tlsAddr := startTLSServer(t, pki, func(c *config.Config) {
				if err := c.Set("tls-auth-clients", tc.mode, true); err != nil {
					t.Fatal(err)
				}
			})
			for _, cl := range []struct {
				name string
				cfg  *tls.Config
				want bool
			}{
				{"no certificate", pki.ClientConfig(t, false), tc.noCert},
				{"CA-signed certificate", pki.ClientConfig(t, true), tc.withCert},
				{"foreign certificate", foreign, tc.foreign},
			} {
				got, err := tlsPing(tlsAddr, cl.cfg)
				served := err == nil && got == "+PONG"
				if served != cl.want {
					t.Errorf("%s: served %v (reply %q, err %v), want %v", cl.name, served, got, err, cl.want)
				}
			}
		})
	}
}

// TestTLS_ServerCertificateVerifies checks the server presents its
// certificate chain: a client trusting only the system roots refuses it,
// one trusting the CA accepts it.
func TestTLS_ServerCertificateVerifies(t *testing.T) {
	pki := testutil.NewTLSPKI(t)
	_, _, tlsAddr := startTLSServer(t, pki, nil)
	cfg := pki.ClientConfig(t, true)
	cfg.RootCAs = x509.NewCertPool()
	if _, err := tlsPing(tlsAddr, cfg); err == nil {
		t.Fatal("a client that does not trust the CA was served")
	}
	if got := peerSerial(t, tlsAddr, pki.ClientConfig(t, true)); got != "2" {
		t.Errorf("server certificate serial %s, want 2", got)
	}
}

// TestTLS_OnlyTLS checks port 0 with a tls-port serves TLS only: Addr is the
// TLS listener.
func TestTLS_OnlyTLS(t *testing.T) {
	pki := testutil.NewTLSPKI(t)
	s, addr := testutil.StartServer(t, func(c *config.Config) {
		c.Port = 0
		pki.Configure(t, c, testutil.FreePort(t))
	})
	if addr != s.TLSAddr() {
		t.Fatalf("Addr %s, TLSAddr %s: want the same (no plain listener)", addr, s.TLSAddr())
	}
	if got, err := tlsPing(addr, pki.ClientConfig(t, true)); err != nil || got != "+PONG" {
		t.Fatalf("PING: %q %v", got, err)
	}
}

// TestTLS_StartupRefusals checks a server whose TLS settings cannot work
// does not start, and says why.
func TestTLS_StartupRefusals(t *testing.T) {
	pki := testutil.NewTLSPKI(t)
	for _, tc := range []struct {
		name string
		set  [][2]string
		want string
	}{
		{"no certificate", [][2]string{{"tls-cert-file", ""}}, "tls-cert-file"},
		{"no key", [][2]string{{"tls-key-file", ""}}, "tls-key-file"},
		{"no CA", [][2]string{{"tls-ca-cert-file", ""}}, "tls-ca-cert-file or tls-ca-cert-dir"},
		{"missing certificate file", [][2]string{{"tls-cert-file", pki.Dir + "/missing.crt"}}, "missing.crt"},
		{"mismatched key", [][2]string{{"tls-key-file", pki.ClientKey}}, "tls-cert-file/tls-key-file"},
		{"missing CA file", [][2]string{{"tls-ca-cert-file", pki.Dir + "/missing-ca.crt"}}, "missing-ca.crt"},
		{"replication without certificate", [][2]string{{"tls-port", "0"}, {"tls-cert-file", ""}, {"tls-replication", "yes"}}, "tls-cert-file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := testutil.StartServerErr(t, testutil.Options{Mutate: func(c *config.Config) {
				c.Port = testutil.FreePort(t)
				pki.Configure(t, c, testutil.FreePort(t))
				for _, kv := range tc.set {
					if err := c.Set(kv[0], kv[1], true); err != nil {
						t.Fatal(err)
					}
				}
			}})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

// TestTLS_ConfigSetReload checks CONFIG SET tls-cert-file and tls-key-file
// swap the certificate for new connections while an established TLS
// connection keeps working, and that tls-auth-clients changes apply to new
// connections.
func TestTLS_ConfigSetReload(t *testing.T) {
	pki := testutil.NewTLSPKI(t)
	_, addr, tlsAddr := startTLSServer(t, pki, nil)
	plain := testutil.MustDial(t, addr)
	old, err := testutil.DialTLS(tlsAddr, pki.ClientConfig(t, true))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.Close() }()
	if got := old.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING: %s", got)
	}

	cert, key := pki.Issue(t, "server2", 42, x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth)
	if got := plain.DoS("CONFIG", "SET", "tls-cert-file", cert, "tls-key-file", key); got != "+OK" {
		t.Fatalf("CONFIG SET: %s", got)
	}
	if got := peerSerial(t, tlsAddr, pki.ClientConfig(t, true)); got != "42" {
		t.Errorf("certificate serial after CONFIG SET: %s, want 42", got)
	}
	if got := old.DoS("PING"); got != "+PONG" {
		t.Errorf("established connection after CONFIG SET: %s", got)
	}

	if got, err := tlsPing(tlsAddr, pki.ClientConfig(t, false)); err == nil && got == "+PONG" {
		t.Fatal("a client without a certificate was served with tls-auth-clients yes")
	}
	if got := plain.DoS("CONFIG", "SET", "tls-auth-clients", "no"); got != "+OK" {
		t.Fatalf("CONFIG SET tls-auth-clients: %s", got)
	}
	if got, err := tlsPing(tlsAddr, pki.ClientConfig(t, false)); err != nil || got != "+PONG" {
		t.Errorf("no certificate after tls-auth-clients no: %q %v", got, err)
	}
}

// TestTLS_ConfigSetRefused checks a CONFIG SET that would leave TLS unusable
// (a missing file, a key that does not match, a refused protocol) fails,
// leaves the parameters as they were and keeps the old certificate in use.
func TestTLS_ConfigSetRefused(t *testing.T) {
	pki := testutil.NewTLSPKI(t)
	_, addr, tlsAddr := startTLSServer(t, pki, nil)
	plain := testutil.MustDial(t, addr)
	for _, args := range [][]string{
		{"tls-cert-file", pki.Dir + "/missing.crt"},
		{"tls-key-file", pki.ClientKey},
		{"tls-cert-file", pki.ClientCert, "tls-key-file", pki.Dir + "/missing.key"},
		{"tls-ca-cert-file", pki.Dir + "/missing-ca.crt"},
		{"tls-protocols", "TLSv1.1"},
	} {
		got := plain.DoS(append([]string{"CONFIG", "SET"}, args...)...)
		if !strings.HasPrefix(got, "-ERR") {
			t.Errorf("CONFIG SET %v: %s, want an error", args, got)
		}
	}
	for name, want := range map[string]string{
		"tls-cert-file": pki.ServerCert, "tls-key-file": pki.ServerKey, "tls-ca-cert-file": pki.CAFile, "tls-protocols": "",
	} {
		v, err := plain.Do("CONFIG", "GET", name)
		if err != nil || len(v.Elems) != 2 || string(v.Elems[1].Str) != want {
			t.Errorf("CONFIG GET %s after refused sets: %s, want %q", name, testutil.Render(v, false), want)
		}
	}
	if got := peerSerial(t, tlsAddr, pki.ClientConfig(t, true)); got != "2" {
		t.Errorf("certificate serial after refused sets: %s, want 2", got)
	}
}

// TestTLS_MaxClients checks maxclients refuses a TLS client over TLS, with
// the plain port's error reply.
func TestTLS_MaxClients(t *testing.T) {
	pki := testutil.NewTLSPKI(t)
	_, _, tlsAddr := startTLSServer(t, pki, func(c *config.Config) {
		if err := c.Set("maxclients", "1", true); err != nil {
			t.Fatal(err)
		}
	})
	first, err := testutil.DialTLS(tlsAddr, pki.ClientConfig(t, true))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	if got := first.DoS("PING"); got != "+PONG" {
		t.Fatalf("first client: %s", got)
	}
	second, err := testutil.DialTLS(tlsAddr, pki.ClientConfig(t, true))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	_ = second.Conn.SetDeadline(time.Now().Add(5 * time.Second))
	v, err := second.Read()
	if err != nil || testutil.Render(v, false) != "-ERR max number of clients reached" {
		t.Errorf("second client: %s %v", testutil.Render(v, false), err)
	}
}

// TestTLS_NotTLSPeer checks clients that do not speak TLS on tls-port (plain
// RESP, random bytes, connections that close at once, one that stalls) are dropped without harm and the server keeps serving TLS and
// plain clients.
func TestTLS_NotTLSPeer(t *testing.T) {
	pki := testutil.NewTLSPKI(t)
	_, addr, tlsAddr := startTLSServer(t, pki, nil)
	plain := testutil.MustDial(t, addr)
	before := clField(plain, "connected_clients", "INFO", "clients")

	// A stalled peer holds only its own goroutine.
	stalled, err := net.Dial("tcp", tlsAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stalled.Close() }()
	// A peer that connects and leaves at once.
	for range 20 {
		if conn, err := net.Dial("tcp", tlsAddr); err == nil {
			_ = conn.Close()
		}
	}
	for _, junk := range []string{"PING\r\n", "*1\r\n$4\r\nPING\r\n", "\x16\x03\x01\x00\x05hello", strings.Repeat("\x00", 4096)} {
		conn, err := net.Dial("tcp", tlsAddr)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = conn.Write([]byte(junk))
		buf := make([]byte, 512)
		n, err := conn.Read(buf)
		for err == nil {
			// Only a TLS alert may come back, never a RESP reply.
			if n > 0 && (buf[0] == '+' || buf[0] == '-') {
				t.Errorf("%q: got a RESP reply %q", junk, buf[:n])
			}
			n, err = conn.Read(buf)
		}
		if err != io.EOF && !isReset(err) {
			t.Errorf("%q: read ended with %v, want the server to close", junk, err)
		}
		_ = conn.Close()
	}
	if got, err := tlsPing(tlsAddr, pki.ClientConfig(t, true)); err != nil || got != "+PONG" {
		t.Fatalf("PING over TLS after junk: %q %v", got, err)
	}
	if got := plain.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING on the plain port after junk: %s", got)
	}
	// The TLS PING's own client leaves the count asynchronously after its
	// close, so wait for it; a failed handshake that counted would keep the
	// number above before for good.
	waitFor(t, "connected_clients back to "+before+" (failed handshakes must not count)", func() bool {
		return clField(plain, "connected_clients", "INFO", "clients") == before
	})
}

// isReset reports whether err is a connection reset, which a peer closing
// with unread input may cause.
func isReset(err error) bool {
	if err == nil {
		return false
	}
	// Windows reports a reset as WSAECONNRESET (10054, "forcibly closed by
	// the remote host") or WSAECONNABORTED (10053).
	var errno syscall.Errno
	if errors.As(err, &errno) && (errno == 10053 || errno == 10054) {
		return true
	}
	return strings.Contains(err.Error(), "reset") || strings.Contains(err.Error(), "broken pipe")
}

// TestTLS_Protocols checks tls-protocols TLSv1.3 refuses a TLS 1.2-only
// client and TLSv1.2 serves it.
func TestTLS_Protocols(t *testing.T) {
	pki := testutil.NewTLSPKI(t)
	for _, tc := range []struct {
		protocols string
		served    bool
	}{{"TLSv1.3", false}, {"TLSv1.2", true}, {"TLSv1.2 TLSv1.3", true}} {
		t.Run(strings.ReplaceAll(tc.protocols, " ", "+"), func(t *testing.T) {
			_, _, tlsAddr := startTLSServer(t, pki, func(c *config.Config) {
				if err := c.Set("tls-protocols", tc.protocols, true); err != nil {
					t.Fatal(err)
				}
			})
			cfg := pki.ClientConfig(t, true)
			cfg.MaxVersion = tls.VersionTLS12
			got, err := tlsPing(tlsAddr, cfg)
			if served := err == nil && got == "+PONG"; served != tc.served {
				t.Errorf("TLS 1.2 client served %v (%q %v), want %v", served, got, err, tc.served)
			}
		})
	}
}

// TestTLS_EncryptedKey checks a legacy-encrypted server key loads with
// tls-key-file-pass and a wrong passphrase fails the start.
func TestTLS_EncryptedKey(t *testing.T) {
	pki := testutil.NewTLSPKI(t)
	encKey := testutil.EncryptKeyFile(t, pki.ServerKey, "s3cret")
	_, _, tlsAddr := startTLSServer(t, pki, func(c *config.Config) {
		for _, kv := range [][2]string{{"tls-key-file", encKey}, {"tls-key-file-pass", "s3cret"}} {
			if err := c.Set(kv[0], kv[1], true); err != nil {
				t.Fatal(err)
			}
		}
	})
	if got, err := tlsPing(tlsAddr, pki.ClientConfig(t, true)); err != nil || got != "+PONG" {
		t.Fatalf("PING: %q %v", got, err)
	}
	err := testutil.StartServerErr(t, testutil.Options{Mutate: func(c *config.Config) {
		c.Port = testutil.FreePort(t)
		pki.Configure(t, c, testutil.FreePort(t))
		for _, kv := range [][2]string{{"tls-key-file", encKey}, {"tls-key-file-pass", "wrong"}} {
			if err := c.Set(kv[0], kv[1], true); err != nil {
				t.Fatal(err)
			}
		}
	}})
	// Usually "cannot decrypt the key"; a wrong passphrase can also yield
	// garbage that only fails as a key, so any refusal naming the key counts.
	if err == nil || !strings.Contains(err.Error(), "tls-key-file") {
		t.Errorf("wrong passphrase: %v", err)
	}
}

// tlsPortOf returns the port of a host:port address.
func tlsPortOf(t *testing.T, addr string) int {
	t.Helper()
	_, p, _ := net.SplitHostPort(addr)
	n, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
