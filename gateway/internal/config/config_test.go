// Tests of settings precedence (default < file < environment < flags),
// the config file format, sizes, lists, the upstream password sources and
// validation.

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

var base = []string{"--dev-self-signed", "--tokens", "t.json"}

func TestDefaults(t *testing.T) {
	c, err := Load(base, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != ":8443" || c.HTTP3 != "auto" || c.Upstreams.String() != "127.0.0.1:7390" ||
		c.MaxBody != 1<<20 || c.MaxValue != 512<<10 || c.MaxKey != 512 || c.MaxMGet != 100 || c.MaxBatch != 100 ||
		!c.Compress || c.CompressMin != 1<<10 {
		t.Errorf("defaults = %+v", c)
	}
}

func TestPrecedence(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "gw.conf")
	body := "# gateway\nlisten :9000\nmax-value 64kb\ncompress false\ncompress-min 4kb\nupstream a:1, b:2\ncors-origins \"https://x.example\"\nlog-level debug\n"
	if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	e := env(map[string]string{"DISTCACHE_GATEWAY_LISTEN": ":9100", "DISTCACHE_GATEWAY_MAX_MGET": "7", "DISTCACHE_GATEWAY_LOG_LEVEL": "warn"})
	c, err := Load(append([]string{"--config", conf, "--log-level", "error"}, base...), e)
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != ":9100" {
		t.Errorf("listen = %s, want the environment's", c.Listen)
	}
	if c.MaxValue != 64<<10 || c.Upstreams.String() != "a:1,b:2" || c.CORSOrigins.String() != "https://x.example" {
		t.Errorf("file values = %v %v %v", c.MaxValue, c.Upstreams, c.CORSOrigins)
	}
	if c.Compress || c.CompressMin != 4<<10 {
		t.Errorf("compress = %v, compress-min = %d, want the file's", c.Compress, c.CompressMin)
	}
	if c.MaxMGet != 7 {
		t.Errorf("max-mget = %d, want 7 from the environment", c.MaxMGet)
	}
	if c.LogLevel != "error" {
		t.Errorf("log-level = %s, want the flag's", c.LogLevel)
	}
	if _, err := Load(append([]string{"--config=" + conf}, base...), env(nil)); err != nil {
		t.Errorf("--config=path: %v", err)
	}
}

func TestConfigFileErrors(t *testing.T) {
	dir := t.TempDir()
	for _, body := range []string{"nosuch 1\n", "max-body lots\n", "config other\n"} {
		conf := filepath.Join(dir, "bad.conf")
		if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(append([]string{"--config", conf}, base...), env(nil)); err == nil {
			t.Errorf("config %q accepted", body)
		}
	}
	if _, err := Load(append([]string{"--config", filepath.Join(dir, "missing")}, base...), env(nil)); err == nil {
		t.Error("missing config file accepted")
	}
}

func TestSize(t *testing.T) {
	for in, want := range map[string]Size{"100": 100, "1kb": 1024, "2MB": 2 << 20, "1gb": 1 << 30, "5b": 5, " 3 kb ": 3072} {
		var s Size
		if err := s.Set(in); err != nil || s != want {
			t.Errorf("Size(%q) = %d, %v; want %d", in, s, err, want)
		}
	}
	for _, bad := range []string{"", "0", "-1", "kb", "1tb", "1.5mb"} {
		var s Size
		if err := s.Set(bad); err == nil {
			t.Errorf("Size(%q) accepted", bad)
		}
	}
}

func TestUpstreamPassword(t *testing.T) {
	dir := t.TempDir()
	pw := filepath.Join(dir, "pw")
	if err := os.WriteFile(pw, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(append([]string{"--upstream-password-file", pw}, base...), env(map[string]string{"DISTCACHE_GATEWAY_UPSTREAM_PASSWORD": "from-env"}))
	if err != nil || c.UpstreamPassword != "from-file" {
		t.Errorf("file password = %q, %v", c.UpstreamPassword, err)
	}
	c, err = Load(base, env(map[string]string{"DISTCACHE_GATEWAY_UPSTREAM_PASSWORD": "from-env", "DISTCACHE_GATEWAY_UPSTREAM_USER": "gw"}))
	if err != nil || c.UpstreamPassword != "from-env" || c.UpstreamUser != "gw" {
		t.Errorf("env password = %q user %q, %v", c.UpstreamPassword, c.UpstreamUser, err)
	}
	c, err = Load(base, env(map[string]string{"DISTCACHE_GATEWAY_UPSTREAM_PASSWORD_FILE": pw}))
	if err != nil || c.UpstreamPassword != "from-file" {
		t.Errorf("password file from env = %q, %v", c.UpstreamPassword, err)
	}
	empty := filepath.Join(dir, "empty")
	_ = os.WriteFile(empty, []byte("\n"), 0o600)
	if _, err := Load(append([]string{"--upstream-password-file", empty}, base...), env(nil)); err == nil {
		t.Error("empty password file accepted")
	}
	// There is no flag that takes the password itself.
	if _, err := Load(append([]string{"--upstream-password", "x"}, base...), env(nil)); err == nil {
		t.Error("--upstream-password accepted")
	}
}

func TestValidation(t *testing.T) {
	cases := map[string][]string{
		"no tls":           {"--tokens", "t.json"},
		"cert without key": {"--tokens", "t.json", "--tls-cert", "c.pem"},
		"dev and cert":     {"--tokens", "t.json", "--dev-self-signed", "--tls-cert", "c", "--tls-key", "k"},
		"no tokens":        {"--dev-self-signed"},
		"bad http3":        append([]string{"--http3", "maybe"}, base...),
		"bad log format":   append([]string{"--log-format", "xml"}, base...),
		"value > body":     append([]string{"--max-value", "2mb", "--max-body", "1mb"}, base...),
		"empty upstream":   append([]string{"--upstream", ""}, base...),
		"stray argument":   append([]string{"extra"}, base...),
		"negative ttl cap": append([]string{"--max-ttl", "-1"}, base...),
		"zero batch":       append([]string{"--max-batch", "0"}, base...),
	}
	for name, args := range cases {
		if _, err := Load(args, env(nil)); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "from-") {
			t.Errorf("%s: error mentions a secret: %v", name, err)
		}
	}
	if _, err := Load(base, env(map[string]string{"DISTCACHE_GATEWAY_MAX_KEY": "x"})); err == nil {
		t.Error("bad environment value accepted")
	}
}
