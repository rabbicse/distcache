// Middleware: request logging (no paths, queries, tokens or values),
// panic recovery, security headers, CORS for the configured origins, and
// bearer-token authentication with the per-token rate limit.

package api

import (
	"context"
	"errors"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/auth"
)

// reqInfo collects what the access log reports about a request.
type reqInfo struct {
	route string
	token string
}

type infoKey struct{}

func infoFrom(ctx context.Context) *reqInfo {
	i, _ := ctx.Value(infoKey{}).(*reqInfo)
	return i
}

// statusWriter records the status and size of a response, and carries
// what the request asked of the response's encoding, for the helpers that
// write bodies with only the writer at hand (writeError). Unwrap lets
// http.ResponseController reach the underlying writer's Flush and
// deadlines.
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
	// req holds the request headers. gzipMin is the smallest body to gzip
	// (0: never). negotiated, proto and gzip cache what the headers ask
	// for, worked out on the first body written (compress.go).
	req        http.Header
	gzipMin    int
	negotiated bool
	proto      bool
	gzip       bool
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush flushes the underlying writer.
func (w *statusWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

// logRequests logs one line per request: method, route pattern, status,
// size, duration, protocol, token name and client IP. It never logs the
// path (keys may be personal data), the query (tickets) or headers
// (tokens). It also bounds how long writing a response may take; event
// streams move that deadline forward per event.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		info := &reqInfo{}
		r = r.WithContext(context.WithValue(r.Context(), infoKey{}, info))
		sw := &statusWriter{ResponseWriter: w, req: r.Header, gzipMin: s.gzipMin}
		_ = http.NewResponseController(w).SetWriteDeadline(start.Add(2*s.cfg.RequestTimeout + 10*time.Second)) // unsupported writers keep the server's
		next.ServeHTTP(sw, r)
		ip, _, _ := net.SplitHostPort(r.RemoteAddr)
		s.log.Info("request",
			"method", r.Method,
			"route", info.route,
			"status", sw.status,
			"bytes", sw.bytes,
			"dur_ms", float64(time.Since(start).Microseconds())/1000,
			"proto", r.Proto,
			"token", info.token,
			"ip", ip,
		)
	})
}

// recoverPanics turns a handler panic into a 500 and a log line.
func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				route := ""
				if info := infoFrom(r.Context()); info != nil {
					route = info.route
				}
				s.log.Error("handler panic", "route", route, "panic", v)
				writeError(w, http.StatusInternalServerError, "internal", "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// headers sets the headers every response carries: no sniffing, no
// framing, no referrer. (Alt-Svc is the transport's business.)
func (s *Server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

// cors answers preflight requests and adds the CORS response headers for
// allowed origins. Credentials (cookies) are never allowed: the API uses
// bearer tokens.
func (s *Server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" {
			next.ServeHTTP(w, r)
			return
		}
		allowed := s.anyOrig || s.origins[origin]
		h := w.Header()
		h.Add("Vary", "Origin")
		preflight := r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""
		if !allowed {
			if preflight {
				writeError(w, http.StatusForbidden, "origin_not_allowed", "this origin may not call the API")
				return
			}
			next.ServeHTTP(w, r) // without CORS headers the browser hides the answer
			return
		}
		if s.anyOrig {
			h.Set("Access-Control-Allow-Origin", "*")
		} else {
			h.Set("Access-Control-Allow-Origin", origin)
		}
		h.Set("Access-Control-Expose-Headers", "Retry-After")
		if preflight {
			h.Set("Access-Control-Allow-Methods", "GET, PUT, POST, DELETE")
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Content-Encoding, Accept")
			h.Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// grantHandler is a handler that runs with an authenticated grant.
type grantHandler func(w http.ResponseWriter, r *http.Request, g *auth.Grant)

// authed requires a valid bearer token and applies its rate limit.
func (s *Server) authed(h grantHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g, ok := s.tokens.Lookup(bearer(r))
		if !ok {
			unauthorized(w, r)
			return
		}
		if !s.admit(w, r, g) {
			return
		}
		h(w, r, g)
	})
}

// admit records the token for the log and applies its rate limit,
// answering 429 when it is exceeded.
func (s *Server) admit(w http.ResponseWriter, r *http.Request, g *auth.Grant) bool {
	if info := infoFrom(r.Context()); info != nil {
		info.token = g.Name
	}
	ok, wait := g.Limiter().Allow(s.cfg.Now())
	if !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests for this token")
		return false
	}
	return true
}

// bearer returns the token of an "Authorization: Bearer <token>" header.
func bearer(r *http.Request) string {
	scheme, tok, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(tok)
}

// unauthorized answers 401 with a Bearer challenge.
func unauthorized(w http.ResponseWriter, r *http.Request) {
	challenge := `Bearer realm="distcache-gateway"`
	if r.Header.Get("Authorization") != "" {
		challenge += `, error="invalid_token"`
	}
	w.Header().Set("WWW-Authenticate", challenge)
	writeError(w, http.StatusUnauthorized, "unauthorized", "a valid bearer token is required")
}

// forbidden answers 403 for an operation the token does not grant.
func forbidden(w http.ResponseWriter, op auth.Op) { forbiddenError(op).write(w) }

// isTooLarge reports whether err comes from http.MaxBytesReader.
func isTooLarge(err error) bool {
	var mb *http.MaxBytesError
	return errors.As(err, &mb)
}
