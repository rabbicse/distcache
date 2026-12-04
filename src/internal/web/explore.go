// Handlers for the Explore page: the catalogue list and filter, the panel of
// one operation with its editable example, and the run and reset actions.
// Runner refusals and failures render as message boxes, never as server
// errors, so htmx always swaps them in.

package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// exListItem is one catalogue entry in the list.
type exListItem struct {
	Name, Summary, Href string
}

// exGroup is one family of the list.
type exGroup struct {
	Title string
	Ops   []exListItem
}

// exTab is one example tab of a panel.
type exTab struct {
	Title, Href string
	Active      bool
}

// exStepView is one displayed step of the example.
type exStepView struct {
	Line  string
	Other bool
}

// exPanel is the data of one operation's panel.
type exPanel struct {
	Name, Summary, Syntax string
	// Demo is true for entries that can be run here.
	Demo bool
	Tabs []exTab
	Ex   int
	// Setup and Steps show the expanded lines; Last is the editable final step.
	Setup  []string
	Steps  []exStepView
	Last   string
	Locked bool
	CSRF   string
	// Lines are the example's commands of a reference, console or Pub/Sub
	// card, each with its Open in Console link.
	Lines []exRefLine
	// Runnable is true when the reference card has a Run button.
	Runnable bool
	// PubSub is true for cards that link to the Pub/Sub page.
	PubSub bool
}

// exRefLine is one command of a non-demo card.
type exRefLine struct {
	Text, Href string
}

// exploreView is the page data of /explore.
type exploreView struct {
	Q      string
	Groups []exGroup
	Panel  *exPanel
	// Missing is set when the requested operation does not exist.
	Missing string
}

// exMessage is the data of the message box fragment.
type exMessage struct {
	// Class is msg-error or msg-ok.
	Class, Text string
}

// exploreGroups lists the registered entries matching q (case-insensitive, in
// name or summary), family by family; families without entries are hidden.
func exploreGroups(q string) []exGroup {
	q = strings.ToLower(strings.TrimSpace(q))
	by := opsByFamily()
	var out []exGroup
	for _, f := range opFamilies {
		g := exGroup{Title: f.Title}
		for _, e := range by[f.Key] {
			if q != "" && !strings.Contains(strings.ToLower(e.Name), q) && !strings.Contains(strings.ToLower(e.Summary), q) {
				continue
			}
			g.Ops = append(g.Ops, exListItem{Name: e.Name, Summary: e.Summary, Href: opHref(e.Name, 0)})
		}
		if len(g.Ops) > 0 {
			out = append(out, g)
		}
	}
	return out
}

// opHref is the panel URL of an operation and example.
func opHref(name string, ex int) string {
	return "/explore/op?" + url.Values{"name": {name}, "ex": {strconv.Itoa(ex)}}.Encode()
}

// expandLine expands $name placeholders of a catalogue line with the session
// tag; a line that does not parse is returned unchanged.
func expandLine(line, tag string) string {
	args, err := parseCommandLine(line)
	if err != nil {
		return line
	}
	return quoteLine(exploreArgs(args, tag))
}

// buildPanel prepares the panel of op's example ex for a session.
func buildPanel(op *opEntry, ex int, s *session) *exPanel {
	if ex < 0 || ex >= len(op.Examples) {
		ex = 0
	}
	p := &exPanel{Name: op.Name, Summary: op.Summary, Syntax: op.Syntax, Demo: op.Kind == kindDemo, Ex: ex, CSRF: s.csrf}
	if len(op.Examples) == 0 {
		p.Demo = false
		p.PubSub = op.Kind == kindPubSub
		return p
	}
	for i, e := range op.Examples {
		title := e.Title
		if title == "" {
			title = "Example " + strconv.Itoa(i+1)
		}
		p.Tabs = append(p.Tabs, exTab{Title: title, Href: opHref(op.Name, i), Active: i == ex})
	}
	e := op.Examples[ex]
	if !p.Demo {
		p.PubSub = op.Kind == kindPubSub
		for _, st := range e.Steps {
			p.Lines = append(p.Lines, exRefLine{Text: st.Line, Href: consoleHref(st.Line)})
		}
		if op.Kind == kindReference {
			_, p.Runnable = refStepsRunnable(e)
		}
		return p
	}
	for _, l := range e.Setup {
		p.Setup = append(p.Setup, expandLine(l, s.exTag))
	}
	for i, st := range e.Steps {
		line := expandLine(st.Line, s.exTag)
		if i == len(e.Steps)-1 {
			p.Last = line
			if args, err := parseCommandLine(st.Line); err == nil && len(args) > 0 {
				p.Locked = lockedStep(args[0])
			}
			continue
		}
		p.Steps = append(p.Steps, exStepView{Line: line, Other: st.Other})
	}
	return p
}

// handleExplore renders the Explore page with the filtered catalogue.
func (c *Console) handleExplore(w http.ResponseWriter, r *http.Request) {
	c.renderExplore(w, r, http.StatusOK, r.URL.Query().Get("q"), nil, "")
}

// renderExplore writes the full Explore page.
func (c *Console) renderExplore(w http.ResponseWriter, r *http.Request, status int, q string, panel *exPanel, missing string) {
	v := &exploreView{Q: q, Groups: exploreGroups(q), Panel: panel, Missing: missing}
	p := page{Title: "Explore", Active: "explore", Insecure: c.insecure(), Explore: v}
	p.setSession(sessionOf(r))
	c.render(w, status, "layout.html", p)
}

// handleExploreList renders the catalogue list alone for the filter box.
func (c *Console) handleExploreList(w http.ResponseWriter, r *http.Request) {
	v := &exploreView{Q: r.URL.Query().Get("q")}
	v.Groups = exploreGroups(v.Q)
	c.renderFragment(w, "explore-list", v)
}

// handleExploreOp renders one operation's panel: a fragment for htmx, the
// full page otherwise. An unknown name gives a 404 page with the filter
// prefilled; an example index out of range selects the first example.
func (c *Console) handleExploreOp(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	name := q.Get("name")
	op, ok := lookupOp(name)
	if !ok {
		c.renderExplore(w, r, http.StatusNotFound, name, nil, name)
		return
	}
	ex, _ := strconv.Atoi(q.Get("ex"))
	panel := buildPanel(op, ex, sessionOf(r))
	if r.Header.Get("HX-Request") == "true" {
		c.renderFragment(w, "explore-panel", panel)
		return
	}
	c.renderExplore(w, r, http.StatusOK, "", panel, "")
}

// capitalize upper-cases the first letter of a sentence.
func capitalize(s string) string {
	for i, r := range s {
		return string(unicode.ToUpper(r)) + s[i+len(string(r)):]
	}
	return s
}

// refusalText turns a runner error into a message for the page.
func refusalText(err error) string {
	switch {
	case errors.Is(err, errNotDemo):
		return "This operation is not run in the explorer. Open it in the Console instead."
	case errors.Is(err, errOutsideNamespace), errors.Is(err, errCommandChanged), errors.Is(err, errLockedStep),
		errors.Is(err, errBlockingTimeout), errors.Is(err, errReadOnlyReplica), errors.Is(err, errLibraryConflict):
		return err.Error()
	}
	return "The explorer could not run this example: " + capitalize(strings.TrimPrefix(err.Error(), "ERR "))
}

// message renders a message box fragment.
func (c *Console) message(w http.ResponseWriter, class, text string) {
	c.renderFragment(w, "explore-msg", exMessage{Class: class, Text: text})
}

// auditExplore logs one explorer run: who ran which operation and example, and
// whether the last step was edited, never the arguments.
func (c *Console) auditExplore(r *http.Request, s *session, op string, ex int, edited bool) {
	c.log.Info("web explore", "user", s.user, "ip", clientIP(r, c.trusted).String(), "op", op, "ex", ex, "edited", edited)
}

// handleExploreRun runs the posted example and renders the result fragment.
func (c *Console) handleExploreRun(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	r.Body = http.MaxBytesReader(w, r.Body, maxCommandBytes)
	if err := r.ParseForm(); err != nil {
		c.message(w, "msg-error", "The command is too large.")
		return
	}
	op, ok := lookupOp(r.PostFormValue("name"))
	if !ok {
		c.message(w, "msg-error", "Unknown operation.")
		return
	}
	ex, err := strconv.Atoi(r.PostFormValue("ex"))
	if err != nil || ex < 0 || ex >= len(op.Examples) {
		ex = 0
	}
	if len(op.Examples) == 0 {
		c.message(w, "msg-error", refusalText(errNotDemo))
		return
	}
	line := r.PostFormValue("line")
	edited := strings.TrimSpace(line) != "" && strings.TrimSpace(line) != buildPanel(op, ex, s).Last
	c.auditExplore(r, s, op.Name, ex, edited)
	res, err := c.runExample(s, op, ex, line)
	if errors.Is(err, errSessionClosed) {
		c.refuseUnauthenticated(w, r)
		return
	}
	if err != nil {
		if !errors.Is(err, errNotDemo) && !errors.Is(err, errOutsideNamespace) && !errors.Is(err, errCommandChanged) &&
			!errors.Is(err, errLockedStep) && !errors.Is(err, errBlockingTimeout) && !errors.Is(err, errReadOnlyReplica) &&
			!errors.Is(err, errLibraryConflict) {
			c.log.Warn("web explore run", "op", op.Name, "err", err)
		}
		c.message(w, "msg-error", refusalText(err))
		return
	}
	c.renderFragment(w, "explore-result", buildResultView(res, op.Examples[ex].View))
}

// handleExploreReset removes every key the session's explorer runs created.
func (c *Console) handleExploreReset(w http.ResponseWriter, r *http.Request) {
	n, err := c.resetExplorer(sessionOf(r))
	if errors.Is(err, errSessionClosed) {
		c.refuseUnauthenticated(w, r)
		return
	}
	if err != nil {
		c.log.Warn("web explore reset", "err", err)
		c.message(w, "msg-error", "The explorer keys could not be removed: "+err.Error())
		return
	}
	c.message(w, "msg-ok", fmt.Sprintf("Removed %d explorer keys.", n))
}
