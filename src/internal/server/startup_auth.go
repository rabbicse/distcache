// This file holds the startup check that a server reachable from other hosts
// never runs without a password: it classifies the bind list, generates and
// stores a password for the default user on first start (or reuses the stored
// one), and warns while an operator has chosen to serve without one.
package server

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/secretfile"
)

// generatedPasswordFile is the name, inside dir, of the file holding the
// generated password for the default user.
const generatedPasswordFile = "distcache.password"

// openServerWarnInterval is how often warnOpenServer repeats its warning.
const openServerWarnInterval = 10 * time.Minute

// Log lines for the rows of the startup table (spec 6.2).
const (
	protectedModeWarning = "no password is set, so clients from other hosts are refused (protected mode). " +
		"Set requirepass-file or DISTCACHE_PASSWORD_FILE to serve them."
	openServerWarning = "serving clients from other hosts without a password (allow-no-auth yes)"
)

// bannerRule frames the generated-password banner.
const bannerRule = "------------------------------------------------------------------------"

// authView is the state that decides whether the server is reachable from
// other hosts without a password. wouldOpen lets a caller change a copy of it
// to judge a configuration change before applying it.
type authView struct {
	bind        []string
	protected   bool
	hasPassword bool
	allowNoAuth bool
}

// open reports whether v is the last row of the startup table: password-less,
// exposed, protected mode off and allow-no-auth not set.
func (v authView) open() bool {
	return v.reachable() && !v.allowNoAuth
}

// reachable reports whether clients from other hosts can connect without a
// password: password-less, exposed and protected mode off.
func (v authView) reachable() bool {
	return !v.hasPassword && !v.protected && exposedBind(v.bind)
}

// currentAuthView returns the effective state of the running configuration.
func (s *Server) currentAuthView() authView {
	return authView{
		bind:        append([]string(nil), s.cfg.Bind...),
		protected:   s.cfg.ProtectedMode.Load(),
		hasPassword: s.acl.authRequired.Load(),
		allowNoAuth: s.cfg.AllowNoAuth(),
	}
}

// reachableWithoutPassword reports whether the server is password-less,
// exposed and has protected mode off.
func (s *Server) reachableWithoutPassword() bool {
	return s.currentAuthView().reachable()
}

// wouldOpen reports whether applying change to the current state would leave
// the server reachable from other hosts without a password while
// allow-no-auth is off. A nil change judges the current state.
func (s *Server) wouldOpen(change func(view *authView)) bool {
	v := s.currentAuthView()
	if change != nil {
		change(&v)
	}
	return v.open()
}

// configSetOpens judges the name/value pairs of a CONFIG SET before any is
// applied. It returns the name, as the client gave it, of the requirepass
// pair when the end state has no password, else the protected-mode pair, when the pairs make the server reachable without
// a password while allow-no-auth is off, or "" when the pairs are safe. A
// value that does not parse is left to the setter to reject.
func (s *Server) configSetOpens(pairs [][]byte) string {
	passName, protName := "", ""
	var final authView
	opens := s.wouldOpen(func(v *authView) {
		defer func() { final = *v }()
		for i := 0; i+1 < len(pairs); i += 2 {
			switch strings.ToLower(string(pairs[i])) {
			case "requirepass":
				v.hasPassword = len(pairs[i+1]) > 0
				passName = string(pairs[i])
			case "protected-mode":
				switch strings.ToLower(string(pairs[i+1])) {
				case "yes":
					v.protected = true
				case "no":
					v.protected = false
				default:
					continue
				}
				protName = string(pairs[i])
			}
		}
	})
	switch {
	case !opens:
		return ""
	case !final.hasPassword && passName != "":
		return passName
	}
	return protName
}

// exposedBind reports whether any address in bind is not loopback. Each
// element may hold several space-separated addresses, as a config line does;
// Redis's leading "-" (optional address) is stripped first. Loopback is an IP
// literal for which IsLoopback is true, or localhost; anything else,
// including "*", hostnames and an empty address (all interfaces), is exposed.
func exposedBind(bind []string) bool {
	for _, b := range bind {
		fields := strings.Fields(b)
		if len(fields) == 0 {
			return true
		}
		for _, f := range fields {
			f = strings.TrimPrefix(f, "-")
			if strings.EqualFold(f, "localhost") {
				continue
			}
			if ip := net.ParseIP(f); ip != nil && ip.IsLoopback() {
				continue
			}
			return true
		}
	}
	return false
}

// SetBannerOutput sets where the generated-password banner is printed
// (standard error by default). Call it before Start.
func (s *Server) SetBannerOutput(w io.Writer) { s.banner = w }

// prepareAuth applies the startup table of spec 6.2 before any data is loaded
// or any listener opened. A server reachable from other hosts without a
// password and without allow-no-auth gets the generated password; when that
// password cannot be read or stored, it returns an error so the server never
// starts open.
func (s *Server) prepareAuth() error {
	path := filepath.Join(s.cfg.Dir, generatedPasswordFile)
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	v := s.currentAuthView()
	switch {
	case v.hasPassword:
		if _, err := os.Lstat(path); err == nil {
			s.log.Warn(fmt.Sprintf("%s is ignored: the password for user default comes from the %s; delete the file if it is no longer needed",
				path, s.cfg.RequirePassSource()))
		}
		return nil
	case !exposedBind(v.bind):
		return nil
	case v.protected:
		s.log.Warn(protectedModeWarning)
		return nil
	case v.allowNoAuth:
		s.warnOpenServer(time.Now())
		return nil
	}
	return s.useGeneratedPassword(path)
}

// useGeneratedPassword reads the stored generated password at path, or
// generates, stores and announces a new one, and makes it the default user's
// password. No error or log line holds the password.
func (s *Server) useGeneratedPassword(path string) error {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		pw, err := readGeneratedPassword(path)
		if err != nil {
			return err
		}
		s.cfg.SetRequirePass(pw, config.SourceGenerated)
		s.syncDefaultPassword()
		s.log.Info(fmt.Sprintf("using the generated password in %s for user default", path))
		return nil
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("cannot check for a generated password in %s: %w", path, err)
	}
	pw, err := generatePassword()
	if err != nil {
		return fmt.Errorf("cannot generate a password: %w", err)
	}
	if err := writeGeneratedPassword(path, pw); err != nil {
		dir := filepath.Dir(path)
		return fmt.Errorf("the server is reachable from other hosts without a password, and a generated password "+
			"cannot be stored in %s: %w; make %s writable, or set requirepass-file or DISTCACHE_PASSWORD_FILE", dir, err, dir)
	}
	s.cfg.SetRequirePass(pw, config.SourceGenerated)
	s.syncDefaultPassword()
	s.printBanner(pw, path)
	s.log.Info(fmt.Sprintf("generated a password for user default and stored it in %s; it was printed to standard error once", path))
	return nil
}

// readGeneratedPassword reads a stored generated password under the
// secret-file rule. An empty, partial or edited file is refused with the
// recovery step, so a crash while writing never leads to an open server.
func readGeneratedPassword(path string) (string, error) {
	pw, err := secretfile.Read(path)
	switch {
	case errors.Is(err, secretfile.ErrBadContent):
		return "", fmt.Errorf("%s: %w; delete it to generate a new one", path, err)
	case err != nil:
		return "", fmt.Errorf("generated password file %s: %w", path, err)
	case !isGeneratedPassword(pw):
		return "", fmt.Errorf("%s does not hold a generated password (64 hexadecimal characters); delete it to generate a new one", path)
	}
	return pw, nil
}

// generatePassword returns 32 bytes from crypto/rand as 64 lowercase hex
// characters.
func generatePassword() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// isGeneratedPassword reports whether pw has the generated form: 64 lowercase
// hex characters.
func isGeneratedPassword(pw string) bool {
	if len(pw) != 64 {
		return false
	}
	for i := 0; i < len(pw); i++ {
		if c := pw[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// writeGeneratedPassword stores pw at path with mode 0600: it writes a fresh
// temp file (O_CREATE|O_EXCL, after removing a stale one), syncs it, renames
// it over path and syncs the directory, so path is either absent or complete.
func writeGeneratedPassword(path, pw string) error {
	tmp := path + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, secretFileMode)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(pw + "\n")
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp) // best-effort: cleanup after failure
		return werr
	}
	return syncDir(filepath.Dir(path))
}

// printBanner prints the one-time generated-password banner to the banner
// output (standard error by default, never the log file).
func (s *Server) printBanner(pw, path string) {
	// best-effort: the password is also in the file
	_, _ = fmt.Fprintf(s.banner, "%s\n"+
		"DistCache generated a password for the default user, because the\n"+
		"server is reachable from other hosts and no password was configured:\n"+
		"\n"+
		"  %s\n"+
		"\n"+
		"It is stored in %s (mode 0600) and is not shown\n"+
		"again. Clients: AUTH <password>, or redis-cli -a / REDISCLI_AUTH.\n"+
		"Set requirepass-file or DISTCACHE_PASSWORD_FILE to choose your own.\n"+
		"%s\n", bannerRule, pw, path, bannerRule)
}

// warnOpenServer logs openServerWarning while the server is reachable from
// other hosts without a password because allow-no-auth is set: at the first
// call and then every openServerWarnInterval. Start and the cron call it; the
// cron is the only caller once the server runs.
func (s *Server) warnOpenServer(now time.Time) {
	v := s.currentAuthView()
	if !v.reachable() || !v.allowNoAuth {
		s.lastOpenWarn = time.Time{}
		return
	}
	if !s.lastOpenWarn.IsZero() && now.Sub(s.lastOpenWarn) < openServerWarnInterval {
		return
	}
	s.lastOpenWarn = now
	s.log.Warn(openServerWarning)
}
