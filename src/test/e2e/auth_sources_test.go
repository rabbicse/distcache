//go:build !windows

// End-to-end tests of where the server takes its credentials from: the
// password environment variables and files, the generated password, the
// allow-no-auth switch and the refusal of a TLS port without a certificate,
// each against a real server process.
package e2e

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/redis/go-redis/v9"
)

// authSecret is the password the tests give the server.
const authSecret = "s3cret-pass-for-e2e"

// writeSecret writes secret to a file in a new temp directory with mode and
// returns its path.
func writeSecret(t *testing.T, secret string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(path, []byte(secret+"\n"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil { // WriteFile's mode is subject to the umask
		t.Fatal(err)
	}
	return path
}

// requireNoAuth fails the test unless a client without a password is refused
// with NOAUTH.
func requireNoAuth(t *testing.T, p *proc) {
	t.Helper()
	anon := redis.NewClient(&redis.Options{Addr: p.rc.Options().Addr, MaxRetries: -1})
	t.Cleanup(func() { _ = anon.Close() }) // best-effort: teardown
	err := anon.Set(context.Background(), "k", "v", 0).Err()
	if err == nil || !strings.HasPrefix(err.Error(), "NOAUTH") {
		t.Fatalf("SET without a password = %v, want NOAUTH", err)
	}
}

// TestPasswordEnv checks that DISTCACHE_PASSWORD sets the password. The
// server removes the variable from its own environment after parsing; that is
// covered by TestUnsetSecretEnv in src/cmd/distcache-server, since a child of
// the server cannot be observed from here. The password must not be logged.
func TestPasswordEnv(t *testing.T) {
	p := startProcEnv(t, t.TempDir(), []string{"DISTCACHE_PASSWORD=" + authSecret}, authSecret)
	ctx := context.Background()
	if err := p.rc.Set(ctx, "k", "v", 0).Err(); err != nil {
		t.Fatalf("SET with the password: %v", err)
	}
	requireNoAuth(t, p)
	if strings.Contains(p.log.String(), authSecret) {
		t.Fatalf("the password is in the server log:\n%s", p.log)
	}
}

// TestPasswordFileEnv checks DISTCACHE_PASSWORD_FILE with a 0600 file.
func TestPasswordFileEnv(t *testing.T) {
	path := writeSecret(t, authSecret, 0o600)
	p := startProcEnv(t, t.TempDir(), []string{"DISTCACHE_PASSWORD_FILE=" + path}, authSecret)
	if err := p.rc.Set(context.Background(), "k", "v", 0).Err(); err != nil {
		t.Fatalf("SET with the password: %v", err)
	}
	requireNoAuth(t, p)
	if strings.Contains(p.log.String(), authSecret) {
		t.Fatalf("the password is in the server log:\n%s", p.log)
	}
}

// TestPasswordFileInsecureExits checks that a 0644 password file is refused
// with the chmod hint.
func TestPasswordFileInsecureExits(t *testing.T) {
	path := writeSecret(t, authSecret, 0o644)
	stderr, code := runExpectExit(t, []string{"DISTCACHE_PASSWORD_FILE=" + path})
	if code == 0 {
		t.Fatalf("exit code 0, want non-zero; stderr:\n%s", stderr)
	}
	if !strings.Contains(stderr, "chmod 600") {
		t.Fatalf("stderr lacks the chmod 600 hint:\n%s", stderr)
	}
	if strings.Contains(stderr, authSecret) {
		t.Fatalf("the password is in stderr:\n%s", stderr)
	}
}

// TestPasswordAndFileBothExits checks that setting DISTCACHE_PASSWORD and
// DISTCACHE_PASSWORD_FILE together is refused.
func TestPasswordAndFileBothExits(t *testing.T) {
	path := writeSecret(t, authSecret, 0o600)
	stderr, code := runExpectExit(t, []string{"DISTCACHE_PASSWORD=" + authSecret, "DISTCACHE_PASSWORD_FILE=" + path})
	if code == 0 {
		t.Fatalf("exit code 0, want non-zero; stderr:\n%s", stderr)
	}
	if !strings.Contains(stderr, "are both set") {
		t.Fatalf("stderr does not say both are set:\n%s", stderr)
	}
	if strings.Contains(stderr, authSecret) {
		t.Fatalf("the password is in stderr:\n%s", stderr)
	}
}

// generatedPassword matches the password line of the generated-password
// banner: 64 lowercase hex characters on a line of their own.
var generatedPassword = regexp.MustCompile(`(?m)^\s+([0-9a-f]{64})\s*$`)

// TestGeneratedPasswordProcess checks the generated password of a server that
// is reachable from other hosts without a password: the banner on stderr, the
// 0600 file, and the same password with no new banner after a restart.
func TestGeneratedPasswordProcess(t *testing.T) {
	dir := t.TempDir()
	args := []string{"--bind", "0.0.0.0", "--protected-mode", "no"}
	p := startProcEnv(t, dir, nil, "", args...)
	out := p.log.String()
	m := generatedPassword.FindStringSubmatch(out)
	if m == nil || !strings.Contains(out, "generated a password") {
		t.Fatalf("no banner in the output:\n%s", out)
	}
	pw := m[1]
	path := filepath.Join(dir, "distcache.password")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("%s has mode %v, want 0600", path, fi.Mode().Perm())
	}
	if b, _ := os.ReadFile(path); strings.TrimSpace(string(b)) != pw {
		t.Fatalf("%s does not hold the printed password", path)
	}
	requireNoAuth(t, p)

	// Restart on the same directory: no banner, the same password.
	_ = p.cmd.Process.Kill() // best-effort: the next start must find the file
	_, _ = p.cmd.Process.Wait()
	p2 := startProcEnv(t, dir, nil, pw, args...)
	if err := p2.rc.Set(context.Background(), "k", "v", 0).Err(); err != nil {
		t.Fatalf("SET with the stored password after restart: %v", err)
	}
	if out := p2.log.String(); generatedPassword.MatchString(out) || strings.Contains(out, pw) {
		t.Fatalf("restart printed the password again:\n%s", out)
	}
}

// TestAllowNoAuthEnv checks that DISTCACHE_ALLOW_NO_AUTH=yes lets a server
// reachable from other hosts run open, and that it says so in the log.
func TestAllowNoAuthEnv(t *testing.T) {
	dir := t.TempDir()
	p := startProcEnv(t, dir, []string{"DISTCACHE_ALLOW_NO_AUTH=yes"}, "",
		"--bind", "0.0.0.0", "--protected-mode", "no")
	if err := p.rc.Set(context.Background(), "k", "v", 0).Err(); err != nil {
		t.Fatalf("SET without a password: %v", err)
	}
	if !strings.Contains(p.log.String(), "without a password") {
		t.Fatalf("log has no open-server warning:\n%s", p.log)
	}
	if _, err := os.Stat(filepath.Join(dir, "distcache.password")); err == nil {
		t.Fatal("a password was generated although allow-no-auth is set")
	}
}

// TestTLSPortWithoutCertificateProcess checks that a server asked for a TLS
// port without a certificate exits and names the missing setting, instead
// of serving without TLS.
func TestTLSPortWithoutCertificateProcess(t *testing.T) {
	stderr, code := runExpectExit(t, nil, "--tls-port", "6390")
	if code == 0 {
		t.Fatalf("exit code 0, want non-zero; stderr:\n%s", stderr)
	}
	if !strings.Contains(stderr, "tls-cert-file") {
		t.Fatalf("stderr does not explain the refusal:\n%s", stderr)
	}
}
