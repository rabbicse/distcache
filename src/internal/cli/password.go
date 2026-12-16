// Password sources that redis-cli does not have: --pass-file reads the
// password from a file, and --server-auth finds the one a DistCache server
// in the same environment uses, so a health check run next to the server
// (the container image's HEALTHCHECK) can authenticate without a password
// on its command line.

package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/rabbicse/distcache/src/internal/secretfile"
)

// readSecretFile reads a password file under the server's secret-file rule;
// tests replace it.
var readSecretFile = secretfile.Read

// implicitPasswordFile is the secret the server reads when no other password
// source is configured (a Compose or Docker secret named distcache_password).
var implicitPasswordFile = "/run/secrets/distcache_password"

// generatedPasswordFile is the name, inside the server's dir, of the
// password the server generates when it is reachable from other hosts
// without one (see src/internal/server/startup_auth.go).
const generatedPasswordFile = "distcache.password"

// readPasswordOptions applies --pass-file and then --server-auth when no
// higher source (-a, --pass, -u) gave a password.
func (o *Options) readPasswordOptions(getenv func(string) string) error {
	if !o.HasPassword && o.PassFile != "" {
		pw, err := readSecretFile(o.PassFile)
		if err != nil {
			return fmt.Errorf("cannot read the password from --pass-file: %w", err)
		}
		o.Password, o.HasPassword = pw, true
	}
	if !o.HasPassword && o.ServerAuthDir != "" {
		pw, ok, err := serverPassword(o.ServerAuthDir, getenv)
		if err != nil {
			return fmt.Errorf("cannot read the password for --server-auth: %w", err)
		}
		if ok {
			o.Password, o.HasPassword = pw, true
		}
	}
	return nil
}

// serverPassword returns the password for the default user of a DistCache
// server started in this environment with data directory dir and no
// password in its config file or arguments. It checks, in the server's own
// order: DISTCACHE_PASSWORD, the file named by DISTCACHE_PASSWORD_FILE, the
// implicit secret /run/secrets/distcache_password, and the generated
// <dir>/distcache.password. Files that do not exist are skipped; ok is false
// when none of the sources is there, as for a server without a password.
func serverPassword(dir string, getenv func(string) string) (pw string, ok bool, err error) {
	if v := getenv("DISTCACHE_PASSWORD"); v != "" {
		return v, true, nil
	}
	if f := getenv("DISTCACHE_PASSWORD_FILE"); f != "" {
		pw, err := readSecretFile(f)
		if err != nil {
			return "", false, err
		}
		return pw, true, nil
	}
	for _, f := range []string{implicitPasswordFile, filepath.Join(dir, generatedPasswordFile)} {
		pw, err := readSecretFile(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", false, err
		}
		return pw, true, nil
	}
	return "", false, nil
}
