// Tests for the tls-* parameters: defaults, parsing, CONFIG SET validation
// and mutability, and the startup checks of Validate.

package config

import (
	"strings"
	"testing"
)

// TestTLS_Defaults checks the Redis 8.4 defaults of every tls-* parameter as
// CONFIG GET reports them.
func TestTLS_Defaults(t *testing.T) {
	c := Default()
	want := map[string]string{
		"tls-port":                  "0",
		"tls-cert-file":             "",
		"tls-key-file":              "",
		"tls-key-file-pass":         "",
		"tls-client-cert-file":      "",
		"tls-client-key-file":       "",
		"tls-client-key-file-pass":  "",
		"tls-ca-cert-file":          "",
		"tls-ca-cert-dir":           "",
		"tls-dh-params-file":        "",
		"tls-protocols":             "",
		"tls-ciphers":               "",
		"tls-ciphersuites":          "",
		"tls-prefer-server-ciphers": "no",
		"tls-session-caching":       "yes",
		"tls-session-cache-size":    "20480",
		"tls-session-cache-timeout": "300",
		"tls-auth-clients":          "yes",
		"tls-replication":           "no",
		"tls-cluster":               "no",
	}
	got := map[string]string{}
	for _, kv := range c.Get("tls-*") {
		got[kv[0]] = kv[1]
	}
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			t.Errorf("%s: got %q (present %v), want %q", k, g, ok, v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("CONFIG GET tls-* returned %d parameters, want %d: %v", len(got), len(want), got)
	}
	ts := c.TLS()
	if ts.Enabled() {
		t.Error("TLS enabled by default")
	}
	if err := c.Validate(); err != nil {
		t.Errorf("Validate with TLS off: %v", err)
	}
}

// TestTLS_ParseArgs checks that the tls-* parameters parse from the command
// line and a config file into TLSSettings.
func TestTLS_ParseArgs(t *testing.T) {
	c := Default()
	err := c.ParseArgs([]string{"--tls-port", "6390", "--port", "0",
		"--tls-cert-file", "/c/server.crt", "--tls-key-file", "/c/server.key",
		"--tls-ca-cert-file", "/c/ca.crt", "--tls-auth-clients", "optional",
		"--tls-replication", "yes", "--tls-cluster", "yes", "--tls-protocols", "TLSv1.3",
		"--tls-ciphers", "ECDHE-RSA-AES128-GCM-SHA256:ECDHE-ECDSA-AES256-GCM-SHA384"})
	if err != nil {
		t.Fatal(err)
	}
	ts := c.TLS()
	if ts.Port != 6390 || ts.CertFile != "/c/server.crt" || ts.KeyFile != "/c/server.key" ||
		ts.CACertFile != "/c/ca.crt" || ts.AuthClients != TLSAuthClientsOptional ||
		!ts.Replication || !ts.Cluster || ts.Protocols != "TLSv1.3" || c.Port != 0 {
		t.Fatalf("parsed %+v port %d", ts, c.Port)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}

	dir := t.TempDir()
	f := writeFile(t, dir, "d.conf", "tls-port 6391\ntls-cert-file a.crt\ntls-key-file a.key\ntls-auth-clients no\n")
	c = Default()
	if err := c.LoadFile(f); err != nil {
		t.Fatal(err)
	}
	if ts := c.TLS(); ts.Port != 6391 || ts.AuthClients != TLSAuthClientsNo {
		t.Fatalf("from file: %+v", ts)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("tls-auth-clients no needs no CA: %v", err)
	}
}

// TestTLS_Protocols checks the accepted and refused tls-protocols values.
func TestTLS_Protocols(t *testing.T) {
	for _, v := range []string{"", "TLSv1.2", "TLSv1.3", "TLSv1.2 TLSv1.3", "tlsv1.3 tlsv1.2"} {
		if err := Default().Set("tls-protocols", v, true); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
	for _, v := range []string{"TLSv1", "TLSv1.1", "TLSv1.1 TLSv1.2", "SSLv3", "TLSv2"} {
		err := Default().Set("tls-protocols", v, true)
		if err == nil {
			t.Errorf("%q accepted", v)
			continue
		}
		if strings.HasPrefix(v, "TLSv1.1") || v == "TLSv1" {
			if !strings.Contains(err.Error(), "not supported") {
				t.Errorf("%q: got %v, want a \"not supported\" error", v, err)
			}
		}
	}
}

// TestTLS_AuthClients checks tls-auth-clients: yes, no and optional in any
// case, and nothing else.
func TestTLS_AuthClients(t *testing.T) {
	c := Default()
	for in, want := range map[string]string{"yes": "yes", "NO": "no", "Optional": "optional"} {
		if err := c.Set("tls-auth-clients", in, false); err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if got := c.TLS().AuthClients; got != want {
			t.Errorf("%s: got %q, want %q", in, got, want)
		}
	}
	err := c.Set("tls-auth-clients", "maybe", false)
	if err == nil || !strings.Contains(err.Error(), "no, yes, optional") {
		t.Errorf("maybe: got %v", err)
	}
	info, _ := c.Info("tls-auth-clients")
	if info.Kind != KindEnum || len(info.Options) != 3 {
		t.Errorf("info %+v", info)
	}
}

// TestTLS_CiphersValidated checks that tls-ciphers and tls-ciphersuites
// refuse unknown names and accept OpenSSL and IANA names.
func TestTLS_CiphersValidated(t *testing.T) {
	c := Default()
	if err := c.Set("tls-ciphers", "ECDHE-RSA-AES256-GCM-SHA384:TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256", false); err != nil {
		t.Errorf("valid ciphers: %v", err)
	}
	if err := c.Set("tls-ciphers", "NOPE-CIPHER", false); err == nil || !strings.Contains(err.Error(), "NOPE-CIPHER") {
		t.Errorf("unknown cipher: %v", err)
	}
	if got := c.TLS().Ciphers; got != "ECDHE-RSA-AES256-GCM-SHA384:TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256" {
		t.Errorf("a refused value replaced the old one: %q", got)
	}
	if err := c.Set("tls-ciphersuites", "TLS_AES_256_GCM_SHA384:TLS_CHACHA20_POLY1305_SHA256", false); err != nil {
		t.Errorf("valid suites: %v", err)
	}
	if err := c.Set("tls-ciphersuites", "TLS_NOPE", false); err == nil {
		t.Error("unknown suite accepted")
	}
}

// TestTLS_Mutability checks which tls-* parameters CONFIG SET may change:
// tls-port and tls-cluster are fixed at startup like port.
func TestTLS_Mutability(t *testing.T) {
	c := Default()
	for _, n := range []string{"tls-port", "tls-cluster"} {
		if c.Mutable(n) {
			t.Errorf("%s is mutable", n)
		}
		if err := c.Set(n, "0", false); err == nil {
			t.Errorf("CONFIG SET %s succeeded", n)
		}
	}
	for _, n := range TLSReloadParams {
		if !c.Mutable(n) {
			t.Errorf("%s is not mutable", n)
		}
		if !IsTLSReloadParam(strings.ToUpper(n)) {
			t.Errorf("IsTLSReloadParam(%s) false", n)
		}
	}
	if IsTLSReloadParam("tls-port") || IsTLSReloadParam("port") {
		t.Error("IsTLSReloadParam true for a startup-only parameter")
	}
	for _, n := range []string{"tls-dh-params-file", "tls-session-cache-size"} {
		if info, _ := c.Info(n); !info.Ignored {
			t.Errorf("%s not marked ignored", n)
		}
	}
	if err := c.Set("tls-session-cache-size", "-1", false); err == nil {
		t.Error("negative tls-session-cache-size accepted")
	}
}

// TestTLS_Validate checks the startup checks: a TLS port, TLS replication or
// TLS cluster needs a certificate and key, and a CA unless clients are not
// verified and neither replication nor the cluster use TLS; and tls-port must
// not collide with another listener.
func TestTLS_Validate(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string // "" for no error
	}{
		{[]string{"--tls-port", "6390"}, "no tls-cert-file"},
		{[]string{"--tls-port", "6390", "--tls-cert-file", "c"}, "no tls-key-file"},
		{[]string{"--tls-port", "6390", "--tls-cert-file", "c", "--tls-key-file", "k"}, "tls-ca-cert-file or tls-ca-cert-dir"},
		{[]string{"--tls-port", "6390", "--tls-cert-file", "c", "--tls-key-file", "k", "--tls-auth-clients", "optional"}, "tls-ca-cert-file or tls-ca-cert-dir"},
		{[]string{"--tls-port", "6390", "--tls-cert-file", "c", "--tls-key-file", "k", "--tls-auth-clients", "no"}, ""},
		{[]string{"--tls-port", "6390", "--tls-cert-file", "c", "--tls-key-file", "k", "--tls-auth-clients", "no", "--tls-replication", "yes"}, "tls-ca-cert-file or tls-ca-cert-dir"},
		{[]string{"--tls-port", "6390", "--tls-cert-file", "c", "--tls-key-file", "k", "--tls-ca-cert-dir", "d"}, ""},
		{[]string{"--tls-replication", "yes"}, "no tls-cert-file"},
		{[]string{"--tls-cluster", "yes", "--tls-cert-file", "c", "--tls-key-file", "k", "--tls-ca-cert-file", "ca"}, ""},
		{[]string{"--port", "6390", "--tls-port", "6390", "--tls-cert-file", "c", "--tls-key-file", "k", "--tls-auth-clients", "no"}, "same as port"},
		{[]string{"--tls-cert-file", "c"}, ""}, // TLS off: nothing is checked
	} {
		c := Default()
		if err := c.ParseArgs(tc.args); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		err := c.Validate()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%v: %v", tc.args, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%v: got %v, want an error containing %q", tc.args, err, tc.want)
		}
	}
}
