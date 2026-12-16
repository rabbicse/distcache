// Package labtest holds helpers shared by the lab's tests: a gate for tests
// that need a real Docker engine, BuildBinaries, which cross-builds the Linux
// binaries the deployer uploads, and FakeEngine, a scripted stand-in for the
// Docker Engine API served on a unix socket.
package labtest

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/lab/internal/config"
)

// NeedDocker skips t unless LAB_DOCKER=1 is set. When it is set, the Docker
// socket (DISTCACHE_LAB_DOCKER_SOCKET, else the default path) must answer
// GET /_ping, or t fails: a run that asked for Docker tests must not pass by
// skipping them.
func NeedDocker(t *testing.T) {
	t.Helper()
	if os.Getenv("LAB_DOCKER") != "1" {
		t.Skip("set LAB_DOCKER=1 to run tests against a real Docker engine")
	}
	socket := os.Getenv("DISTCACHE_LAB_DOCKER_SOCKET")
	if socket == "" {
		socket = config.DefaultDockerSocket
	}
	hc := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
		},
	}
	resp, err := hc.Get("http://docker/_ping")
	if err != nil {
		t.Fatalf("LAB_DOCKER=1 but the Docker socket %s is unusable: %v", socket, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("LAB_DOCKER=1 but %s answered /_ping with %s", socket, resp.Status)
	}
}

// Binaries built once per test binary by BuildBinaries.
var (
	binOnce sync.Once
	binDir  string
	binErr  error
)

// BuildBinaries cross-builds distcache-server (../src/cmd/distcache-server
// from the lab module) and distcache-lab (./cmd/distcache-lab) for
// GOOS=linux and the host architecture into a temporary directory and
// returns it. The build runs once per package test run; later calls return
// the same directory. A failed build fails t.
func BuildBinaries(t *testing.T) string {
	t.Helper()
	binOnce.Do(func() { binDir, binErr = buildBinaries() })
	if binErr != nil {
		t.Fatalf("building the Linux binaries: %v", binErr)
	}
	return binDir
}

// buildBinaries does the work of BuildBinaries.
func buildBinaries() (string, error) {
	labRoot, err := moduleRoot()
	if err != nil {
		return "", err
	}
	// The directory outlives the test that asked first, since every test
	// of the package shares it; it is left in the system temp dir.
	dir, err := os.MkdirTemp("", "distcache-lab-bins")
	if err != nil {
		return "", err
	}
	builds := []struct{ moduleDir, pkg, out string }{
		{filepath.Dir(labRoot), "./src/cmd/distcache-server", "distcache-server"},
		{labRoot, "./cmd/distcache-lab", "distcache-lab"},
	}
	for _, b := range builds {
		cmd := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(dir, b.out), b.pkg)
		cmd.Dir = b.moduleDir
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("go build %s: %v\n%s", b.pkg, err, out)
		}
	}
	return dir, nil
}

// moduleRoot walks up from the working directory to the lab module's
// go.mod.
func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil && strings.Contains(string(b), "module github.com/rabbicse/distcache/lab\n") {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no lab go.mod above the working directory")
		}
		dir = parent
	}
}

// versionPrefix matches the /v1.NN prefix the client puts on every path.
var versionPrefix = regexp.MustCompile(`^/v[0-9]+\.[0-9]+(?:/|$)`)

// FakeEngine is a scripted Docker Engine API on a unix socket. Handlers are
// registered per "METHOD /path" pattern (http.ServeMux syntax) without the
// API version prefix, which the engine strips before routing. Every request
// is recorded as "METHOD /path" or "METHOD /path?query", also without the
// version prefix.
type FakeEngine struct {
	srv    *httptest.Server
	mux    *http.ServeMux
	socket string

	mu       sync.Mutex
	requests []string
}

// NewFakeEngine starts a FakeEngine that is shut down when t ends.
func NewFakeEngine(t *testing.T) *FakeEngine {
	t.Helper()
	// A short directory keeps the socket path under the unix limit (104
	// bytes on macOS, 108 on Linux), which t.TempDir with a long test name
	// could exceed.
	dir, err := os.MkdirTemp("", "labfe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &FakeEngine{mux: http.NewServeMux(), socket: filepath.Join(dir, "d.sock")}
	ln, err := net.Listen("unix", f.socket)
	if err != nil {
		t.Fatal(err)
	}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	f.srv.Listener = ln
	f.srv.Start()
	t.Cleanup(f.srv.Close)
	return f
}

// serve strips the version prefix, records the request and routes it.
func (f *FakeEngine) serve(w http.ResponseWriter, r *http.Request) {
	if p := versionPrefix.FindString(r.URL.Path); p != "" {
		r.URL.Path = "/" + strings.TrimPrefix(r.URL.Path[len(p):], "/")
		r.URL.RawPath = ""
	}
	rec := r.Method + " " + r.URL.Path
	if r.URL.RawQuery != "" {
		rec += "?" + r.URL.RawQuery
	}
	f.mu.Lock()
	f.requests = append(f.requests, rec)
	f.mu.Unlock()
	f.mux.ServeHTTP(w, r)
}

// Socket returns the path of the engine's unix socket.
func (f *FakeEngine) Socket() string { return f.socket }

// Handle registers h for pattern, for example "GET /containers/{id}/json".
// Unregistered requests get 404.
func (f *FakeEngine) Handle(pattern string, h http.HandlerFunc) {
	f.mux.HandleFunc(pattern, h)
}

// Requests returns every request received so far, in order.
func (f *FakeEngine) Requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}
