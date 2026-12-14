// The key endpoints: GET, PUT and DELETE /v1/kv/{key}, POST
// /v1/kv/{key}/incr and POST /v1/mget. Client keys are validated and the
// token's prefix is prepended; responses name keys as the client did. The
// checks, commands and answers come from ops.go, which POST /v1/batch
// shares.

package api

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/rabbicse/distcache/gateway/internal/auth"
	"github.com/rabbicse/distcache/gateway/internal/pbcodec"
	"github.com/rabbicse/distcache/gateway/internal/upstream"
)

// valueJSON is a value in a response. Values that are valid UTF-8 are sent
// as text, others as standard base64.
type valueJSON struct {
	Key      string `json:"key"`
	Value    string `json:"value"`
	Encoding string `json:"encoding"`
}

// encodeValue returns v for a JSON response, under the client's key.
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
	full, e := s.keyFor(g, auth.OpRead, key)
	if e == nil {
		e = onlyParams(r)
	}
	if e != nil {
		e.write(w)
		return
	}
	c := getCommand(key, full)
	ctx, cancel := s.upstreamCtx(r)
	defer cancel()
	v, err := s.up.Do(ctx, s.creds(g), c.key, c.args...)
	res := s.outcome(&c, v, err)
	if res.err == nil && strings.Contains(r.Header.Get("Accept"), "application/octet-stream") {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Length", strconv.Itoa(len(res.value)))
		_, _ = w.Write(res.value) // a failed write means the client left
		return
	}
	s.respond(w, r, &res)
}

// put answers PUT /v1/kv/{key}?ttl=N&nx&xx.
func (s *Server) put(w http.ResponseWriter, r *http.Request, g *auth.Grant, key string) {
	full, e := s.keyFor(g, auth.OpWrite, key)
	if e == nil {
		e = onlyParams(r, "ttl", "nx", "xx")
	}
	if e != nil {
		e.write(w)
		return
	}
	var ttl int64
	q := r.URL.Query()
	hasTTL := q.Has("ttl")
	if hasTTL {
		if n, err := strconv.ParseInt(q.Get("ttl"), 10, 64); err == nil {
			ttl = n // otherwise 0, which putCommand refuses as not positive
		}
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
	c, e := s.putCommand(full, hasTTL, ttl, nx, xx)
	if e == nil {
		c.args[2], e = s.readPayload(w, r, "value")
	}
	if e != nil {
		e.write(w)
		return
	}
	ctx, cancel := s.upstreamCtx(r)
	defer cancel()
	v, err := s.up.Do(ctx, s.creds(g), c.key, c.args...)
	res := s.outcome(&c, v, err)
	s.respond(w, r, &res)
}

// del answers DELETE /v1/kv/{key} with the number of keys removed.
func (s *Server) del(w http.ResponseWriter, r *http.Request, g *auth.Grant, key string) {
	full, e := s.keyFor(g, auth.OpWrite, key)
	if e == nil {
		e = onlyParams(r)
	}
	if e != nil {
		e.write(w)
		return
	}
	c := deleteCommand(full)
	ctx, cancel := s.upstreamCtx(r)
	defer cancel()
	v, err := s.up.Do(ctx, s.creds(g), c.key, c.args...)
	res := s.outcome(&c, v, err)
	s.respond(w, r, &res)
}

// incr answers POST /v1/kv/{key}/incr?by=N with the new value.
func (s *Server) incr(w http.ResponseWriter, r *http.Request, g *auth.Grant, key string) {
	full, e := s.keyFor(g, auth.OpWrite, key)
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
	c := incrCommand(full, by)
	ctx, cancel := s.upstreamCtx(r)
	defer cancel()
	v, err := s.up.Do(ctx, s.creds(g), c.key, c.args...)
	res := s.outcome(&c, v, err)
	s.respond(w, r, &res)
}

// mget answers POST /v1/mget {"keys":[...]} with {"values":[...]}, null
// for missing keys; or an MGetRequest with an MGetResponse.
func (s *Server) mget(w http.ResponseWriter, r *http.Request, g *auth.Grant) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, "POST")
		return
	}
	e := allow(g, auth.OpRead)
	if e == nil {
		e = onlyParams(r)
	}
	if e != nil {
		e.write(w)
		return
	}
	var keys []string
	switch mediaType(r) {
	case ctypeJSON:
		var body struct {
			Keys []string `json:"keys"`
		}
		e = s.decodeJSON(w, r, &body)
		keys = body.Keys
	case ctypeProto:
		var raw []byte
		if raw, e = s.readBody(w, r); e == nil {
			keys, e = s.decodeProtoKeys(raw)
		}
	default:
		e = unsupportedMedia("application/json or application/x-protobuf")
	}
	if e != nil {
		e.write(w)
		return
	}
	full, e := s.mgetKeys(g, keys)
	if e != nil {
		e.write(w)
		return
	}
	c := mgetCommand(keys, full)
	ctx, cancel := s.upstreamCtx(r)
	defer cancel()
	vals, err := s.up.MGet(ctx, s.creds(g), full)
	res := s.outcome(&c, upstream.Value{Kind: upstream.KindArray, Array: vals}, err)
	s.respond(w, r, &res)
}

// decodeJSON reads a JSON body of at most MaxBody bytes into v, refusing
// unknown fields and trailing data.
func (s *Server) decodeJSON(w http.ResponseWriter, r *http.Request, v any) *apiError {
	if !isJSON(r) {
		return &apiError{http.StatusUnsupportedMediaType, "unsupported_media_type", "the body must be application/json"}
	}
	src, e := s.openBody(w, r)
	if e != nil {
		return e
	}
	defer src.close()
	dec := json.NewDecoder(src.Reader)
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
func isJSON(r *http.Request) bool { return mediaType(r) == ctypeJSON }

// tooLarge is the answer to a body, value or message over its limit.
func tooLarge(what string, limit int64) *apiError {
	return &apiError{http.StatusRequestEntityTooLarge, "too_large", what + " is larger than " + strconv.FormatInt(limit, 10) + " bytes"}
}

// readPayload reads a stored value or a message: the raw body; with a JSON
// content type {"<field>": "...", "encoding": "utf8"|"base64"}; with a
// protobuf content type a Payload message.
func (s *Server) readPayload(w http.ResponseWriter, r *http.Request, field string) ([]byte, *apiError) {
	var val []byte
	switch mediaType(r) {
	case ctypeJSON:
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
		b, e := decodeText(field, text, enc)
		if e != nil {
			return nil, e
		}
		val = b
	case ctypeProto:
		body, e := s.readBody(w, r)
		if e != nil {
			return nil, e
		}
		b, err := pbcodec.DecodePayload(body)
		if err != nil {
			return nil, errProtoBody
		}
		val = b
	default:
		b, e := s.readBody(w, r)
		if e != nil {
			return nil, e
		}
		val = b
	}
	if e := s.checkValue(val, field); e != nil {
		return nil, e
	}
	return val, nil
}
