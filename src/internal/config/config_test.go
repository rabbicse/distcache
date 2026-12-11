// Tests for configuration parsing: command-line pairs and config files with
// includes, runtime CONFIG SET validation, CONFIG REWRITE round trips, the
// web-* parameters and the web-port/port start-up check.

package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseArgs_Pairs(t *testing.T) {
	c := Default()
	err := c.ParseArgs([]string{"--port", "6380", "--appendonly", "yes", "--save", "60", "1", "300", "10"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Port != 6380 {
		t.Errorf("port got %d, want 6380", c.Port)
	}
	if !c.AppendOnly.Load() {
		t.Error("appendonly not enabled")
	}
	if want := [][2]int64{{60, 1}, {300, 10}}; !reflect.DeepEqual(c.Save, want) {
		t.Errorf("save got %v, want %v", c.Save, want)
	}
}

func TestParseArgs_ConfigFileThenOverride(t *testing.T) {
	path := writeFile(t, t.TempDir(), "redis.conf", "port 7000\n")
	c := Default()
	if err := c.ParseArgs([]string{path, "--port", "7001"}); err != nil {
		t.Fatal(err)
	}
	if c.Port != 7001 {
		t.Errorf("port got %d, want 7001", c.Port)
	}
	if c.ConfigFile != path {
		t.Errorf("ConfigFile got %q, want %q", c.ConfigFile, path)
	}
	c2 := Default()
	if err := c2.ParseArgs([]string{path}); err != nil || c2.Port != 7000 {
		t.Errorf("file only got port %d err %v, want 7000", c2.Port, err)
	}
}

func TestParseArgs_Errors(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"missing file", []string{filepath.Join(t.TempDir(), "nope.conf")}, ""},
		{"single dash flag", []string{"-port", "1"}, "unexpected argument"},
		{"bad port", []string{"--port", "99999"}, "between 0 and 65535"},
		{"unknown option", []string{"--bogus", "1"}, "Unknown option"},
		{"listenAddr missing value", []string{"-listenAddr"}, "missing value"},
		{"listenAddr no port", []string{"-listenAddr", "localhost"}, "host:port"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := Default().ParseArgs(tc.args)
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %q, want substring %q", err, tc.want)
			}
		})
	}
}

func TestLegacyListenAddr(t *testing.T) {
	c := Default()
	if err := c.ParseArgs([]string{"-listenAddr", "127.0.0.1:6400"}); err != nil {
		t.Fatal(err)
	}
	if c.Port != 6400 || !slices.Equal(c.Bind, []string{"127.0.0.1"}) {
		t.Errorf("got bind=%v port=%d", c.Bind, c.Port)
	}
	c = Default()
	if err := c.ParseArgs([]string{"--listenAddr", ":6401"}); err != nil {
		t.Fatal(err)
	}
	if c.Port != 6401 || !slices.Equal(c.Bind, []string{"0.0.0.0"}) {
		t.Errorf("empty host should keep bind: bind=%v port=%d", c.Bind, c.Port)
	}
}

func TestLoadFile_Include(t *testing.T) {
	dir := t.TempDir()
	inc := writeFile(t, dir, "inc.conf", "port 7100\nmaxclients 42\n")
	main := writeFile(t, dir, "main.conf", "# comment\n\ninclude "+inc+"\nhz 20\nrequirepass \"se cret\"\n")
	c := Default()
	if err := c.LoadFile(main); err != nil {
		t.Fatal(err)
	}
	if c.Port != 7100 || c.MaxClients.Load() != 42 || c.Hz.Load() != 20 {
		t.Errorf("got port=%d maxclients=%d hz=%d", c.Port, c.MaxClients.Load(), c.Hz.Load())
	}
	if c.RequirePass() != "se cret" || !c.RequirePassSet.Load() {
		t.Errorf("requirepass got %q", c.RequirePass())
	}
}

func TestLoadFile_IncludeKeepsMainConfigFile(t *testing.T) {
	dir := t.TempDir()
	inc := writeFile(t, dir, "inc.conf", "port 7100\n")
	mainPath := writeFile(t, dir, "main.conf", "include "+inc+"\nhz 20\n")
	c := Default()
	if err := c.LoadFile(mainPath); err != nil {
		t.Fatal(err)
	}
	if c.ConfigFile != mainPath {
		t.Errorf("ConfigFile got %q, want %q", c.ConfigFile, mainPath)
	}
}

func TestLoadFile_Errors(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name string
		body string
		want string
	}{
		{"unbalanced quotes", "requirepass \"abc\n", "unbalanced quotes"},
		{"bad value", "port abc\n", "main.conf:1"},
		{"unknown directive", "nonsense 1\n", "Unknown option"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := writeFile(t, dir, "main.conf", tc.body)
			err := Default().LoadFile(p)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want substring %q", err, tc.want)
			}
		})
	}
	if err := Default().LoadFile(filepath.Join(dir, "missing.conf")); err == nil {
		t.Error("missing file accepted")
	}
	p := writeFile(t, dir, "bad-include.conf", "include "+filepath.Join(dir, "missing.conf")+"\n")
	if err := Default().LoadFile(p); err == nil {
		t.Error("missing include accepted")
	}
}

func TestSaveEmptyStringDisables(t *testing.T) {
	p := writeFile(t, t.TempDir(), "redis.conf", "save \"\"\n")
	c := Default()
	if err := c.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	if c.Save != nil {
		t.Errorf("Save got %v, want nil", c.Save)
	}
	c = Default()
	if err := c.ParseArgs([]string{"--save", ""}); err != nil {
		t.Fatal(err)
	}
	if c.Save != nil {
		t.Errorf("--save \"\" got %v, want nil", c.Save)
	}
}

func TestSaveAccumulates(t *testing.T) {
	p := writeFile(t, t.TempDir(), "redis.conf", "save 900 1\nsave 300 10\n")
	c := Default()
	if err := c.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	if want := [][2]int64{{900, 1}, {300, 10}}; !reflect.DeepEqual(c.Save, want) {
		t.Errorf("got %v, want %v", c.Save, want)
	}
}

func TestSet_SaveValidation(t *testing.T) {
	for _, v := range []string{"60", "0 1", "a b", "60 -1"} {
		t.Run(v, func(t *testing.T) {
			if err := Default().Set("save", v, false); err == nil {
				t.Error("invalid save accepted")
			}
		})
	}
}

func TestImmutableParamRejectedAtRuntime(t *testing.T) {
	c := Default()
	err := c.Set("port", "1", false)
	if err == nil || !strings.Contains(err.Error(), "can't set immutable config") {
		t.Fatalf("got %v, want immutable error", err)
	}
	if c.Port != 6379 {
		t.Errorf("port changed to %d", c.Port)
	}
	if err := c.Set("port", "1234", true); err != nil || c.Port != 1234 {
		t.Errorf("startup set got err=%v port=%d", err, c.Port)
	}
	if err := c.Set("hz", "50", false); err != nil || c.Hz.Load() != 50 {
		t.Errorf("mutable set got err=%v hz=%d", err, c.Hz.Load())
	}
}

func TestSet_ErrorsAndCase(t *testing.T) {
	c := Default()
	tests := []struct {
		name, key, val string
		startup        bool
		want           string
	}{
		{"unknown", "nope", "1", false, "Unknown option"},
		{"hz range", "hz", "0", false, "between 1 and 500"},
		{"hz not int", "hz", "x", false, "couldn't be parsed"},
		{"bool bad", "appendonly", "maybe", true, "'yes' or 'no'"},
		{"loglevel bad", "loglevel", "loud", false, "one of the following"},
		{"policy bad", "maxmemory-policy", "x", false, "one of the following"},
		{"fsync bad", "appendfsync", "sometimes", false, "always, everysec, no"},
		{"shards pow2", "shards", "3", true, "power of two"},
		{"databases range", "databases", "0", true, "between 1"},
		{"notify bad", "notify-keyspace-events", "Q", false, "Invalid event class"},
		{"maxmemory bad", "maxmemory", "-1", false, "memory value"},
		{"rename args", "rename-command", "only", true, "two arguments"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := c.Set(tc.key, tc.val, tc.startup)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want substring %q", err, tc.want)
			}
		})
	}
	if err := c.Set("HZ", "30", false); err != nil || c.Hz.Load() != 30 {
		t.Errorf("name should be case-insensitive: %v", err)
	}
}

func TestSet_TypedParams(t *testing.T) {
	c := Default()
	sets := [][2]string{
		{"maxmemory", "100mb"}, {"maxmemory-policy", "ALLKEYS-LRU"}, {"appendfsync", "ALWAYS"},
		{"loglevel", "debug"}, {"dir", "/data"}, {"requirepass", "pw"}, {"masterauth", "m"},
		{"bind", "127.0.0.1 ::1"}, {"replicaof", "h 1"}, {"rename-command", `FLUSHALL "x"`},
		{"client-output-buffer-limit", "normal 1 1 1"}, {"stop-writes-on-bgsave-error", "no"},
	}
	for _, s := range sets {
		if err := c.Set(s[0], s[1], true); err != nil {
			t.Fatalf("Set(%s): %v", s[0], err)
		}
	}
	if c.MaxMemory.Load() != 100<<20 || PolicyName(c.MaxMemoryPolicy.Load()) != "allkeys-lru" {
		t.Errorf("memory settings wrong: %d", c.MaxMemory.Load())
	}
	if c.AppendFsync != "always" || c.LogLevel != "debug" || c.Dir != "/data" {
		t.Errorf("string settings wrong: %q %q %q", c.AppendFsync, c.LogLevel, c.Dir)
	}
	if c.MasterAuth() != "m" || c.RequirePass() != "pw" || !slices.Equal(c.Bind, []string{"127.0.0.1", "::1"}) {
		t.Error("auth/bind wrong")
	}
	if c.Renamed()["flushall"] != "x" || c.ReplicaOf != "h 1" || c.StopWritesOnBgsave.Load() {
		t.Error("renamed/replicaof/bool wrong")
	}
	if got := c.GetString(func(c *Config) string { return c.Dir }); got != "/data" {
		t.Errorf("GetString got %q", got)
	}
	if err := c.Set("requirepass", "", false); err != nil || c.RequirePassSet.Load() {
		t.Error("clearing requirepass failed")
	}
}

func TestParseMemory(t *testing.T) {
	tests := []struct {
		in      string
		want    int64
		wantErr bool
	}{
		{"1gb", 1 << 30, false},
		{"100mb", 100 << 20, false},
		{"1k", 1000, false},
		{"1kb", 1024, false},
		{"2m", 2_000_000, false},
		{"3g", 3_000_000_000, false},
		{"12", 12, false},
		{"12b", 12, false},
		{" 1GB ", 1 << 30, false},
		{"0", 0, false},
		{"-1", 0, true},
		{"abc", 0, true},
		{"", 0, true},
		{"1.5gb", 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			got, err := ParseMemory(tc.in)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Errorf("got %d,%v, want %d, err=%v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestNotifyFlagsRoundTrip(t *testing.T) {
	f, ok := ParseNotifyFlags("KEA")
	if !ok {
		t.Fatal("parse failed")
	}
	if got := NotifyFlagsString(f); got != "AKE" {
		t.Errorf("got %q, want AKE", got)
	}
	f, _ = ParseNotifyFlags("Kgx$mn")
	if got := NotifyFlagsString(f); got != "g$xKmn" {
		t.Errorf("got %q, want g$xKmn", got)
	}
	if _, ok := ParseNotifyFlags("Z"); ok {
		t.Error("invalid flag accepted")
	}
	if f, ok := ParseNotifyFlags(""); !ok || NotifyFlagsString(f) != "" {
		t.Error("empty flags wrong")
	}
	for _, s := range []string{"lshzet", "dKE"} {
		f, _ := ParseNotifyFlags(s)
		f2, _ := ParseNotifyFlags(NotifyFlagsString(f))
		if f != f2 {
			t.Errorf("%q not stable", s)
		}
	}
}

func TestIgnoredParamsAccepted(t *testing.T) {
	c := Default()
	if err := c.Set("protected-mode", "yes", true); err != nil {
		t.Fatal(err)
	}
	if err := c.Set("protected-mode", "no", false); err != nil {
		t.Fatalf("ignored params should be mutable: %v", err)
	}
	p := writeFile(t, t.TempDir(), "redis.conf", "protected-mode yes\ndaemonize no\n")
	if err := Default().LoadFile(p); err != nil {
		t.Errorf("load got %v", err)
	}
	if got := c.Get("protected-mode"); len(got) != 1 || got[0][1] != "no" {
		t.Errorf("Get got %v", got)
	}
}

// TestParamsRegisteredOnce fails when a parameter is registered twice, for
// instance a real parameter still listed in ignoredParams: the later
// registration would silently replace the other one.
func TestParamsRegisteredOnce(t *testing.T) {
	c := Default()
	seen := map[string]bool{}
	for _, n := range c.order {
		if seen[n] {
			t.Errorf("parameter %q registered twice", n)
		}
		seen[n] = true
	}
}

func TestGet_PatternAndHelpers(t *testing.T) {
	c := Default()
	got := c.Get("MAXMEMORY*")
	var names []string
	for _, p := range got {
		names = append(names, p[0])
	}
	for _, want := range []string{"maxmemory", "maxmemory-policy", "maxmemory-samples"} {
		if !slices.Contains(names, want) {
			t.Errorf("missing %s in %v", want, names)
		}
	}
	if !slices.IsSorted(names) {
		t.Errorf("not sorted: %v", names)
	}
	if g := c.Get("rename-command"); len(g) != 0 {
		t.Errorf("rename-command should be hidden, got %v", g)
	}
	if v := c.Get("port"); len(v) != 1 || v[0][1] != "6379" {
		t.Errorf("port got %v", v)
	}
	if !c.Has("Port") || c.Has("nope") {
		t.Error("Has wrong")
	}
	if v := c.Get("save"); v[0][1] != "3600 1 300 100 60 10000" {
		t.Errorf("default save got %q", v[0][1])
	}
}

func TestRewrite_NoConfigFile(t *testing.T) {
	if err := Default().Rewrite(); err == nil {
		t.Error("rewrite without file accepted")
	}
}

func TestRewriteRoundTrip(t *testing.T) {
	path := writeFile(t, t.TempDir(), "redis.conf", "port 7000\n")
	c := Default()
	if err := c.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	for _, s := range [][2]string{
		{"maxmemory", "64mb"}, {"maxmemory-policy", "volatile-ttl"}, {"appendonly", "yes"},
		{"save", "120 5 30 50"}, {"requirepass", "p w\"x"}, {"notify-keyspace-events", "KEA"},
		{"hz", "25"}, {"dir", "/some dir"}, {"loglevel", "warning"},
	} {
		if err := c.Set(s[0], s[1], true); err != nil {
			t.Fatalf("Set(%s): %v", s[0], err)
		}
	}
	if err := c.Rewrite(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Error("temp file left behind")
	}
	fresh := Default()
	if err := fresh.LoadFile(path); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got, want := fresh.Get("*"), c.Get("*"); !reflect.DeepEqual(got, want) {
		for i := range want {
			if i < len(got) && got[i] != want[i] {
				t.Errorf("mismatch: got %v, want %v", got[i], want[i])
			}
		}
		t.Fatalf("round trip differs (%d vs %d params)", len(got), len(want))
	}
}

func TestRewriteRoundTrip_SaveDisabled(t *testing.T) {
	path := writeFile(t, t.TempDir(), "redis.conf", "save \"\"\n")
	c := Default()
	if err := c.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	if err := c.Rewrite(); err != nil {
		t.Fatal(err)
	}
	fresh := Default()
	if err := fresh.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	if fresh.Save != nil {
		t.Errorf("Save got %v, want nil", fresh.Save)
	}
}

func TestRewrite_UnwritableDir(t *testing.T) {
	c := Default()
	c.ConfigFile = filepath.Join(t.TempDir(), "missing-dir", "redis.conf")
	if err := c.Rewrite(); err == nil {
		t.Error("expected write error")
	}
}

func TestPolicyName(t *testing.T) {
	if PolicyName(PolicyVolatileTTL) != "volatile-ttl" || PolicyName(PolicyNoEviction) != "noeviction" {
		t.Error("PolicyName wrong")
	}
}

func TestDefault_Values(t *testing.T) {
	c := Default()
	if c.Port != 6379 || c.Databases != 16 || c.LogLevel != "notice" || !c.ReplicaReadOnly.Load() {
		t.Errorf("unexpected defaults: %d %d %q", c.Port, c.Databases, c.LogLevel)
	}
	if c.Get("client-output-buffer-limit")[0][1] == "" {
		t.Error("client-output-buffer-limit default empty")
	}
}

// In Redis lua-time-limit is an alias of busy-reply-threshold.
func TestConfig_LuaTimeLimitAlias(t *testing.T) {
	c := Default()
	if err := c.Set("lua-time-limit", "123", false); err != nil {
		t.Fatal(err)
	}
	if got := c.BusyReplyThreshold.Load(); got != 123 {
		t.Errorf("busy-reply-threshold got %d, want 123", got)
	}
	if err := c.Set("busy-reply-threshold", "456", false); err != nil {
		t.Fatal(err)
	}
	if got := c.Get("lua-time-limit"); len(got) != 1 || got[0][1] != "456" {
		t.Errorf("lua-time-limit got %v, want 456", got)
	}
}

func TestConfig_WebParams(t *testing.T) {
	d := Default()
	if d.WebPort != DefaultWebPort || d.WebBind != "127.0.0.1" || d.WebTLS != "auto" || d.WebInsecure ||
		d.WebSessionTimeout != 30*time.Minute {
		t.Errorf("defaults got port=%d bind=%q tls=%q insecure=%v timeout=%v",
			d.WebPort, d.WebBind, d.WebTLS, d.WebInsecure, d.WebSessionTimeout)
	}

	c := Default()
	err := c.ParseArgs([]string{"--web-port", "7380", "--web-tls", "on",
		"--web-trusted-proxy", "10.0.0.1,10.1.0.0/16", "--web-session-timeout", "45m", "--web-insecure", "yes",
		"--web-tls-hosts", "a.example,b.example"})
	if err != nil {
		t.Fatal(err)
	}
	if c.WebPort != 7380 || c.WebTLS != "on" || !c.WebInsecure || c.WebSessionTimeout != 45*time.Minute {
		t.Errorf("parsed got port=%d tls=%q insecure=%v timeout=%v", c.WebPort, c.WebTLS, c.WebInsecure, c.WebSessionTimeout)
	}
	if want := []string{"10.0.0.1", "10.1.0.0/16"}; !slices.Equal(c.WebTrustedProxy, want) {
		t.Errorf("trusted proxy got %v, want %v", c.WebTrustedProxy, want)
	}
	if want := []string{"a.example", "b.example"}; !slices.Equal(c.WebTLSHosts, want) {
		t.Errorf("tls hosts got %v, want %v", c.WebTLSHosts, want)
	}

	if err := Default().ParseArgs([]string{"--web-tls", "maybe"}); err == nil {
		t.Error("web-tls maybe: want error")
	}
	if err := Default().ParseArgs([]string{"--web-session-timeout", "1800"}); err != nil {
		t.Errorf("plain seconds: %v", err)
	}
	s := Default()
	if err := s.Set("web-session-timeout", "1800", true); err != nil || s.WebSessionTimeout != 30*time.Minute {
		t.Errorf("seconds got err=%v timeout=%v", err, s.WebSessionTimeout)
	}

	if got := c.Get("web-port"); len(got) != 1 || got[0][1] != "7380" {
		t.Errorf("CONFIG GET web-port got %v, want 7380", got)
	}
	err = c.Set("web-port", "1", false)
	if err == nil || !strings.Contains(err.Error(), "can't set immutable config") {
		t.Errorf("CONFIG SET web-port got %v, want immutable error", err)
	}

	path := writeFile(t, t.TempDir(), "distcache.conf", "web-port 7380\nweb-bind 0.0.0.0\n")
	f := Default()
	if err := f.ParseArgs([]string{path}); err != nil {
		t.Fatal(err)
	}
	if f.WebPort != 7380 || f.WebBind != "0.0.0.0" {
		t.Errorf("file got port=%d bind=%q", f.WebPort, f.WebBind)
	}
}

func TestConfig_WebParams_Edges(t *testing.T) {
	tests := []struct {
		name, param, value string
		wantErr            bool
	}{
		{"port -1", "web-port", "-1", true},
		{"port 65536", "web-port", "65536", true},
		{"port 65535", "web-port", "65535", false},
		{"port abc", "web-port", "abc", true},
		{"timeout -1", "web-session-timeout", "-1", true},
		{"timeout -5m", "web-session-timeout", "-5m", true},
		{"timeout 0", "web-session-timeout", "0", true},
		{"timeout 30s", "web-session-timeout", "30s", true},
		{"timeout 1m", "web-session-timeout", "1m", false},
		{"timeout 60 seconds", "web-session-timeout", "60", false},
		{"timeout abc", "web-session-timeout", "abc", true},
		{"timeout huge seconds", "web-session-timeout", "99999999999999", true},
		{"timeout huge unit", "web-session-timeout", "99999999999h", true},
		{"proxy ip", "web-trusted-proxy", "10.0.0.1, ::1", false},
		{"proxy cidr", "web-trusted-proxy", "10.0.0.0/8", false},
		{"proxy bad cidr", "web-trusted-proxy", "10.0.0.1/99", true},
		{"proxy hostname", "web-trusted-proxy", "10.0.0.1,foo", true},
		{"proxy empty", "web-trusted-proxy", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := Default().Set(tc.param, tc.value, true)
			if (err != nil) != tc.wantErr {
				t.Errorf("Set(%s, %q) got err=%v, wantErr=%v", tc.param, tc.value, err, tc.wantErr)
			}
		})
	}

	t.Run("list whitespace and empties", func(t *testing.T) {
		c := Default()
		if err := c.Set("web-tls-hosts", " a , b ,, ", true); err != nil {
			t.Fatal(err)
		}
		if want := []string{"a", "b"}; !slices.Equal(c.WebTLSHosts, want) {
			t.Errorf("got %v, want %v", c.WebTLSHosts, want)
		}
		if err := c.Set("web-tls-hosts", "", true); err != nil || len(c.WebTLSHosts) != 0 {
			t.Errorf("empty got err=%v hosts=%v", err, c.WebTLSHosts)
		}
	})
}

func TestConfig_WebParams_RewriteRoundTrip(t *testing.T) {
	path := writeFile(t, t.TempDir(), "distcache.conf", "")
	c := Default()
	if err := c.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	for _, s := range [][2]string{
		{"web-port", "7380"}, {"web-bind", "0.0.0.0"}, {"web-tls", "on"}, {"web-tls-cert", "/p a/c.pem"},
		{"web-tls-key", "/p a/k.pem"}, {"web-tls-hosts", "a.example,b.example"},
		{"web-trusted-proxy", "10.0.0.1,10.1.0.0/16"}, {"web-insecure", "yes"}, {"web-session-timeout", "45m"},
	} {
		if err := c.Set(s[0], s[1], true); err != nil {
			t.Fatalf("Set(%s): %v", s[0], err)
		}
	}
	if err := c.Rewrite(); err != nil {
		t.Fatal(err)
	}
	fresh := Default()
	if err := fresh.LoadFile(path); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got, want := fresh.Get("web-*"), c.Get("web-*"); !reflect.DeepEqual(got, want) || len(want) != 9 {
		t.Errorf("round trip got %v, want %v", got, want)
	}
}

func TestConfig_WebPortDefault(t *testing.T) {
	c := Default()
	if c.WebPort != DefaultWebPort || DefaultWebPort != 7380 {
		t.Fatalf("WebPort got %d, want 7380", c.WebPort)
	}
	got := c.Get("web-port")
	if len(got) != 1 || got[0][1] != "7380" {
		t.Errorf("CONFIG GET web-port got %v, want 7380", got)
	}
}

func TestConfig_IsSet(t *testing.T) {
	c := Default()
	if err := c.ParseArgs([]string{"--port", "6400"}); err != nil {
		t.Fatal(err)
	}
	if !c.IsSet("port") || c.IsSet("web-port") {
		t.Errorf("IsSet(port)=%v IsSet(web-port)=%v, want true false", c.IsSet("port"), c.IsSet("web-port"))
	}

	path := writeFile(t, t.TempDir(), "redis.conf", "web-port 7390\n")
	c2 := Default()
	if err := c2.ParseArgs([]string{path}); err != nil {
		t.Fatal(err)
	}
	if !c2.IsSet("web-port") {
		t.Error("web-port from a file should count as set")
	}

	if err := c.SetFromClient("maxmemory", "1mb", true); err != nil {
		t.Fatal(err)
	}
	if c.IsSet("maxmemory") {
		t.Error("CONFIG SET must not count as explicitly set")
	}

	c3 := Default()
	if err := c3.Set("slaveof", "127.0.0.1 7000", true); err != nil {
		t.Fatal(err)
	}
	if !c3.IsSet("slaveof") || !c3.IsSet("replicaof") {
		t.Error("alias should record both the given and the canonical name")
	}
}

func TestConfig_ValidateWebPort(t *testing.T) {
	cases := []struct {
		args     []string
		conflict bool
		collides bool
	}{
		{[]string{"--port", "7380", "--web-port", "7380"}, true, false},
		{[]string{"--port", "7380"}, false, true},
		{[]string{"--web-port", "0", "--port", "7380"}, false, false},
		{nil, false, false},
	}
	for _, tc := range cases {
		c := Default()
		if err := c.ParseArgs(tc.args); err != nil {
			t.Fatal(err)
		}
		err := c.Validate()
		if tc.conflict {
			if !errors.Is(err, ErrWebPortConflict) || !strings.Contains(err.Error(), "web-port 7380 is the same as port 7380") {
				t.Errorf("%v: Validate got %v, want ErrWebPortConflict", tc.args, err)
			}
		} else if err != nil {
			t.Errorf("%v: Validate got %v, want nil", tc.args, err)
		}
		if got := c.WebPortCollides(); got != tc.collides {
			t.Errorf("%v: WebPortCollides got %v, want %v", tc.args, got, tc.collides)
		}
	}
}

// TestConfig_MutableProtected checks the Mutable and Protected lookups,
// including that an unknown name is neither.
func TestConfig_MutableProtected(t *testing.T) {
	c := Default()
	for _, tc := range []struct {
		name                  string
		wantMutable, wantProt bool
	}{
		{"maxmemory", true, false},
		{"MaxMemory", true, false},
		{"port", false, false},
		{"dir", true, true},
		{"nope", false, false},
	} {
		if got := c.Mutable(tc.name); got != tc.wantMutable {
			t.Errorf("Mutable(%q) = %v, want %v", tc.name, got, tc.wantMutable)
		}
		if got := c.Protected(tc.name); got != tc.wantProt {
			t.Errorf("Protected(%q) = %v, want %v", tc.name, got, tc.wantProt)
		}
	}
}

// TestTLSPortRefused checks that a non-zero tls-port fails at start-up while 0
// is accepted, since this release has no TLS listener.
func TestTLSPortRefused(t *testing.T) {
	err := Default().ParseArgs([]string{"--tls-port", "6380"})
	if err == nil || !strings.Contains(err.Error(), "TLS is not supported") {
		t.Fatalf("tls-port 6380: got %v, want a \"TLS is not supported\" error", err)
	}
	if err := Default().ParseArgs([]string{"--tls-port", "0"}); err != nil {
		t.Errorf("tls-port 0: %v", err)
	}
	if err := Default().Set("tls-port", "0", false); err == nil {
		t.Error("CONFIG SET tls-port must fail as immutable")
	}
}

// TestConfig_ProtobufPort checks protobuf-port: off by default, set only at
// startup, and refused when it is a port another listener has.
func TestConfig_ProtobufPort(t *testing.T) {
	c := Default()
	if got := c.Get("protobuf-port"); len(got) != 1 || got[0][1] != "0" {
		t.Fatalf("default: got %v, want 0", got)
	}
	if err := c.ParseArgs([]string{"--protobuf-port", "6390"}); err != nil || c.ProtobufPort != 6390 {
		t.Fatalf("got %d, %v", c.ProtobufPort, err)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("got %v", err)
	}
	if err := c.Set("protobuf-port", "1", false); err == nil {
		t.Error("protobuf-port must not change at run time")
	}
	for _, bad := range []string{"-1", "65536", "x"} {
		if err := Default().Set("protobuf-port", bad, true); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, same := range []int{6379, DefaultWebPort} {
		c := Default()
		c.ProtobufPort = same
		if err := c.Validate(); err == nil {
			t.Errorf("protobuf-port %d: no error", same)
		}
	}
}

// TestUnixSocketPermParam checks octal parsing, the CONFIG GET string and
// rejection of values that are not octal permission bits.
func TestUnixSocketPermParam(t *testing.T) {
	c := Default()
	if err := c.ParseArgs([]string{"--unixsocketperm", "700"}); err != nil {
		t.Fatal(err)
	}
	if c.UnixSocketPerm != 0o700 {
		t.Errorf("UnixSocketPerm = %o, want 700", c.UnixSocketPerm)
	}
	if got := c.Get("unixsocketperm"); len(got) != 1 || got[0][1] != "700" {
		t.Errorf("CONFIG GET = %v, want 700", got)
	}
	for _, bad := range []string{"999", "abc", "1000", "-1"} {
		if err := Default().Set("unixsocketperm", bad, true); err == nil {
			t.Errorf("unixsocketperm %q accepted", bad)
		}
	}
	if err := Default().Set("unixsocketperm", "700", false); err == nil {
		t.Error("CONFIG SET unixsocketperm must fail as immutable")
	}
}

// TestReplParams_Defaults checks the defaults, bounds and file loading of
// repl-backlog-ttl and repl-disable-tcp-nodelay.
func TestReplParams_Defaults(t *testing.T) {
	c := Default()
	if got := c.Get("repl-backlog-ttl")[0][1]; got != "3600" {
		t.Fatalf("repl-backlog-ttl default %q", got)
	}
	if got := c.Get("repl-disable-tcp-nodelay")[0][1]; got != "no" {
		t.Fatalf("repl-disable-tcp-nodelay default %q", got)
	}
	if err := c.Set("repl-backlog-ttl", "1", false); err != nil || c.ReplBacklogTTL.Load() != 1 {
		t.Fatalf("set ttl: %v, %d", err, c.ReplBacklogTTL.Load())
	}
	if err := c.Set("repl-backlog-ttl", "-1", false); err == nil {
		t.Fatal("negative ttl accepted")
	}
	if err := c.Set("repl-disable-tcp-nodelay", "yes", false); err != nil || !c.ReplDisableTCPNoDelay.Load() {
		t.Fatalf("set nodelay: %v", err)
	}
	f := writeFile(t, t.TempDir(), "a.conf", "repl-backlog-ttl 7\n")
	d := Default()
	if err := d.LoadFile(f); err != nil || d.ReplBacklogTTL.Load() != 7 {
		t.Fatalf("load file: %v, %d", err, d.ReplBacklogTTL.Load())
	}
}

// TestReplicaApplyWorkers_Param checks replica-apply-workers: default 1,
// range 1 to 64, live through CONFIG SET, loaded from a file and written
// back by CONFIG REWRITE.
func TestReplicaApplyWorkers_Param(t *testing.T) {
	c := Default()
	if got := c.Get("replica-apply-workers"); len(got) != 1 || got[0][1] != "1" {
		t.Fatalf("CONFIG GET replica-apply-workers = %v, want 1", got)
	}
	if c.ReplicaApplyWorkers.Load() != 1 {
		t.Fatalf("default %d, want 1", c.ReplicaApplyWorkers.Load())
	}
	for _, v := range []string{"1", "4", "64"} {
		if err := c.Set("replica-apply-workers", v, false); err != nil {
			t.Fatalf("CONFIG SET %s: %v", v, err)
		}
		if got := c.Get("replica-apply-workers")[0][1]; got != v {
			t.Fatalf("after SET %s, GET = %s", v, got)
		}
	}
	for _, bad := range []string{"0", "65", "-1", "x"} {
		if err := c.Set("replica-apply-workers", bad, false); err == nil {
			t.Errorf("replica-apply-workers %q accepted", bad)
		}
	}
	if c.ReplicaApplyWorkers.Load() != 64 {
		t.Fatalf("rejected values changed the setting to %d", c.ReplicaApplyWorkers.Load())
	}
	path := writeFile(t, t.TempDir(), "a.conf", "replica-apply-workers 3\n")
	d := Default()
	if err := d.LoadFile(path); err != nil || d.ReplicaApplyWorkers.Load() != 3 {
		t.Fatalf("load file: %v, %d", err, d.ReplicaApplyWorkers.Load())
	}
	if err := d.Set("replica-apply-workers", "8", false); err != nil {
		t.Fatal(err)
	}
	if err := d.Rewrite(); err != nil {
		t.Fatal(err)
	}
	e := Default()
	if err := e.LoadFile(path); err != nil || e.ReplicaApplyWorkers.Load() != 8 {
		t.Fatalf("after rewrite: %v, %d", err, e.ReplicaApplyWorkers.Load())
	}
}
