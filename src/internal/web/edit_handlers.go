// The Save and Confirm routes of the key page editors: POST /key/edit turns
// a form into a plan and shows the commands for approval, POST /key/confirm
// runs the pending plan under its guard and re-renders the key.

package web

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/web/edit"
)

// editArgNames are the form fields copied into an edit.Change.
var editArgNames = []string{"value", "field", "newfield", "seconds", "index", "end", "member", "newmember"}

// lengthCommand maps the first word of an edit kind to the cheap command that
// counts the elements of that collection.
var lengthCommand = map[string]string{"hash": "HLEN", "list": "LLEN", "set": "SCARD"}

// removalKinds are the kinds whose whole effect is deleting one element.
var removalKinds = map[edit.Kind]bool{edit.KindHashDel: true, edit.KindListDel: true, edit.KindSetDel: true}

// editConfirmView is the data of the edit-confirm fragment.
type editConfirmView struct {
	ID string
	// Commands are the plan's commands, quoted for display.
	Commands []string
	// Link opens the only command in the console; empty for several commands.
	Link string
	// LastElement warns that the key will be deleted.
	LastElement bool
}

// editMessage is the data of the edit-message and edit-conflict fragments.
type editMessage struct {
	Text string
	// Current is the value the guard read found, shown on a conflict.
	Current string
}

// consoleLink returns the console URL that pre-fills the command args.
func consoleLink(args []string) string {
	return "/console?line=" + url.QueryEscape(quoteLine(args))
}

// editMsg renders a message fragment with the given status.
func (c *Console) editMsg(w http.ResponseWriter, status int, name string, m editMessage) {
	w.WriteHeader(status)
	c.renderFragment(w, name, m)
}

// doInDB runs one command on the data session in database db without
// changing the browser's selected database.
func (s *session) doInDB(db int, args ...string) (resp.Value, error) {
	var v resp.Value
	err := s.withData(func(d *server.Session) error {
		if prev := d.DB(); prev != db {
			if err := switchDB(d, db); err != nil {
				return err
			}
			defer func() { _ = switchDB(d, prev) }()
		}
		var err error
		v, err = d.Exec(args...)
		return err
	})
	return v, err
}

// handleEditSave builds the plan for the posted form, keeps it pending and
// shows the commands with Confirm and Cancel. It runs nothing.
func (c *Console) handleEditSave(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.editMsg(w, http.StatusServiceUnavailable, "edit-message", editMessage{Text: "No server session"})
		return
	}
	key, err := decodeKey(r.PostFormValue("k"))
	if err != nil || r.PostFormValue("k") == "" {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: "Invalid key parameter"})
		return
	}
	ch := edit.Change{Kind: edit.Kind(r.PostFormValue("kind")), Key: key, Args: map[string]string{},
		Old: r.PostFormValue("oldsum"), Nonce: randomToken()}
	total := 0
	for _, n := range editArgNames {
		if vals, ok := r.PostForm[n]; ok {
			ch.Args[n] = vals[0]
			total += len(vals[0])
		}
	}
	if total > stringCap {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: "That value is too large to edit here — use Open in console."})
		return
	}
	plan, err := edit.Build(ch)
	if err != nil {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: strings.TrimPrefix(err.Error(), edit.ErrInvalid.Error()+": ")})
		return
	}
	db := int(s.selectedDB.Load())
	view := editConfirmView{Commands: make([]string, len(plan.Commands))}
	for i, cmd := range plan.Commands {
		view.Commands[i] = quoteLine(cmd)
	}
	if len(plan.Commands) == 1 {
		view.Link = consoleLink(plan.Commands[0])
	}
	if plan.RemovesElement && removalKinds[plan.Kind] {
		view.LastElement = c.isLastElement(s, db, plan)
	}
	view.ID = s.putPending(plan, db, time.Now())
	c.renderFragment(w, "edit-confirm", view)
}

// isLastElement reports whether the plan's collection holds exactly one
// element, read with its length command on the data session.
func (c *Console) isLastElement(s *session, db int, p edit.Plan) bool {
	cmd := lengthCommand[strings.SplitN(string(p.Kind), "-", 2)[0]]
	if cmd == "" {
		return false
	}
	v, err := s.doInDB(db, cmd, p.Key)
	return err == nil && v.Type == ':' && v.Int == 1
}

// expiredEditText is shown for a confirm id that is unknown, used or old.
const expiredEditText = "This change expired or was already applied. Reload the key."

// handleEditConfirm runs the pending plan named by the id field.
func (c *Console) handleEditConfirm(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.editMsg(w, http.StatusServiceUnavailable, "edit-message", editMessage{Text: "No server session"})
		return
	}
	pp, ok := s.takePending(r.PostFormValue("id"), time.Now())
	if !ok {
		c.editMsg(w, http.StatusGone, "edit-message", editMessage{Text: expiredEditText})
		return
	}
	res, err := s.runPlan(pp)
	if err != nil {
		c.log.Warn("web edit run", "err", err)
		c.editMsg(w, http.StatusInternalServerError, "edit-message", editMessage{Text: "The change could not be run."})
		return
	}
	if res.Conflict {
		m := editMessage{Text: "changed since you opened it, reload"}
		if g := pp.plan.Guard; g.Mode != edit.GuardNone {
			if v, err := s.doInDB(pp.db, g.Read...); err == nil {
				m.Current = viewOf(v).Text
			}
		}
		c.editMsg(w, http.StatusConflict, "edit-conflict", m)
		return
	}
	c.auditEdit(r, s, pp.plan)
	if res.ServerErr != "" {
		c.editMsg(w, http.StatusUnprocessableEntity, "edit-message", editMessage{Text: res.ServerErr})
		return
	}
	c.renderEdited(w, s, pp.plan.Key)
}

// renderEdited answers a successful confirm with the whole key view, which
// htmx swaps in place of the key page.
func (c *Console) renderEdited(w http.ResponseWriter, s *session, key string) {
	w.Header().Set("HX-Retarget", ".key-page")
	w.Header().Set("HX-Reswap", "outerHTML")
	kv, _, _ := c.buildKeyView(s, keyQuery{Key: key, Cursor: "0", Page: 1})
	if kv == nil {
		c.renderFragment(w, "key-gone", nil)
		return
	}
	c.renderFragment(w, "key", kv)
}
