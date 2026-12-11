// Tests of the assembled gateway with a dev certificate over real TCP:
// HTTP/3 over QUIC and HTTP/2 and HTTP/1.1 on the same port number,
// Alt-Svc, --http3 off, an event stream over HTTP/3, token reload and
// graceful shutdown.

package gateway

import (
	"bufio"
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
	g, fake, _ := start(t, "--http3", "on")
	if !g.HTTP3() {
		t.Fatal("--http3 on but no HTTP/3 listener")
	}
	fake.Set("gw:k", "v")
	c, err := transport.NewClient("h3", g.ClientTLS(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	base := "https://" + g.Addr().String()
	res, body := get(t, c, base+"/v1/kv/k", token)
	if res.StatusCode != 200 || res.ProtoMajor != 3 || !strings.Contains(body, `"value":"v"`) {
		t.Errorf("h3 GET: %d %s %s", res.StatusCode, res.Proto, body)
	}
	if res.Header.Get("Alt-Svc") != "" {
		t.Errorf("Alt-Svc %q sent over HTTP/3 itself", res.Header.Get("Alt-Svc"))
	}
	req, _ := http.NewRequest(http.MethodPut, base+"/v1/kv/new?ttl=60", strings.NewReader("over quic"))
	req.Header.Set("Authorization", "Bearer "+token)
	pres, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	pres.Body.Close()
	if v, _ := fake.Get("gw:new"); pres.StatusCode != 200 || v != "over quic" {
		t.Errorf("h3 PUT: %d, stored %q", pres.StatusCode, v)
	}
	res, body = get(t, c, base+"/healthz", "")
	if res.StatusCode != 200 || !strings.Contains(body, "HTTP/3") {
		t.Errorf("h3 healthz: %d %s", res.StatusCode, body)
	}
	// The TCP side advertises the UDP port it serves.
	h2, _ := transport.NewClient("h2", g.ClientTLS(), 5*time.Second)
	res, _ = get(t, h2, base+"/healthz", "")
	_, port, _ := strings.Cut(g.Addr().String(), "]:")
	if port == "" {
		_, port, _ = strings.Cut(g.Addr().String(), ":")
	}
	if want := `h3=":` + port + `"`; !strings.HasPrefix(res.Header.Get("Alt-Svc"), want) {
		t.Errorf("Alt-Svc %q, want prefix %s", res.Header.Get("Alt-Svc"), want)
	}
}

func TestHTTP3Off(t *testing.T) {
	g, _, _ := start(t, "--http3", "off")
	if g.HTTP3() {
		t.Fatal("--http3 off still serves HTTP/3")
	}
	c, _ := transport.NewClient("h2", g.ClientTLS(), 5*time.Second)
	if res, _ := get(t, c, "https://"+g.Addr().String()+"/healthz", ""); res.Header.Get("Alt-Svc") != "" {
		t.Errorf("Alt-Svc %q with HTTP/3 off", res.Header.Get("Alt-Svc"))
	}
	h3, _ := transport.NewClient("h3", g.ClientTLS(), 2*time.Second)
	if _, err := h3.Get("https://" + g.Addr().String() + "/healthz"); err == nil {
		t.Error("an HTTP/3 request succeeded with HTTP/3 off")
	}
}

func TestEventStreamOverHTTP3(t *testing.T) {
	fake, err := fakeresp.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer fake.Close()
	dir := t.TempDir()
	b, _ := json.Marshal(auth.File{Tokens: []auth.Entry{{Name: "s", SHA256: auth.HashToken(token), ChannelPrefix: "c:", Ops: []string{"subscribe", "publish"}}}})
	tf := filepath.Join(dir, "tokens.json")
	if err := os.WriteFile(tf, b, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load([]string{"--listen", "127.0.0.1:0", "--dev-self-signed", "--tokens", tf, "--upstream", fake.Addr(), "--http3", "on"}, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	g, err := New(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- g.Serve() }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = g.Shutdown(ctx) // ends the stream too
		<-done
	}()
	c, _ := transport.NewClient("h3", g.ClientTLS(), 0)
	base := "https://" + g.Addr().String()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/subscribe/room", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := c.Do(req)
	if err != nil || res.StatusCode != 200 || res.ProtoMajor != 3 {
		t.Fatalf("subscribe over h3: %v %v", res, err)
	}
	defer res.Body.Close()
	br := bufio.NewReader(res.Body)
	readData := func() string {
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				t.Fatalf("stream: %v", err)
			}
			if d, ok := strings.CutPrefix(strings.TrimSpace(line), "data: "); ok {
				return d
			}
		}
	}
	if d := readData(); !strings.Contains(d, `"channel":"room"`) {
		t.Fatalf("first event %q", d)
	}
	preq, _ := http.NewRequest(http.MethodPost, base+"/v1/publish/room", strings.NewReader("hello quic"))
	preq.Header.Set("Authorization", "Bearer "+token)
	pres, err := c.Do(preq)
	if err != nil {
		t.Fatal(err)
	}
	pres.Body.Close()
	if d := readData(); !strings.Contains(d, "hello quic") {
		t.Errorf("message event %q", d)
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
