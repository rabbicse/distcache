package main

// web.go is the HTML side: full pages, htmx fragments and the SSE stream.
// It calls the same Store methods as backend-go's api.go, but answers with
// HTML instead of JSON.
//
//	GET  /             the page
//	POST /login        form: name  -> sets the sid cookie, 303 to /; 429 page when an IP logs in too often
//	POST /logout       -> 303 to /
//	POST /score        form: score -> "note" fragment (200, 400, 401 or 429)
//	POST /chat         form: text  -> "note" fragment
//	GET  /leaderboard  "leaderboard" fragment for the viewer
//	GET  /status       "status" fragment
//	GET  /events       text/event-stream; "score" and "chat" carry HTML for sse-swap
//	GET  /static/...   htmx, the SSE extension and the stylesheet (embedded)
//
// Every POST body is capped at maxBody (413 above it). Names are not
// authenticated, so rate limits count per session and per client IP, never
// per name.

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

var tmpl = template.Must(template.New("").Funcs(template.FuncMap{
	"clock": func(ms int64) string { return time.UnixMilli(ms).Format("15:04") },
}).ParseFS(templateFS, "templates/*.html"))

const cookieName = "sid"

var validName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,20}$`)

// boardView is the data for the "leaderboard" block.
type boardView struct {
	Top    []Entry
	Me     *Entry
	Viewer string
}

// note is the data for the "note" block: a one-line result under a form.
type note struct {
	Text  string
	Error bool
}

// Web serves the htmx UI on top of a Store.
type Web struct {
	store     *Store
	proxy     Proxy // trust X-Forwarded-* headers (TRUST_PROXY)
	keepAlive time.Duration
}

// NewWeb returns the UI handlers.
func NewWeb(s *Store, proxy Proxy) *Web {
	return &Web{store: s, proxy: proxy, keepAlive: 15 * time.Second}
}

// Handler returns the UI with request bodies capped at maxBody.
func (h *Web) Handler() http.Handler { return limitBody(h.Routes()) }

// Routes registers every handler on a new mux.
func (h *Web) Routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", h.page)
	mux.HandleFunc("POST /login", h.login)
	mux.HandleFunc("POST /logout", h.logout)
	mux.HandleFunc("POST /score", h.score)
	mux.HandleFunc("POST /chat", h.chat)
	mux.HandleFunc("GET /leaderboard", h.leaderboard)
	mux.HandleFunc("GET /status", h.status)
	mux.HandleFunc("GET /events", h.events)
	mux.Handle("GET /static/", http.FileServerFS(staticFS))
	return mux
}

func render(w io.Writer, name string, data any) error {
	return tmpl.ExecuteTemplate(w, name, data)
}

func serverError(w http.ResponseWriter, err error) {
	log.Printf("error: %v", err)
	http.Error(w, "server error", http.StatusInternalServerError)
}

// writeNote answers an htmx form post with a one-line fragment.
func writeNote(w http.ResponseWriter, code int, text string, isErr bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	render(w, "note", note{Text: text, Error: isErr})
}

// session is the logged-in player: the session id (cookie) and the name.
type session struct{ id, name string }

// user returns the session, or a zero session when there is no valid one.
func (h *Web) user(r *http.Request) (session, error) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return session{}, nil
	}
	name, err := h.store.Session(r.Context(), c.Value)
	if errors.Is(err, ErrNoSession) {
		return session{}, nil
	}
	if err != nil {
		return session{}, err
	}
	return session{c.Value, name}, nil
}

// requireUser writes a 401 note and returns a zero session when not logged in.
func (h *Web) requireUser(w http.ResponseWriter, r *http.Request) session {
	u, err := h.user(r)
	if err != nil {
		serverError(w, err)
		return session{}
	}
	if u.name == "" {
		writeNote(w, http.StatusUnauthorized, "Your session expired: reload and log in again.", true)
	}
	return u
}

// rateCheck is one counter for over: a key ("sid:..." or "ip:...") and its limit.
type rateCheck struct {
	who   string
	limit Limit
}

// over counts one action against every given key and limit. It returns the
// time to wait (> 0) as soon as one of them is exceeded.
func (h *Web) over(r *http.Request, action string, checks ...rateCheck) (time.Duration, error) {
	for _, c := range checks {
		ok, retry, err := h.store.Allow(r.Context(), action, c.who, c.limit)
		if err != nil || !ok {
			return max(retry, time.Millisecond), err
		}
	}
	return 0, nil
}

// limited writes a 429 note and returns true when the session or the client
// IP is over its limit. Both are checked, so a new name (a new session) does
// not reset anything.
func (h *Web) limited(w http.ResponseWriter, r *http.Request, action string, u session) bool {
	retry, err := h.over(r, action,
		rateCheck{"sid:" + u.id, h.store.SessionLimit},
		rateCheck{"ip:" + h.proxy.ClientIP(r), h.store.IPLimit})
	if err != nil {
		serverError(w, err)
		return true
	}
	if retry > 0 {
		secs := int(math.Ceil(retry.Seconds()))
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeNote(w, http.StatusTooManyRequests, fmt.Sprintf("Slow down: try again in %ds.", secs), true)
		return true
	}
	return false
}

// parseForm reads the posted form, writing 413 or 400 (returning false) on failure.
func parseForm(w http.ResponseWriter, r *http.Request) bool {
	err := r.ParseForm()
	switch {
	case tooLarge(err):
		writeNote(w, http.StatusRequestEntityTooLarge, "Request too large.", true)
	case err != nil:
		writeNote(w, http.StatusBadRequest, "Bad request.", true)
	default:
		return true
	}
	return false
}

func (h *Web) board(r *http.Request, viewer string) (boardView, error) {
	top, me, err := h.store.Board(r.Context(), viewer)
	return boardView{Top: top, Me: me, Viewer: viewer}, err
}

func (h *Web) page(w http.ResponseWriter, r *http.Request) {
	h.renderPage(w, r, http.StatusOK, r.URL.Query().Get("error"))
}

// renderPage renders the whole page with an optional error under the login form.
func (h *Web) renderPage(w http.ResponseWriter, r *http.Request, code int, errMsg string) {
	u, err := h.user(r)
	if err != nil {
		serverError(w, err)
		return
	}
	board, err := h.board(r, u.name)
	if err != nil {
		serverError(w, err)
		return
	}
	msgs, err := h.store.History(r.Context(), 50)
	if err != nil {
		serverError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	render(w, "page", map[string]any{"User": u.name, "Board": board, "Messages": msgs, "Error": errMsg})
}

func (h *Web) login(w http.ResponseWriter, r *http.Request) {
	if !parseForm(w, r) {
		return
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	if !validName.MatchString(name) {
		h.renderPage(w, r, http.StatusBadRequest, "Name: 1-20 letters, digits, _ or -")
		return
	}
	retry, err := h.over(r, "login", rateCheck{"ip:" + h.proxy.ClientIP(r), h.store.LoginLimit})
	if err != nil {
		serverError(w, err)
		return
	}
	if retry > 0 {
		secs := int(math.Ceil(retry.Seconds()))
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		h.renderPage(w, r, http.StatusTooManyRequests, fmt.Sprintf("Too many logins: try again in %ds.", secs))
		return
	}
	id, err := h.store.CreateSession(r.Context(), name)
	if err != nil {
		serverError(w, err)
		return
	}
	http.SetCookie(w, h.proxy.SessionCookie(r, id, int(h.store.SessionTTL.Seconds())))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (h *Web) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		h.store.DeleteSession(r.Context(), c.Value)
	}
	http.SetCookie(w, h.proxy.SessionCookie(r, "", -1))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (h *Web) score(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u.name == "" || !parseForm(w, r) {
		return
	}
	score, err := strconv.ParseInt(r.PostForm.Get("score"), 10, 64)
	if err != nil || score < 0 || score > 1_000_000 {
		writeNote(w, http.StatusBadRequest, "Score: a whole number from 0 to 1000000.", true)
		return
	}
	if h.limited(w, r, "score", u) {
		return
	}
	best, rank, err := h.store.SubmitScore(r.Context(), u.name, score)
	if err != nil {
		serverError(w, err)
		return
	}
	// The leaderboard itself updates through the "score" event, in every tab.
	writeNote(w, http.StatusOK, fmt.Sprintf("Your best is %d, rank #%d.", best, rank), false)
}

func (h *Web) chat(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u.name == "" || !parseForm(w, r) {
		return
	}
	text := strings.TrimSpace(r.PostForm.Get("text"))
	if text == "" || utf8.RuneCountInString(text) > 280 {
		writeNote(w, http.StatusBadRequest, "Message: 1-280 characters.", true)
		return
	}
	if h.limited(w, r, "chat", u) {
		return
	}
	if _, err := h.store.PostChat(r.Context(), u.name, text); err != nil {
		serverError(w, err)
		return
	}
	// The message itself arrives through the "chat" event; clear the note.
	writeNote(w, http.StatusOK, "", false)
}

func (h *Web) leaderboard(w http.ResponseWriter, r *http.Request) {
	u, _ := h.user(r)
	board, err := h.board(r, u.name)
	if err != nil {
		serverError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	render(w, "leaderboard", board)
}

func (h *Web) status(w http.ResponseWriter, r *http.Request) {
	st, err := h.store.Status(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	render(w, "status", st)
}

// writeEvent sends one SSE event whose data is an HTML fragment. Every line of
// the fragment needs its own "data:" prefix; the browser joins them with \n.
// A bare CR also ends a line in the SSE format, so CRLF and CR are turned into
// LF first: otherwise chat text containing "\r" could add its own "event:" and
// "data:" fields to the stream that every viewer's browser swaps in as HTML.
func writeEvent(w io.Writer, event string, html []byte) {
	fmt.Fprintf(w, "event: %s\n", event)
	frag := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(strings.TrimSpace(string(html)))
	for _, line := range strings.Split(frag, "\n") {
		fmt.Fprintf(w, "data: %s\n", line)
	}
	fmt.Fprint(w, "\n")
}

// events relays pub/sub messages to the browser as ready-to-swap HTML. Each
// connection has its own SUBSCRIBE, and renders the leaderboard for its own
// viewer, so "You are #N" stays personal while the event is shared.
func (h *Web) events(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u, _ := h.user(r)
	viewer := u.name
	ps, err := h.store.Subscribe(ctx)
	if err != nil {
		serverError(w, err)
		return
	}
	defer ps.Close()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	fmt.Fprint(w, "retry: 3000\nevent: ready\ndata: ok\n\n")
	if rc.Flush() != nil {
		return
	}

	ping := time.NewTicker(h.keepAlive)
	defer ping.Stop()
	msgs := ps.Channel()
	var buf bytes.Buffer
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
			buf.Reset()
			switch e.Type {
			case "score":
				board, err := h.board(r, viewer)
				if err != nil {
					log.Printf("events: %v", err)
					continue
				}
				render(&buf, "leaderboard", board)
			case "chat":
				render(&buf, "message", e.Message)
			default:
				continue
			}
			writeEvent(w, e.Type, buf.Bytes())
		}
		if rc.Flush() != nil {
			return
		}
	}
}
