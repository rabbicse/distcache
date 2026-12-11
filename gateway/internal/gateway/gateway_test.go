// Tests of the assembled gateway with a dev certificate over real TCP:
// HTTP/2 and HTTP/1.1 fallback on one port, HTTP/3 when compiled in,
// Alt-Svc, token reload and graceful shutdown.

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/auth"
	"github.com/rabbicse/distcache/gateway/internal/config"
	"github.com/rabbicse/distcache/gateway/internal/fakeresp"
	"github.com/rabbicse/distcache/gateway/internal/transport"
)

const token = "tok-gateway-test-0123456789"

func tokenFile(t *testing.T, dir string, tokens ...string) string {
	t.Helper()
	var entries []auth.Entry
	for i, tok := range tokens {
		entries = append(entries, auth.Entry{Name: "t" + string(rune('a'+i)), SHA256: auth.HashToken(tok), KeyPrefix: "gw:", Ops: []string{"read", "write"}, Rate: 1000})
	}
	b, err := json.Marshal(auth.File{Tokens: entries})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "tokens.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// start runs a gateway with a dev certificate on a free loopback port in
// front of a fake upstream.
func start(t *testing.T, extra ...string) (*Gateway, *fakeresp.Server, string) {
	t.Helper()
	fake, err := fakeresp.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fake.Close)
	dir := t.TempDir()
	tf := tokenFile(t, dir, token)
	args := append([]string{"--listen", "127.0.0.1:0", "--dev-self-signed", "--tokens", tf, "--upstream", fake.Addr()}, extra...)
	cfg, err := config.Load(args, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	g, err := New(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- g.Serve() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = g.Shutdown(ctx) // the test may have shut it down already
		<-done
	})
	return g, fake, tf
}

func get(t *testing.T, c *http.Client, url, tok string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func TestHTTP2AndHTTP1OnOnePort(t *testing.T) {
	g, fake, _ := start(t)
	fake.Set("gw:k", "v")
	base := "https://" + g.Addr().String()
	for proto, want := range map[string]string{"h2": "HTTP/2.0", "h1": "HTTP/1.1"} {
		c, err := transport.NewClient(proto, g.ClientTLS(), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		res, body := get(t, c, base+"/v1/kv/k", token)
		if res.StatusCode != 200 || res.Proto != want || !strings.Contains(body, `"value":"v"`) {
			t.Errorf("%s: %d %s %s", proto, res.StatusCode, res.Proto, body)
		}
		if !g.HTTP3() && res.Header.Get("Alt-Svc") != "" {
			t.Errorf("%s: Alt-Svc %q without HTTP/3", proto, res.Header.Get("Alt-Svc"))
		}
		if g.HTTP3() && !strings.HasPrefix(res.Header.Get("Alt-Svc"), `h3=":`) {
			t.Errorf("%s: Alt-Svc %q with HTTP/3 on", proto, res.Header.Get("Alt-Svc"))
		}
		res, body = get(t, c, base+"/healthz", "")
		if res.StatusCode != 200 || !strings.Contains(body, want) {
			t.Errorf("%s healthz: %d %s", proto, res.StatusCode, body)
		}
	}
}

func TestPlainHTTPIsRefused(t *testing.T) {
	g, _, _ := start(t)
	res, err := (&http.Client{Timeout: 5 * time.Second}).Get("http://" + g.Addr().String() + "/healthz")
	if err == nil {
		defer res.Body.Close()
		if res.StatusCode == 200 {
			t.Fatal("plain HTTP served")
		}
	}
}

func TestUntrustedCertificateIsRejected(t *testing.T) {
	g, _, _ := start(t)
	c, _ := transport.NewClient("h2", nil, 5*time.Second)
	if _, err := c.Get("https://" + g.Addr().String() + "/healthz"); err == nil {
		t.Fatal("a client without the dev certificate trusted it")
	}
}

func TestHTTP3(t *testing.T) {
	if !transport.HTTP3Available() {
		t.Skip("no HTTP/3 implementation compiled in (see internal/transport/http3.go)")
	}
	g, fake, _ := start(t, "--http3", "on")
	fake.Set("gw:k", "v")
	c, err := transport.NewClient("h3", g.ClientTLS(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	res, body := get(t, c, "https://"+g.Addr().String()+"/v1/kv/k", token)
	if res.StatusCode != 200 || res.ProtoMajor != 3 || !strings.Contains(body, `"value":"v"`) {
		t.Errorf("h3: %d %s %s", res.StatusCode, res.Proto, body)
	}
}

func TestHTTP3OnFailsWithoutImplementation(t *testing.T) {
	if transport.HTTP3Available() {
		t.Skip("HTTP/3 is compiled in")
	}
	fake, err := fakeresp.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer fake.Close()
	tf := tokenFile(t, t.TempDir(), token)
	cfg, err := config.Load([]string{"--listen", "127.0.0.1:0", "--dev-self-signed", "--tokens", tf, "--upstream", fake.Addr(), "--http3", "on"}, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(cfg, slog.New(slog.DiscardHandler)); !errors.Is(err, transport.ErrNoHTTP3) {
		t.Fatalf("New with --http3 on = %v, want ErrNoHTTP3", err)
	}
	if _, err := transport.NewClient("h3", nil, time.Second); !errors.Is(err, transport.ErrNoHTTP3) {
		t.Errorf("NewClient(h3) = %v, want ErrNoHTTP3", err)
	}
}

func TestReloadTokens(t *testing.T) {
	g, _, tf := start(t)
	c, _ := transport.NewClient("h2", g.ClientTLS(), 5*time.Second)
	base := "https://" + g.Addr().String()
	const second = "tok-second-0123456789"
	if res, _ := get(t, c, base+"/v1/kv/k", second); res.StatusCode != 401 {
		t.Fatalf("unknown token: %d", res.StatusCode)
	}
	if err := os.WriteFile(tf, mustJSON(t, second), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := g.Reload(); err != nil {
		t.Fatal(err)
	}
	if res, _ := get(t, c, base+"/v1/kv/k", second); res.StatusCode != 404 {
		t.Errorf("token added by reload: %d", res.StatusCode)
	}
	if res, _ := get(t, c, base+"/v1/kv/k", token); res.StatusCode != 401 {
		t.Errorf("token removed by reload: %d", res.StatusCode)
	}
}

func mustJSON(t *testing.T, tok string) []byte {
	t.Helper()
	b, err := json.Marshal(auth.File{Tokens: []auth.Entry{{Name: "x", SHA256: auth.HashToken(tok), KeyPrefix: "gw:", Ops: []string{"read"}}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestShutdownEndsStreams(t *testing.T) {
	fake, err := fakeresp.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer fake.Close()
	dir := t.TempDir()
	b, _ := json.Marshal(auth.File{Tokens: []auth.Entry{{Name: "s", SHA256: auth.HashToken(token), ChannelPrefix: "c:", Ops: []string{"subscribe"}}}})
	tf := filepath.Join(dir, "tokens.json")
	if err := os.WriteFile(tf, b, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load([]string{"--listen", "127.0.0.1:0", "--dev-self-signed", "--tokens", tf, "--upstream", fake.Addr()}, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	g, err := New(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- g.Serve() }()
	c, _ := transport.NewClient("h2", g.ClientTLS(), 0)
	req, _ := http.NewRequest(http.MethodGet, "https://"+g.Addr().String()+"/v1/subscribe/room", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := c.Do(req)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("subscribe: %v %v", res, err)
	}
	defer res.Body.Close()
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := g.Shutdown(ctx); err != nil {
		t.Errorf("Shutdown: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("shutdown took %v with an open stream", d)
	}
	rest, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(rest), "shutting_down") {
		t.Errorf("stream tail %q lacks the shutting_down event", rest)
	}
	if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
		t.Errorf("Serve: %v", err)
	}
}
