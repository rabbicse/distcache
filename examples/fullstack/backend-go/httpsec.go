package main

// httpsec.go holds the small request-hardening helpers: body size limits,
// the client IP for rate limiting, and the session cookie flags. go-htmx has
// the same file.

import (
	"errors"
	"net"
	"net/http"
	"strings"
)

// maxBody caps every POST body. The largest legitimate one is a 280-character
// chat line, so a few KiB is plenty.
const maxBody = 4 << 10

// limitBody wraps every request body in http.MaxBytesReader, so a handler can
// never read more than maxBody bytes whatever Content-Length claims.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r)
	})
}

// tooLarge reports whether err came from reading past maxBody.
func tooLarge(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

// Proxy says whether to trust X-Forwarded-For and X-Forwarded-Proto. Turn it
// on (TRUST_PROXY=1) only behind a reverse proxy that sets both: otherwise
// any client could pick its own IP and dodge the per-IP limits.
type Proxy bool

// ClientIP is the address used for per-IP rate limits.
func (p Proxy) ClientIP(r *http.Request) string {
	if p {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			// The proxy appends the address it saw: the last entry is the one
			// it vouches for.
			parts := strings.Split(xff, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// HTTPS reports whether the browser reached us over TLS.
func (p Proxy) HTTPS(r *http.Request) bool {
	return r.TLS != nil || (bool(p) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"))
}

// SessionCookie returns the sid cookie: HttpOnly, SameSite=Lax, and Secure
// when the request came over HTTPS. maxAge < 0 deletes it; the deleting
// cookie carries the same flags so browsers match and replace it.
func (p Proxy) SessionCookie(r *http.Request, id string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: cookieName, Value: id, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: p.HTTPS(r),
	}
}
