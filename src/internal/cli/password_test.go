// Tests for --pass-file and --server-auth: where the password comes from,
// precedence against -a and the environment, and errors.

package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// writeSecret writes content to name in dir with mode 0600 and returns its path.
func writeSecret(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// envOf returns a Getenv that knows only vars.
func envOf(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

func TestParsePassFile(t *testing.T) {
	dir := t.TempDir()
	f := writeSecret(t, dir, "pw", "from-file\n")

	o, err := ParseArgs([]string{"--pass-file", f, "PING"}, noEnv, false)
	if err != nil {
		t.Fatal(err)
	}
	if o.Password != "from-file" || !o.HasPassword || o.PasswordOnCommandLine {
		t.Errorf("--pass-file: %+v", o)
	}
	if strings.Join(o.Command, " ") != "PING" {
		t.Errorf("command: %q", o.Command)
	}

	o, err = ParseArgs([]string{"--pass-file", f}, envOf(map[string]string{"DISTCACHECLI_AUTH": "env"}), false)
	if err != nil || o.Password != "from-file" {
		t.Errorf("--pass-file should win over the environment: %q %v", o.Password, err)
	}
	o, err = ParseArgs([]string{"-a", "flag", "--pass-file", f}, noEnv, false)
	if err != nil || o.Password != "flag" {
		t.Errorf("-a should win over --pass-file: %q %v", o.Password, err)
	}

	if _, err := ParseArgs([]string{"--pass-file", filepath.Join(dir, "missing")}, noEnv, false); err == nil {
		t.Error("a missing --pass-file should be an error")
	}
	if _, err := ParseArgs([]string{"--pass-file"}, noEnv, false); err == nil {
		t.Error("--pass-file without a value should be an error")
	}
	empty := writeSecret(t, dir, "empty", "\n")
	if _, err := ParseArgs([]string{"--pass-file", empty}, noEnv, false); err == nil {
		t.Error("an empty --pass-file should be an error")
	}
	// Unix permission bits are only checked on Unix.
	if runtime.GOOS != "windows" {
		open := writeSecret(t, dir, "open", "x\n")
		if err := os.Chmod(open, 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := ParseArgs([]string{"--pass-file", open}, noEnv, false)
		if err == nil || !strings.Contains(err.Error(), "--pass-file") {
			t.Errorf("a world-readable --pass-file should be refused: %v", err)
		}
	}
}

func TestParseServerAuth(t *testing.T) {
	secrets := t.TempDir()
	saved := implicitPasswordFile
	implicitPasswordFile = filepath.Join(secrets, "distcache_password")
	t.Cleanup(func() { implicitPasswordFile = saved })

	data := t.TempDir()
	parse := func(t *testing.T, env map[string]string, args ...string) *Options {
		t.Helper()
		o, err := ParseArgs(append([]string{"--server-auth", data}, args...), envOf(env), false)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}

	t.Run("nothing", func(t *testing.T) {
		if o := parse(t, nil); o.HasPassword {
			t.Errorf("no source should give no password: %+v", o)
		}
	})

	writeSecret(t, data, "distcache.password", "generated\n")
	t.Run("generated", func(t *testing.T) {
		if o := parse(t, nil); o.Password != "generated" || !o.HasPassword || o.PasswordOnCommandLine {
			t.Errorf("generated file: %+v", o)
		}
	})

	writeSecret(t, secrets, "distcache_password", "implicit\n")
	t.Run("implicit secret wins over generated", func(t *testing.T) {
		if o := parse(t, nil); o.Password != "implicit" {
			t.Errorf("got %q", o.Password)
		}
	})

	fileVar := writeSecret(t, secrets, "other", "from-file-var\n")
	t.Run("DISTCACHE_PASSWORD_FILE wins over files", func(t *testing.T) {
		if o := parse(t, map[string]string{"DISTCACHE_PASSWORD_FILE": fileVar}); o.Password != "from-file-var" {
			t.Errorf("got %q", o.Password)
		}
	})

	t.Run("DISTCACHE_PASSWORD wins over everything else", func(t *testing.T) {
		env := map[string]string{"DISTCACHE_PASSWORD": "from-env", "DISTCACHE_PASSWORD_FILE": fileVar}
		if o := parse(t, env); o.Password != "from-env" {
			t.Errorf("got %q", o.Password)
		}
	})

	t.Run("client options win", func(t *testing.T) {
		if o := parse(t, nil, "-a", "flag"); o.Password != "flag" {
			t.Errorf("-a: got %q", o.Password)
		}
		pf := writeSecret(t, t.TempDir(), "pf", "pass-file\n")
		if o := parse(t, nil, "--pass-file", pf); o.Password != "pass-file" {
			t.Errorf("--pass-file: got %q", o.Password)
		}
		if o := parse(t, map[string]string{"DISTCACHECLI_AUTH": "cli-env"}); o.Password != "implicit" {
			t.Errorf("--server-auth should win over DISTCACHECLI_AUTH: got %q", o.Password)
		}
	})

	t.Run("a missing DISTCACHE_PASSWORD_FILE is an error", func(t *testing.T) {
		_, err := ParseArgs([]string{"--server-auth", data},
			envOf(map[string]string{"DISTCACHE_PASSWORD_FILE": filepath.Join(secrets, "nope")}), false)
		if err == nil || !strings.Contains(err.Error(), "--server-auth") {
			t.Errorf("got %v", err)
		}
	})
}
