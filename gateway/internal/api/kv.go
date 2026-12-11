// The key endpoints: GET, PUT and DELETE /v1/kv/{key}, POST
// /v1/kv/{key}/incr and POST /v1/mget. Client keys are validated and the
// token's prefix is prepended; responses name keys as the client did.

package api

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/rabbicse/distcache/gateway/internal/auth"
	"github.com/rabbicse/distcache/gateway/internal/upstream"
)

// valueJSON is a value in a response. Values that are valid UTF-8 are sent
// as text, others as standard base64.
type valueJSON struct {
	Key      string `json:"key"`
	Value    string `json:"value"`
	Encoding string `json:"encoding"`
}

func encodeValue(key string, v []byte) valueJSON {
	if utf8.Valid(v) {
		return valueJSON{Key: key, Value: string(v), Encoding: "utf8"}
	}
	return valueJSON{Key: key, Value: base64.StdEncoding.EncodeToString(v), Encoding: "base64"}
}

// checkName validates a client key or channel name: not empty, at most
// MaxKey bytes, valid UTF-8 without control characters, and no "." or ".."
// segment between slashes. Whatever passes is still only ever used after
// the token's prefix.
//
// Dot segments are refused here, on every method, rather than left to the
// router: ServeMux cleans and redirects only dot segments it sees in the
// decoded path, so escaped ones ("..%2F") reach the handler as part of the
// name. Prefixing makes such a name harmless, but a name that reads like a
// path escape is never a legitimate key, so it gets a 400 everywhere.
func (s *Server) checkName(name, what string) *apiError {
	switch {
	case name == "":
		return badRequest(what + " is empty")
	case len(name) > s.cfg.MaxKey:
		return badRequest(what + " is longer than " + strconv.Itoa(s.cfg.MaxKey) + " bytes")
	case !utf8.ValidString(name):
		return badRequest(what + " is not valid UTF-8")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return badRequest(what + " contains a control character")
		}
	}
	for seg := range strings.SplitSeq(name, "/") {
		if seg == "." || seg == ".." {
			return badRequest(what + " contains a dot segment")
		}
	}
	return nil
}

// fullKey validates key and returns it with g's prefix.
func (s *Server) fullKey(g *auth.Grant, key string) ([]byte, *apiError) {
	if e := s.checkName(key, "key"); e != nil {
		return nil, e
	}
	return []byte(g.KeyPrefix + key), nil
}

// onlyParams rejects query parameters other than names, so a misspelt
// "ttl" cannot silently store a key forever.
func onlyParams(r *http.Request, names ...string) *apiError {
	for k := range r.URL.Query() {
		ok := false
		for _, n := range names {
			ok = ok || k == n
		}
		if !ok {
			return badRequest("unknown query parameter " + strconv.Quote(k))
		}
	}
	return nil
}

// flag parses a boolean query parameter: absent is false; present with an
// empty value, "1" or "true" is true.
func flag(r *http.Request, name string) (bool, *apiError) {
	q := r.URL.Query()
	if !q.Has(name) {
		return false, nil
	}
	switch strings.ToLower(q.Get(name)) {
	case "", "1", "true", "yes":
		return true, nil
	case "0", "false", "no":
		return false, nil
	}
	return false, badRequest(name + " must be true or false")
}

// kv dispatches /v1/kv/{key...} by method.
func (s *Server) kv(w http.ResponseWriter, r *http.Request, g *auth.Grant) {
	key := r.PathValue("key")
	switch r.Method {
	case http.MethodGet:
		s.get(w, r, g, key)
	case http.MethodPut:
		s.put(w, r, g, key)
	case http.MethodDelete:
		s.del(w, r, g, key)
	case http.MethodPost:
		k, ok := strings.CutSuffix(key, "/incr")
		if !ok {
			writeError(w, http.StatusNotFound, "not_found", "POST is only for /v1/kv/{key}/incr")
			return
		}
		s.incr(w, r, g, k)
	default:
		methodNotAllowed(w, "GET, PUT, DELETE, POST")
	}
}

// get answers GET /v1/kv/{key}: the value as JSON, or the raw bytes when the
// client accepts application/octet-stream.
func (s *Server) get(w http.ResponseWriter, r *http.Request, g *auth.Grant, key string) {
	if !g.Allows(auth.OpRead) {
		forbidden(w, auth.OpRead)
		return
	}
	full, e := s.fullKey(g, key)
	if e == nil {
		e = onlyParams(r)
	}
	if e != nil {
		e.write(w)
		return
	}
	ctx, cancel := s.upstreamCtx(r)
	defer cancel()
	v, err := s.up.Do(ctx, s.creds(g), full, []byte("GET"), full)
	if err == nil {
		err = v.Err()
	}
	if err != nil {
		s.upstreamError(w, r, err)
		return
	}
	if v.Null {
		writeError(w, http.StatusNotFound, "not_found", "no such key")
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "application/octet-stream") {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Length", strconv.Itoa(len(v.Str)))
		_, _ = w.Write(v.Str) // a failed write means the client left
		return
	}
	writeJSON(w, http.StatusOK, encodeValue(key, v.Str))
}

// put answers PUT /v1/kv/{key}?ttl=N&nx&xx.
func (s *Server) put(w http.ResponseWriter, r *http.Request, g *auth.Grant, key string) {
	if !g.Allows(auth.OpWrite) {
		forbidden(w, auth.OpWrite)
		return
	}
	full, e := s.fullKey(g, key)
	if e == nil {
		e = onlyParams(r, "ttl", "nx", "xx")
	}
	if e != nil {
		e.write(w)
		return
	}
	args := [][]byte{[]byte("SET"), full, nil}
	if q := r.URL.Query(); q.Has("ttl") {
		n, err := strconv.ParseInt(q.Get("ttl"), 10, 64)
		if err != nil || n <= 0 || (s.cfg.MaxTTL > 0 && n > s.cfg.MaxTTL) {
			msg := "ttl must be a positive number of seconds"
			if s.cfg.MaxTTL > 0 {
				msg += " up to " + strconv.FormatInt(s.cfg.MaxTTL, 10)
			}
			badRequest(msg).write(w)
			return
		}
		args = append(args, []byte("EX"), []byte(strconv.FormatInt(n, 10)))
	}
	nx, e := flag(r, "nx")
	if e != nil {
		e.write(w)
		return
	}
	xx, e := flag(r, "xx")
	if e != nil {
		e.write(w)
		return
	}
	if nx && xx {
		badRequest("nx and xx exclude each other").write(w)
		return
	}
	if nx {
		args = append(args, []byte("NX"))
	} else if xx {
		args = append(args, []byte("XX"))
	}
	val, e := s.readPayload(w, r, "value")
	if e != nil {
		e.write(w)
		return
	}
	args[2] = val
	ctx, cancel := s.upstreamCtx(r)
	defer cancel()
	v, err := s.up.Do(ctx, s.creds(g), full, args...)
	if err == nil {
		err = v.Err()
	}
	if err != nil {
		s.upstreamError(w, r, err)
		return
	}
	if v.Null {
		msg := "the key exists (nx)"
		if xx {
			msg = "the key does not exist (xx)"
		}
		writeError(w, http.StatusPreconditionFailed, "precondition_failed", msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"stored": true})
}

// del answers DELETE /v1/kv/{key} with the number of keys removed.
func (s *Server) del(w http.ResponseWriter, r *http.Request, g *auth.Grant, key string) {
	if !g.Allows(auth.OpWrite) {
		forbidden(w, auth.OpWrite)
		return
	}
	full, e := s.fullKey(g, key)
	if e == nil {
		e = onlyParams(r)
	}
	if e != nil {
		e.write(w)
		return
	}
	ctx, cancel := s.upstreamCtx(r)
	defer cancel()
	v, err := s.up.Do(ctx, s.creds(g), full, []byte("DEL"), full)
	if err == nil {
		err = v.Err()
	}
	if err != nil {
		s.upstreamError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"deleted": v.Int})
}

// incr answers POST /v1/kv/{key}/incr?by=N with the new value.
func (s *Server) incr(w http.ResponseWriter, r *http.Request, g *auth.Grant, key string) {
	if !g.Allows(auth.OpWrite) {
		forbidden(w, auth.OpWrite)
		return
	}
	full, e := s.fullKey(g, key)
	if e == nil {
		e = onlyParams(r, "by")
	}
	if e != nil {
		e.write(w)
		return
	}
	by := int64(1)
	if q := r.URL.Query(); q.Has("by") {
		n, err := strconv.ParseInt(q.Get("by"), 10, 64)
		if err != nil {
			badRequest("by must be a 64-bit integer").write(w)
			return
		}
		by = n
	}
	ctx, cancel := s.upstreamCtx(r)
	defer cancel()
	v, err := s.up.Do(ctx, s.creds(g), full, []byte("INCRBY"), full, []byte(strconv.FormatInt(by, 10)))
	if err == nil {
		err = v.Err()
	}
	if err != nil {
		s.upstreamError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"value": v.Int})
}

// mget answers POST /v1/mget {"keys":[...]} with {"values":[...]}, null
// for missing keys.
func (s *Server) mget(w http.ResponseWriter, r *http.Request, g *auth.Grant) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, "POST")
		return
	}
	if !g.Allows(auth.OpRead) {
		forbidden(w, auth.OpRead)
		return
	}
	if e := onlyParams(r); e != nil {
		e.write(w)
		return
	}
	var body struct {
		Keys []string `json:"keys"`
	}
	if e := s.decodeJSON(w, r, &body); e != nil {
		e.write(w)
		return
	}
	if len(body.Keys) == 0 || len(body.Keys) > s.cfg.MaxMGet {
		badRequest("keys must hold 1 to " + strconv.Itoa(s.cfg.MaxMGet) + " keys").write(w)
		return
	}
	full := make([][]byte, len(body.Keys))
	for i, k := range body.Keys {
		var e *apiError
		if full[i], e = s.fullKey(g, k); e != nil {
			e.write(w)
			return
		}
	}
	ctx, cancel := s.upstreamCtx(r)
	defer cancel()
	vals, err := s.up.MGet(ctx, s.creds(g), full)
	if err != nil {
		s.upstreamError(w, r, err)
		return
	}
	out := make([]*valueJSON, len(vals))
	for i, v := range vals {
		if v.Kind == upstream.KindBulk && !v.Null {
			ev := encodeValue(body.Keys[i], v.Str)
			out[i] = &ev
		}
	}
	writeJSON(w, http.StatusOK, map[string][]*valueJSON{"values": out})
}

// decodeJSON reads a JSON body of at most MaxBody bytes into v, refusing
// unknown fields and trailing data.
func (s *Server) decodeJSON(w http.ResponseWriter, r *http.Request, v any) *apiError {
	if !isJSON(r) {
		return &apiError{http.StatusUnsupportedMediaType, "unsupported_media_type", "the body must be application/json"}
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, s.cfg.MaxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if isTooLarge(err) {
			return tooLarge("request body", s.cfg.MaxBody)
		}
		return badRequest("invalid JSON body")
	}
	if dec.More() {
		return badRequest("invalid JSON body: trailing data")
	}
	return nil
}

// isJSON reports whether the request body is declared as JSON.
func isJSON(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "application/json"
}

func tooLarge(what string, limit int64) *apiError {
	return &apiError{http.StatusRequestEntityTooLarge, "too_large", what + " is larger than " + strconv.FormatInt(limit, 10) + " bytes"}
}

// readPayload reads a stored value or a message: the raw body, or with a
// JSON content type {"<field>": "...", "encoding": "utf8"|"base64"}.
func (s *Server) readPayload(w http.ResponseWriter, r *http.Request, field string) ([]byte, *apiError) {
	var val []byte
	if isJSON(r) {
		var body map[string]json.RawMessage
		if e := s.decodeJSON(w, r, &body); e != nil {
			return nil, e
		}
		var text, enc string
		for k, raw := range body {
			var dst *string
			switch k {
			case field:
				dst = &text
			case "encoding":
				dst = &enc
			default:
				return nil, badRequest("unknown field " + strconv.Quote(k))
			}
			if err := json.Unmarshal(raw, dst); err != nil {
				return nil, badRequest(k + " must be a string")
			}
		}
		if _, ok := body[field]; !ok {
			return nil, badRequest("missing field " + strconv.Quote(field))
		}
		switch enc {
		case "", "utf8":
			val = []byte(text)
		case "base64":
			b, err := base64.StdEncoding.DecodeString(text)
			if err != nil {
				return nil, badRequest(field + " is not valid base64")
			}
			val = b
		default:
			return nil, badRequest("encoding must be utf8 or base64")
		}
	} else {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.cfg.MaxBody))
		if err != nil {
			if isTooLarge(err) {
				return nil, tooLarge("request body", s.cfg.MaxBody)
			}
			return nil, badRequest("could not read the body")
		}
		val = b
	}
	if len(val) > s.cfg.MaxValue {
		return nil, tooLarge(field, int64(s.cfg.MaxValue))
	}
	return val, nil
}
