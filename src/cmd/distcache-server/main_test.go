// Tests for the server entry point's handling of secret environment
// variables and startup notes. Not parallel: they use t.Setenv.
package main

import (
	"bytes"
	"log/slog"
	"os"
	"strings"
	"testing"
)

func TestUnsetSecretEnv(t *testing.T) {
	for _, k := range []string{"DISTCACHE_PASSWORD", "DISTCACHE_PASSWORD_FILE", "DISTCACHE_MASTERAUTH", "DISTCACHE_MASTERAUTH_FILE"} {
		t.Setenv(k, "x")
	}
	t.Setenv("DISTCACHE_ALLOW_NO_AUTH", "yes")
	unsetSecretEnv()
	for _, k := range []string{"DISTCACHE_PASSWORD", "DISTCACHE_PASSWORD_FILE", "DISTCACHE_MASTERAUTH", "DISTCACHE_MASTERAUTH_FILE"} {
		if _, ok := os.LookupEnv(k); ok {
			t.Errorf("%s still set", k)
		}
	}
	if os.Getenv("DISTCACHE_ALLOW_NO_AUTH") != "yes" {
		t.Error("a non-secret variable was removed")
	}
}

func TestLogStartupNotesLevels(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	logStartupNotes(log, []string{
		"password for user default read from DISTCACHE_PASSWORD_FILE (/run/secrets/x)",
		"requirepass on the command line is visible in the process list; use requirepass-file or DISTCACHE_PASSWORD_FILE",
	})
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "level=INFO") || !strings.Contains(lines[1], "level=WARN") {
		t.Fatalf("log = %q, want INFO then WARN", lines)
	}
}
