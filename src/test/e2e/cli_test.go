// End-to-end tests of the distcache-cli binary: it is built once, then run
// as a user would run it against a started server, in one-shot mode, with
// stdin as the last argument and in interactive mode reading a pipe.

package e2e

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

var (
	cliBuildOnce sync.Once
	cliBinPath   string
	cliBuildErr  error
)

// cliBinary builds src/cmd/distcache-cli once per test run.
func cliBinary(t *testing.T) string {
	t.Helper()
	cliBuildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "distcache-e2e-cli")
		if err != nil {
			cliBuildErr = err
			return
		}
		cliBinPath = filepath.Join(dir, "distcache-cli")
		if runtime.GOOS == "windows" {
			cliBinPath += ".exe"
		}
		cmd := exec.Command("go", "build", "-o", cliBinPath, "./src/cmd/distcache-cli")
		cmd.Dir = filepath.Join("..", "..", "..")
		if out, err := cmd.CombinedOutput(); err != nil {
			cliBuildErr = fmt.Errorf("go build: %w\n%s", err, out)
		}
	})
	if cliBuildErr != nil {
		t.Fatal(cliBuildErr)
	}
	return cliBinPath
}

// runCLI runs the binary against addr with args and stdin, returning its
// stdout, stderr and exit code.
func runCLI(t *testing.T, addr, stdin string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(cliBinary(t), append([]string{"-h", host, "-p", port}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("run distcache-cli: %v", err)
		}
		code = exitErr.ExitCode()
	}
	return out.String(), errOut.String(), code
}

func TestCLIOneShot(t *testing.T) {
	s, rc := startNode(t, t.TempDir(), nil)
	ctx := context.Background()
	if err := rc.RPush(ctx, "list", "a", "b c").Err(); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		stdin string
		args  []string
		want  string
	}{
		{"set", "", []string{"SET", "greeting", "hello"}, "OK\n"},
		{"get", "", []string{"GET", "greeting"}, "hello\n"},
		{"raw list", "", []string{"LRANGE", "list", "0", "-1"}, "a\nb c\n"},
		{"no-raw list", "", []string{"--no-raw", "LRANGE", "list", "0", "-1"}, "1) \"a\"\n2) \"b c\"\n"},
		{"csv", "", []string{"--csv", "LRANGE", "list", "0", "-1"}, "\"a\",\"b c\"\n"},
		{"json", "", []string{"--json", "LRANGE", "list", "0", "-1"}, "[\"a\",\"b c\"]\n"},
		{"stdin last arg", "from stdin", []string{"-x", "SET", "piped"}, "OK\n"},
		{"repeat", "", []string{"-r", "3", "INCR", "counter"}, "1\n2\n3\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, errOut, code := runCLI(t, s.Addr(), tt.stdin, tt.args...)
			if code != 0 || errOut != "" {
				t.Fatalf("exit %d, stderr %q", code, errOut)
			}
			if tt.want != "" && out != tt.want {
				t.Errorf("got %q, want %q", out, tt.want)
			}
		})
	}
	if got := rc.Get(ctx, "piped").Val(); got != "from stdin" {
		t.Errorf("-x stored %q", got)
	}
}

func TestCLIInteractivePipe(t *testing.T) {
	s, _ := startNode(t, t.TempDir(), nil)
	out, errOut, code := runCLI(t, s.Addr(), "set k v\nget k\nselect 2\nget k\nexists\n")
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	// Raw mode prints an error and then the reply delimiter, as redis-cli does.
	want := "OK\nv\nOK\n\nERR wrong number of arguments for 'exists' command\n\n"
	if out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestCLIErrors(t *testing.T) {
	s, _ := startNode(t, t.TempDir(), nil)
	if _, errOut, code := runCLI(t, s.Addr(), "", "-e", "NOSUCHCOMMAND"); code != 1 || !strings.Contains(errOut, "unknown command") {
		t.Errorf("-e: exit %d, stderr %q", code, errOut)
	}
	if out, _, code := runCLI(t, s.Addr(), "", "--cluster", "check", s.Addr()); code != 1 || !strings.Contains(out, "is not configured as a cluster node.") {
		t.Errorf("--cluster check of a standalone node: exit %d, stdout %q", code, out)
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := l.Addr().String()
	_ = l.Close() // nothing listens there now
	if _, errOut, code := runCLI(t, closed, "", "PING"); code != 1 || !strings.Contains(errOut, "Could not connect to DistCache at "+closed) {
		t.Errorf("refused: exit %d, stderr %q", code, errOut)
	}
}
