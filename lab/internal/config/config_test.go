// Tests for the lab's configuration: defaults, environment and flag
// precedence, password files, the loopback check and CPU sets.
package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// envOf returns a getenv function backed by m.
func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestParse_Defaults(t *testing.T) {
	c, err := Parse(nil, envOf(nil))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := Config{
		Listen:       "127.0.0.1:7480",
		DataDir:      "./lab-data",
		DockerSocket: "/var/run/docker.sock",
		BinDir:       "/usr/local/lib/distcache-lab",
		RedisImage:   "redis:8.12.2",
		ServerCPUs:   "0-3",
		LoadCPUs:     "4-7",
	}
	if c != want {
		t.Fatalf("Parse(nil) = %+v, want %+v", c, want)
	}
}

func TestParse_Precedence(t *testing.T) {
	env := envOf(map[string]string{"DISTCACHE_LAB_LISTEN": "0.0.0.0:1"})
	c, err := Parse([]string{"--listen", "127.0.0.1:2"}, env)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if c.Listen != "127.0.0.1:2" {
		t.Errorf("flag over env: Listen = %q, want 127.0.0.1:2", c.Listen)
	}
	c, err = Parse(nil, env)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if c.Listen != "0.0.0.0:1" {
		t.Errorf("env alone: Listen = %q, want 0.0.0.0:1", c.Listen)
	}
}

func TestParse_EnvForEveryField(t *testing.T) {
	env := envOf(map[string]string{
		"DISTCACHE_LAB_DATA":          "/d",
		"DISTCACHE_LAB_DOCKER_SOCKET": "/s.sock",
		"DISTCACHE_LAB_BIN_DIR":       "/b",
		"DISTCACHE_LAB_REDIS_IMAGE":   "redis:8.4.8",
		"DISTCACHE_LAB_SERVER_CPUS":   "0",
		"DISTCACHE_LAB_LOAD_CPUS":     "1",
	})
	c, err := Parse(nil, env)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if c.DataDir != "/d" || c.DockerSocket != "/s.sock" || c.BinDir != "/b" ||
		c.RedisImage != "redis:8.4.8" || c.ServerCPUs != "0" || c.LoadCPUs != "1" {
		t.Fatalf("env not applied: %+v", c)
	}
}

func TestParse_PasswordFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pw")
	if err := os.WriteFile(path, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const envPassword = "env-password-must-not-leak"
	env := envOf(map[string]string{"DISTCACHE_LAB_PASSWORD": envPassword})

	c, err := Parse([]string{"--password-file", path}, envOf(nil))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if c.Password != "s3cret" {
		t.Errorf("Password = %q, want s3cret (no env password)", c.Password)
	}
	if c.PasswordFile != path {
		t.Errorf("PasswordFile = %q, want %q", c.PasswordFile, path)
	}

	c, err = Parse(nil, envOf(map[string]string{"DISTCACHE_LAB_PASSWORD_FILE": path}))
	if err != nil {
		t.Fatalf("Parse with env file: %v", err)
	}
	if c.Password != "s3cret" {
		t.Errorf("env file: Password = %q, want s3cret", c.Password)
	}

	c, err = Parse(nil, env)
	if err != nil {
		t.Fatalf("Parse with env password: %v", err)
	}
	if c.Password != envPassword {
		t.Errorf("env password not used")
	}

	c, err = Parse([]string{"--password-file", path}, env)
	if err != nil {
		t.Fatalf("Parse with both: %v", err)
	}
	if c.Password != envPassword {
		t.Errorf("Password = %q, want the environment password (environment beats file)", c.Password)
	}

	missing := filepath.Join(dir, "missing")
	_, err = Parse([]string{"--password-file", missing}, envOf(nil))
	if err == nil {
		t.Fatal("missing password file: no error")
	}
	if !strings.Contains(err.Error(), missing) {
		t.Errorf("error %q does not name %s", err, missing)
	}
	if strings.Contains(err.Error(), envPassword) {
		t.Errorf("error %q contains the env password", err)
	}
}

func TestParse_EmptyPasswordFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(path, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse([]string{"--password-file", path}, envOf(nil)); err == nil {
		t.Fatal("empty password file: no error")
	}
}

func TestParseCPUSet_TooHigh(t *testing.T) {
	for _, in := range []string{"4096", "0-4096", "0-99999999999", "1000000"} {
		if got, err := ParseCPUSet(in); err == nil {
			t.Errorf("ParseCPUSet(%q) = %d CPUs, want an error", in, len(got))
		}
	}
	if _, err := ParseCPUSet("0-4095"); err != nil {
		t.Errorf("ParseCPUSet(0-4095): %v", err)
	}
}

func TestParse_UnknownFlag(t *testing.T) {
	if _, err := Parse([]string{"--nope", "x"}, envOf(nil)); err == nil {
		t.Fatal("--nope x: no error")
	}
}

func TestLoopback(t *testing.T) {
	for listen, want := range map[string]bool{
		"127.0.0.1:7480": true,
		"[::1]:7480":     true,
		"localhost:7480": true,
		"0.0.0.0:7480":   false,
		":7480":          false,
	} {
		if got := (Config{Listen: listen}).Loopback(); got != want {
			t.Errorf("Loopback(%q) = %v, want %v", listen, got, want)
		}
	}
}

func TestParseCPUSet(t *testing.T) {
	for in, want := range map[string][]int{
		"0-3":     {0, 1, 2, 3},
		"4,0-1,1": {0, 1, 4},
		"0,2,4-5": {0, 2, 4, 5},
		"7":       {7},
	} {
		got, err := ParseCPUSet(in)
		if err != nil {
			t.Errorf("ParseCPUSet(%q): %v", in, err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("ParseCPUSet(%q) = %v, want %v", in, got, want)
		}
	}
	for _, in := range []string{"", "3-1", "a", "-1", "1,", "1-", "0-a"} {
		if got, err := ParseCPUSet(in); err == nil {
			t.Errorf("ParseCPUSet(%q) = %v, want an error", in, got)
		}
	}
}

func TestParse_CPUSetsOverlap(t *testing.T) {
	_, err := Parse([]string{"--server-cpus", "0-3", "--load-cpus", "3-5"}, envOf(nil))
	if err == nil {
		t.Fatal("overlapping CPU sets: no error")
	}
	if !strings.Contains(err.Error(), "CPU 3") {
		t.Errorf("error %q does not name CPU 3", err)
	}
}

func TestParse_BadCPUSet(t *testing.T) {
	if _, err := Parse([]string{"--server-cpus", "x"}, envOf(nil)); err == nil {
		t.Fatal("--server-cpus x: no error")
	}
}
