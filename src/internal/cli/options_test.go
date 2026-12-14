// Tests for command-line parsing: defaults, every option, redis-cli's
// error messages, URIs and the password sources.

package cli

import (
	"strings"
	"testing"
	"time"
)

// noEnv is a Getenv that knows no variables.
func noEnv(string) string { return "" }

// mustParse parses args or fails the test.
func mustParse(t *testing.T, tty bool, args ...string) *Options {
	t.Helper()
	o, err := ParseArgs(args, noEnv, tty)
	if err != nil {
		t.Fatalf("ParseArgs(%q): %v", args, err)
	}
	return o
}

func TestParseDefaults(t *testing.T) {
	o := mustParse(t, true)
	if o.Host != "127.0.0.1" || o.Port != 7390 || o.DB != 0 || o.Protocol != 2 || o.Repeat != 1 {
		t.Errorf("defaults: %+v", o)
	}
	if o.Output != OutputStandard {
		t.Errorf("tty stdout: output %d, want standard", o.Output)
	}
	if o.BulkDelimiter != "\n" || o.ReplyDelimiter != "\n" || o.ScanCount != 10 || o.PipeTimeout != 30*time.Second {
		t.Errorf("defaults: %+v", o)
	}
	if o := mustParse(t, false); o.Output != OutputRaw {
		t.Errorf("non-tty stdout: output %d, want raw", o.Output)
	}
	if len(o.Command) != 0 {
		t.Errorf("command %q", o.Command)
	}
}

func TestParseOptions(t *testing.T) {
	o := mustParse(t, false, "-h", "example", "-p", "7000", "-n", "3", "-a", "pw", "--user", "bob",
		"-r", "-1", "-i", "0.25", "-t", "1.5", "-x", "-e", "-d", ",", "-D", "|", "--no-auth-warning",
		"--name", "me", "--no-raw", "-3", "set", "-k", "--raw")
	if o.Host != "example" || o.Port != 7000 || o.DB != 3 || o.Password != "pw" || !o.HasPassword || o.User != "bob" {
		t.Errorf("connection: %+v", o)
	}
	if o.Repeat != -1 || o.Interval != 250*time.Millisecond || o.ConnectTimeout != 1500*time.Millisecond {
		t.Errorf("timing: %+v", o)
	}
	if !o.StdinLastArg || !o.ExitOnError || o.BulkDelimiter != "," || o.ReplyDelimiter != "|" || !o.NoAuthWarning || o.ClientName != "me" {
		t.Errorf("misc: %+v", o)
	}
	if o.Output != OutputStandard || o.Protocol != 3 {
		t.Errorf("output %d protocol %d", o.Output, o.Protocol)
	}
	// Options stop at the first word; later dashes belong to the command.
	if strings.Join(o.Command, " ") != "set -k --raw" {
		t.Errorf("command %q", o.Command)
	}
	if !o.PasswordOnCommandLine {
		t.Error("-a should trigger the warning")
	}
}

func TestParseOutputModes(t *testing.T) {
	tests := []struct {
		args     []string
		mode     OutputMode
		protocol int
	}{
		{[]string{"--raw"}, OutputRaw, 2},
		{[]string{"--csv"}, OutputCSV, 2},
		{[]string{"--json"}, OutputJSON, 3},
		{[]string{"-2", "--json"}, OutputJSON, 2},
		{[]string{"--quoted-json"}, OutputQuotedJSON, 3},
		{[]string{"--raw", "--no-raw"}, OutputStandard, 2},
		{[]string{"--no-raw", "--csv"}, OutputCSV, 2},
	}
	for _, tt := range tests {
		o := mustParse(t, true, tt.args...)
		if o.Output != tt.mode || o.Protocol != tt.protocol {
			t.Errorf("%q: mode %d protocol %d, want %d %d", tt.args, o.Output, o.Protocol, tt.mode, tt.protocol)
		}
	}
}

func TestParseTools(t *testing.T) {
	o := mustParse(t, false, "--scan", "--pattern", "user:*", "--count", "100")
	if !o.Scan || o.Pattern != "user:*" || o.ScanCount != 100 {
		t.Errorf("scan: %+v", o)
	}
	o = mustParse(t, false, "--scan", "--quoted-pattern", `"a\x00*"`)
	if o.Pattern != "a\x00*" {
		t.Errorf("quoted pattern %q", o.Pattern)
	}
	o = mustParse(t, false, "--pipe", "--pipe-timeout", "5")
	if !o.Pipe || o.PipeTimeout != 5*time.Second {
		t.Errorf("pipe: %+v", o)
	}
	o = mustParse(t, false, "--memkeys-samples", "7")
	if !o.MemKeys || o.MemKeysSamples != 7 {
		t.Errorf("memkeys: %+v", o)
	}
	o = mustParse(t, false, "--latency-history")
	if !o.Latency || !o.LatencyHistory {
		t.Errorf("latency-history: %+v", o)
	}
	o = mustParse(t, false, "--eval", "f.lua", "k", ",", "a")
	if o.EvalFile != "f.lua" || strings.Join(o.Command, " ") != "k , a" {
		t.Errorf("eval: %+v", o)
	}
	o = mustParse(t, false, "--intrinsic-latency", "3")
	if o.IntrinsicLatency != 3 {
		t.Errorf("intrinsic: %+v", o)
	}
	for _, flag := range []string{"--bigkeys", "--keystats", "--stat", "--latency-dist", "--version", "-v", "--help"} {
		mustParse(t, false, flag)
	}
}

func TestParseQuotedInput(t *testing.T) {
	o := mustParse(t, false, "--quoted-input", "set", `"a\x00b"`, "plain")
	if strings.Join(o.Command, "|") != "set|a\x00b|plain" {
		t.Errorf("command %q", o.Command)
	}
	if _, err := ParseArgs([]string{"--quoted-input", "set", `"open`}, noEnv, false); err == nil {
		t.Error("unbalanced quotes accepted")
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"--foo"}, "Unrecognized option or bad number of args for: '--foo'"},
		{[]string{"-p"}, "Unrecognized option or bad number of args for: '-p'"},
		{[]string{"-p", "x"}, "Invalid server port: x"},
		{[]string{"-r", "many"}, "Invalid value for '-r': many"},
		{[]string{"--cluster"}, "Unrecognized option or bad number of args for: '--cluster'"},
		{[]string{"--cluster", "check", "--cluster", "info"}, "Unrecognized option or bad number of args for: '--cluster'"},
		{[]string{"--cluster-slots", "many"}, "Invalid value for '--cluster-slots': many"},
		{[]string{"--cluster-replicas"}, "Unrecognized option or bad number of args for: '--cluster-replicas'"},
		{[]string{"--cluster-weight", "a=1", "--cluster-weight", "b=2"}, "WARNING: you cannot use --cluster-weight more than once.\n" +
			"You can set more weights by adding them as a space-separated list, ie:\n--cluster-weight n1=w n2=w"},
		{[]string{"--lru-test", "many"}, "Invalid value for '--lru-test': many"},
		{[]string{"--rdb"}, "Unrecognized option or bad number of args for: '--rdb'"},
		{[]string{"-u", "http://h"}, "Invalid URI scheme"},
		{[]string{"--quoted-pattern", `"x`}, "Invalid quoted string specified for --quoted-pattern."},
	}
	for _, tt := range tests {
		_, err := ParseArgs(tt.args, noEnv, false)
		if err == nil || err.Error() != tt.want {
			t.Errorf("%q: got %v, want %q", tt.args, err, tt.want)
		}
	}
}

func TestParseURI(t *testing.T) {
	o := mustParse(t, false, "-u", "redis://alice:p%40ss@db.example:7000/4")
	if o.Host != "db.example" || o.Port != 7000 || o.DB != 4 || o.User != "alice" || o.Password != "p@ss" || !o.PasswordOnCommandLine {
		t.Errorf("uri: %+v", o)
	}
	o = mustParse(t, false, "-u", "distcache://:secret@127.0.0.1")
	if o.Port != 7390 || o.Password != "secret" || o.User != "" {
		t.Errorf("distcache uri: %+v", o)
	}
	o = mustParse(t, false, "-u", "redis://localhost:6380")
	if o.HasPassword || o.Port != 6380 || o.Host != "localhost" {
		t.Errorf("no credentials: %+v", o)
	}
}

func TestParsePasswordSources(t *testing.T) {
	env := func(vars map[string]string) func(string) string {
		return func(k string) string { return vars[k] }
	}
	o, _ := ParseArgs(nil, env(map[string]string{"REDISCLI_AUTH": "r"}), false)
	if o.Password != "r" || o.PasswordOnCommandLine {
		t.Errorf("REDISCLI_AUTH: %+v", o)
	}
	o, _ = ParseArgs(nil, env(map[string]string{"REDISCLI_AUTH": "r", "DISTCACHECLI_AUTH": "d"}), false)
	if o.Password != "d" {
		t.Errorf("DISTCACHECLI_AUTH should win: %q", o.Password)
	}
	o, _ = ParseArgs([]string{"-a", "flag"}, env(map[string]string{"DISTCACHECLI_AUTH": "d"}), false)
	if o.Password != "flag" {
		t.Errorf("-a should win: %q", o.Password)
	}
}

func TestEvalArgs(t *testing.T) {
	got := evalArgs("return 1", []string{"k1", "k2", ",", "a1"})
	if strings.Join(got, "|") != "EVAL|return 1|2|k1|k2|a1" {
		t.Errorf("got %q", got)
	}
	got = evalArgs("s", nil)
	if strings.Join(got, "|") != "EVAL|s|0" {
		t.Errorf("no keys: %q", got)
	}
}

func TestParseNewOptions(t *testing.T) {
	o, err := ParseArgs([]string{
		"-c", "--tls", "--sni", "n", "--cacert", "ca", "--cacertdir", "cd", "--insecure",
		"--cert", "c", "--key", "k", "--tls-ciphers", "x", "--tls-ciphersuites", "y",
		"--hotkeys", "--lru-test", "500", "--slave", "--rdb", "f.dcs", "--functions-rdb", "g.dcs",
		"--ldb-sync-mode", "--eval", "s.lua",
	}, noEnv, false)
	if err != nil {
		t.Fatal(err)
	}
	if !o.Cluster || !o.TLS || o.TLSSNI != "n" || o.TLSCACert != "ca" || o.TLSCACertDir != "cd" || !o.TLSInsecure ||
		o.TLSCert != "c" || o.TLSKey != "k" || o.TLSCiphers != "x" || o.TLSCipherSuites != "y" ||
		!o.HotKeys || !o.LRUTest || o.LRUTestKeys != 500 || !o.Replica ||
		o.RDBFile != "f.dcs" || o.FunctionsRDBFile != "g.dcs" || !o.LDB || !o.LDBSync || o.EvalFile != "s.lua" {
		t.Errorf("options not applied: %+v", o)
	}
	o, err = ParseArgs([]string{"-u", "rediss://h:1"}, noEnv, false)
	if err != nil || !o.TLS || o.Host != "h" || o.Port != 1 {
		t.Errorf("rediss URI: %+v %v", o, err)
	}
}
