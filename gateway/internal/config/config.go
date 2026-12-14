// Package config reads the gateway's settings from, in rising precedence:
// defaults, a config file ("name value" lines, the flag names without
// dashes), DISTCACHE_GATEWAY_* environment variables, and command-line
// flags. The upstream password has no flag, so it never shows in a process
// list: it comes from upstream-password-file, DISTCACHE_GATEWAY_UPSTREAM_PASSWORD
// or /run/secrets/distcache_password.
package config

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/auth"
)

// DefaultSecretPath is read for the upstream password when nothing else
// names one, as the server does.
const DefaultSecretPath = "/run/secrets/distcache_password"

// EnvPrefix prefixes the environment variable of every setting.
const EnvPrefix = "DISTCACHE_GATEWAY_"

// Config is the gateway's configuration.
type Config struct {
	Listen        string
	TLSCert       string
	TLSKey        string
	DevSelfSigned bool
	DevCertOut    string
	DevHosts      List
	HTTP3         string

	Upstreams            List
	UpstreamUser         string
	UpstreamPasswordFile string
	// UpstreamPassword is resolved by Load; never log it.
	UpstreamPassword string
	UpstreamPoolSize int
	UpstreamTimeout  time.Duration

	TokenFile      string
	CORSOrigins    List
	MaxBody        Size
	MaxValue       Size
	MaxKey         int
	MaxMGet        int
	MaxBatch       int
	Compress       bool
	CompressMin    Size
	MaxTTL         int64
	RequestTimeout time.Duration
	KeepAlive      time.Duration
	MaxStreams     int

	LogLevel  string
	LogFormat string
}

// List is a comma-separated flag value.
type List []string

// String joins the list.
func (l *List) String() string { return strings.Join(*l, ",") }

// Set replaces the list.
func (l *List) Set(v string) error {
	*l = nil
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*l = append(*l, p)
		}
	}
	return nil
}

// Size is a byte count flag value: a number with an optional kb, mb or gb
// suffix (powers of 1024).
type Size int64

// String formats the size in bytes.
func (s *Size) String() string { return strconv.FormatInt(int64(*s), 10) }

// Set parses a size.
func (s *Size) Set(v string) error {
	v = strings.ToLower(strings.TrimSpace(v))
	mult := int64(1)
	for _, u := range []struct {
		suffix string
		m      int64
	}{{"gb", 1 << 30}, {"mb", 1 << 20}, {"kb", 1 << 10}, {"b", 1}} {
		if n, ok := strings.CutSuffix(v, u.suffix); ok {
			v, mult = strings.TrimSpace(n), u.m
			break
		}
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return errors.New("must be a positive size such as 512kb or 1mb")
	}
	*s = Size(n * mult)
	return nil
}

// flags declares every setting on fs with its default.
func (c *Config) flags(fs *flag.FlagSet) {
	fs.StringVar(&c.Listen, "listen", ":8443", "TCP (and UDP for HTTP/3) listen address")
	fs.StringVar(&c.TLSCert, "tls-cert", "", "PEM certificate chain file")
	fs.StringVar(&c.TLSKey, "tls-key", "", "PEM private key file")
	fs.BoolVar(&c.DevSelfSigned, "dev-self-signed", false, "DEV ONLY: serve a generated self-signed certificate instead of tls-cert/tls-key")
	fs.StringVar(&c.DevCertOut, "dev-cert-out", "", "DEV ONLY: write the generated certificate (public part, PEM) to this file")
	fs.Var(&c.DevHosts, "dev-hosts", "DEV ONLY: extra host names or IPs for the generated certificate, comma-separated")
	fs.StringVar(&c.HTTP3, "http3", "auto", "HTTP/3 over QUIC: auto, on or off")
	c.Upstreams = List{"127.0.0.1:7390"}
	fs.Var(&c.Upstreams, "upstream", "DistCache node address(es), comma-separated: one node or cluster seeds; unix:/path for a socket")
	fs.StringVar(&c.UpstreamUser, "upstream-user", "", "ACL user the gateway authenticates as (default: the default user)")
	fs.StringVar(&c.UpstreamPasswordFile, "upstream-password-file", "", "file holding the upstream password")
	fs.IntVar(&c.UpstreamPoolSize, "upstream-pool-size", 64, "connections in use per node and user")
	fs.DurationVar(&c.UpstreamTimeout, "upstream-dial-timeout", 5*time.Second, "timeout to connect and authenticate upstream")
	fs.StringVar(&c.TokenFile, "tokens", "", "token file (JSON); required")
	fs.Var(&c.CORSOrigins, "cors-origins", "browser origins allowed to call the API, comma-separated; * for any")
	c.MaxBody = 1 << 20
	fs.Var(&c.MaxBody, "max-body", "largest request body")
	c.MaxValue = 512 << 10
	fs.Var(&c.MaxValue, "max-value", "largest stored value or published message")
	fs.IntVar(&c.MaxKey, "max-key", 512, "longest client key or channel name, in bytes, before the prefix")
	fs.IntVar(&c.MaxMGet, "max-mget", 100, "most keys in one /v1/mget or one mget op of a batch")
	fs.IntVar(&c.MaxBatch, "max-batch", 100, "most operations in one /v1/batch")
	fs.BoolVar(&c.Compress, "compress", true, "gzip JSON and protobuf responses for clients that accept it")
	c.CompressMin = 1 << 10
	fs.Var(&c.CompressMin, "compress-min", "smallest response body to gzip")
	fs.Int64Var(&c.MaxTTL, "max-ttl", 0, "largest ?ttl= in seconds; 0 for no cap")
	fs.DurationVar(&c.RequestTimeout, "request-timeout", 5*time.Second, "timeout of each upstream call")
	fs.DurationVar(&c.KeepAlive, "sse-keepalive", 15*time.Second, "interval of keep-alive comments on event streams")
	fs.IntVar(&c.MaxStreams, "max-streams", 1000, "most open event streams across all tokens")
	fs.StringVar(&c.LogLevel, "log-level", "info", "debug, info, warn or error")
	fs.StringVar(&c.LogFormat, "log-format", "text", "text or json")
}

// Load parses args (without the program name) over the config file named
// by --config and the environment. getenv is os.Getenv outside tests.
func Load(args []string, getenv func(string) string) (*Config, error) {
	c := &Config{}
	fs := flag.NewFlagSet("distcache-gateway", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c.flags(fs)
	var confPath string
	fs.StringVar(&confPath, "config", "", "config file")

	// The config file, then the environment, then the arguments.
	for i := 0; i < len(args); i++ {
		a := strings.TrimLeft(args[i], "-")
		if v, ok := strings.CutPrefix(a, "config="); ok {
			confPath = v
		} else if a == "config" && i+1 < len(args) && args[i] != a {
			confPath = args[i+1]
		}
	}
	if confPath != "" {
		if err := applyFile(fs, confPath); err != nil {
			return nil, err
		}
	}
	var envErr error
	fs.VisitAll(func(f *flag.Flag) {
		if f.Name == "config" || envErr != nil {
			return
		}
		name := EnvPrefix + strings.ToUpper(strings.ReplaceAll(f.Name, "-", "_"))
		if v := getenv(name); v != "" {
			if err := fs.Set(f.Name, v); err != nil {
				envErr = fmt.Errorf("%s: %w", name, err)
			}
		}
	})
	if envErr != nil {
		return nil, envErr
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := c.resolvePassword(getenv); err != nil {
		return nil, err
	}
	return c, c.validate()
}

// Usage writes the flag list to w.
func Usage(w io.Writer) {
	fs := flag.NewFlagSet("distcache-gateway", flag.ContinueOnError)
	(&Config{}).flags(fs)
	fs.String("config", "", "config file: one \"name value\" per line, names as the flags")
	fs.SetOutput(w)
	fs.PrintDefaults()
}

// applyFile sets flags from "name value" lines; # starts a comment.
func applyFile(fs *flag.FlagSet, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		name, value, _ := strings.Cut(line, " ")
		value = strings.Trim(strings.TrimSpace(value), `"`)
		if name == "config" || fs.Lookup(name) == nil {
			return fmt.Errorf("config %s:%d: unknown setting %q", path, n, name)
		}
		if err := fs.Set(name, value); err != nil {
			return fmt.Errorf("config %s:%d: %s: %w", path, n, name, err)
		}
	}
	return sc.Err()
}

// resolvePassword finds the upstream password: upstream-password-file,
// then DISTCACHE_GATEWAY_UPSTREAM_PASSWORD, then the default secret path.
func (c *Config) resolvePassword(getenv func(string) string) error {
	switch {
	case c.UpstreamPasswordFile != "":
		pw, err := auth.ReadSecretFile(c.UpstreamPasswordFile)
		if err != nil {
			return err
		}
		c.UpstreamPassword = pw
	case getenv(EnvPrefix+"UPSTREAM_PASSWORD") != "":
		c.UpstreamPassword = getenv(EnvPrefix + "UPSTREAM_PASSWORD")
	default:
		if _, err := os.Stat(DefaultSecretPath); err == nil {
			pw, err := auth.ReadSecretFile(DefaultSecretPath)
			if err != nil {
				return err
			}
			c.UpstreamPassword = pw
		}
	}
	return nil
}

// validate checks the settings.
func (c *Config) validate() error {
	switch {
	case c.DevSelfSigned && (c.TLSCert != "" || c.TLSKey != ""):
		return errors.New("set either tls-cert and tls-key or dev-self-signed, not both")
	case !c.DevSelfSigned && (c.TLSCert == "" || c.TLSKey == ""):
		return errors.New("TLS is required: set tls-cert and tls-key (or dev-self-signed for local testing)")
	case c.TokenFile == "":
		return errors.New("tokens (the token file) is required")
	case len(c.Upstreams) == 0:
		return errors.New("upstream is required")
	case c.UpstreamPoolSize <= 0 || c.MaxKey <= 0 || c.MaxMGet <= 0 || c.MaxBatch <= 0 || c.MaxStreams <= 0 || c.MaxTTL < 0:
		return errors.New("upstream-pool-size, max-key, max-mget, max-batch and max-streams must be positive, max-ttl not negative")
	case c.RequestTimeout <= 0 || c.KeepAlive <= 0 || c.UpstreamTimeout <= 0:
		return errors.New("timeouts must be positive")
	case int64(c.MaxValue) > int64(c.MaxBody):
		return errors.New("max-value must not exceed max-body")
	}
	switch c.HTTP3 {
	case "auto", "on", "off":
	default:
		return fmt.Errorf("http3 must be auto, on or off, not %q", c.HTTP3)
	}
	switch c.LogFormat {
	case "text", "json":
	default:
		return fmt.Errorf("log-format must be text or json, not %q", c.LogFormat)
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("log-level must be debug, info, warn or error, not %q", c.LogLevel)
	}
	return nil
}
