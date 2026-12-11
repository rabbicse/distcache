// Package e2e tests the gateway against real DistCache processes built from
// this repository: one node with a password and ACL users, and a
// three-primary cluster with live slot moves (MOVED) and migrations (ASK).
// The gateway runs in-process over HTTP/2 + TLS.
package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/api"
	"github.com/rabbicse/distcache/gateway/internal/auth"
	"github.com/rabbicse/distcache/gateway/internal/upstream"
)

var (
	buildOnce sync.Once
	binPath   string
	buildErr  error
)

// serverBinary builds distcache-server from the repository root once.
func serverBinary(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "distcache-gateway-e2e")
		if err != nil {
			buildErr = err
			return
		}
		binPath = filepath.Join(dir, "distcache-server")
		cmd := exec.Command("go", "build", "-o", binPath, "./src/cmd/distcache-server")
		cmd.Dir = filepath.Join("..", "..")
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("go build: %w\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return binPath
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// node is one server process.
type node struct {
	addr string
	port int
	bus  int
	log  *bytes.Buffer
	pw   string
}

// startNode starts distcache-server on free ports with extra args and
// waits until it answers PING (with password pw when set).
func startNode(t *testing.T, pw string, extra ...string) *node {
	t.Helper()
	n := &node{port: freePort(t), log: &bytes.Buffer{}, pw: pw}
	n.addr = "127.0.0.1:" + strconv.Itoa(n.port)
	args := []string{"--port", strconv.Itoa(n.port), "--bind", "127.0.0.1", "--dir", t.TempDir(), "--save", "", "--web-port", "0"}
	if pw != "" {
		args = append(args, "--requirepass", pw)
	}
	cmd := exec.Command(serverBinary(t), append(args, extra...)...)
	var mu sync.Mutex
	w := writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return n.log.Write(p) })
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill() // no-op if it already exited
		_, _ = cmd.Process.Wait()
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		if v, err := n.do("PING"); err == nil && v == "PONG" {
			return n
		}
		if time.Now().After(deadline) {
			mu.Lock()
			defer mu.Unlock()
			t.Fatalf("server on %s did not start; log:\n%s", n.addr, n.log)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// do runs one command on its own connection, authenticated as default,
// and returns the reply flattened to text (arrays joined by newlines).
func (n *node) do(args ...string) (string, error) { return n.run(args) }

// asking runs ASKING and then args on one connection.
func (n *node) asking(args ...string) (string, error) { return n.run([]string{"ASKING"}, args) }

// run sends cmds on one connection and returns the last reply.
func (n *node) run(cmds ...[]string) (string, error) {
	c, err := net.DialTimeout("tcp", n.addr, time.Second)
	if err != nil {
		return "", err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if n.pw != "" {
		cmds = append([][]string{{"AUTH", n.pw}}, cmds...)
	}
	var buf bytes.Buffer
	for _, cmd := range cmds {
		fmt.Fprintf(&buf, "*%d\r\n", len(cmd))
		for _, a := range cmd {
			fmt.Fprintf(&buf, "$%d\r\n%s\r\n", len(a), a)
		}
	}
	if _, err := c.Write(buf.Bytes()); err != nil {
		return "", err
	}
	br := bufio.NewReader(c)
	var out string
	for range cmds {
		if out, err = readReply(br); err != nil {
			return "", err
		}
	}
	return out, nil
}

// must runs a command and fails the test on an error.
func (n *node) must(t *testing.T, args ...string) string {
	t.Helper()
	v, err := n.do(args...)
	if err != nil {
		t.Fatalf("%s %v: %v", n.addr, args, err)
	}
	return v
}

// readReply reads one reply; error replies become Go errors.
func readReply(br *bufio.Reader) (string, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return "", err
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return "", errors.New("empty reply line")
	}
	switch line[0] {
	case '+', ':':
		return line[1:], nil
	case '-':
		return "", errors.New(line[1:])
	case '$':
		l, _ := strconv.Atoi(line[1:])
		if l < 0 {
			return "", nil
		}
		b := make([]byte, l+2)
		if _, err := io.ReadFull(br, b); err != nil {
			return "", err
		}
		return string(b[:l]), nil
	case '*':
		l, _ := strconv.Atoi(line[1:])
		parts := make([]string, 0, max(l, 0))
		for range l {
			p, err := readReply(br)
			if err != nil {
				return "", err
			}
			parts = append(parts, p)
		}
		return strings.Join(parts, "\n"), nil
	}
	return "", fmt.Errorf("unexpected reply %q", line)
}

// gw is an in-process gateway over HTTP/2 + TLS.
type gw struct {
	t      *testing.T
	srv    *httptest.Server
	client *http.Client
	up     *upstream.Client
}

// startGateway serves the API in front of addrs with the default
// credentials cred and the given tokens.
func startGateway(t *testing.T, addrs []string, cred upstream.Credentials, entries ...auth.Entry) *gw {
	t.Helper()
	up, err := upstream.New(upstream.Options{Addrs: addrs, Credentials: cred, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = up.Close() })
	tokens, err := auth.NewStore(entries)
	if err != nil {
		t.Fatal(err)
	}
	a := api.New(api.Config{Credentials: cred, RequestTimeout: 5 * time.Second}, up, tokens)
	srv := httptest.NewUnstartedServer(a.Handler())
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return &gw{t: t, srv: srv, client: srv.Client(), up: up}
}

// call sends a request and decodes a JSON reply into a map (nil for other
// bodies).
func (g *gw) call(method, path, token, body string, hdr ...string) (int, map[string]any) {
	g.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, _ := http.NewRequest(method, g.srv.URL+path, rd)
	req.Header.Set("Authorization", "Bearer "+token)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := g.client.Do(req)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	var m map[string]any
	_ = json.Unmarshal(b, &m) // non-JSON bodies leave m nil
	return res.StatusCode, m
}

// expect fails unless the status matches.
func (g *gw) expect(method, path, token, body string, status int, hdr ...string) map[string]any {
	g.t.Helper()
	got, m := g.call(method, path, token, body, hdr...)
	if got != status {
		g.t.Fatalf("%s %s = %d %v, want %d", method, path, got, m, status)
	}
	return m
}

// subscribe opens an event stream and returns a reader of its data lines,
// after the subscribed event.
func (g *gw) subscribe(ctx context.Context, path, token string) *bufio.Reader {
	g.t.Helper()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, g.srv.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := g.client.Do(req)
	if err != nil || res.StatusCode != 200 {
		g.t.Fatalf("subscribe %s: %v %v", path, res, err)
	}
	g.t.Cleanup(func() { _ = res.Body.Close() })
	br := bufio.NewReader(res.Body)
	if d := nextData(g.t, br); !strings.Contains(d, `"channel"`) {
		g.t.Fatalf("first event data %q", d)
	}
	return br
}

// nextData returns the data of the next event.
func nextData(t *testing.T, br *bufio.Reader) string {
	t.Helper()
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("event stream: %v", err)
		}
		if d, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), "data: "); ok {
			return d
		}
	}
}

func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", timeout, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
