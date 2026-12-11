// Playground page: guided tutorials whose steps run with one click. The
// request names only a tutorial and a step; the commands come from the
// tutorials table, never from the browser. Every key and channel a tutorial
// uses lives under pg:<tag>:<tutorial>:, where <tag> is the browser
// session's explorer tag, and every line is checked against that prefix
// before anything runs (the explorer's guard, applied to another prefix).
// Runs use the session's data session, so they carry the logged-in user's
// ACL permissions; a permission error or a read-only replica stops the run
// with a plain message.

package web

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
)

const (
	// pgKeyTTLms is the expiry given to playground keys that have none, so
	// keys left behind by a crashed console still go away.
	pgKeyTTLms = 3600000
	// pgListenWait is how long a Pub/Sub step waits for its message.
	pgListenWait = 500 * time.Millisecond
	// pgMaxBlockSeconds caps the timeout of blocking tutorial commands.
	pgMaxBlockSeconds = 1
	// pgMaxForm caps a Playground POST body; it carries only ids.
	pgMaxForm = 4 << 10
)

// pgPlaceholderRE matches a whole-argument $name placeholder of a tutorial
// line; unlike the explorer's, ':' is allowed so keys read like user:42.
var pgPlaceholderRE = regexp.MustCompile(`^\$[a-z][a-z0-9_:]*$`)

// pgKeyless lists the commands without key arguments a tutorial may run.
var pgKeyless = map[string]bool{"MULTI": true, "EXEC": true, "DISCARD": true, "UNWATCH": true, "PUBLISH": true, "PING": true}

var (
	// errOutsidePlayground refuses a line that names a key or channel
	// outside the tutorial's prefix.
	errOutsidePlayground = errors.New("The playground only uses its own keys (pg:<tag>:…). Use the Console for other keys.")
	// errPlaygroundReplica refuses runs on a read-only replica.
	errPlaygroundReplica = errors.New("This server is a read-only replica, so the playground cannot write here. Try the tutorials on the primary.")
)

// pgPrefix is the key and channel prefix of tutorial id for session tag.
func pgPrefix(tag, id string) string { return "pg:" + tag + ":" + id + ":" }

// pgArgs expands a tutorial line into the command it runs.
func pgArgs(line, prefix string) ([]string, error) {
	a, err := parseCommandLine(line)
	if err != nil {
		return nil, err
	}
	if len(a) == 0 {
		return nil, errors.New("empty command")
	}
	return namespaceArgs(a, prefix, pgPlaceholderRE), nil
}

// vetPlayground checks one expanded tutorial line against prefix and
// returns the keys it touches. It applies the explorer's rules (deny list,
// short blocking timeouts, SORT patterns, every key inside the prefix) and
// adds two: a command without keys must be on the pgKeyless list, and
// channels of PUBLISH and of a listening SUBSCRIBE (sub) must be inside the
// prefix too. Keys come from the server's command table, so the check needs
// no permission beyond the command itself.
func (c *Console) vetPlayground(args []string, prefix string, sub bool) ([]string, error) {
	name := strings.ToUpper(args[0])
	if sub {
		if name != "SUBSCRIBE" || len(args) < 2 {
			return nil, errors.New("a listening line must be SUBSCRIBE with channels")
		}
		for _, ch := range args[1:] {
			if !strings.HasPrefix(ch, prefix) {
				return nil, errOutsidePlayground
			}
		}
		return nil, nil
	}
	if c.srv == nil || c.srv.CommandName(args[0]) == "" {
		return nil, fmt.Errorf("This server has no %s command, so this step cannot run.", name)
	}
	if timeout, ok := timeoutSeconds[name]; ok {
		if t, known := timeout(args); known && (t <= 0 || t > pgMaxBlockSeconds) {
			return nil, errBlockingTimeout
		}
	}
	if reason, bad := denyReason(args); bad {
		return nil, fmt.Errorf("The playground cannot run %s: %s", name, reason)
	}
	if err := sortPatternsWithin(args, prefix); err != nil {
		return nil, errOutsidePlayground
	}
	if (name == "PUBLISH" || name == "SPUBLISH") && (len(args) < 2 || !strings.HasPrefix(args[1], prefix)) {
		return nil, errOutsidePlayground
	}
	pos := c.srv.KeyPositions(args)
	if len(pos) == 0 && !pgKeyless[name] {
		return nil, fmt.Errorf("The playground does not run %s.", name)
	}
	keys := make([]string, 0, len(pos))
	for _, p := range pos {
		if p >= len(args) || !strings.HasPrefix(args[p], prefix) {
			return nil, errOutsidePlayground
		}
		keys = append(keys, args[p])
	}
	return keys, nil
}

// pgLineResult is the outcome of one tutorial line, or (Note set) of the
// message a listening client received.
type pgLineResult struct {
	Line  string
	Note  string
	Other bool
	Reply replyView
}

// pgStepResult is the outcome of one step.
type pgStepResult struct {
	// Index is the step's position in the tutorial, from 0.
	Index int
	Lines []pgLineResult
	Then  string
	// Refusal explains why the step stopped (no permission, replica).
	Refusal string
	// ResultID is the element id of the step's result area.
	ResultID string
}

// pgResultID is the element id of a step's result area.
func pgResultID(id string, i int) string { return "pg-r-" + id + "-" + strconv.Itoa(i) }

// pgRefusalFor turns an error reply that means "not allowed here" into a
// plain message, or returns "" for an ordinary error reply.
func pgRefusalFor(user, msg string) string {
	switch {
	case strings.HasPrefix(msg, "NOPERM"):
		return fmt.Sprintf("Your user %s is not allowed to run this step (%s). Ask an administrator to grant the permission, or log in as a user that has it.", user, msg)
	case strings.HasPrefix(msg, "READONLY"):
		return errPlaygroundReplica.Error()
	}
	return ""
}

// pgPrepared is a tutorial line expanded and checked, ready to run.
type pgPrepared struct {
	args []string
	line pgLine
}

// runPlayground runs steps of t for s, in order. With fresh set it first
// removes the tutorial's keys, so "Run all" always starts clean. Every line
// of every requested step is checked before anything runs; a refusal there
// is returned as the error. A permission error or a replica stops the run
// with Refusal set on the step that hit it.
func (c *Console) runPlayground(s *session, t *tutorial, steps []int, fresh bool) ([]pgStepResult, error) {
	prefix := pgPrefix(s.exTag, t.ID)
	var out []pgStepResult
	err := s.withData(func(db *server.Session) error {
		if v, err := db.Exec("ROLE"); err == nil && len(v.Elems) > 0 && string(v.Elems[0].Str) == "slave" {
			return errPlaygroundReplica
		}
		plan := make([][]pgPrepared, len(steps))
		var tracked []exKeyRef
		for si, i := range steps {
			if i < 0 || i >= len(t.Steps) {
				return errors.New("unknown step")
			}
			for _, l := range t.Steps[i].Lines {
				args, err := pgArgs(l.Line, prefix)
				if err != nil {
					return err
				}
				keys, err := c.vetPlayground(args, prefix, l.Sub)
				if err != nil {
					return err
				}
				for _, k := range keys {
					tracked = append(tracked, exKeyRef{db.DB(), k})
				}
				plan[si] = append(plan[si], pgPrepared{args, l})
			}
		}
		if fresh {
			unlinkPlayground(s, db, prefix)
		}
		if s.pgKeys == nil {
			s.pgKeys = map[exKeyRef]struct{}{}
		}
		for _, r := range tracked {
			s.pgKeys[r] = struct{}{}
		}
		start := db.DB()
		defer func() {
			_, _ = db.Exec("DISCARD")
			_, _ = db.Exec("UNWATCH")
			expirePlayground(db, s.pgKeys, prefix, start)
		}()
		for si, i := range steps {
			res := pgStepResult{Index: i, Then: t.Steps[i].Then, ResultID: pgResultID(t.ID, i)}
			c.runPlaygroundStep(s, db, plan[si], &res)
			out = append(out, res)
			if res.Refusal != "" {
				break
			}
		}
		return nil
	})
	return out, err
}

// runPlaygroundStep runs one step's prepared lines on db, a second client
// for Other lines and a listening client for a Sub line, and records the
// replies in res.
func (c *Console) runPlaygroundStep(s *session, db *server.Session, lines []pgPrepared, res *pgStepResult) {
	_, _ = db.Exec("DISCARD")
	_, _ = db.Exec("UNWATCH")
	defer func() {
		_, _ = db.Exec("DISCARD")
		_, _ = db.Exec("UNWATCH")
	}()
	var listener *server.Session
	defer func() {
		if listener != nil {
			listener.Close()
		}
	}()
	for _, p := range lines {
		lr := pgLineResult{Line: quoteLine(p.args), Other: p.line.Other || p.line.Sub}
		runner := db
		switch {
		case p.line.Sub:
			if listener == nil {
				listener = c.newServerSession(s.user, true)
				selectDB(listener, db.DB())
			}
			runner = listener
		case p.line.Other:
			runner = c.newServerSession(s.user, true)
			selectDB(runner, db.DB())
		}
		v, err := runner.Exec(p.args...)
		if p.line.Other && !p.line.Sub {
			runner.Close()
		}
		if err != nil {
			lr.Reply = replyView{Kind: "error", Text: "the command could not run: " + err.Error()}
			res.Lines = append(res.Lines, lr)
			res.Refusal = "The step stopped because a command could not run."
			return
		}
		lr.Reply = viewOf(v)
		res.Lines = append(res.Lines, lr)
		if msg := replyError(v.Type, v.Str); msg != "" {
			if r := pgRefusalFor(s.user, msg); r != "" {
				res.Refusal = r
				return
			}
		}
	}
	if listener != nil {
		deadline := time.Now().Add(pgListenWait)
		for time.Now().Before(deadline) {
			v, err := listener.ReadPush(time.Until(deadline))
			if err != nil {
				break
			}
			if isMessagePush(v) {
				res.Lines = append(res.Lines, pgLineResult{Note: "The second client received:", Other: true, Reply: viewOf(v)})
				return
			}
		}
		res.Lines = append(res.Lines, pgLineResult{Note: "The second client received nothing within half a second.", Other: true, Reply: nilView()})
	}
}

// expirePlayground gives every tracked key under prefix that has no expiry
// the playground lifetime (PEXPIRE NX leaves an expiry a step set alone).
func expirePlayground(db *server.Session, refs map[exKeyRef]struct{}, prefix string, restore int) {
	for r := range refs {
		if !strings.HasPrefix(r.Key, prefix) {
			continue
		}
		selectDB(db, r.DB)
		_, _ = db.Exec("PEXPIRE", r.Key, strconv.Itoa(pgKeyTTLms), "NX")
	}
	selectDB(db, restore)
}

// unlinkPlayground unlinks and forgets the tracked playground keys of s
// under prefix ("" for all of them) and returns how many existed. The caller
// holds s.dataMu and passes the data session.
func unlinkPlayground(s *session, db *server.Session, prefix string) int {
	var refs []exKeyRef
	for r := range s.pgKeys {
		if strings.HasPrefix(r.Key, prefix) {
			refs = append(refs, r)
			delete(s.pgKeys, r)
		}
	}
	return unlinkRefs(db, refs, db.DB())
}

// resetPlayground removes the keys tutorial t created for s.
func (c *Console) resetPlayground(s *session, t *tutorial) (int, error) {
	n := 0
	err := s.withData(func(db *server.Session) error {
		n = unlinkPlayground(s, db, pgPrefix(s.exTag, t.ID))
		return nil
	})
	return n, err
}

// pgSeg is a piece of a displayed command line; Dim marks the key prefix.
type pgSeg struct {
	Text string
	Dim  bool
}

// pgLineView is one command line of a step as the page shows it.
type pgLineView struct {
	Segs  []pgSeg
	Href  string // Open in Console link; empty for a listening line
	Other bool
	Sub   bool
}

// pgStepView is one step of the tutorial page.
type pgStepView struct {
	N, Index int
	Say      string
	Lines    []pgLineView
	ResultID string
}

// pgListItem is one tutorial in the list.
type pgListItem struct {
	ID, Title, Summary, Href string
	N, Steps                 int
	Active                   bool
}

// pgTutorialView is the open tutorial.
type pgTutorialView struct {
	ID, Title, Summary string
	N                  int
	Prefix             string
	Steps              []pgStepView
	CSRF               string
	Prev, Next         *pgListItem
}

// playgroundView is the page data of /playground.
type playgroundView struct {
	Tutorials []pgListItem
	Current   *pgTutorialView
	Missing   string
	Help      string
}

// pgSegments splits a quoted line so the namespace prefix can be dimmed.
func pgSegments(args []string, prefix string) []pgSeg {
	var segs []pgSeg
	for i, a := range args {
		q := a
		if needsQuotes(a) {
			q = quoteArg(a)
		}
		if i > 0 {
			q = " " + q
		}
		if j := strings.Index(q, prefix); j >= 0 {
			segs = append(segs, pgSeg{Text: q[:j]}, pgSeg{Text: prefix, Dim: true}, pgSeg{Text: q[j+len(prefix):]})
			continue
		}
		segs = append(segs, pgSeg{Text: q})
	}
	return segs
}

// pgList returns the tutorial list with id marked active.
func pgList(id string) []pgListItem {
	out := make([]pgListItem, len(tutorials))
	for i, t := range tutorials {
		out[i] = pgListItem{ID: t.ID, Title: t.Title, Summary: t.Summary, Href: "/playground?t=" + t.ID, N: i + 1, Steps: len(t.Steps), Active: t.ID == id}
	}
	return out
}

// buildTutorialView prepares tutorial t (at position idx) for session s.
func buildTutorialView(t *tutorial, idx int, s *session) *pgTutorialView {
	prefix := pgPrefix(s.exTag, t.ID)
	v := &pgTutorialView{ID: t.ID, Title: t.Title, Summary: t.Summary, N: idx + 1, Prefix: prefix, CSRF: s.csrf}
	list := pgList("")
	if idx > 0 {
		v.Prev = &list[idx-1]
	}
	if idx+1 < len(list) {
		v.Next = &list[idx+1]
	}
	for i, st := range t.Steps {
		sv := pgStepView{N: i + 1, Index: i, Say: st.Say, ResultID: pgResultID(t.ID, i)}
		for _, l := range st.Lines {
			args, err := pgArgs(l.Line, prefix)
			if err != nil {
				continue
			}
			lv := pgLineView{Segs: pgSegments(args, prefix), Other: l.Other, Sub: l.Sub}
			if !l.Sub {
				lv.Href = consoleHref(quoteLine(args))
			}
			sv.Lines = append(sv.Lines, lv)
		}
		v.Steps = append(v.Steps, sv)
	}
	return v
}

// helpURL is the getting-started guide the console's Help links open.
const helpURL = "https://github.com/rabbicse/distcache/blob/master/docs/getting-started/README.md"

// handlePlayground renders the Playground page: the tutorial list and, with
// ?t=, one tutorial. An unknown tutorial gives a 404 with the list.
func (c *Console) handlePlayground(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	id := r.URL.Query().Get("t")
	v := &playgroundView{Tutorials: pgList(id), Help: helpURL}
	status := http.StatusOK
	if id != "" {
		if t, idx, ok := lookupTutorial(id); ok {
			v.Current = buildTutorialView(t, idx, s)
		} else {
			v.Missing, status = id, http.StatusNotFound
		}
	}
	p := page{Title: "Playground", Active: "playground", Insecure: c.insecure(), Playground: v}
	p.setSession(s)
	c.render(w, status, "layout.html", p)
}

// pgForm parses a Playground POST and returns its tutorial, or writes a
// message box and returns nil.
func (c *Console) pgForm(w http.ResponseWriter, r *http.Request) *tutorial {
	r.Body = http.MaxBytesReader(w, r.Body, pgMaxForm)
	if err := r.ParseForm(); err != nil {
		c.message(w, "msg-error", "The request is too large.")
		return nil
	}
	t, _, ok := lookupTutorial(r.PostFormValue("t"))
	if !ok {
		c.message(w, "msg-error", "Unknown tutorial.")
		return nil
	}
	return t
}

// auditPlayground logs one playground action: who ran which tutorial and
// step ("all" or "reset" for the tutorial buttons).
func (c *Console) auditPlayground(r *http.Request, s *session, id, step string) {
	c.log.Info("web playground", "user", s.user, "ip", clientIP(r, c.trusted).String(), "tutorial", id, "step", step)
}

// pgRunError writes the response for a run that was refused before it
// started.
func (c *Console) pgRunError(w http.ResponseWriter, r *http.Request, t *tutorial, err error) {
	if errors.Is(err, errSessionClosed) {
		c.refuseUnauthenticated(w, r)
		return
	}
	switch {
	case errors.Is(err, errOutsidePlayground), errors.Is(err, errPlaygroundReplica), errors.Is(err, errBlockingTimeout):
		c.message(w, "msg-error", err.Error())
	default:
		c.log.Warn("web playground run", "tutorial", t.ID, "err", err)
		c.message(w, "msg-error", "The playground could not run this step: "+capitalize(strings.TrimPrefix(err.Error(), "ERR ")))
	}
}

// handlePlaygroundRun runs one step and renders its result.
func (c *Console) handlePlaygroundRun(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	t := c.pgForm(w, r)
	if t == nil {
		return
	}
	i, err := strconv.Atoi(r.PostFormValue("step"))
	if err != nil || i < 0 || i >= len(t.Steps) {
		c.message(w, "msg-error", "Unknown step.")
		return
	}
	c.auditPlayground(r, s, t.ID, strconv.Itoa(i+1))
	res, err := c.runPlayground(s, t, []int{i}, false)
	if err != nil {
		c.pgRunError(w, r, t, err)
		return
	}
	c.renderFragment(w, "pg-step-result", res[0])
}

// pgBatch is the data of the Run all and Reset responses: a status message
// for the tutorial and out-of-band results for its steps.
type pgBatch struct {
	Class, Text string
	Steps       []pgStepResult
}

// handlePlaygroundRunAll removes the tutorial's keys and runs every step.
func (c *Console) handlePlaygroundRunAll(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	t := c.pgForm(w, r)
	if t == nil {
		return
	}
	c.auditPlayground(r, s, t.ID, "all")
	all := make([]int, len(t.Steps))
	for i := range all {
		all[i] = i
	}
	res, err := c.runPlayground(s, t, all, true)
	if err != nil {
		c.pgRunError(w, r, t, err)
		return
	}
	b := pgBatch{Class: "msg-ok", Text: fmt.Sprintf("Ran all %d steps from a clean start.", len(t.Steps)), Steps: res}
	if n := len(res); n > 0 && res[n-1].Refusal != "" {
		b.Class, b.Text = "msg-error", fmt.Sprintf("Stopped at step %d: %s", res[n-1].Index+1, res[n-1].Refusal)
	}
	for i := len(res); i < len(t.Steps); i++ {
		b.Steps = append(b.Steps, pgStepResult{Index: i, ResultID: pgResultID(t.ID, i)})
	}
	c.renderFragment(w, "pg-batch", b)
}

// handlePlaygroundReset deletes the keys the tutorial created and clears its
// step results.
func (c *Console) handlePlaygroundReset(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	t := c.pgForm(w, r)
	if t == nil {
		return
	}
	c.auditPlayground(r, s, t.ID, "reset")
	n, err := c.resetPlayground(s, t)
	if errors.Is(err, errSessionClosed) {
		c.refuseUnauthenticated(w, r)
		return
	}
	if err != nil {
		c.log.Warn("web playground reset", "err", err)
		c.message(w, "msg-error", "The tutorial keys could not be removed: "+err.Error())
		return
	}
	b := pgBatch{Class: "msg-ok", Text: fmt.Sprintf("Removed %d tutorial keys. Run the steps again from the top.", n)}
	if n == 1 {
		b.Text = "Removed 1 tutorial key. Run the steps again from the top."
	}
	for i := range t.Steps {
		b.Steps = append(b.Steps, pgStepResult{Index: i, ResultID: pgResultID(t.ID, i)})
	}
	c.renderFragment(w, "pg-batch", b)
}
