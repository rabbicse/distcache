package secretfile

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// skipWithoutModes skips a test of the permission rule where file modes and
// owners are not available (Windows), since Read only checks the file kind there.
func skipWithoutModes(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no Unix file modes or owners on Windows; Read checks only that the file is regular")
	}
}

// TestCheck covers the permission rule inside and outside the secrets directory.
func TestCheck(t *testing.T) {
	sec := t.TempDir()
	in := filepath.Join(sec, "pw")
	out := "/etc/distcache/pw"
	for _, tc := range []struct {
		name  string
		path  string
		mode  fs.FileMode
		owner int
		ok    bool
	}{
		{"0600 own", out, 0o600, 1000, true},
		{"0400 own", out, 0o400, 1000, true},
		{"0600 root", out, 0o600, 0, true},
		{"0640 own", out, 0o640, 1000, false},
		{"0644 own", out, 0o644, 1000, false},
		{"0604 own", out, 0o604, 1000, false},
		{"0600 other owner", out, 0o600, 1234, false},
		{"secrets 0444 any owner", in, 0o444, 1234, true},
		{"secrets 0440 any owner", in, 0o440, 1234, true},
		{"secrets 0644", in, 0o644, 1000, false},
		{"directory", out, fs.ModeDir | 0o700, 1000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Check(tc.path, tc.mode, tc.owner, 1000, sec)
			if (err == nil) != tc.ok {
				t.Fatalf("Check(%s, %o) = %v, want ok=%v", tc.path, tc.mode, err, tc.ok)
			}
			if err != nil && !strings.Contains(err.Error(), tc.path) {
				t.Fatalf("error %q does not name the path", err)
			}
		})
	}
}

// TestReadContent covers newline stripping and content rejection.
func TestReadContent(t *testing.T) {
	for _, tc := range []struct {
		body string
		want string
		ok   bool
	}{
		{"s3cret", "s3cret", true},
		{"s3cret\n", "s3cret", true},
		{"s3cret\r\n", "s3cret", true},
		{"s3cret\n\n", "", false},
		{"", "", false},
		{"\n", "", false},
		{"a\x00b", "", false},
		{"a\nb", "", false},
		{strings.Repeat("x", MaxSize+1), "", false},
	} {
		p := filepath.Join(t.TempDir(), "pw")
		if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := readWithPolicy(p, []string{t.TempDir()}, os.Geteuid())
		if (err == nil) != tc.ok || got != tc.want {
			t.Fatalf("Read(%q) = %q, %v; want %q ok=%v", tc.body, got, err, tc.want, tc.ok)
		}
	}
}

// TestReadSymlinkIntoSecretsJudgedByTarget checks the rule uses the link target.
func TestReadSymlinkIntoSecretsJudgedByTarget(t *testing.T) {
	skipWithoutModes(t)
	sec, other := t.TempDir(), t.TempDir()
	good := filepath.Join(sec, "pw")
	if err := os.WriteFile(good, []byte("x\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(other, "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if got, err := readWithPolicy(link, []string{sec}, os.Geteuid()); err != nil || got != "x" {
		t.Fatalf("link into secrets = %q, %v; want ok", got, err)
	}
	bad := filepath.Join(other, "bad")
	if err := os.WriteFile(bad, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link2 := filepath.Join(sec, "link2")
	if err := os.Symlink(bad, link2); err != nil {
		t.Fatal(err)
	}
	if _, err := readWithPolicy(link2, []string{sec}, os.Geteuid()); err == nil {
		t.Fatal("link inside secrets to a 0644 file outside passed")
	}
}

// TestReadRefusalNamesFix checks the error tells the user how to fix the mode.
func TestReadRefusalNamesFix(t *testing.T) {
	skipWithoutModes(t)
	p := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := readWithPolicy(p, []string{t.TempDir()}, os.Geteuid())
	if err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("err = %v, want chmod 600 hint", err)
	}
}

// TestReadCredentialsDirectory checks a systemd credentials directory is
// trusted like /run/secrets: newer systemd shares a LoadCredential= file with
// the service user through an ACL, so it shows as root-owned 0440, and that
// must be accepted there, while the same mode elsewhere is refused.
func TestReadCredentialsDirectory(t *testing.T) {
	skipWithoutModes(t)
	creds, other := t.TempDir(), t.TempDir()
	for _, dir := range []string{creds, other} {
		p := filepath.Join(dir, "password")
		if err := os.WriteFile(p, []byte("x\n"), 0o440); err != nil {
			t.Fatal(err)
		}
	}
	trusted := []string{"", filepath.Join(other, "missing"), creds}
	if got, err := readWithPolicy(filepath.Join(creds, "password"), trusted, os.Geteuid()); err != nil || got != "x" {
		t.Fatalf("0440 in the credentials directory = %q, %v; want ok", got, err)
	}
	if _, err := readWithPolicy(filepath.Join(other, "password"), trusted, os.Geteuid()); err == nil {
		t.Fatal("0440 outside the trusted directories passed")
	}
	w := filepath.Join(creds, "writable")
	if err := os.WriteFile(w, []byte("x\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := readWithPolicy(w, trusted, os.Geteuid()); err == nil {
		t.Fatal("a writable file in the credentials directory passed")
	}
}
