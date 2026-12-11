// Tests for --hotkeys, --lru-test, --replica, --rdb, --functions-rdb, --ldb
// and --ldb-sync-mode against an in-process server.

package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// lfuServer starts a server with an LFU eviction policy.
func lfuServer(t *testing.T) string {
	t.Helper()
	addr, _ := startServer(t, func(c *config.Config) {
		if err := c.Set("maxmemory-policy", "allkeys-lfu", true); err != nil {
			t.Fatal(err)
		}
	})
	return addr
}

func TestHotKeys(t *testing.T) {
	addr := lfuServer(t)
	cl := testutilDial(t, addr)
	for _, k := range []string{"cold", "warm", "hot"} {
		cl.DoS("SET", k, "v")
	}
	for range 200 {
		cl.DoS("GET", "hot")
	}
	r := runCLI(t, addr, "", "--hotkeys")
	if r.status != 0 {
		t.Fatalf("status %d: %+v", r.status, r)
	}
	for _, want := range []string{
		"# Scanning the entire keyspace to find hot keys",
		"Hot key '\"hot\"' found so far with counter",
		"-------- summary -------",
		"Sampled 3 keys in the keyspace!",
		"keyname: \"hot\"",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, r.stdout)
		}
	}
	// The hottest key is listed first in the summary.
	sum := r.stdout[strings.Index(r.stdout, "summary"):]
	if i, j := strings.Index(sum, `"hot"`), strings.Index(sum, `"cold"`); i < 0 || (j >= 0 && j < i) {
		t.Errorf("hot key not first in summary:\n%s", sum)
	}
}

func TestHotKeysNeedsLFU(t *testing.T) {
	addr, cl := startServer(t, nil)
	cl.DoS("SET", "k", "v")
	r := runCLI(t, addr, "", "--hotkeys")
	if r.status != 1 || !strings.Contains(r.stderr, "LFU maxmemory policy is not selected") {
		t.Errorf("got %+v", r)
	}
}

func TestLRUTest(t *testing.T) {
	addr, _ := startServer(t, nil)
	lruCycleLimit = 1
	t.Cleanup(func() { lruCycleLimit = 0 })
	r := runCLI(t, addr, "", "--lru-test", "100")
	re := regexp.MustCompile(`(?m)^\d+ Gets/sec \| Hits: \d+ \(\d+\.\d\d%\) \| Misses: \d+ \(\d+\.\d\d%\)$`)
	if r.status != 0 || !re.MatchString(r.stdout) {
		t.Errorf("got %+v", r)
	}
}

func TestRDBSave(t *testing.T) {
	addr, cl := startServer(t, nil)
	cl.DoS("SET", "k", "v")
	cl.DoS("RPUSH", "l", "a", "b")
	file := filepath.Join(t.TempDir(), "out.dcs")
	r := runCLI(t, addr, "", "--rdb", file)
	if r.status != 0 || !strings.Contains(r.stderr, "Transfer finished with success.") {
		t.Fatalf("got %+v", r)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), "DCSNAP") {
		t.Errorf("payload does not start with the DCSNAP magic: %q", data[:min(len(data), 16)])
	}
	if !strings.Contains(r.stderr, "writing ") {
		t.Errorf("stderr %q", r.stderr)
	}
	// No temp file is left behind.
	if m, _ := filepath.Glob(filepath.Join(filepath.Dir(file), "temp-*")); len(m) != 0 {
		t.Errorf("leftover temp files %v", m)
	}

	// --functions-rdb saves the same payload and says it is the whole thing.
	file2 := filepath.Join(t.TempDir(), "fn.dcs")
	r = runCLI(t, addr, "", "--functions-rdb", file2)
	if r.status != 0 || !strings.Contains(r.stderr, "whole dataset") {
		t.Errorf("functions-rdb: %+v", r)
	}
	if got, err := os.ReadFile(file2); err != nil || !strings.HasPrefix(string(got), "DCSNAP") {
		t.Errorf("functions payload: %v %q", err, got)
	}

	// "-" writes the payload to stdout.
	r = runCLI(t, addr, "", "--rdb", "-")
	if r.status != 0 || !strings.HasPrefix(r.stdout, "DCSNAP") {
		t.Errorf("stdout payload: status %d, %q", r.status, r.stdout[:min(len(r.stdout), 16)])
	}
}

func TestReplicaStream(t *testing.T) {
	addr, cl := startServer(t, nil)
	var stdout, stderr syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- Main(append(hostPort(t, addr), "--replica"), Env{Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr})
	}()
	waitFor(t, "SYNC to finish", func() bool { return strings.Contains(stderr.String(), "SYNC done.") })
	cl.DoS("SET", "streamed", "value")
	waitFor(t, "the SET in the stream", func() bool { return strings.Contains(stdout.String(), `"SET","streamed","value"`) })
	cl.DoS("CLIENT", "KILL", "TYPE", "replica")
	select {
	case status := <-done:
		if status != 1 || !strings.Contains(stderr.String(), "Server closed the connection") {
			t.Errorf("status %d, stderr %q", status, stderr.String())
		}
	case <-after5s():
		t.Fatal("--replica did not stop when the link closed")
	}
	if !strings.Contains(stderr.String(), "sending REPLCONF capa eof") {
		t.Errorf("stderr %q", stderr.String())
	}
}

// writeScript writes a Lua script file and returns its path.
func writeScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.lua")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLdbSession(t *testing.T) {
	addr, cl := startServer(t, nil)
	script := writeScript(t, "redis.call('set', 'ldbkey', '1')\nreturn 7\n")
	// Step once, then continue: the script finishes and the session ends.
	r := runCLI(t, addr, "s\nc\n", "--ldb", "--eval", script)
	if r.status != 0 {
		t.Fatalf("status %d: %+v", r.status, r)
	}
	for _, want := range []string{
		"Lua debugging session started, please use:",
		"* Stopped at 1, stop reason = step over",
		"<endsession>",
		"7", // the script's reply
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, r.stdout)
		}
	}
	// --ldb rolls the script's writes back.
	if got := cl.DoS("EXISTS", "ldbkey"); got != ":0" {
		t.Errorf("EXISTS ldbkey after --ldb = %s, want :0", got)
	}

	// --ldb-sync-mode keeps them.
	r = runCLI(t, addr, "c\n", "--ldb-sync-mode", "--eval", script)
	if r.status != 0 {
		t.Fatalf("sync status %d: %+v", r.status, r)
	}
	if got := cl.DoS("EXISTS", "ldbkey"); got != ":1" {
		t.Errorf("EXISTS ldbkey after --ldb-sync-mode = %s, want :1", got)
	}
}

func TestLdbCompileError(t *testing.T) {
	addr, _ := startServer(t, nil)
	script := writeScript(t, "return (\n")
	r := runCLI(t, addr, "", "--ldb", "--eval", script)
	if r.status != 1 || !strings.Contains(r.stdout, "Eval debugging session can't start:") {
		t.Errorf("got %+v", r)
	}
}

func TestLdbNeedsEval(t *testing.T) {
	addr, _ := startServer(t, nil)
	r := runCLI(t, addr, "", "--ldb")
	if r.status != 1 || !strings.Contains(r.stderr, "--eval") {
		t.Errorf("got %+v", r)
	}
}

// after5s returns a channel that fires after five seconds.
func after5s() <-chan time.Time { return time.After(5 * time.Second) }

// testutilDial connects a test client to addr.
func testutilDial(t *testing.T, addr string) *testutil.Client { return testutil.MustDial(t, addr) }
