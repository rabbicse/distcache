// Package api is the gateway's HTTP API, versioned under /v1: key reads and
// writes, counters, multi-key reads, publish, batches of those operations,
// and subscribe as Server-Sent Events. Every key and channel a client names is prefixed with its token's
// prefix by construction, and only these fixed operations exist: there is
// no way to send a raw command upstream.
package api

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/auth"
	"github.com/rabbicse/distcache/gateway/internal/upstream"
)

// Upstream is what the API needs from DistCache; *upstream.Client
// implements it.
type Upstream interface {
	Do(ctx context.Context, cred upstream.Credentials, key []byte, args ...[]byte) (upstream.Value, error)
	MGet(ctx context.Context, cred upstream.Credentials, keys [][]byte) ([]upstream.Value, error)
	Batch(ctx context.Context, cred upstream.Credentials, cmds []upstream.Cmd) []upstream.Result
	Publish(ctx context.Context, cred upstream.Credentials, channel, msg []byte) (int64, error)
	Subscribe(ctx context.Context, cred upstream.Credentials, channel []byte) (*upstream.Subscription, error)
	Ping(ctx context.Context) error
}

// Config holds the API's limits and options. Zero values take the defaults
// shown.
type Config struct {
	// Credentials are used for tokens without an upstream user.
	Credentials upstream.Credentials
	// MaxBody caps a request body (default 1 MiB).
	MaxBody int64
	// MaxValue caps a stored value or published message (default 512 KiB).
	MaxValue int
	// MaxKey caps a client key or channel name, before the prefix, in bytes
	// (default 512).
	MaxKey int
	// MaxMGet caps the keys of one /v1/mget, and of one mget op of a batch
	// (default 100).
	MaxMGet int
	// MaxBatch caps the operations of one /v1/batch (default 100).
	MaxBatch int
	// CompressMin is the smallest JSON or protobuf response body gzipped
	// for a client that accepts gzip (default 1024 bytes).
	CompressMin int
	// DisableCompression turns response compression off. Gzip request
	// bodies are still accepted.
	DisableCompression bool
	// MaxTTL caps ?ttl= in seconds; 0 means no cap.
	MaxTTL int64
	// RequestTimeout bounds each upstream call (default 5 s).
	RequestTimeout time.Duration
	// KeepAlive is the interval of SSE comments that keep idle streams
	// open through proxies (default 15 s).
	KeepAlive time.Duration
	// StallTimeout is how long an event stream's reader may stall a write,
	// beyond the keep-alive interval, before the stream is dropped
	// (default 10 s).
	StallTimeout time.Duration
	// MaxStreams caps event streams across all tokens (default 1000).
	MaxStreams int
	// TicketTTL is how long a subscription ticket is valid (default 30 s).
	TicketTTL time.Duration
	// CORSOrigins are the browser origins allowed to call the API; "*"
	// allows any. Empty allows none.
	CORSOrigins []string
	// Logger receives one line per request; nil discards.
	Logger *slog.Logger
	// Now is the clock, for tests (default time.Now).
	Now func() time.Time
}

// Server serves the API.
type Server struct {
	cfg     Config
	up      Upstream
	tokens  *auth.Store
	tickets *auth.Tickets
	log     *slog.Logger
	streams chan struct{}
	origins map[string]bool
	anyOrig bool
	closing chan struct{}
	once    sync.Once
	gzipMin int // smallest body to gzip; 0 turns compression off
}

// New returns an API server over up, authorizing with tokens.
func New(cfg Config, up Upstream, tokens *auth.Store) *Server {
	if cfg.MaxBody <= 0 {
		cfg.MaxBody = 1 << 20
	}
	if cfg.MaxValue <= 0 {
		cfg.MaxValue = 512 << 10
	}
	if cfg.MaxKey <= 0 {
		cfg.MaxKey = 512
	}
	if cfg.MaxMGet <= 0 {
		cfg.MaxMGet = 100
	}
	if cfg.MaxBatch <= 0 {
		cfg.MaxBatch = 100
	}
	if cfg.CompressMin <= 0 {
		cfg.CompressMin = 1024
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = 5 * time.Second
	}
	if cfg.KeepAlive <= 0 {
		cfg.KeepAlive = 15 * time.Second
	}
	if cfg.StallTimeout <= 0 {
		cfg.StallTimeout = 10 * time.Second
	}
	if cfg.MaxStreams <= 0 {
		cfg.MaxStreams = 1000
	}
	if cfg.TicketTTL <= 0 {
		cfg.TicketTTL = 30 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &Server{
		cfg:     cfg,
		up:      up,
		tokens:  tokens,
		tickets: auth.NewTickets(cfg.TicketTTL, 100_000),
		log:     log,
		streams: make(chan struct{}, cfg.MaxStreams),
		origins: map[string]bool{},
		closing: make(chan struct{}),
	}
	if !cfg.DisableCompression {
		s.gzipMin = cfg.CompressMin
	}
	for _, o := range cfg.CORSOrigins {
		if o == "*" {
			s.anyOrig = true
		}
		s.origins[o] = true
	}
	return s
}

// CloseStreams ends every event stream (each gets an error event with code
// "shutting_down"), so a graceful shutdown does not wait for them.
func (s *Server) CloseStreams() { s.once.Do(func() { close(s.closing) }) }

// Handler returns the API's HTTP handler with its middleware.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	route := func(pattern string, h http.Handler) {
		mux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if info := infoFrom(r.Context()); info != nil {
				info.route = r.Pattern
			}
			h.ServeHTTP(w, r)
		}))
	}
	route("/healthz", http.HandlerFunc(s.health))
	route("/v1/kv/{key...}", s.authed(s.kv))
	route("/v1/mget", s.authed(s.mget))
	route("/v1/batch", s.authed(s.batch))
	route("/v1/publish/{channel...}", s.authed(s.publish))
	route("/v1/tickets", s.authed(s.issueTicket))
	route("/v1/subscribe/{channel...}", http.HandlerFunc(s.subscribe))
	route("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	}))
	return s.logRequests(s.recoverPanics(s.headers(s.cors(mux))))
}

// health answers GET /healthz: 200 when the upstream answers PING, else
// 503. It needs no token and reveals nothing but the state.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w, "GET, HEAD")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.up.Ping(ctx); err != nil {
		s.log.Warn("health check: upstream unreachable", "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "protocol": r.Proto})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "protocol": r.Proto})
}

// creds returns the upstream identity for g.
func (s *Server) creds(g *auth.Grant) upstream.Credentials {
	if g.Upstream != nil {
		return *g.Upstream
	}
	return s.cfg.Credentials
}

// upstreamCtx bounds one upstream call.
func (s *Server) upstreamCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), s.cfg.RequestTimeout)
}
