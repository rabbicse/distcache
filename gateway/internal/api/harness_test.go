// Test harness: the API over HTTP/2 + TLS (httptest) in front of the real
// upstream client and the fake RESP server, with a settable clock and the
// log captured.

package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/auth"
	"github.com/rabbicse/distcache/gateway/internal/fakeresp"
	"github.com/rabbicse/distcache/gateway/internal/upstream"
)

// The tokens every harness knows.
const (
	aliceToken  = "tok-alice-0123456789"
	readerToken = "tok-reader-0123456789"
	slowToken   = "tok-slow-0123456789"
	// publisherToken may only publish.
	publisherToken = "tok-pub-0123456789"
)

func testEntries() []auth.Entry {
	return []auth.Entry{
		{Name: "t-alice", SHA256: auth.HashToken(aliceToken), Subject: "alice", KeyPrefix: "app:{sub}:", ChannelPrefix: "chat:{sub}:",
			Ops: []string{"read", "write", "publish", "subscribe"}, Rate: 1000, Burst: 1000, MaxSubscriptions: 2},
		{Name: "t-reader", SHA256: auth.HashToken(readerToken), Subject: "bob", KeyPrefix: "app:{sub}:", ChannelPrefix: "chat:{sub}:",
			Ops: []string{"read"}, Rate: 1000, Burst: 1000},
		{Name: "t-slow", SHA256: auth.HashToken(slowToken), KeyPrefix: "slow:", Ops: []string{"read"}, Rate: 1, Burst: 2},
		{Name: "t-pub", SHA256: auth.HashToken(publisherToken), Subject: "carol", ChannelPrefix: "chat:{sub}:",
			Ops: []string{"publish"}, Rate: 1000, Burst: 1000},
	}
}

// syncBuf is a goroutine-safe log sink.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type harness struct {
	t      *testing.T
	fake   *fakeresp.Server
	api    *Server
	srv    *httptest.Server
	client *http.Client
	logs   *syncBuf

	clockMu sync.Mutex
	now     time.Time
}

func newHarness(t *testing.T, mutate func(*Config)) *harness {
	t.Helper()
	fake := startFake(t)
	return startHarness(t, fake, mutate)
}

// startFake starts a fake RESP server stopped at the end of the test.
func startFake(t *testing.T) *fakeresp.Server {
	t.Helper()
	fake, err := fakeresp.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fake.Close)
	return fake
}

// newClusterHarness serves the API over two fakes that split the slots in
// half, a with 0-8191 and b with the rest; h.fake is a.
func newClusterHarness(t *testing.T, mutate func(*Config)) (h *harness, a, b *fakeresp.Server) {
	t.Helper()
	a, b = startFake(t), startFake(t)
	ranges := []fakeresp.SlotRange{{From: 0, To: 8191, Addr: a.Addr()}, {From: 8192, To: upstream.SlotCount - 1, Addr: b.Addr()}}
	a.SetSlots(ranges)
	b.SetSlots(ranges)
	return startHarness(t, a, mutate), a, b
}

// startHarness serves the API over HTTP/2 with fake as the upstream seed.
func startHarness(t *testing.T, fake *fakeresp.Server, mutate func(*Config)) *harness {
	t.Helper()
	up, err := upstream.New(upstream.Options{Addrs: []string{fake.Addr()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = up.Close() })
	tokens, err := auth.NewStore(testEntries())
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, fake: fake, logs: &syncBuf{}, now: time.Unix(1_800_000_000, 0)}
	cfg := Config{
		RequestTimeout: 2 * time.Second,
		Logger:         slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Now:            h.clock,
		CORSOrigins:    []string{"https://app.example"},
	}
	if mutate != nil {
		mutate(&cfg)
	}
	h.api = New(cfg, up, tokens)
	h.srv = httptest.NewUnstartedServer(h.api.Handler())
	h.srv.EnableHTTP2 = true
	h.srv.StartTLS()
	t.Cleanup(h.srv.Close)
	h.client = h.srv.Client()
	h.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return h
}

func (h *harness) clock() time.Time {
	h.clockMu.Lock()
	defer h.clockMu.Unlock()
	return h.now
}

func (h *harness) advance(d time.Duration) {
	h.clockMu.Lock()
	defer h.clockMu.Unlock()
	h.now = h.now.Add(d)
}

// resp is a finished response.
type resp struct {
	status int
	header http.Header
	body   []byte
	proto  string
}

// json decodes the body into a map.
func (r resp) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.body, &m); err != nil {
		t.Fatalf("body %q is not JSON: %v", r.body, err)
	}
	return m
}

// code returns error.code of an error body.
func (r resp) code(t *testing.T) string {
	t.Helper()
	e, _ := r.json(t)["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

// do sends a request. hdr holds extra header pairs.
func (h *harness) do(method, path, token string, body string, hdr ...string) resp {
	h.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, h.srv.URL+path, rd)
	if err != nil {
		h.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return resp{status: res.StatusCode, header: res.Header, body: b, proto: res.Proto}
}

// sseEvent is one server-sent event.
type sseEvent struct {
	event string
	data  string
}

// stream is an open event stream.
type stream struct {
	res *http.Response
	br  *bufio.Reader
}

// openStream opens GET path; it returns the response when the status is
// not 200.
func (h *harness) openStream(ctx context.Context, path, token string) (*stream, resp) {
	h.t.Helper()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, h.srv.URL+path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := h.client.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return nil, resp{status: res.StatusCode, header: res.Header, body: b}
	}
	h.t.Cleanup(func() { _ = res.Body.Close() })
	return &stream{res: res, br: bufio.NewReader(res.Body)}, resp{status: 200, header: res.Header}
}

// next reads the next event, skipping comments.
func (s *stream) next(t *testing.T) sseEvent {
	t.Helper()
	var ev sseEvent
	for {
		line, err := s.br.ReadString('\n')
		if err != nil {
			t.Fatalf("event stream: %v", err)
		}
		line = strings.TrimRight(line, "\n")
		switch {
		case line == "":
			if ev.event != "" || ev.data != "" {
				return ev
			}
		case strings.HasPrefix(line, ":"), strings.HasPrefix(line, "retry:"):
		case strings.HasPrefix(line, "event: "):
			ev.event = line[len("event: "):]
		case strings.HasPrefix(line, "data: "):
			ev.data = line[len("data: "):]
		}
	}
}
