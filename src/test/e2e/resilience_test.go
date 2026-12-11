//go:build !windows

// Resilience tests: crash recovery of a SIGKILLed server subprocess and
// survival of a panicking command handler.
package e2e

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

var (
	buildOnce sync.Once
	binPath   string
	buildErr  error
)

// serverBinary builds src/cmd/distcache-server once per test run.
func serverBinary(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "distcache-e2e-bin")
		if err != nil {
			buildErr = err
			return
		}
		binPath = filepath.Join(dir, "distcache-server")
		cmd := exec.Command("go", "build", "-o", binPath, "./src/cmd/distcache-server")
		cmd.Dir = filepath.Join("..", "..", "..")
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("go build: %w\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return binPath
}

// syncBuffer is a bytes.Buffer safe for the process's output copier to write
// while a test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends p to the buffer.
func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns the output captured so far.
func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// proc is a server subprocess and a client connected to it.
type proc struct {
	cmd *exec.Cmd
	log *syncBuffer
	rc  *redis.Client
}

// startProc launches the server binary on a free port with dir and args and
// waits up to 10 s for it to answer PING. It is killed on cleanup.
func startProc(t *testing.T, dir string, args ...string) *proc {
	t.Helper()
	return startProcConf(t, dir, "", args...)
}

// startProcConf is startProc with a config file, which the server takes as
// its first argument; the flags after it override the file.
func startProcConf(t *testing.T, dir, conf string, args ...string) *proc {
	t.Helper()
	password := ""
	if i := slices.Index(args, "--requirepass"); i >= 0 && i+1 < len(args) {
		password = args[i+1]
	}
	return launchProc(t, dir, conf, nil, password, false, args...)
}

// startProcEnv is startProc with extra environment entries (NAME=value) and
// the password the client authenticates with ("" for none). The server counts
// as ready on PONG or on a NOAUTH reply to PING, so a test can start a server
// whose password the client does not know.
func startProcEnv(t *testing.T, dir string, env []string, password string, args ...string) *proc {
	t.Helper()
	return launchProc(t, dir, "", env, password, true, args...)
}

// launchProc starts the server binary on a free port (or the one a --port in
// args names) and waits up to 10 s for
// it to be ready: PONG, or also NOAUTH when readyOnNoAuth is set.
func launchProc(t *testing.T, dir, conf string, env []string, password string, readyOnNoAuth bool, args ...string) *proc {
	t.Helper()
	var port int
	if i := slices.Index(args, "--port"); i >= 0 && i+1 < len(args) {
		// The caller's --port comes after ours and wins; connect to it.
		port, _ = strconv.Atoi(args[i+1])
	} else {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port = l.Addr().(*net.TCPAddr).Port
		_ = l.Close() // free the port for the server; a tiny reuse race is acceptable in tests
	}
	var all []string
	if conf != "" {
		all = append(all, conf)
	}
	all = append(all, "--port", strconv.Itoa(port), "--bind", "127.0.0.1", "--dir", dir, "--save", "", "--enable-debug-command", "local")
	all = append(all, args...)
	if !slices.Contains(args, "--web-port") {
		all = append(all, "--web-port", "0") // keep the web console off unless the test asks for it
	}
	p := &proc{cmd: exec.Command(serverBinary(t), all...), log: &syncBuffer{}}
	p.cmd.Env = append(os.Environ(), env...)
	p.cmd.Stdout, p.cmd.Stderr = p.log, p.log
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p.rc = redis.NewClient(&redis.Options{Addr: "127.0.0.1:" + strconv.Itoa(port), PoolSize: 16, MaxRetries: -1, Password: password})
	t.Cleanup(func() {
		_ = p.rc.Close()         // best-effort: teardown
		_ = p.cmd.Process.Kill() // no-op if already dead
		_, _ = p.cmd.Process.Wait()
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := p.rc.Ping(context.Background()).Err()
		if err == nil || (readyOnNoAuth && strings.HasPrefix(err.Error(), "NOAUTH")) {
			return p
		}
		if time.Now().After(deadline) {
			t.Fatalf("server did not answer PING within 10s\ncommand: %s\nlast PING error: %v\n%s\noutput:\n%s",
				strings.Join(p.cmd.Args, " "), err, p.postMortem(), p.log)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// postMortem ends a process that failed to start and says how it ended. A
// process that is still running gets SIGQUIT first, so the Go runtime adds
// the stacks of all its goroutines to its output: where it hangs.
func (p *proc) postMortem() string {
	_ = p.cmd.Process.Signal(syscall.SIGQUIT) // no-op if it already exited
	done := make(chan *os.ProcessState, 1)
	go func() {
		st, _ := p.cmd.Process.Wait()
		done <- st
	}()
	var st *os.ProcessState
	select {
	case st = <-done:
	case <-time.After(5 * time.Second):
		_ = p.cmd.Process.Kill() // best-effort: SIGQUIT did not end it
		st = <-done
	}
	switch {
	case st == nil:
		return "process state: unknown"
	case st.Sys().(syscall.WaitStatus).Signaled() && st.Sys().(syscall.WaitStatus).Signal() == syscall.SIGQUIT:
		return "process state: still running after 10s (hung; goroutine dump below)"
	default:
		return "process state: exited early: " + st.String()
	}
}

// runExpectExit runs the server binary with env added to the environment and
// args after a free port, for a configuration it must refuse. It fails the
// test when the process is still running after 5 s, and returns what the
// process wrote to standard error and its exit code.
func runExpectExit(t *testing.T, env []string, args ...string) (stderr string, code int) {
	t.Helper()
	cmd := exec.Command(serverBinary(t), append([]string{"--port", "0", "--web-port", "0"}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	var errBuf syncBuffer
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if ee, ok := err.(*exec.ExitError); ok {
			return errBuf.String(), ee.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return errBuf.String(), 0
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill() // best-effort: the process should have exited
		<-done
		t.Fatalf("server did not exit within 5s; stderr:\n%s", errBuf.String())
		return "", -1
	}
}

// quietLogger drops go-redis's internal log lines; the crash test makes it
// log every failed redial after the SIGKILL, which is expected noise.
type quietLogger struct{}

func (quietLogger) Printf(context.Context, string, ...interface{}) {}

func TestMain(m *testing.M) {
	redis.SetLogger(quietLogger{})
	os.Exit(m.Run())
}

// ack is one acknowledged write by a worker.
type ack struct {
	seq int
	at  time.Time
}

func TestCrashRecoveryEverysec(t *testing.T) {
	tests := []struct {
		fsync string
		// grace is how long before the kill a write must have been acked to
		// be required after restart; 0 means every acked write.
		grace time.Duration
	}{
		{fsync: "everysec", grace: 1500 * time.Millisecond},
		{fsync: "always", grace: 0},
	}
	for _, tc := range tests {
		t.Run(tc.fsync, func(t *testing.T) {
			dir := t.TempDir()
			args := []string{"--appendonly", "yes", "--appendfsync", tc.fsync}
			p := startProc(t, dir, args...)

			const workers = 8
			acks := make([][]ack, workers)
			stop := make(chan struct{})
			var wg sync.WaitGroup
			for w := range workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					ctx := context.Background()
					for i := 0; ; i++ {
						select {
						case <-stop:
							return
						default:
						}
						if p.rc.Set(ctx, fmt.Sprintf("k:%d:%d", w, i), i, 0).Err() != nil {
							return // server killed
						}
						if p.rc.Incr(ctx, fmt.Sprint("ctr:", w)).Err() != nil {
							return
						}
						acks[w] = append(acks[w], ack{seq: i, at: time.Now()})
					}
				}()
			}
			time.Sleep(3 * time.Second) // the write window the spec prescribes
			killAt := time.Now()
			if err := p.cmd.Process.Signal(syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			_, _ = p.cmd.Process.Wait() // reap; exit status is "killed"
			close(stop)
			wg.Wait()

			p2 := startProc(t, dir, args...)
			ctx := context.Background()
			total := 0
			for w := range workers {
				required := 0
				for _, a := range acks[w] {
					if tc.grace == 0 || a.at.Before(killAt.Add(-tc.grace)) {
						required = a.seq + 1
					}
				}
				total += required
				if required == 0 {
					continue
				}
				last := fmt.Sprintf("k:%d:%d", w, required-1)
				if got := p2.rc.Get(ctx, last).Val(); got != strconv.Itoa(required-1) {
					t.Errorf("worker %d: %s = %q after restart, want %d", w, last, got, required-1)
				}
				if n, _ := p2.rc.Get(ctx, fmt.Sprint("ctr:", w)).Int(); n < required {
					t.Errorf("worker %d: ctr = %d after restart, want >= %d", w, n, required)
				}
				for i := 0; i < required; i += 97 { // sample earlier writes too
					if got := p2.rc.Get(ctx, fmt.Sprintf("k:%d:%d", w, i)).Val(); got != strconv.Itoa(i) {
						t.Fatalf("worker %d: k:%d:%d = %q, want %d", w, w, i, got, i)
					}
				}
			}
			if total == 0 {
				t.Fatal("no writes were required to survive; the workload did not run")
			}
			t.Logf("%s: %d acknowledged writes required and present", tc.fsync, total)
		})
	}
}

func TestPanicDoesNotKillServer(t *testing.T) {
	ctx := context.Background()
	s, rc := startNode(t, t.TempDir(), nil)
	err := rc.Do(ctx, "DEBUG", "PANIC").Err()
	if err == nil {
		t.Fatal("DEBUG PANIC: got nil error, want an error reply")
	}
	if strings.Contains(err.Error(), "EOF") || strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("DEBUG PANIC: connection dropped (%v), want an error reply", err)
	}
	fresh := redis.NewClient(&redis.Options{Addr: s.Addr()})
	t.Cleanup(func() { _ = fresh.Close() }) // best-effort: teardown
	if v, err := fresh.Ping(ctx).Result(); err != nil || v != "PONG" {
		t.Fatalf("PING after panic: got %q, %v; want PONG", v, err)
	}
}
