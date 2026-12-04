package main

// api.go is the JSON API and the Server-Sent Events stream the React app uses.
//
//	POST /api/login        {"name"}  -> sets the sid cookie
//	POST /api/logout
//	GET  /api/me           -> {"name"} or 401
//	GET  /api/leaderboard  -> {"top": [...], "me": {...} | null}
//	POST /api/score        {"score"} -> {"best", "rank"}; 429 when rate limited
//	GET  /api/chat         -> newest messages first
//	POST /api/chat         {"text"}  -> the stored message; 429 when rate limited
//	GET  /api/events       -> text/event-stream of "score" and "chat" events
//	GET  /api/status       -> PING latency and server version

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
	keepAlive time.Duration // SSE comment interval, keeps proxies from closing idle streams
}

// NewAPI returns the API handlers.
func NewAPI(s *Store) *API { return &API{store: s, keepAlive: 15 * time.Second} }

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

// user returns the logged-in name, or "" when there is no valid session.
func (a *API) user(r *http.Request) (string, error) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return "", nil
	}
	name, err := a.store.Session(r.Context(), c.Value)
	if errors.Is(err, ErrNoSession) {
		return "", nil
	}
	return name, err
}

// requireUser writes 401 and returns "" when the request is not logged in.
func (a *API) requireUser(w http.ResponseWriter, r *http.Request) string {
	name, err := a.user(r)
	if err != nil {
		serverError(w, err)
		return ""
	}
	if name == "" {
		writeError(w, http.StatusUnauthorized, "log in first")
	}
	return name
}

// limited writes 429 with Retry-After and returns true when user is over the limit.
func (a *API) limited(w http.ResponseWriter, r *http.Request, action, user string) bool {
	ok, retry, err := a.store.Allow(r.Context(), action, user)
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
	return false
}

func (a *API) login(w http.ResponseWriter, r *http.Request) {
	var body struct{ Name string }
	if json.NewDecoder(r.Body).Decode(&body) != nil || !validName.MatchString(body.Name) {
		writeError(w, http.StatusBadRequest, "name: 1-20 letters, digits, _ or -")
		return
	}
	id, err := a.store.CreateSession(r.Context(), body.Name)
	if err != nil {
		serverError(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: id, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		MaxAge: int(a.store.SessionTTL.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]string{"name": body.Name})
}

func (a *API) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		a.store.DeleteSession(r.Context(), c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1})
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) me(w http.ResponseWriter, r *http.Request) {
	if name := a.requireUser(w, r); name != "" {
		writeJSON(w, http.StatusOK, map[string]string{"name": name})
	}
}

func (a *API) leaderboard(w http.ResponseWriter, r *http.Request) {
	name, _ := a.user(r)
	top, me, err := a.store.Board(r.Context(), name)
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
	name := a.requireUser(w, r)
	if name == "" {
		return
	}
	var body struct{ Score int64 }
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Score < 0 || body.Score > 1_000_000 {
		writeError(w, http.StatusBadRequest, "score: a whole number from 0 to 1000000")
		return
	}
	if a.limited(w, r, "score", name) {
		return
	}
	best, rank, err := a.store.SubmitScore(r.Context(), name, body.Score)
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
	name := a.requireUser(w, r)
	if name == "" {
		return
	}
	var body struct{ Text string }
	err := json.NewDecoder(r.Body).Decode(&body)
	body.Text = strings.TrimSpace(body.Text)
	if err != nil || body.Text == "" || utf8.RuneCountInString(body.Text) > 280 {
		writeError(w, http.StatusBadRequest, "text: 1-280 characters")
		return
	}
	if a.limited(w, r, "chat", name) {
		return
	}
	m, err := a.store.PostChat(r.Context(), name, body.Text)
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
