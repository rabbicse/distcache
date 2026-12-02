// Web console end-to-end tests: the real distcache-server binary starts the
// console beside the RESP listener, and plain HTTP clients drive it.
package e2e

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// freePort returns a TCP port that was free a moment ago.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }() // best-effort: freeing the probe port
	return l.Addr().(*net.TCPAddr).Port
}

// httpGet fetches url with client and returns the status and body.
func httpGet(t *testing.T, client *http.Client, u string) (int, string) {
	t.Helper()
	resp, err := client.Get(u)
	if err != nil {
		t.Fatalf("GET %s: %v", u, err)
	}
	defer func() { _ = resp.Body.Close() }() // best-effort: test teardown
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// waitHTTP polls u until it answers or the deadline passes.
func waitHTTP(t *testing.T, u string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := http.Get(u)
		if err == nil {
			_ = resp.Body.Close() // best-effort: probe only
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("console at %s did not answer within 10s: %v", u, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestWebConsole_OnWithoutFlagsLocal checks that, with no password, the
// console serves a same-machine browser and logs its address.
func TestWebConsole_OnWithoutFlagsLocal(t *testing.T) {
	wp := freePort(t)
	p := startProcConf(t, t.TempDir(), "", "--web-port", strconv.Itoa(wp))
	base := "http://127.0.0.1:" + strconv.Itoa(wp)
	waitHTTP(t, base+"/")
	code, body := httpGet(t, http.DefaultClient, base+"/")
	if code != 200 || !strings.Contains(body, "ops/s") {
		t.Fatalf("GET /: %d, body lacks ops/s:\n%.300s", code, body)
	}
	if want := "web console at " + base; !strings.Contains(p.log.String(), want) {
		t.Fatalf("log lacks %q:\n%s", want, p.log)
	}
}

// TestWebConsole_LoginDashboardKey logs in with a password, loads the
// dashboard and reads a key through the console command runner.
func TestWebConsole_LoginDashboardKey(t *testing.T) {
	wp := freePort(t)
	p := startProcConf(t, t.TempDir(), "", "--requirepass", "pw", "--web-port", strconv.Itoa(wp))
	base := "http://127.0.0.1:" + strconv.Itoa(wp)
	waitHTTP(t, base+"/")

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	code, form := httpGet(t, client, base+"/login")
	if code != 200 {
		t.Fatalf("GET /login: %d", code)
	}
	tok := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(form)
	if tok == nil {
		t.Fatalf("no csrf token in login form:\n%.300s", form)
	}
	resp, err := client.PostForm(base+"/login", url.Values{"csrf": {tok[1]}, "password": {"pw"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close() // best-effort: the redirect target is fetched below
	code, dash := httpGet(t, client, base+"/")
	if code != 200 || !strings.Contains(dash, "ops/s") {
		t.Fatalf("dashboard after login: %d, lacks ops/s:\n%.300s", code, dash)
	}
	meta := regexp.MustCompile(`<meta name="csrf" content="([^"]+)"`).FindStringSubmatch(dash)
	if meta == nil {
		t.Fatalf("no session csrf meta on dashboard")
	}
	if err := p.rc.Set(context.Background(), "webkey", "hello-from-resp", 0).Err(); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, base+"/console/exec", strings.NewReader(url.Values{"cmd": {"GET webkey"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-CSRF-Token", meta[1])
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // best-effort: test teardown
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "hello-from-resp") {
		t.Fatalf("console GET webkey: %d\n%s", resp.StatusCode, b)
	}
}

// TestWebConsole_BindFailureDoesNotStopServer checks that a busy web port
// disables only the console.
func TestWebConsole_BindFailureDoesNotStopServer(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }() // best-effort: release the squatted port
	wp := l.Addr().(*net.TCPAddr).Port
	p := startProcConf(t, t.TempDir(), "", "--web-port", strconv.Itoa(wp))
	if err := p.rc.Ping(context.Background()).Err(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "web console disabled log", func() bool {
		return strings.Contains(p.log.String(), "web console disabled")
	})
}

// TestWebConsole_ExplicitPortConflictFails checks that an explicit web-port
// equal to port is a fatal configuration error.
func TestWebConsole_ExplicitPortConflictFails(t *testing.T) {
	port := freePort(t)
	var out syncBuffer
	cmd := exec.Command(serverBinary(t), "--port", strconv.Itoa(port), "--web-port", strconv.Itoa(port),
		"--bind", "127.0.0.1", "--dir", t.TempDir(), "--save", "")
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("server exited zero; want a config error")
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill() // best-effort: it should have exited already
		t.Fatalf("server still running after 5s; output:\n%s", out.String())
	}
	want := "web-port " + strconv.Itoa(port) + " is the same as port " + strconv.Itoa(port)
	if !strings.Contains(out.String(), want) {
		t.Fatalf("output lacks %q:\n%s", want, out.String())
	}
}

// TestWebConsole_DefaultPortCollisionIsSoft checks that running the Redis
// port on the console's default port only disables the console.
func TestWebConsole_DefaultPortCollisionIsSoft(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:7380")
	if err != nil {
		t.Skip("port 7380 is busy")
	}
	_ = l.Close() // best-effort: hand the port to the server
	var out syncBuffer
	cmd := exec.Command(serverBinary(t), "--port", "7380", "--bind", "127.0.0.1", "--dir", t.TempDir(), "--save", "")
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	rc := redis.NewClient(&redis.Options{Addr: "127.0.0.1:7380"})
	t.Cleanup(func() { _ = rc.Close() })
	waitFor(t, 10*time.Second, "PING", func() bool { return rc.Ping(context.Background()).Err() == nil })
	waitFor(t, 5*time.Second, "collision log", func() bool {
		return strings.Contains(out.String(), "web console disabled: port 7380 is also the Redis port")
	})
}
