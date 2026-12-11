// This file implements console authentication: the login and logout
// handlers, server-side sessions, CSRF protection, per-IP login lockout and
// the janitor that expires sessions and stale lockout entries (spec §4).
//
// Login CSRF: there is no session before login, so the login POST is
// protected by (1) a pre-session token, set by GET /login as the
// SameSite=Strict HttpOnly cookie dc_login and echoed in the form, which a
// cross-site page can neither read nor make the browser send, and (2) an
// Origin check that rejects any POST whose Origin header names another host.
// Origin alone is not enough because the console's Referrer-Policy
// no-referrer makes browsers send "Origin: null" on same-origin form posts.
// A real Origin must match the expected scheme and host, taken from
// X-Forwarded-Proto / X-Forwarded-Host when the peer is a trusted proxy.
//
// Cookies: over HTTPS they carry the __Host- prefix (__Host-dc_session,
// __Host-dc_login), which forces Secure, Path=/ and no Domain so a sibling
// service on the same host cannot plant them; over HTTP plain names are used.
//
// Lockout: failures are keyed per IPv4 address or per IPv6 /64. The lock check
// and an in-flight attempt reservation happen in one critical section, so
// concurrent requests cannot exceed 5 password checks per window. In addition,
// more than 100 failures across all clients within 1 minute rejects every
// login attempt for 1 minute (logged once at warn).

package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
)

// remoteRefusal is the 403 message for a browser that is not on this machine
// while no password is set.
const remoteRefusal = "This console only answers browsers on the same machine until a password is set. Set requirepass-file or DISTCACHE_PASSWORD_FILE and log in."

// Cookie names, session lifetime and login lockout limits.
const (
	sessionCookie = "dc_session"
	loginCookie   = "dc_login"

	absoluteSessionLifetime = 12 * time.Hour

	maxLoginFailures = 5
	lockoutWindow    = 5 * time.Minute // failures counted within this window
	lockoutDuration  = 5 * time.Minute

	// maxLockoutEntries bounds the lockout map so a client spraying source
	// addresses cannot grow it without limit; the oldest entry is evicted.
	maxLockoutEntries = 10000
	// maxSessions bounds live sessions (relevant without a password, where any
	// local request creates one); the least recently seen goes.
	maxSessions = 1024

	globalFailLimit  = 100
	globalFailWindow = time.Minute
	globalLockout    = time.Minute

	janitorEvery   = time.Minute
	maxLoginBody   = 4 << 10
	maxAuditString = 64

	defaultUser = "default"
)

// session is one logged-in browser. id, csrf, user, created, passwordless,
// console and data are fixed at creation; lastSeen and reused are guarded by
// Console.authMu.
//
// A browser session owns two in-process server sessions. console runs what
// the user types in the console, so it carries the user's MULTI, WATCH and
// blocking commands. data runs every read and write of the other pages
// (keys, keyspace, dashboard memory control, Pub/Sub listing and publish),
// so an open transaction or a blocking command in the console neither breaks
// those pages nor receives their commands. Both follow selectedDB, the
// database the browser chose; see do and Console.handleKeyspaceDB.
type session struct {
	id, csrf, user string
	created        time.Time
	lastSeen       time.Time
	reused         bool // seen on a request after the one that created it
	passwordless   bool // created without login because no password was set
	// cred is the server's credential value for user at login (see
	// server.Server.Credentials); hasCred says it was recorded. The session
	// ends when the value changes.
	cred    uint64
	hasCred bool
	exTag   string // explorer key namespace tag, random per session
	ip      string // the browser's address when the session was created

	mu      sync.Mutex      // serialises console.Exec; server.Session is single-goroutine
	console *server.Session // nil when the console has no server (tests)

	dataMu sync.Mutex      // serialises data.Exec
	data   *server.Session // nil when the console has no server (tests)
	// closed is set by closeSession; withData refuses work afterwards.
	// Guarded by dataMu.
	closed bool
	// exKeys are the explorer keys this session's runs touched; guarded by dataMu.
	exKeys map[exKeyRef]struct{}
	// pgKeys are the playground keys this session's tutorial runs touched
	// (all under pg:<exTag>:); guarded by dataMu.
	pgKeys map[exKeyRef]struct{}
	// newDB opens a temporary server session for cleanup; nil without a server.
	newDB func() *server.Session
	// log is the console's logger, for data session problems no request
	// reports; nil in tests that build a bare session.
	log *slog.Logger

	// selectedDB is the database the browser chose, by a SELECT on either
	// session or the keyspace selector; data pages always run on it.
	selectedDB atomic.Int32
	// consoleDB mirrors the console session's database after each command,
	// so pages can tell when the console did not follow selectedDB.
	consoleDB atomic.Int32

	// pending holds the edit plans awaiting Confirm, oldest first in
	// pendingOrder; both are guarded by pendingMu.
	pendingMu    sync.Mutex
	pending      map[string]pendingPlan
	pendingOrder []string

	history       []string     // console history, newest first; guarded by mu
	streams       atomic.Int32 // open dashboard SSE streams on this session
	pubsubStreams atomic.Int32 // open /events/pubsub streams on this session
	serverStreams atomic.Int32 // open /events/server streams on this session
	monitorMu     sync.Mutex   // guards monitor
	monitor       *monitorRun  // the session's Monitor run; nil when none
	inMulti       bool         // an open MULTI on console; guarded by mu
	queued        int          // commands queued in that MULTI; guarded by mu
}

// lockout tracks login failures from one client IP.
type lockout struct {
	failures    int
	inflight    int // attempts reserved but not yet resolved
	windowStart time.Time
	lockedUntil time.Time
	touched     time.Time // last update, for eviction and sweeping
}

// sessionKey is the request context key of the browser session.
type sessionKey struct{}

// sessionOf returns the session attached by the auth middleware, or nil.
func sessionOf(r *http.Request) *session {
	s, _ := r.Context().Value(sessionKey{}).(*session)
	return s
}

// randomToken returns 32 bytes of crypto/rand, base64url encoded.
func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error
	return base64.RawURLEncoding.EncodeToString(b)
}

// tokenEqual compares secrets in constant time. Hashing first makes the
// comparison independent of the lengths involved.
func tokenEqual(a, b string) bool {
	ha, hb := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

// parsePrefixes converts validated web-trusted-proxy entries to prefixes.
func parsePrefixes(list []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, s := range list {
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(s)
		if err != nil {
			return nil, err
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

// inPrefixes reports whether a is a valid address inside one of ps.
func inPrefixes(a netip.Addr, ps []netip.Prefix) bool {
	if !a.IsValid() {
		return false
	}
	for _, p := range ps {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// peerAddr returns the TCP peer address of r, or the zero Addr.
func peerAddr(r *http.Request) netip.Addr {
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		return ap.Addr().Unmap()
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		if a, err := netip.ParseAddr(host); err == nil {
			return a.Unmap()
		}
	}
	return netip.Addr{}
}

// clientIP returns the address used for lockout and audit. X-Forwarded-For
// is honoured only when the peer is a trusted proxy; it is walked from the
// right, skipping further trusted hops, so a client cannot choose its own
// address by prepending entries.
func clientIP(r *http.Request, trusted []netip.Prefix) netip.Addr {
	return clientIPLog(r, trusted, nil)
}

// clientIPLog is clientIP with a logger for unparsable hops (nil: silent).
func clientIPLog(r *http.Request, trusted []netip.Prefix, log *slog.Logger) netip.Addr {
	peer := peerAddr(r)
	if !inPrefixes(peer, trusted) {
		return peer
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		a, ok := parseHop(hops[i])
		if !ok {
			if log != nil {
				log.Debug("web unparsable X-Forwarded-For hop", "hop", hops[i])
			}
			return peer // malformed chain: fall back to the proxy itself
		}
		if !inPrefixes(a, trusted) {
			return a
		}
	}
	return peer
}

// parseHop parses one X-Forwarded-For entry: ip, ip:port or [v6]:port.
func parseHop(h string) (netip.Addr, bool) {
	h = strings.TrimSpace(h)
	if a, err := netip.ParseAddr(h); err == nil {
		return a.Unmap(), true
	}
	if ap, err := netip.ParseAddrPort(h); err == nil {
		return ap.Addr().Unmap(), true
	}
	return netip.Addr{}, false
}

// lockoutKey is the lockout bucket for a: the address itself for IPv4, its
// /64 for IPv6 (a single host typically controls a whole /64).
func lockoutKey(a netip.Addr) netip.Prefix {
	if a.Is6() {
		p, _ := a.WithZone("").Prefix(64) // cannot fail for 64 <= 128
		return p
	}
	if !a.IsValid() {
		return netip.Prefix{}
	}
	return netip.PrefixFrom(a, a.BitLen())
}

// isHTTPS reports whether the browser's connection is HTTPS, directly or
// through a trusted proxy.
func (c *Console) isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !inPrefixes(peerAddr(r), c.trusted) {
		return false
	}
	proto, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	return strings.EqualFold(strings.TrimSpace(proto), "https")
}

// isLocal reports whether the browser is on this machine. The Host header
// must name this machine (see hostAllowed), which defeats DNS rebinding. A
// direct peer must be loopback and the request must carry no Forwarded or
// X-Forwarded-For header. Through a trusted proxy, the request is local only
// when an X-Forwarded-For hop resolves to a loopback address; the proxy's own
// address proves nothing, so there is no fallback to it.
func (c *Console) isLocal(r *http.Request) bool {
	if !c.hostAllowed(r.Host) {
		return false
	}
	peer := peerAddr(r)
	if inPrefixes(peer, c.trusted) {
		return len(r.Header.Values("Forwarded")) == 0 && forwardedLoopback(r, c.trusted)
	}
	if len(r.Header.Values("Forwarded")) > 0 || len(r.Header.Values("X-Forwarded-For")) > 0 {
		return false
	}
	return peer.IsLoopback()
}

// hostAllowed reports whether a Host header names this machine: localhost, a
// loopback IP literal, or a name in web-tls-hosts (case-insensitive). Without
// the check a page on another domain could rebind its name to 127.0.0.1 and
// act as a same-machine browser.
func (c *Console) hostAllowed(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return a.Unmap().IsLoopback()
	}
	for _, n := range c.cfg.WebTLSHosts {
		if strings.EqualFold(host, n) {
			return true
		}
	}
	return false
}

// forwardedLoopback walks X-Forwarded-For from the right, skipping trusted
// hops, and reports whether the first untrusted hop is a loopback address. An
// absent chain, an unparsable hop or a chain of only trusted hops is false.
func forwardedLoopback(r *http.Request, trusted []netip.Prefix) bool {
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		a, ok := parseHop(hops[i])
		if !ok {
			return false
		}
		if !inPrefixes(a, trusted) {
			return a.IsLoopback()
		}
	}
	return false
}

// cookieName returns base with the __Host- prefix when the request is HTTPS.
func (c *Console) cookieName(r *http.Request, base string) string {
	if c.isHTTPS(r) {
		return "__Host-" + base
	}
	return base
}

// cookie returns the request's cookie named base, under the name
// cookieName gives it for this request.
func (c *Console) cookie(r *http.Request, base string) (*http.Cookie, error) {
	return r.Cookie(c.cookieName(r, base))
}

// setCookie sets the HttpOnly, SameSite=Strict cookie named base, Secure
// over HTTPS, with the given value and max age.
func (c *Console) setCookie(w http.ResponseWriter, r *http.Request, base, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: c.cookieName(r, base), Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: c.isHTTPS(r), SameSite: http.SameSiteStrictMode,
	})
}

// newSession creates and stores a browser session with its console and data
// server sessions. When the cap is reached it evicts one session, preferring
// sessions that were never reused (see evictionVictimLocked).
func (c *Console) newSession(user string, passwordless bool, ip string) *session {
	return c.newSessionCred(user, passwordless, ip, 0, false)
}

// newSessionCred is newSession for a login: cred is the user's credential
// value read before the password was checked, so a change that races the
// login ends the new session too.
func (c *Console) newSessionCred(user string, passwordless bool, ip string, cred uint64, hasCred bool) *session {
	now := c.now()
	s := &session{id: randomToken(), csrf: randomToken(), user: user, created: now, lastSeen: now, passwordless: passwordless, ip: ip, log: c.log,
		cred: cred, hasCred: hasCred}
	if c.srv != nil {
		s.newDB = func() *server.Session { return c.newHiddenSessionAs(user) }
		s.console, s.data = c.newServerSession(user, false), c.newServerSession(user, true)
	}
	var evicted *session
	c.authMu.Lock()
	if len(c.sessions) >= maxSessions {
		evicted = c.evictionVictimLocked()
		delete(c.sessions, evicted.id)
	}
	s.exTag = c.freeExploreTagLocked(evicted)
	c.sessions[s.id] = s
	c.authMu.Unlock()
	closeSession(evicted)
	return s
}

// freeExploreTagLocked draws an explorer tag that no live session holds, nor
// the session being evicted (its keys are unlinked after this returns, which
// must not hit the new session's keys). Caller holds authMu.
func (c *Console) freeExploreTagLocked(evicted *session) string {
	for {
		tag := exploreTagFn()
		if evicted != nil && evicted.exTag == tag {
			continue
		}
		clash := false
		for _, o := range c.sessions {
			if o.exTag == tag {
				clash = true
				break
			}
		}
		if !clash {
			return tag
		}
	}
}

// newServerSession opens an in-process server session for a browser session.
// RESP3 lets the console show maps, doubles and booleans natively. A HELLO
// failure only degrades display to RESP2 shapes, so it is not fatal. A hidden
// session stays out of MONITOR from its first command; the Console page's
// session is the one that is not hidden, as its commands are the user's own.
// It runs as user, the ACL user the browser logged in as.
func (c *Console) newServerSession(user string, hidden bool) *server.Session {
	db := c.srv.NewSessionAs(user)
	db.SetMonitorHidden(hidden)
	if _, err := db.Exec("HELLO", "3"); err != nil {
		c.log.Warn("web session HELLO 3", "err", err)
	}
	return db
}

// newHiddenSession opens a plain server session that MONITOR never shows, as
// the default user, for the console's own samplers.
func (c *Console) newHiddenSession() *server.Session { return c.newHiddenSessionAs(defaultUser) }

// newHiddenSessionAs opens a plain server session that MONITOR never shows,
// as the ACL user a browser session logged in as, for that session's
// streams and short-lived reads.
func (c *Console) newHiddenSessionAs(user string) *server.Session {
	db := c.srv.NewSessionAs(user)
	db.SetMonitorHidden(true)
	return db
}

// showInMonitor runs fn with d visible to MONITOR, then hides d again. It is
// for the commands a person asked for (an edit, a publish), not for the reads
// the console makes around them. The caller owns d, as with any session use.
func showInMonitor(d *server.Session, fn func() error) error {
	d.SetMonitorHidden(false)
	defer d.SetMonitorHidden(true)
	return fn()
}

// evictionVictimLocked picks the session to drop when the cap is reached: the
// least recently seen session that was never reused, or, when every session
// was reused, the least recently seen of all. A burst of fresh one-request
// sessions therefore cannot push out a browser that is in use. Caller holds
// authMu and the map is not empty.
func (c *Console) evictionVictimLocked() *session {
	var victim *session
	for _, o := range c.sessions {
		switch {
		case victim == nil:
			victim = o
		case victim.reused && !o.reused:
			victim = o
		case victim.reused == o.reused && o.lastSeen.Before(victim.lastSeen):
			victim = o
		}
	}
	return victim
}

// closeSession releases the session's server sessions. Close may run while
// another goroutine is inside Exec; server.Session allows that.
func closeSession(s *session) {
	if s == nil {
		return
	}
	s.clearPending()
	if s.console != nil {
		s.console.Close()
	}
	if s.data != nil {
		// Close first so an Exec blocked on the data session is interrupted
		// and releases dataMu, then unlink through a temporary session.
		s.data.Close()
		s.dataMu.Lock()
		s.closed = true
		if s.newDB != nil && (len(s.exKeys) > 0 || len(s.pgKeys) > 0) {
			tmp := s.newDB()
			unlinkTracked(s, tmp)
			unlinkPlayground(s, tmp, "")
			tmp.Close()
		}
		s.dataMu.Unlock()
	}
}

// expired reports whether s ran past its idle timeout or absolute lifetime.
func (c *Console) expired(s *session, now time.Time) bool {
	return now.Sub(s.lastSeen) > c.cfg.WebSessionTimeout || now.Sub(s.created) > absoluteSessionLifetime
}

// ended reports whether s may no longer be used: it expired, it is a
// passwordless session and a password has been set since (spec section 5.1:
// those sessions are ended when a password appears; turning the default
// user off counts too), its user was deleted or lost a channel it was
// subscribed to, which closes a network connection of that user, or its
// user's passwords or on/off state changed since the login.
func (c *Console) ended(s *session, now time.Time) bool {
	return c.expired(s, now) || (s.passwordless && c.authRequired()) || s.revoked() || c.credChanged(s)
}

// credChanged reports whether the passwords or on/off state of the user s
// logged in as changed since, or the user is gone: a stolen session cookie
// must not outlive a password rotation or ACL SETUSER off.
func (c *Console) credChanged(s *session) bool {
	if !s.hasCred || c.srv == nil {
		return false
	}
	gen, ok := c.srv.Credentials(s.user)
	return !ok || gen != s.cred
}

// authRequired reports whether logging in is needed: the server's default
// user is off or has a password (requirepass sets it). A console without a
// server (tests) looks at requirepass.
func (c *Console) authRequired() bool {
	if c.srv != nil {
		return c.srv.AuthRequired()
	}
	return c.cfg.RequirePass() != ""
}

// revoked reports whether one of the session's server sessions lost its
// user (see server.Session.Revoked).
func (s *session) revoked() bool {
	return (s.console != nil && s.console.Revoked()) || (s.data != nil && s.data.Revoked())
}

// sessionByID returns the live session with id, refreshing its idle timer
// and marking it reused, or nil when absent or ended (an ended session is
// deleted).
func (c *Console) sessionByID(id string) *session { return c.lookupSession(id, true) }

// lookupSession is sessionByID with a choice: touch false leaves the idle
// timer and the reused mark alone, for requests that are not user activity.
func (c *Console) lookupSession(id string, touch bool) *session {
	now := c.now()
	c.authMu.Lock()
	s := c.sessions[id]
	if s != nil && c.ended(s, now) {
		delete(c.sessions, id)
		c.authMu.Unlock()
		closeSession(s)
		return nil
	}
	if s != nil && touch {
		s.lastSeen, s.reused = now, true
	}
	c.authMu.Unlock()
	return s
}

// sessionFrom returns the request's session, or nil when absent or expired.
// Only a request that is user activity refreshes the idle timer; a passive
// one (see passiveRoute) does not.
func (c *Console) sessionFrom(r *http.Request) *session {
	ck, err := c.cookie(r, sessionCookie)
	if err != nil || ck.Value == "" {
		return nil
	}
	return c.lookupSession(ck.Value, !c.isPassive(r))
}

// passiveRoute registers a handler for a background poll the page makes by
// itself. Such a request is authenticated and checked like any other but does
// not count as activity, so an idle tab cannot keep its session alive; once
// the session has ended it is answered like any expired request, and with no
// session it never mints one.
func (c *Console) passiveRoute(pattern string, h http.HandlerFunc) {
	c.passive[pattern] = true
	c.mux.HandleFunc(pattern, h)
}

// isPassive reports whether r is routed to a passiveRoute handler.
func (c *Console) isPassive(r *http.Request) bool {
	_, pattern := c.mux.Handler(r)
	return c.passive[pattern]
}

// deleteSession removes the session id and closes its server sessions.
func (c *Console) deleteSession(id string) {
	c.authMu.Lock()
	s := c.sessions[id]
	delete(c.sessions, id)
	c.authMu.Unlock()
	closeSession(s)
}

// requireAuth is the session/CSRF middleware. /static/ passes through. A
// request another site made the browser send is refused before anything else
// (see fromOtherSite). With a password set, /login passes through and
// everything else needs a session from login; a passwordless session dies
// when a password appears. Without a password, browsers on this machine get
// an automatic passwordless session (except for a path that does not exist)
// and everyone else the 403 page (see isLocal). Every state-changing method
// needs the session's CSRF token.
func (c *Console) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/static/") {
			next.ServeHTTP(w, r)
			return
		}
		if fromOtherSite(r) {
			c.refuseOtherSite(w, r)
			return
		}
		s := c.sessionFrom(r)
		if c.authRequired() {
			if s != nil && s.passwordless {
				// A password was set after this session was issued.
				c.deleteSession(s.id)
				s = nil
			}
			if r.URL.Path == "/login" {
				next.ServeHTTP(w, r)
				return
			}
		} else {
			if !c.isLocal(r) {
				c.renderError(w, http.StatusForbidden, remoteRefusal)
				return
			}
			if r.URL.Path == "/login" {
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
			if s == nil {
				if c.isPassive(r) {
					c.refuseUnauthenticated(w, r) // a poll must not mint a session
					return
				}
				if c.unrouted(r) {
					c.notFound(w, r) // a stray path must not mint a session
					return
				}
				s = c.newSession(defaultUser, true, clientIP(r, c.trusted).String())
				c.setCookie(w, r, sessionCookie, s.id, 0)
			}
		}
		if s == nil {
			c.refuseUnauthenticated(w, r)
			return
		}
		if !safeMethod(r.Method) {
			tok := r.Header.Get("X-CSRF-Token")
			if tok == "" {
				r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
				tok = r.PostFormValue("csrf")
			}
			if tok == "" || !tokenEqual(tok, s.csrf) {
				c.renderError(w, http.StatusForbidden, "Invalid or missing CSRF token")
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, s)))
	})
}

// refuseUnauthenticated sends a request without a session to the login page:
// an htmx request through HX-Redirect (which also ends its polling), anything
// else by redirect.
func (c *Console) refuseUnauthenticated(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", "/login")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// fromOtherSite reports whether the browser marked r as made on behalf of
// another site (Sec-Fetch-Site cross-site or same-site): an image, form or
// link on some other page, or on another port of this host. Such requests
// never create a session and never run commands, so a hostile page can
// neither evict the operator's session by minting new ones nor load the
// server through the console. same-origin, none (typed address, bookmark)
// and an absent header (older browsers, curl) are served as usual.
func fromOtherSite(r *http.Request) bool {
	switch strings.ToLower(r.Header.Get("Sec-Fetch-Site")) {
	case "cross-site", "same-site":
		return true
	}
	return false
}

// refuseOtherSite answers a request from another site. A top-level navigation
// (someone followed a link) gets a static page with a same-origin link to the
// console; anything else an empty 403.
func (c *Console) refuseOtherSite(w http.ResponseWriter, r *http.Request) {
	dest := r.Header.Get("Sec-Fetch-Dest")
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Mode"), "navigate") && (dest == "" || strings.EqualFold(dest, "document")) {
		c.render(w, http.StatusOK, "othersite.html", page{Title: "Open the DistCache console", Insecure: c.insecure()})
		return
	}
	w.WriteHeader(http.StatusForbidden)
}

// unrouted reports whether r matches no console route, so the mux would
// answer it with the 404 page.
func (c *Console) unrouted(r *http.Request) bool {
	_, pattern := c.mux.Handler(r)
	return pattern == "/"
}

// safeMethod reports whether m is a method that must not change state, so it
// needs no CSRF token.
func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// sameOrigin reports whether an Origin header, if present and not "null",
// matches the scheme and host the browser addressed. Behind a trusted proxy
// those come from X-Forwarded-Proto and X-Forwarded-Host.
func (c *Console) sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" || o == "null" {
		return true
	}
	u, err := url.Parse(o)
	if err != nil {
		return false
	}
	scheme, host := "http", r.Host
	if c.isHTTPS(r) {
		scheme = "https"
	}
	if inPrefixes(peerAddr(r), c.trusted) {
		if fh, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Host"), ","); strings.TrimSpace(fh) != "" {
			host = strings.TrimSpace(fh)
		}
	}
	return strings.EqualFold(u.Scheme, scheme) && strings.EqualFold(u.Host, host)
}

// loginPage renders the login form, issuing a fresh pre-session token.
func (c *Console) loginPage(w http.ResponseWriter, r *http.Request, status int, msg string) {
	tok := randomToken()
	c.setCookie(w, r, loginCookie, tok, int(lockoutWindow/time.Second)*2)
	c.render(w, status, "login.html", page{Title: "Sign in", Active: "login", Insecure: c.insecure(), CSRF: tok, Message: msg})
}

// handleLoginGet renders the login form.
func (c *Console) handleLoginGet(w http.ResponseWriter, r *http.Request) {
	// A passwordless session is void once a password is set, so it must not
	// bounce the browser away from the login form.
	if s := c.sessionFrom(r); s != nil && !s.passwordless {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	c.loginPage(w, r, http.StatusOK, "")
}

// handleLoginPost checks the login form and, on success, starts a session.
func (c *Console) handleLoginPost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBody)
	lc, err := c.cookie(r, loginCookie)
	if !c.sameOrigin(r) || err != nil || lc.Value == "" || !tokenEqual(lc.Value, r.PostFormValue("csrf")) {
		c.renderError(w, http.StatusForbidden, "Login form expired or cross-site request; reload and try again")
		return
	}
	ip := clientIPLog(r, c.trusted, c.log)
	user := r.PostFormValue("username")
	if user == "" {
		user = defaultUser
	}
	auditUser := user
	if len(auditUser) > maxAuditString {
		auditUser = auditUser[:maxAuditString]
	}
	if !c.reserveAttempt(ip) {
		c.log.Info("web login fail", "user", auditUser, "ip", ip.String(), "reason", "locked out")
		c.loginPage(w, r, http.StatusTooManyRequests, "Too many failed attempts; try again later")
		return
	}
	// The credentials are read before the check, so a change in between
	// ends the session. A user that does not exist yet records 0, which no
	// live user's credentials equal, so a login racing the user's creation
	// gets a session that ends at once instead of one that never does.
	var cred uint64
	hasCred := c.srv != nil
	if hasCred {
		cred, _ = c.srv.Credentials(user)
	}
	ok := c.checkPass(user, r.PostFormValue("password"))
	c.finishAttempt(ip, ok)
	if !ok {
		c.log.Info("web login fail", "user", auditUser, "ip", ip.String())
		c.loginPage(w, r, http.StatusUnauthorized, "Invalid credentials")
		return
	}
	// Never reuse a pre-existing session ID (fixation).
	if ck, err := c.cookie(r, sessionCookie); err == nil {
		c.deleteSession(ck.Value)
	}
	s := c.newSessionCred(user, false, ip.String(), cred, hasCred)
	c.setCookie(w, r, sessionCookie, s.id, 0)
	c.setCookie(w, r, loginCookie, "", -1)
	c.log.Info("web login ok", "user", auditUser, "ip", ip.String())
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// checkPassword checks a login against the server's ACL users with the same
// checks as AUTH: an enabled user and one of its passwords (or nopass). It
// never matches while no login is needed, since then login is not offered.
// A console without a server (tests) accepts only the default user's
// requirepass.
func (c *Console) checkPassword(user, pass string) bool {
	if c.srv != nil {
		return c.srv.CheckCredentials(user, pass) && c.authRequired()
	}
	want := c.cfg.RequirePass()
	ok := tokenEqual(pass, want)
	return ok && want != "" && user == defaultUser
}

// handleLogout ends the browser's session and returns to the login page.
func (c *Console) handleLogout(w http.ResponseWriter, r *http.Request) {
	if s := sessionOf(r); s != nil {
		c.deleteSession(s.id)
	}
	c.setCookie(w, r, sessionCookie, "", -1)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// reserveAttempt checks the global and per-client locks and, if neither
// applies, reserves an in-flight attempt that counts toward the per-client
// limit until finishAttempt resolves it. Check and reservation share one
// critical section so concurrent requests cannot exceed the limit.
func (c *Console) reserveAttempt(ip netip.Addr) bool {
	now := c.now()
	c.authMu.Lock()
	defer c.authMu.Unlock()
	if now.Before(c.globalLockedUntil) {
		return false
	}
	l := c.lockoutLocked(lockoutKey(ip), now)
	if now.Before(l.lockedUntil) || l.failures+l.inflight >= maxLoginFailures {
		return false
	}
	l.inflight++
	l.touched = now
	return true
}

// finishAttempt resolves a reserved attempt: success clears the client's
// entry, failure records it.
func (c *Console) finishAttempt(ip netip.Addr, ok bool) {
	key := lockoutKey(ip)
	c.authMu.Lock()
	defer c.authMu.Unlock()
	if ok {
		delete(c.lockouts, key)
		return
	}
	if l := c.lockouts[key]; l != nil && l.inflight > 0 {
		l.inflight--
	}
	c.recordFailureLocked(ip)
}

// lockoutLocked returns the entry for key, creating it (and evicting when
// full) as needed and resetting an expired failure window. Caller holds authMu.
func (c *Console) lockoutLocked(key netip.Prefix, now time.Time) *lockout {
	l := c.lockouts[key]
	if l == nil {
		if len(c.lockouts) >= maxLockoutEntries {
			c.evictOldestLockoutLocked()
		}
		l = &lockout{windowStart: now, touched: now}
		c.lockouts[key] = l
	}
	if now.Sub(l.windowStart) > lockoutWindow {
		l.failures, l.windowStart = 0, now
	}
	return l
}

// recordFailureLocked counts a failed login from ip, per client and
// globally. Caller holds authMu.
func (c *Console) recordFailureLocked(ip netip.Addr) {
	now := c.now()
	l := c.lockoutLocked(lockoutKey(ip), now)
	l.failures++
	l.touched = now
	if l.failures >= maxLoginFailures {
		l.lockedUntil = now.Add(lockoutDuration)
		l.failures, l.windowStart = 0, now
	}
	if now.Sub(c.globalWindowStart) > globalFailWindow {
		c.globalFailures, c.globalWindowStart = 0, now
	}
	c.globalFailures++
	if c.globalFailures > globalFailLimit && !now.Before(c.globalLockedUntil) {
		c.globalLockedUntil = now.Add(globalLockout)
		c.globalFailures, c.globalWindowStart = 0, now
		c.log.Warn("web login globally locked: too many failed logins", "failures", globalFailLimit+1, "window", globalFailWindow.String(), "duration", globalLockout.String())
	}
}

// evictOldestLockoutLocked drops the least recently updated entry, preferring
// entries that are not currently locked. Caller holds authMu.
func (c *Console) evictOldestLockoutLocked() {
	now := c.now()
	var victim netip.Prefix
	var vl *lockout
	for ip, l := range c.lockouts {
		locked := now.Before(l.lockedUntil)
		if vl == nil {
			victim, vl = ip, l
			continue
		}
		vlocked := now.Before(vl.lockedUntil)
		if (vlocked && !locked) || (vlocked == locked && l.touched.Before(vl.touched)) {
			victim, vl = ip, l
		}
	}
	delete(c.lockouts, victim)
}

// sweep deletes ended sessions and lockout entries that no longer matter.
func (c *Console) sweep() {
	now := c.now()
	var dead []*session
	c.authMu.Lock()
	for id, s := range c.sessions {
		if c.ended(s, now) {
			delete(c.sessions, id)
			dead = append(dead, s)
		}
	}
	for ip, l := range c.lockouts {
		if l.inflight == 0 && !now.Before(l.lockedUntil) && now.Sub(l.windowStart) > lockoutWindow {
			delete(c.lockouts, ip)
		}
	}
	c.authMu.Unlock()
	for _, s := range dead {
		closeSession(s)
	}
}

// janitor runs sweep every minute until done is closed. Owned by Start/Close.
func (c *Console) janitor(done <-chan struct{}) {
	t := time.NewTicker(janitorEvery)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			c.sweep()
		}
	}
}

// closeAllSessions drops every session; used by Close.
func (c *Console) closeAllSessions() {
	c.authMu.Lock()
	all := c.sessions
	c.sessions = make(map[string]*session)
	c.authMu.Unlock()
	for _, s := range all {
		closeSession(s)
	}
}

// hxHeaders returns the hx-headers JSON that makes htmx send the CSRF token.
func hxHeaders(csrf string) string {
	b, _ := json.Marshal(map[string]string{"X-CSRF-Token": csrf}) // cannot fail for a string map
	return string(b)
}
