// Tests for distcache-bench flag parsing, output formats and runner error paths.

package main

import (
	"bytes"
	"math/rand/v2"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// serverArgs returns the -h/-p flags pointing at addr.
func serverArgs(t *testing.T, addr string) []string {
	t.Helper()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	return []string{"-h", host, "-p", port}
}

func TestRealMain_OutputFormats(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	base := append(serverArgs(t, addr), "-c", "2", "-n", "200", "-P", "4", "-t", "set,get")

	t.Run("csv", func(t *testing.T) {
		var out, errOut bytes.Buffer
		if err := realMain(append(append([]string{}, base...), "-csv"), &out, &errOut); err != nil {
			t.Fatalf("realMain: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) != 2 {
			t.Fatalf("got %d lines, want 2: %q", len(lines), out.String())
		}
		for i, want := range []string{"set", "get"} {
			f := strings.Split(lines[i], ",")
			if len(f) != 5 || f[0] != want {
				t.Fatalf("line %q: want 5 fields starting with %q", lines[i], want)
			}
			if ops, err := strconv.ParseFloat(f[1], 64); err != nil || ops <= 0 {
				t.Errorf("ops_per_sec %q: want a positive number", f[1])
			}
			for _, us := range f[2:] {
				if _, err := strconv.ParseInt(us, 10, 64); err != nil {
					t.Errorf("latency %q is not an integer microsecond count", us)
				}
			}
		}
	})

	t.Run("quiet", func(t *testing.T) {
		var out, errOut bytes.Buffer
		if err := realMain(append(append([]string{}, base...), "-q"), &out, &errOut); err != nil {
			t.Fatalf("realMain: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[0], "SET: ") || !strings.HasPrefix(lines[1], "GET: ") {
			t.Fatalf("unexpected quiet output %q", out.String())
		}
		if !strings.Contains(lines[0], " requests per second, p50=") {
			t.Errorf("line %q lacks the throughput/p50 summary", lines[0])
		}
	})

	t.Run("default report", func(t *testing.T) {
		var out, errOut bytes.Buffer
		if err := realMain(base, &out, &errOut); err != nil {
			t.Fatalf("realMain: %v", err)
		}
		for _, want := range []string{"====== SET ======", "====== GET ======", "200 requests in ", "requests per second", "latency per batch p50="} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("output lacks %q:\n%s", want, out.String())
			}
		}
	})

	t.Run("spread with key space", func(t *testing.T) {
		var out, errOut bytes.Buffer
		args := append(serverArgs(t, addr), "-c", "1", "-n", "50", "-r", "10", "-spread", "-d", "16", "-t", "hset,sadd", "-q")
		if err := realMain(args, &out, &errOut); err != nil {
			t.Fatalf("realMain: %v", err)
		}
		if !strings.Contains(out.String(), "HSET: ") || !strings.Contains(out.String(), "SADD: ") {
			t.Errorf("unexpected output %q", out.String())
		}
	})

	t.Run("duration", func(t *testing.T) {
		var out, errOut bytes.Buffer
		args := append(serverArgs(t, addr), "-c", "1", "-duration", "50ms", "-t", "ping", "-q")
		if err := realMain(args, &out, &errOut); err != nil {
			t.Fatalf("realMain: %v", err)
		}
		if !strings.HasPrefix(out.String(), "PING: ") {
			t.Errorf("unexpected output %q", out.String())
		}
	})
}

func TestRealMain_Errors(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"unknown flag", []string{"-bogus"}, "flag provided but not defined"},
		{"bad int", []string{"-c", "many"}, "invalid value"},
		{"unknown test", []string{"-t", "nope", "-n", "1"}, `unknown test "nope"`},
		{"connection refused", []string{"-h", "127.0.0.1", "-p", "1", "-n", "1", "-t", "set"}, "dial 127.0.0.1:1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			err := realMain(c.args, &out, &errOut)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got error %v, want containing %q", err, c.want)
			}
			if out.Len() != 0 {
				t.Errorf("failed run wrote to stdout: %q", out.String())
			}
		})
	}
}

func TestRealMain_Help(t *testing.T) {
	var out, errOut bytes.Buffer
	if err := realMain([]string{"-h"}, &out, &errOut); err == nil {
		// -h is the host flag here, so it needs a value
		t.Fatal("-h without a value should fail")
	}
	if !strings.Contains(errOut.String(), "Usage of distcache-bench") {
		t.Errorf("usage not written to stderr: %q", errOut.String())
	}
}

func TestRun_ServerErrorReplyIsReported(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	if got := c.DoS("SET", "mylist", "not-a-list"); got != "+OK" {
		t.Fatalf("SET: %s", got)
	}
	_, err := Run(Config{Addr: addr, Clients: 1, Requests: 4, Pipeline: 2, Tests: []string{"lpush"}})
	if err == nil || !strings.Contains(err.Error(), "WRONGTYPE") || !strings.Contains(err.Error(), "LPUSH") {
		t.Fatalf("got %v, want a WRONGTYPE error naming LPUSH", err)
	}
}

func TestRun_DefaultTestsAndDataSize(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	res, err := Run(Config{Addr: addr, Clients: 2, Requests: 40, Pipeline: 5, DataSize: 100})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res) != len(DefaultTests) {
		t.Fatalf("got %d results, want %d", len(res), len(DefaultTests))
	}
	for i, r := range res {
		if r.Test != DefaultTests[i] || r.Requests != 40 {
			t.Errorf("result %d = %s/%d, want %s/40", i, r.Test, r.Requests, DefaultTests[i])
		}
	}
	c := testutil.MustDial(t, addr)
	if got := c.DoS("STRLEN", "key:000000000000"); got != ":100" {
		t.Errorf("STRLEN of benchmark key = %s, want :100", got)
	}
}

func TestWithDefaults(t *testing.T) {
	got := Config{Clients: -3, Pipeline: 0}.withDefaults()
	if got.Clients != 1 || got.Pipeline != 1 {
		t.Errorf("clients/pipeline = %d/%d, want 1/1", got.Clients, got.Pipeline)
	}
	if len(got.Tests) != len(DefaultTests) {
		t.Errorf("tests = %v, want the default set", got.Tests)
	}
	keep := Config{Clients: 7, Pipeline: 3, Tests: []string{"get"}}.withDefaults()
	if keep.Clients != 7 || keep.Pipeline != 3 || len(keep.Tests) != 1 {
		t.Errorf("explicit values were overwritten: %+v", keep)
	}
}

func TestGenerators_WireFormat(t *testing.T) {
	rnd := rand.New(rand.NewPCG(3, 4))
	cases := []struct {
		test  string
		want  string // exact RESP when deterministic, else a prefix
		exact bool
	}{
		{"flushall", "*1\r\n$8\r\nFLUSHALL\r\n", true},
		{"ping", "*1\r\n$4\r\nPING\r\n", true},
		{"set", "*3\r\n$3\r\nSET\r\n$5\r\nkey:1\r\n$2\r\nvv\r\n", true},
		{"get", "*2\r\n$3\r\nGET\r\n$5\r\nkey:1\r\n", true},
		{"incr", "*2\r\n$4\r\nINCR\r\n$13\r\ncounter:key:1\r\n", true},
		{"lpush", "*3\r\n$5\r\nLPUSH\r\n$6\r\nmylist\r\n$2\r\nvv\r\n", true},
		{"rpush", "*3\r\n$5\r\nRPUSH\r\n$6\r\nmylist\r\n$2\r\nvv\r\n", true},
		{"lpop", "*2\r\n$4\r\nLPOP\r\n$6\r\nmylist\r\n", true},
		{"rpop", "*2\r\n$4\r\nRPOP\r\n$6\r\nmylist\r\n", true},
		{"hset", "*4\r\n$4\r\nHSET\r\n$6\r\nmyhash\r\n$13\r\nelement:key:1\r\n$2\r\nvv\r\n", true},
		{"sadd", "*3\r\n$4\r\nSADD\r\n$5\r\nmyset\r\n$", false},
		{"zadd", "*4\r\n$4\r\nZADD\r\n$6\r\nmyzset\r\n$", false},
	}
	for _, c := range cases {
		got := string(generators[c.test](nil, "key:1", "vv", rnd, false))
		if c.exact && got != c.want || !c.exact && !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.test, got, c.want)
		}
	}
	// generators append to dst rather than overwrite it
	if got := string(generators["ping"]([]byte("X"), "", "", rnd, false)); !strings.HasPrefix(got, "X*1") {
		t.Errorf("ping did not append to dst: %q", got)
	}
}

func TestKey(t *testing.T) {
	rnd := rand.New(rand.NewPCG(5, 6))
	fixed := &shared{cfg: Config{}}
	if got := fixed.key(rnd); got != "key:000000000000" {
		t.Errorf("fixed key = %q", got)
	}
	ranged := &shared{cfg: Config{KeySpace: 3}}
	seen := map[string]bool{}
	for range 200 {
		seen[ranged.key(rnd)] = true
	}
	for k := range seen {
		if k != "key:0" && k != "key:1" && k != "key:2" {
			t.Errorf("key %q outside the key space", k)
		}
	}
	if len(seen) != 3 {
		t.Errorf("saw %d distinct keys in 200 draws, want 3", len(seen))
	}
}
