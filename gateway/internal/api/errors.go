// JSON responses and the error shape: {"error":{"code":"...","message":"..."}}
// with a matching HTTP status (an Error message for protobuf clients). Upstream errors are mapped to codes; their
// text goes to the log, not to the client.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/rabbicse/distcache/gateway/internal/pbcodec"
	"github.com/rabbicse/distcache/gateway/internal/upstream"
)

// errorBody is the JSON error shape.
type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writeJSON writes v as JSON with status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // a failed write means the client left
}

// buffer is a pooled byte slice in which response bodies are built.
type buffer struct{ b []byte }

// Write appends p, so that encoders can write into a buffer.
func (b *buffer) Write(p []byte) (int, error) {
	b.b = append(b.b, p...)
	return len(p), nil
}

// buffers holds the buffers between requests.
var buffers = sync.Pool{New: func() any { return &buffer{b: make([]byte, 0, 2048)} }}

// getBuffer returns an empty buffer from the pool.
func getBuffer() *buffer { return buffers.Get().(*buffer) }

// putBuffer returns b to the pool, unless a large body made it too big to
// keep.
func putBuffer(b *buffer) {
	if cap(b.b) > 1<<20 {
		return
	}
	b.b = b.b[:0]
	buffers.Put(b)
}

// writeBody writes a complete body with status and content type.
func writeBody(w http.ResponseWriter, status int, ctype string, body []byte) {
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body) // a failed write means the client left
}

// writeError writes the error shape: an Error message when the client asked
// for protobuf, else JSON.
func writeError(w http.ResponseWriter, status int, code, msg string) {
	if wantsProto(w) {
		buf := getBuffer()
		buf.b = pbcodec.AppendError(buf.b, code, msg)
		writeBody(w, status, ctypeProto, buf.b)
		putBuffer(buf)
		return
	}
	writeJSON(w, status, errorBody{errorDetail{Code: code, Message: msg}})
}

// methodNotAllowed answers 405 with the Allow header.
func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "allowed: "+allow)
}

// apiError is a client-facing error from validation.
type apiError struct {
	status int
	code   string
	msg    string
}

func (e *apiError) write(w http.ResponseWriter) { writeError(w, e.status, e.code, e.msg) }

func badRequest(msg string) *apiError {
	return &apiError{http.StatusBadRequest, "bad_request", msg}
}

// upstreamError maps an upstream failure to a response and logs it.
func (s *Server) upstreamError(w http.ResponseWriter, r *http.Request, err error) {
	status, code, msg := classify(err)
	if r.Context().Err() != nil {
		return // the client is gone; nobody reads the answer
	}
	s.logUpstream(r, status, err)
	writeError(w, status, code, msg)
}

// logUpstream logs an upstream failure answered with status: at info level
// for refusals that are the client's business (409, 403), else at warn.
// attrs are added to the line.
func (s *Server) logUpstream(r *http.Request, status int, err error, attrs ...any) {
	lvl := s.log.Warn
	if status == http.StatusConflict || status == http.StatusForbidden {
		lvl = s.log.Info
	}
	lvl("upstream error", append([]any{"route", r.Pattern, "status", status, "err", err}, attrs...)...)
}

// classify maps an upstream error to status, code and message.
func classify(err error) (int, string, string) {
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout, "upstream_timeout", "the cache did not answer in time"
	}
	var e upstream.Error
	if !errors.As(err, &e) {
		return http.StatusBadGateway, "upstream_unavailable", "the cache is unreachable"
	}
	switch e.Prefix() {
	case "WRONGTYPE":
		return http.StatusConflict, "wrong_type", "the key holds a value that is not a string"
	case "NOPERM":
		return http.StatusForbidden, "forbidden", "the cache refused this operation for the token's user"
	case "NOAUTH", "WRONGPASS":
		return http.StatusBadGateway, "upstream_auth", "the gateway could not authenticate to the cache"
	case "OOM":
		return http.StatusInsufficientStorage, "cache_full", "the cache is out of memory"
	case "CLUSTERDOWN", "LOADING", "BUSY", "MASTERDOWN", "TRYAGAIN", "MOVED", "ASK", "READONLY", "MISCONF":
		return http.StatusServiceUnavailable, "upstream_unavailable", "the cache cannot serve this right now"
	}
	if strings.Contains(string(e), "not an integer") || strings.Contains(string(e), "overflow") {
		return http.StatusConflict, "not_integer", "the value is not an integer or the result would overflow"
	}
	return http.StatusBadGateway, "upstream_error", "the cache rejected the request"
}
