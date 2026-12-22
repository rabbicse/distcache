// Package secretfile reads credentials from files under one permission rule.
//
// The rule: the file, after symlinks are resolved, must be a regular file.
// Outside the trusted directories it must have no group or other permission
// bits and belong to the effective user or root. Inside a trusted directory
// any owner is accepted, but no write bit may be set. The trusted directories
// are /run/secrets, where Compose and Kubernetes mount secrets (often 0444 and
// owned by another user), and systemd's $CREDENTIALS_DIRECTORY, which holds
// LoadCredential= files private to the unit: newer systemd grants the service
// user read access to those with an ACL, so they show as root-owned 0440.
// The encryption-at-rest key-file check uses the same rule.
package secretfile

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// SecretsDir is the directory container runtimes mount secrets into.
const SecretsDir = "/run/secrets"

// MaxSize is the largest secret file content accepted, in bytes.
const MaxSize = 4096

var (
	// ErrInsecureMode reports a file whose permissions or owner are too open.
	ErrInsecureMode = errors.New("insecure secret file permissions")
	// ErrNotRegular reports a secret path that is not a regular file.
	ErrNotRegular = errors.New("secret file is not a regular file")
	// ErrBadContent reports secret content that is empty, too large or malformed.
	ErrBadContent = errors.New("invalid secret file content")
)

// inside reports whether path lies within dir (both already resolved).
func inside(path, dir string) bool {
	if dir == "" {
		return false
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Check applies the permission rule to a resolved path with the given mode and
// owner uid. An owner below zero means the owner is unknown (non-Unix) and only
// the regular-file test applies. It is pure: no file system access.
func Check(resolved string, mode fs.FileMode, owner, euid int, secretsDir string) error {
	if !mode.IsRegular() {
		return fmt.Errorf("%w: %s (mode %v)", ErrNotRegular, resolved, mode)
	}
	if owner < 0 {
		return nil
	}
	perm := mode.Perm()
	if inside(resolved, secretsDir) {
		if perm&0o222 != 0 {
			return fmt.Errorf("%w: %s has mode %04o; a file in %s must have no write bit (chmod 444 %s)",
				ErrInsecureMode, resolved, perm, secretsDir, resolved)
		}
		return nil
	}
	if perm&0o077 != 0 {
		return fmt.Errorf("%w: %s has mode %04o; group and other access must be off (chmod 600 %s)",
			ErrInsecureMode, resolved, perm, resolved)
	}
	if owner != euid && owner != 0 {
		return fmt.Errorf("%w: %s is owned by uid %d, not uid %d or root (chown the file, then chmod 600 %s)",
			ErrInsecureMode, resolved, owner, euid, resolved)
	}
	return nil
}

// CredentialsDirEnv is the variable systemd sets to the unit's credentials
// directory when it has LoadCredential= or SetCredential= entries.
const CredentialsDirEnv = "CREDENTIALS_DIRECTORY"

// Read returns the secret stored in the file at path, judged by the rule in
// the package comment with SecretsDir and $CREDENTIALS_DIRECTORY trusted.
func Read(path string) (string, error) {
	return readWithPolicy(path, []string{SecretsDir, os.Getenv(CredentialsDirEnv)}, os.Geteuid())
}

// readWithPolicy is Read with explicit trusted directories and effective uid.
// Empty or missing directories are skipped.
func readWithPolicy(path string, trustedDirs []string, euid int) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	secretsDir := ""
	for _, dir := range trustedDirs {
		if dir == "" {
			continue
		}
		if d, err := filepath.EvalSymlinks(dir); err == nil && inside(resolved, d) {
			secretsDir = d
			break
		}
	}
	fi, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	owner := -1
	if o, ok := fileOwner(fi); ok {
		owner = o
	}
	if err := Check(resolved, fi.Mode(), owner, euid, secretsDir); err != nil {
		return "", err
	}
	f, err := os.Open(resolved)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, MaxSize+1))
	if err != nil {
		return "", err
	}
	if len(data) > MaxSize {
		return "", fmt.Errorf("%w: %s is larger than %d bytes", ErrBadContent, resolved, MaxSize)
	}
	s := string(data)
	if t, ok := strings.CutSuffix(s, "\r\n"); ok {
		s = t
	} else if t, ok := strings.CutSuffix(s, "\n"); ok {
		s = t
	}
	if s == "" {
		return "", fmt.Errorf("%w: %s is empty", ErrBadContent, resolved)
	}
	if strings.ContainsAny(s, "\x00\r\n") {
		return "", fmt.Errorf("%w: %s must hold a single line without NUL bytes", ErrBadContent, resolved)
	}
	return s, nil
}
