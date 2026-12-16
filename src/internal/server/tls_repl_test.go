// Tests of replication over TLS (tls-replication): a replica reaches its
// master's tls-port with the server or the client certificate, and refuses
// a master whose certificate its CA did not sign.

package server_test

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// startTLSReplica starts a replica with tls-replication yes and the given
// tls-* settings; it has no tls-port of its own.
func startTLSReplica(t *testing.T, set [][2]string) *testutil.Client {
	t.Helper()
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		for _, kv := range append([][2]string{{"tls-replication", "yes"}}, set...) {
			if err := c.Set(kv[0], kv[1], true); err != nil {
				t.Fatal(err)
			}
		}
	})
	return testutil.MustDial(t, addr)
}

// TestTLS_Replication checks a replica with tls-replication yes syncs from
// its master's tls-port, presenting tls-cert-file (no client certificate
// configured) or tls-client-cert-file, and keeps receiving the stream.
func TestTLS_Replication(t *testing.T) {
	pki := testutil.NewTLSPKI(t)
	_, maddr, mtls := startTLSServer(t, pki, nil)
	m := testutil.MustDial(t, maddr)
	mustDo(t, m, "+OK", "SET", "before", "1")
	host, port, _ := net.SplitHostPort(mtls)

	for _, tc := range []struct {
		name string
		set  [][2]string
	}{
		{"server certificate", [][2]string{
			{"tls-cert-file", pki.ServerCert}, {"tls-key-file", pki.ServerKey}, {"tls-ca-cert-file", pki.CAFile}}},
		{"client certificate", [][2]string{
			{"tls-cert-file", pki.ServerCert}, {"tls-key-file", pki.ServerKey}, {"tls-ca-cert-file", pki.CAFile},
			{"tls-client-cert-file", pki.ClientCert}, {"tls-client-key-file", pki.ClientKey}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := startTLSReplica(t, tc.set)
			mustDo(t, r, "+OK", "REPLICAOF", host, port)
			waitInfoField(t, r, "replication", "master_link_status:up")
			waitFor(t, "the snapshot to arrive", func() bool { return r.DoS("GET", "before") == `"1"` })
			mustDo(t, m, "+OK", "SET", "after:"+tc.name, "2")
			waitFor(t, "the stream to arrive", func() bool { return r.DoS("GET", "after:"+tc.name) == `"2"` })
		})
	}
}

// TestTLS_ReplicationRefused checks the link stays down when the replica
// does not speak TLS to a tls-port, or does not trust the master's CA.
func TestTLS_ReplicationRefused(t *testing.T) {
	pki, other := testutil.NewTLSPKI(t), testutil.NewTLSPKI(t)
	_, _, mtls := startTLSServer(t, pki, nil)
	host, port, _ := net.SplitHostPort(mtls)

	plain := testutil.MustDial(t, func() string {
		_, addr := testutil.StartServer(t, nil)
		return addr
	}())
	untrusting := startTLSReplica(t, [][2]string{
		{"tls-cert-file", other.ServerCert}, {"tls-key-file", other.ServerKey}, {"tls-ca-cert-file", other.CAFile}})
	for _, r := range []*testutil.Client{plain, untrusting} {
		mustDo(t, r, "+OK", "REPLICAOF", host, port)
	}
	time.Sleep(1500 * time.Millisecond)
	for name, r := range map[string]*testutil.Client{"plain": plain, "untrusting": untrusting} {
		if info := r.DoS("INFO", "replication"); !strings.Contains(info, "master_link_status:down") {
			t.Errorf("%s replica: link not down: %s", name, info)
		}
	}
}
