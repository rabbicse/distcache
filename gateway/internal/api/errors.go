// JSON responses and the error shape: {"error":{"code":"...","message":"..."}}
// with a matching HTTP status. Upstream errors are mapped to codes; their
// text goes to the log, not to the client.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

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

// writeError writes the error shape.
func writeError(w http.ResponseWriter, status int, code, msg string) {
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
	lvl := s.log.Warn
	if status == http.StatusConflict || status == http.StatusForbidden {
		lvl = s.log.Info
	}
	lvl("upstream error", "route", r.Pattern, "status", status, "err", err)
	writeError(w, status, code, msg)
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
