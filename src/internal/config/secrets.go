// Credential sources: where requirepass and masterauth come from (config file,
// environment, secret files, the command line, generation or CONFIG SET), the
// precedence between them, and the notes logged at startup about them. No
// secret value ever appears in an error or a note produced here.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/rabbicse/distcache/src/internal/secretfile"
)

// Source says where a credential's current value came from.
type Source int

// Credential sources, in no particular order of precedence.
const (
	SourceDefault    Source = iota // built-in default (no password)
	SourceConfigFile               // a directive in the config file or an include
	SourceArgs                     // a --name value command-line argument
	SourceEnv                      // a DISTCACHE_* environment variable
	SourceSecretFile               // a file named by a -file directive, a _FILE variable or the implicit secret
	SourceGenerated                // generated at first start
	SourceRuntime                  // CONFIG SET
)

// String returns the source as it appears in log lines.
func (s Source) String() string {
	switch s {
	case SourceConfigFile:
		return "config file"
	case SourceArgs:
		return "command line"
	case SourceEnv:
		return "environment"
	case SourceSecretFile:
		return "secret file"
	case SourceGenerated:
		return "generated"
	case SourceRuntime:
		return "CONFIG SET"
	}
	return "default"
}

// SecretEnvVars are the environment variables that hold secrets. main unsets
// them, and their _FILE forms, after parsing so child processes never see them.
var SecretEnvVars = []string{"DISTCACHE_PASSWORD", "DISTCACHE_MASTERAUTH"}

// Environment variables that are not secrets.
const (
	envUsername    = "DISTCACHE_USERNAME"
	envAllowNoAuth = "DISTCACHE_ALLOW_NO_AUTH"
)

// readSecretFile reads a credential file under the secret-file rule; tests
// replace it.
var readSecretFile = secretfile.Read

// implicitPasswordFile is read for the default user's password when no other
// password source is configured (a Compose secret named distcache_password).
var implicitPasswordFile = "/run/secrets/distcache_password"

// argvWarningMarker is the text every command-line password warning holds.
const argvWarningMarker = "is visible in the process list"

// IsWarningNote reports whether a StartupNotes line should be logged at
// warning level rather than notice level.
func IsWarningNote(note string) bool { return strings.Contains(note, argvWarningMarker) }

// credInput is what one parse level (config file, environment or command
// line) gave for a credential.
type credInput struct {
	value    string // the plain value
	file     string // the path given to the -file form
	hasValue bool
	hasFile  bool
}

// credential is requirepass or masterauth: the value in force, where it came
// from, and the inputs seen while parsing. Fields are guarded by Config.mu.
type credential struct {
	name     string       // directive name, e.g. requirepass
	envVar   string       // environment variable, e.g. DISTCACHE_PASSWORD
	label    string       // subject in log lines, e.g. "password for user default"
	implicit bool         // whether implicitPasswordFile applies when nothing is set
	flag     *atomic.Bool // RequirePassSet for requirepass; nil otherwise

	value string
	src   Source
	// level is the precedence level the value came from: SourceArgs or
	// SourceEnv for the command line or the environment (a value or a file
	// they named), SourceConfigFile, or src itself otherwise.
	level Source
	// file is the path of the -file directive in force (config file or
	// command line); empty otherwise. CONFIG GET and REWRITE show it.
	file   string
	inputs map[Source]*credInput
}

// fileParam returns the name of the credential's -file directive.
func (cr *credential) fileParam() string { return cr.name + "-file" }

// input returns the parse-level input for level, creating it.
func (cr *credential) input(level Source) *credInput {
	if cr.inputs == nil {
		cr.inputs = map[Source]*credInput{}
	}
	in := cr.inputs[level]
	if in == nil {
		in = &credInput{}
		cr.inputs[level] = in
	}
	return in
}

// apply stores a value and its source. It is the one place a credential
// changes, so requirepass always keeps RequirePassSet in step (pre-flight C2).
// The caller holds c.mu.
func (cr *credential) apply(v string, src Source) {
	cr.value = v
	cr.src = src
	cr.level = src
	if cr.flag != nil {
		cr.flag.Store(v != "")
	}
}

// describe names an input in a log line or error, e.g. "DISTCACHE_PASSWORD"
// or "--requirepass-file on the command line".
func (cr *credential) describe(level Source, file bool) string {
	name := cr.name
	if file {
		name = cr.fileParam()
	}
	switch level {
	case SourceEnv:
		if file {
			return cr.envVar + "_FILE"
		}
		return cr.envVar
	case SourceArgs:
		return "--" + name + " on the command line"
	}
	return name + " in the config file"
}

// initCredentials sets up requirepass and masterauth; Default calls it
// before registering parameters.
func (c *Config) initCredentials() {
	c.pass = credential{name: "requirepass", envVar: "DISTCACHE_PASSWORD", label: "password for user default",
		implicit: true, flag: &c.RequirePassSet}
	c.master = credential{name: "masterauth", envVar: "DISTCACHE_MASTERAUTH", label: "masterauth"}
}

// registerCredentialParams registers <name> (mutable) and <name>-file
// (immutable: a settable path plus CONFIG GET would read any file) for cr,
// plus allow-no-auth and auth-throttle.
func (c *Config) registerCredentialParams() {
	for _, cr := range []*credential{&c.pass, &c.master} {
		c.add(cr.name, true, func(*Config) string { return cr.value }, nil)
		c.params[cr.name].setSrc = func(c *Config, v string, src Source) error { return c.setCredential(cr, v, src) }
		c.add(cr.fileParam(), false, func(*Config) string { return cr.file }, nil)
		c.params[cr.fileParam()].setSrc = func(c *Config, v string, src Source) error { return c.setCredentialFile(cr, v, src) }
	}
	c.add("allow-no-auth", false, func(c *Config) string { return yesno(c.allowNoAuth) }, nil)
	c.params["allow-no-auth"].setSrc = func(c *Config, v string, src Source) error {
		b, err := parseYesNo(v)
		if err != nil {
			return err
		}
		c.allowNoAuth = b
		c.allowNoAuthEnv = src == SourceEnv
		return nil
	}
	c.boolParam("auth-throttle", &c.AuthThrottle)
}

// setCredential is the requirepass/masterauth setter. While ParseArgsEnv
// runs it only records the input, which resolveCredential weighs later;
// otherwise it applies the value at once. CONFIG SET drops the -file
// directive, so a later REWRITE leaves one source. The caller holds c.mu.
func (c *Config) setCredential(cr *credential, v string, src Source) error {
	if c.parsing != SourceDefault {
		in := cr.input(src)
		in.value, in.hasValue = v, true
		return nil
	}
	cr.apply(v, src)
	if src == SourceRuntime {
		cr.file = ""
	}
	return nil
}

// setCredentialFile is the <name>-file setter (startup only). While
// ParseArgsEnv runs it records the path; otherwise it reads the file at once.
// The caller holds c.mu.
func (c *Config) setCredentialFile(cr *credential, path string, src Source) error {
	if c.parsing != SourceDefault {
		in := cr.input(src)
		in.file, in.hasFile = path, true
		return nil
	}
	v, err := readSecretFile(path)
	if err != nil {
		return err
	}
	cr.apply(v, SourceSecretFile)
	cr.file = path
	return nil
}

// applyEnv records the environment level: credentials, allow-no-auth and the
// part A check of DISTCACHE_USERNAME. Empty variables are ignored.
func (c *Config) applyEnv(lookup func(string) (string, bool)) error {
	get := func(k string) string {
		v, _ := lookup(k)
		return v
	}
	u := get(envUsername)
	if strings.ContainsAny(u, " \t\r\n") {
		return fmt.Errorf("%s must be a user name without spaces", envUsername)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// A name other than default makes the server create that user with the
	// configured password and full access (see Username).
	if u != "default" {
		c.username = u
	}
	if v := get(envAllowNoAuth); v != "" {
		b, err := parseYesNo(v)
		if err != nil {
			return fmt.Errorf("%s must be yes or no, not %q", envAllowNoAuth, v)
		}
		c.allowNoAuth = b
		c.allowNoAuthEnv = true
		c.markSet("allow-no-auth")
	}
	for _, cr := range []*credential{&c.pass, &c.master} {
		v, f := get(cr.envVar), get(cr.envVar+"_FILE")
		if v != "" && f != "" {
			return fmt.Errorf("%s and %s are both set; set only one of them", cr.envVar, cr.envVar+"_FILE")
		}
		if v != "" {
			in := cr.input(SourceEnv)
			in.value, in.hasValue = v, true
		}
		if f != "" {
			in := cr.input(SourceEnv)
			in.file, in.hasFile = f, true
		}
	}
	return nil
}

// resolveCredentials picks each credential's value from the inputs recorded
// while parsing: command line over environment over config file; with none,
// the implicit secret file for requirepass. It runs after parsing.
func (c *Config) resolveCredentials() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, cr := range []*credential{&c.pass, &c.master} {
		if err := c.resolveCredential(cr); err != nil {
			return err
		}
	}
	return nil
}

// resolveCredential applies the winning input for cr and records notes. A
// lower-level secret file is never read. The caller holds c.mu.
func (c *Config) resolveCredential(cr *credential) error {
	defer func() { cr.inputs = nil }()
	for _, level := range []Source{SourceConfigFile, SourceArgs} {
		if in := cr.inputs[level]; in != nil && in.hasValue && in.hasFile {
			return fmt.Errorf("%s and %s are both set; keep only one of them",
				cr.describe(level, false), cr.describe(level, true))
		}
	}
	var (
		win   Source
		input *credInput
	)
	for _, level := range []Source{SourceArgs, SourceEnv, SourceConfigFile} {
		in := cr.inputs[level]
		if in == nil {
			continue
		}
		if input == nil {
			win, input = level, in
			continue
		}
		c.notes = append(c.notes, fmt.Sprintf("%s ignored: %s takes precedence",
			cr.describe(level, in.hasFile), cr.describe(win, input.hasFile)))
	}
	switch {
	case input == nil:
		if cr.implicit {
			return c.readImplicit(cr)
		}
	case input.hasFile:
		origin := cr.describe(win, true)
		if win != SourceEnv {
			origin = cr.fileParam()
		}
		v, err := readSecretFile(input.file)
		if err != nil {
			return fmt.Errorf("%s: %w", origin, err)
		}
		cr.apply(v, SourceSecretFile)
		cr.level = win
		cr.file = ""
		if win != SourceEnv {
			cr.file = input.file
		}
		c.notes = append(c.notes, fmt.Sprintf("%s read from %s (%s)", cr.label, origin, input.file))
	default:
		cr.apply(input.value, win)
		cr.file = ""
		if input.value == "" {
			break
		}
		c.notes = append(c.notes, fmt.Sprintf("%s set by %s", cr.label, cr.describe(win, false)))
		if win == SourceArgs {
			c.notes = append(c.notes, fmt.Sprintf("%s on the command line %s; use %s or %s_FILE",
				cr.name, argvWarningMarker, cr.fileParam(), cr.envVar))
		}
	}
	return nil
}

// readImplicit uses implicitPasswordFile when it exists. The caller holds c.mu.
func (c *Config) readImplicit(cr *credential) error {
	if _, err := os.Stat(implicitPasswordFile); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	v, err := readSecretFile(implicitPasswordFile)
	if err != nil {
		return fmt.Errorf("%s (read because no password is configured): %w", implicitPasswordFile, err)
	}
	cr.apply(v, SourceSecretFile)
	cr.file = ""
	c.notes = append(c.notes, fmt.Sprintf("%s read from %s", cr.label, implicitPasswordFile))
	return nil
}

// rewriteCredentials sets CONFIG REWRITE's lines for requirepass, masterauth,
// their -file forms and allow-no-auth from the live values, under one lock,
// replacing whatever an earlier CONFIG GET snapshot put there: a CONFIG SET
// in between can change both value and source, and the snapshot value must
// never be written under the new source. allow-no-auth from the environment
// is left unmanaged, so a temporary opt-out never becomes permanent.
func (c *Config) rewriteCredentials(lines map[string]string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, cr := range []*credential{&c.pass, &c.master} {
		cr.rewriteLines(lines)
	}
	if c.allowNoAuthEnv {
		delete(lines, "allow-no-auth")
	}
}

// rewriteLines sets cr's REWRITE lines in lines ("" omits a line; no entry
// leaves the file's lines as they are). No secret from the environment, a
// secret file or generation is written: for those sources the parameter and
// its -file form become unmanaged, so the file's existing lines stay and
// nothing is appended (pre-flight C7). A password read through a -file
// directive keeps that directive and drops any plain line; a plain value
// drops the -file line, so the rewritten file has one source. The caller
// holds c.mu.
func (cr *credential) rewriteLines(lines map[string]string) {
	switch {
	case cr.src == SourceEnv || cr.src == SourceGenerated || cr.src == SourceSecretFile && cr.file == "":
		delete(lines, cr.name)
		delete(lines, cr.fileParam())
	case cr.src == SourceSecretFile:
		lines[cr.name] = ""
		lines[cr.fileParam()] = rewriteLine(cr.fileParam(), cr.file)
	default:
		lines[cr.name] = rewriteLine(cr.name, cr.value)
		lines[cr.fileParam()] = ""
	}
}

// rewriteLine formats one REWRITE line as Rewrite does, or "" for an empty
// value.
func rewriteLine(name, v string) string {
	if v == "" {
		return ""
	}
	return name + " " + strconv.Quote(v)
}

// RequirePassSource returns where the current requirepass came from.
func (c *Config) RequirePassSource() Source {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.pass.src
}

// RequirePassOverridesUsers reports whether requirepass came from the
// environment or the command line, directly or through a secret file they
// named. Such a password takes precedence over the users of the aclfile and
// the config file's user lines (default < config file < environment <
// arguments), and is never written to either.
func (c *Config) RequirePassOverridesUsers() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.pass.value != "" && (c.pass.level == SourceEnv || c.pass.level == SourceArgs)
}

// MasterAuthSource returns where the current masterauth came from.
func (c *Config) MasterAuthSource() Source {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.master.src
}

// SetRequirePass sets the default user's password from src (for example a
// generated password) and keeps RequirePassSet in step.
func (c *Config) SetRequirePass(pw string, src Source) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pass.apply(pw, src)
}

// AllowNoAuth reports allow-no-auth: whether the server may serve clients from
// other hosts without a password.
func (c *Config) AllowNoAuth() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.allowNoAuth
}

// StartupNotes returns the lines collected while parsing (credential sources
// used, overridden sources, the command-line password warning) for main to
// log once the logger exists. They never contain a secret.
func (c *Config) StartupNotes() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]string(nil), c.notes...)
}
