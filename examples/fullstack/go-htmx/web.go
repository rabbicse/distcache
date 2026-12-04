package main

// web.go is the HTML side: full pages, htmx fragments and the SSE stream.
// It calls the same Store methods as backend-go's api.go, but answers with
// HTML instead of JSON.
//
//	GET  /             the page
//	POST /login        form: name  -> sets the sid cookie, 303 to /
//	POST /logout       -> 303 to /
//	POST /score        form: score -> "note" fragment (200, 400, 401 or 429)
//	POST /chat         form: text  -> "note" fragment
//	GET  /leaderboard  "leaderboard" fragment for the viewer
//	GET  /status       "status" fragment
//	GET  /events       text/event-stream; "score" and "chat" carry HTML for sse-swap
//	GET  /static/...   htmx, the SSE extension and the stylesheet (embedded)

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
	keepAlive time.Duration
}

// NewWeb returns the UI handlers.
func NewWeb(s *Store) *Web { return &Web{store: s, keepAlive: 15 * time.Second} }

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

// user returns the logged-in name, or "" when there is no valid session.
func (h *Web) user(r *http.Request) (string, error) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return "", nil
	}
	name, err := h.store.Session(r.Context(), c.Value)
	if errors.Is(err, ErrNoSession) {
		return "", nil
	}
	return name, err
}

// requireUser writes a 401 note and returns "" when the request is not logged in.
func (h *Web) requireUser(w http.ResponseWriter, r *http.Request) string {
	name, err := h.user(r)
	if err != nil {
		serverError(w, err)
		return ""
	}
	if name == "" {
		writeNote(w, http.StatusUnauthorized, "Your session expired: reload and log in again.", true)
	}
	return name
}

// limited writes a 429 note and returns true when user is over the limit.
func (h *Web) limited(w http.ResponseWriter, r *http.Request, action, user string) bool {
	ok, retry, err := h.store.Allow(r.Context(), action, user)
	if err != nil {
		serverError(w, err)
		return true
	}
	if !ok {
		secs := int(math.Ceil(retry.Seconds()))
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeNote(w, http.StatusTooManyRequests, fmt.Sprintf("Slow down: try again in %ds.", secs), true)
		return true
	}
	return false
}

func (h *Web) board(r *http.Request, viewer string) (boardView, error) {
	top, me, err := h.store.Board(r.Context(), viewer)
	return boardView{Top: top, Me: me, Viewer: viewer}, err
}

func (h *Web) page(w http.ResponseWriter, r *http.Request) {
	name, err := h.user(r)
	if err != nil {
		serverError(w, err)
		return
	}
	board, err := h.board(r, name)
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
	render(w, "page", map[string]any{
		"User": name, "Board": board, "Messages": msgs, "Error": r.URL.Query().Get("error"),
	})
}

func (h *Web) login(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	if !validName.MatchString(name) {
		http.Redirect(w, r, "/?error=Name:+1-20+letters,+digits,+_+or+-", http.StatusSeeOther)
		return
	}
	id, err := h.store.CreateSession(r.Context(), name)
	if err != nil {
		serverError(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: id, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		MaxAge: int(h.store.SessionTTL.Seconds()),
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (h *Web) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		h.store.DeleteSession(r.Context(), c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (h *Web) score(w http.ResponseWriter, r *http.Request) {
	name := h.requireUser(w, r)
	if name == "" {
		return
	}
	score, err := strconv.ParseInt(r.FormValue("score"), 10, 64)
	if err != nil || score < 0 || score > 1_000_000 {
		writeNote(w, http.StatusBadRequest, "Score: a whole number from 0 to 1000000.", true)
		return
	}
	if h.limited(w, r, "score", name) {
		return
	}
	best, rank, err := h.store.SubmitScore(r.Context(), name, score)
	if err != nil {
		serverError(w, err)
		return
	}
	// The leaderboard itself updates through the "score" event, in every tab.
	writeNote(w, http.StatusOK, fmt.Sprintf("Your best is %d, rank #%d.", best, rank), false)
}

func (h *Web) chat(w http.ResponseWriter, r *http.Request) {
	name := h.requireUser(w, r)
	if name == "" {
		return
	}
	text := strings.TrimSpace(r.FormValue("text"))
	if text == "" || utf8.RuneCountInString(text) > 280 {
		writeNote(w, http.StatusBadRequest, "Message: 1-280 characters.", true)
		return
	}
	if h.limited(w, r, "chat", name) {
		return
	}
	if _, err := h.store.PostChat(r.Context(), name, text); err != nil {
		serverError(w, err)
		return
	}
	// The message itself arrives through the "chat" event; clear the note.
	writeNote(w, http.StatusOK, "", false)
}

func (h *Web) leaderboard(w http.ResponseWriter, r *http.Request) {
	name, _ := h.user(r)
	board, err := h.board(r, name)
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
	viewer, _ := h.user(r)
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
