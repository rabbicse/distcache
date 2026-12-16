// Compression: gzip for JSON and protobuf response bodies of at least
// CompressMin bytes when the client accepts it, and gzip-encoded request
// bodies, decompressed with a cap so that a small "zip bomb" cannot become
// a large body.
//
// BREACH: compressing a response that holds both a secret and text an
// attacker chose lets the attacker guess the secret from the compressed
// sizes. Bearer tokens never appear in a response; subscription tickets do,
// and POST /v1/tickets is never compressed. The API uses no cookies, so a
// third-party page cannot make a victim's browser send authenticated
// requests to measure. What stays possible is a response that mixes a
// secret value with text another writer of the same keys chose; operators
// who share prefixes between users can turn compression off.

package api

import (
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// gzipLevel favours speed: the bodies are made per request, and the
// gateway's CPU serves every client.
const gzipLevel = gzip.BestSpeed

// Pools of gzip state, which is large to allocate per request.
var (
	gzipWriters = sync.Pool{New: func() any {
		zw, _ := gzip.NewWriterLevel(io.Discard, gzipLevel) // the level is valid
		return zw
	}}
	gzipReaders = sync.Pool{New: func() any { return new(gzip.Reader) }}
)

// errEncoding is the answer to a request body in an encoding other than
// gzip.
var errEncoding = &apiError{http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Encoding must be gzip or identity"}

// negotiated returns w's statusWriter after working out, once per request,
// what the request asks of the response: protobuf, and whether gzip is
// accepted. It returns nil for a writer the middleware did not wrap.
func negotiated(w http.ResponseWriter) *statusWriter {
	sw, ok := w.(*statusWriter)
	if !ok {
		return nil
	}
	if !sw.negotiated {
		sw.negotiated = true
		sw.proto = strings.Contains(sw.req.Get("Accept"), ctypeProto)
		sw.gzip = sw.gzipMin > 0 && acceptsGzip(sw.req.Values("Accept-Encoding"))
	}
	return sw
}

// acceptsGzip reports whether Accept-Encoding values accept gzip: gzip
// (or x-gzip) or "*" with a q above zero, where an explicit gzip;q=0 wins
// over "*".
func acceptsGzip(values []string) bool {
	gz, star := -1.0, -1.0
	for _, v := range values {
		for part := range strings.SplitSeq(v, ",") {
			coding, params, _ := strings.Cut(part, ";")
			coding = strings.TrimSpace(coding)
			switch {
			case strings.EqualFold(coding, "gzip"), strings.EqualFold(coding, "x-gzip"):
				gz = max(gz, qValue(params))
			case coding == "*":
				star = max(star, qValue(params))
			}
		}
	}
	if gz >= 0 {
		return gz > 0
	}
	return star > 0
}

// qValue returns the q parameter of an Accept-Encoding element: 1 when
// absent, 0 when it does not parse.
func qValue(params string) float64 {
	for p := range strings.SplitSeq(params, ";") {
		name, val, ok := strings.Cut(p, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(name), "q") {
			continue
		}
		q, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
		if err != nil || !(q >= 0 && q <= 1) {
			return 0
		}
		return q
	}
	return 1
}

// writeBody writes a complete JSON or protobuf body with status, gzipped
// when the client accepts gzip and the body is at least CompressMin bytes.
func writeBody(w http.ResponseWriter, status int, ctype string, body []byte) {
	writeBodyAs(w, status, ctype, body, true)
}

// writeBodyAs is writeBody; compress false never compresses, for bodies
// that hold a secret (see BREACH above).
func writeBodyAs(w http.ResponseWriter, status int, ctype string, body []byte, compress bool) {
	sw := negotiated(w)
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Cache-Control", "no-store")
	if compress && sw != nil && sw.gzipMin > 0 {
		h.Add("Vary", "Accept-Encoding")
	}
	if !compress || sw == nil || !sw.gzip || len(body) < sw.gzipMin {
		h.Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(status)
		_, _ = w.Write(body) // a failed write means the client left
		return
	}
	h.Set("Content-Encoding", "gzip")
	w.WriteHeader(status)
	zw := gzipWriters.Get().(*gzip.Writer)
	zw.Reset(w)
	_, _ = zw.Write(body) // a failed write means the client left
	_ = zw.Close()
	zw.Reset(io.Discard) // drop the reference to w before pooling
	gzipWriters.Put(zw)
}

// body is a request body being read; close returns its pooled state.
type body struct {
	io.Reader
	zr *gzip.Reader
}

// close returns the gzip reader, if any, to the pool.
func (b *body) close() {
	if b.zr != nil {
		_ = b.zr.Close() // closing a gzip.Reader cannot fail
		gzipReaders.Put(b.zr)
	}
}

// openBody returns r's body limited to MaxBody bytes. A gzip-encoded body
// is decompressed and limited to MaxBody bytes again, so compression never
// lets a larger body in: past the cap the read fails as an over-size body
// (413), however small the compressed body was.
func (s *Server) openBody(w http.ResponseWriter, r *http.Request) (body, *apiError) {
	src := http.MaxBytesReader(w, r.Body, s.cfg.MaxBody)
	gz, e := contentEncoding(r)
	if e != nil {
		return body{}, e
	}
	if !gz {
		return body{Reader: src}, nil
	}
	zr := gzipReaders.Get().(*gzip.Reader)
	if err := zr.Reset(src); err != nil {
		gzipReaders.Put(zr)
		if isTooLarge(err) {
			return body{}, tooLarge("request body", s.cfg.MaxBody)
		}
		return body{}, badRequest("invalid gzip body")
	}
	return body{Reader: &capReader{r: zr, left: s.cfg.MaxBody, limit: s.cfg.MaxBody}, zr: zr}, nil
}

// contentEncoding reports whether the request body is gzip-encoded; any
// encoding but gzip and identity, or more than one, is refused.
func contentEncoding(r *http.Request) (bool, *apiError) {
	vals := r.Header["Content-Encoding"]
	switch len(vals) {
	case 0:
		return false, nil
	case 1:
	default:
		return false, errEncoding
	}
	switch v := strings.TrimSpace(vals[0]); {
	case v == "" || strings.EqualFold(v, "identity"):
		return false, nil
	case strings.EqualFold(v, "gzip") || strings.EqualFold(v, "x-gzip"):
		return true, nil
	}
	return false, errEncoding
}

// capReader passes on at most limit bytes of r; a byte more fails the read
// with *http.MaxBytesError, as http.MaxBytesReader does.
type capReader struct {
	r           io.Reader
	left, limit int64
	one         [1]byte
}

// Read reads from r within the cap.
func (c *capReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		// Only a byte past the cap proves the body is over it.
		n, err := c.r.Read(c.one[:])
		if n > 0 {
			return 0, &http.MaxBytesError{Limit: c.limit}
		}
		return 0, err
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	return n, err
}
