package main

// api.go is the JSON API and the Server-Sent Events stream the React app uses.
//
//	POST /api/login        {"name"}  -> sets the sid cookie; 429 when an IP logs in too often
//	POST /api/logout
//	GET  /api/me           -> {"name"} or 401
//	GET  /api/leaderboard  -> {"top": [...], "me": {...} | null}
//	POST /api/score        {"score"} -> {"best", "rank"}; 429 when rate limited
//	GET  /api/chat         -> newest messages first
//	POST /api/chat         {"text"}  -> the stored message; 429 when rate limited
//	GET  /api/events       -> text/event-stream of "score" and "chat" events
//	GET  /api/status       -> PING latency and server version
//
// Every POST body is capped at maxBody (413 above it). Names are not
// authenticated, so rate limits count per session and per client IP, never
// per name.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const cookieName = "sid"

var validName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,20}$`)

// API serves the JSON endpoints on top of a Store.
type API struct {
	store     *Store
	proxy     Proxy         // trust X-Forwarded-* headers (TRUST_PROXY)
	keepAlive time.Duration // SSE comment interval, keeps proxies from closing idle streams
}

// NewAPI returns the API handlers.
func NewAPI(s *Store, proxy Proxy) *API {
	return &API{store: s, proxy: proxy, keepAlive: 15 * time.Second}
}

// Handler returns the API with request bodies capped at maxBody.
func (a *API) Handler() http.Handler { return limitBody(a.Routes()) }

// Routes registers the API on a new mux.
func (a *API) Routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/login", a.login)
	mux.HandleFunc("POST /api/logout", a.logout)
	mux.HandleFunc("GET /api/me", a.me)
	mux.HandleFunc("GET /api/leaderboard", a.leaderboard)
	mux.HandleFunc("POST /api/score", a.score)
	mux.HandleFunc("GET /api/chat", a.chatHistory)
	mux.HandleFunc("POST /api/chat", a.chatPost)
	mux.HandleFunc("GET /api/events", a.events)
	mux.HandleFunc("GET /api/status", a.status)
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// serverError logs the real error and gives the browser a generic one.
func serverError(w http.ResponseWriter, err error) {
	log.Printf("error: %v", err)
	writeError(w, http.StatusInternalServerError, "server error")
}

// session is the logged-in player: the session id (cookie) and the name.
type session struct{ id, name string }

// user returns the session, or a zero session when there is no valid one.
func (a *API) user(r *http.Request) (session, error) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return session{}, nil
	}
	name, err := a.store.Session(r.Context(), c.Value)
	if errors.Is(err, ErrNoSession) {
		return session{}, nil
	}
	if err != nil {
		return session{}, err
	}
	return session{c.Value, name}, nil
}

// requireUser writes 401 and returns a zero session when not logged in.
func (a *API) requireUser(w http.ResponseWriter, r *http.Request) session {
	u, err := a.user(r)
	if err != nil {
		serverError(w, err)
		return session{}
	}
	if u.name == "" {
		writeError(w, http.StatusUnauthorized, "log in first")
	}
	return u
}

// limited counts one action against every given key and limit, and writes 429
// with Retry-After (returning true) as soon as one of them is exceeded.
func (a *API) limited(w http.ResponseWriter, r *http.Request, action string, checks ...rateCheck) bool {
	for _, c := range checks {
		ok, retry, err := a.store.Allow(r.Context(), action, c.who, c.limit)
		if err != nil {
			serverError(w, err)
			return true
		}
		if !ok {
			secs := int(math.Ceil(retry.Seconds()))
			w.Header().Set("Retry-After", fmt.Sprint(secs))
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("slow down: try again in %ds", secs))
			return true
		}
	}
	return false
}

// rateCheck is one counter for limited: a key ("sid:..." or "ip:...") and its limit.
type rateCheck struct {
	who   string
	limit Limit
}

// actionLimits are the checks for a score or chat post: the session and the
// client IP must both be under their limits, so a new name (a new session)
// does not reset anything.
func (a *API) actionLimits(r *http.Request, u session) []rateCheck {
	return []rateCheck{
		{"sid:" + u.id, a.store.SessionLimit},
		{"ip:" + a.proxy.ClientIP(r), a.store.IPLimit},
	}
}

// decode reads a JSON body into v, writing 413 or 400 (returning false) on failure.
func decode(w http.ResponseWriter, r *http.Request, v any, badMsg string) bool {
	err := json.NewDecoder(r.Body).Decode(v)
	switch {
	case tooLarge(err):
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
	case err != nil:
		writeError(w, http.StatusBadRequest, badMsg)
	default:
		return true
	}
	return false
}

func (a *API) login(w http.ResponseWriter, r *http.Request) {
	const badName = "name: 1-20 letters, digits, _ or -"
	var body struct{ Name string }
	if !decode(w, r, &body, badName) {
		return
	}
	if !validName.MatchString(body.Name) {
		writeError(w, http.StatusBadRequest, badName)
		return
	}
	if a.limited(w, r, "login", rateCheck{"ip:" + a.proxy.ClientIP(r), a.store.LoginLimit}) {
		return
	}
	id, err := a.store.CreateSession(r.Context(), body.Name)
	if err != nil {
		serverError(w, err)
		return
	}
	http.SetCookie(w, a.proxy.SessionCookie(r, id, int(a.store.SessionTTL.Seconds())))
	writeJSON(w, http.StatusOK, map[string]string{"name": body.Name})
}

func (a *API) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		a.store.DeleteSession(r.Context(), c.Value)
	}
	http.SetCookie(w, a.proxy.SessionCookie(r, "", -1))
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) me(w http.ResponseWriter, r *http.Request) {
	if u := a.requireUser(w, r); u.name != "" {
		writeJSON(w, http.StatusOK, map[string]string{"name": u.name})
	}
}

func (a *API) leaderboard(w http.ResponseWriter, r *http.Request) {
	u, _ := a.user(r)
	top, me, err := a.store.Board(r.Context(), u.name)
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Top []Entry `json:"top"`
		Me  *Entry  `json:"me"`
	}{top, me})
}

func (a *API) score(w http.ResponseWriter, r *http.Request) {
	u := a.requireUser(w, r)
	if u.name == "" {
		return
	}
	const badScore = "score: a whole number from 0 to 1000000"
	var body struct{ Score int64 }
	if !decode(w, r, &body, badScore) {
		return
	}
	if body.Score < 0 || body.Score > 1_000_000 {
		writeError(w, http.StatusBadRequest, badScore)
		return
	}
	if a.limited(w, r, "score", a.actionLimits(r, u)...) {
		return
	}
	best, rank, err := a.store.SubmitScore(r.Context(), u.name, body.Score)
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"best": best, "rank": rank})
}

func (a *API) chatHistory(w http.ResponseWriter, r *http.Request) {
	msgs, err := a.store.History(r.Context(), 50)
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, msgs)
}

func (a *API) chatPost(w http.ResponseWriter, r *http.Request) {
	u := a.requireUser(w, r)
	if u.name == "" {
		return
	}
	const badText = "text: 1-280 characters"
	var body struct{ Text string }
	if !decode(w, r, &body, badText) {
		return
	}
	body.Text = strings.TrimSpace(body.Text)
	if body.Text == "" || utf8.RuneCountInString(body.Text) > 280 {
		writeError(w, http.StatusBadRequest, badText)
		return
	}
	if a.limited(w, r, "chat", a.actionLimits(r, u)...) {
		return
	}
	m, err := a.store.PostChat(r.Context(), u.name, body.Text)
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// events streams pub/sub messages to the browser. Each connection has its own
// SUBSCRIBE, so the fan-out to every open tab is done by DistCache itself.
func (a *API) events(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ps, err := a.store.Subscribe(ctx)
	if err != nil {
		serverError(w, err)
		return
	}
	defer ps.Close()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no") // tell nginx-style proxies not to buffer
	rc := http.NewResponseController(w)
	// "ready" tells the client (and the tests) that the subscription is live.
	fmt.Fprint(w, "retry: 3000\nevent: ready\ndata: {}\n\n")
	if rc.Flush() != nil {
		return
	}

	ping := time.NewTicker(a.keepAlive)
	defer ping.Stop()
	msgs := ps.Channel()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
		case m, ok := <-msgs:
			if !ok {
				return
			}
			var e Event
			if json.Unmarshal([]byte(m.Payload), &e) != nil {
				continue
			}
			// The payload is one line of JSON, so a single data: line is enough.
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Type, m.Payload)
		}
		if rc.Flush() != nil {
			return
		}
	}
}

func (a *API) status(w http.ResponseWriter, r *http.Request) {
	st, err := a.store.Status(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}
