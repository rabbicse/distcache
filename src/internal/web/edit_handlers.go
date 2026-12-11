// The Save and Confirm routes of the key page editors: POST /key/edit turns
// a form into a plan and shows the commands for approval, POST /key/confirm
// runs the pending plan under its guard and re-renders the key. Every form
// names the database its page showed (the db field); an edit runs there, and
// Save refuses it when the browser has since switched to another database.

package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/web/edit"
)

// maxStreamFormPairs is how many field/value pairs of a stream form are read;
// one more than the builder allows, so an oversized form is refused instead
// of silently cut.
const maxStreamFormPairs = 33

// editArgNames are the form fields copied into an edit.Change.
var editArgNames = formArgNames()

// formArgNames lists the fixed form fields and the numbered stream pairs.
func formArgNames() []string {
	names := []string{"value", "field", "newfield", "seconds", "index", "end", "member", "newmember",
		"score", "lon", "lat", "id", "element", "at", "oldttl", "oldtype", "newname", "replace", "type",
		"text", "expireat"}
	for i := 1; i <= maxStreamFormPairs; i++ {
		names = append(names, "field"+strconv.Itoa(i), "value"+strconv.Itoa(i))
	}
	return names
}

// lengthCommand maps the first word of an edit kind to the cheap command that
// counts the elements of that collection.
var lengthCommand = map[string]string{"hash": "HLEN", "list": "LLEN", "set": "SCARD", "zset": "ZCARD"}

// removalKinds are the kinds whose whole effect is deleting one element.
var removalKinds = map[edit.Kind]bool{edit.KindHashDel: true, edit.KindListDel: true, edit.KindSetDel: true, edit.KindZsetDel: true}

// renameExistsText is shown when RENAMENX finds the target name taken.
const renameExistsText = "a key with that name already exists"

// invalidDBText answers a form or URL without a valid db parameter.
const invalidDBText = "Invalid database parameter"

// confirmFailedText answers a Confirm whose run failed part way: the id is
// spent and the server may have applied the change.
const confirmFailedText = "The change may or may not have been applied — reload the key."

// absentTexts say why a field or member rename was refused: the new name is
// already taken (see edit.Plan.Absent).
var absentTexts = map[edit.Kind]string{
	edit.KindHashRenameField: "a field with that name already exists",
	edit.KindZsetRename:      "a member with that name already exists",
}

// editConfirmView is the data of the edit-confirm fragment.
type editConfirmView struct {
	ID string
	// Where names the database the commands run in ("in db 3"); empty for
	// FLUSHALL, which empties them all.
	Where string
	// Commands are the plan's commands, quoted for display.
	Commands []string
	// Link opens the only command in the console; empty for several commands.
	Link string
	// LastElement warns that the key will be deleted.
	LastElement bool
	// Replaces warns that RENAME will overwrite an existing key.
	Replaces bool
	// Diff lists what a whole-value edit changes (at most wholeDiffMax lines)
	// and DiffMore how many further lines are not shown.
	Diff     []diffRow
	DiffMore int
	// Removes says how many keys a flush deletes; empty for other plans.
	Removes string
	// Whole marks a whole-value replace, which runs as one transaction.
	Whole bool
	// DeletesKey warns that an expiry time in the past deletes the key.
	DeletesKey bool
	// Note is an extra line under the commands of a server action; it
	// replaces the footer the key edits show.
	Note string
	// Target is the element Confirm answers into: "" for #edit-panel, or a
	// Settings card's own panel.
	Target string
}

// whereText names database db for the confirm panel.
func whereText(db int) string { return "in db " + strconv.Itoa(db) }

// diffRow is one line of a whole-value diff: Op is "+", "-" or "~".
type diffRow struct{ Op, Text string }

// editMessage is the data of the edit-message and edit-conflict fragments.
type editMessage struct {
	Text string
	// Current is the value the guard read found, shown on a conflict.
	Current string
	// Reload is the key page URL a conflict offers to reload; empty for none.
	Reload string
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

// conflict answers 409 with the conflict text, the current value when
// known, and Reload (the key page of key) and Cancel.
func (c *Console) conflict(w http.ResponseWriter, key, current string) {
	m := editMessage{Text: changedText, Current: current}
	if key != "" {
		m.Reload = "/key?k=" + encodeKey(key)
	}
	c.editMsg(w, http.StatusConflict, "edit-conflict", m)
}

// handleEditSave builds the plan for the posted form, keeps it pending and
// shows the commands with Confirm and Cancel. It runs nothing.
func (c *Console) handleEditSave(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.editMsg(w, http.StatusServiceUnavailable, "edit-message", editMessage{Text: "No server session"})
		return
	}
	kind := edit.Kind(r.PostFormValue("kind"))
	var key string
	if kind == edit.KindCreate {
		// The new key's name is typed into the form, not carried encoded.
		key = r.PostFormValue("keyname")
	} else {
		var err error
		if key, err = decodeKey(r.PostFormValue("k")); err != nil || r.PostFormValue("k") == "" {
			c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: "Invalid key parameter"})
			return
		}
	}
	db, ok := parseDB(r.PostFormValue("db"))
	if !ok {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: invalidDBText})
		return
	}
	if db != int(s.selectedDB.Load()) {
		// The page was read in another database than the browser now
		// selects: whatever the user saw there is not what they would change.
		c.conflict(w, key, "")
		return
	}
	ch := edit.Change{Kind: kind, Key: key, Args: map[string]string{},
		Old: r.PostFormValue("oldsum"), Nonce: randomToken()}
	total := 0
	for _, n := range editArgNames {
		if vals, ok := r.PostForm[n]; ok {
			// Editable text never holds a carriage return, but browsers
			// submit textarea line breaks as CRLF; store them as LF.
			ch.Args[n] = strings.ReplaceAll(vals[0], "\r\n", "\n")
			total += len(ch.Args[n])
		}
	}
	if kind != edit.KindReplace && total > stringCap {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: "That value is too large to edit here — use Open in console."})
		return
	}
	plan, err := edit.Build(ch)
	if err != nil {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: strings.TrimPrefix(err.Error(), edit.ErrInvalid.Error()+": ")})
		return
	}
	d := s.in(db)
	if plan.Kind == edit.KindReplace {
		wv, msg, status := c.wholeConfirm(s, db, plan, ch.Old, ch.Args["expireat"], ch.Args["text"])
		if wv == nil {
			if status == http.StatusConflict {
				c.conflict(w, key, "")
				return
			}
			c.editMsg(w, status, "edit-message", editMessage{Text: msg})
			return
		}
		wv.Where, wv.Whole = whereText(db), true
		wv.ID = s.putPending(plan, db, time.Now())
		c.renderFragment(w, "edit-confirm", wv)
		return
	}
	if len(plan.Absent) > 0 {
		v, err := d.do(plan.Absent...)
		if err != nil {
			c.log.Warn("web edit save", "err", err)
			c.editMsg(w, http.StatusInternalServerError, "edit-message", editMessage{Text: "The change could not be prepared."})
			return
		}
		if isErrReply(v) || !replyEmpty(v) {
			c.editMsg(w, http.StatusUnprocessableEntity, "edit-message", editMessage{Text: absentTexts[plan.Kind]})
			return
		}
	}
	view := editConfirmView{Where: whereText(db), Commands: make([]string, len(plan.Commands))}
	for i, cmd := range plan.Commands {
		view.Commands[i] = quoteLine(cmd)
	}
	if len(plan.Commands) == 1 {
		view.Link = consoleLink(plan.Commands[0])
	}
	if plan.RemovesElement && removalKinds[plan.Kind] {
		view.LastElement = c.isLastElement(s, db, plan)
	}
	view.Replaces = plan.Kind == edit.KindRename && plan.Commands[0][0] == "RENAME"
	view.DeletesKey = expiresNow(plan, time.Now())
	view.ID = s.putPending(plan, db, time.Now())
	c.renderFragment(w, "edit-confirm", view)
}

// expiresNow reports whether p is an EXPIREAT at or before now, which
// deletes the key.
func expiresNow(p edit.Plan, now time.Time) bool {
	if p.Kind != edit.KindTTLSet || p.Commands[0][0] != "EXPIREAT" {
		return false
	}
	at, err := strconv.ParseInt(p.Commands[0][2], 10, 64)
	return err == nil && at <= now.Unix()
}

// isLastElement reports whether the plan's collection holds exactly one
// element, read with its length command on the data session.
func (c *Console) isLastElement(s *session, db int, p edit.Plan) bool {
	cmd := lengthCommand[strings.SplitN(string(p.Kind), "-", 2)[0]]
	if cmd == "" {
		return false
	}
	v, err := s.in(db).do(cmd, p.Key)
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
		c.editMsg(w, http.StatusInternalServerError, "edit-message", editMessage{Text: confirmFailedText})
		return
	}
	if res.Conflict {
		var current string
		if g := pp.plan.Guard; g.Mode != edit.GuardNone && g.Mode != edit.GuardWhole {
			if v, err := s.in(pp.db).do(g.Read...); err == nil {
				current = viewOf(v).Text
			}
		}
		c.conflict(w, pp.plan.Key, current)
		return
	}
	c.auditEdit(r, s, pp.plan)
	if res.ServerErr != "" {
		c.editMsg(w, http.StatusUnprocessableEntity, "edit-message", editMessage{Text: res.ServerErr})
		return
	}
	if renameRefused(pp.plan, res) {
		c.editMsg(w, http.StatusUnprocessableEntity, "edit-message", editMessage{Text: renameExistsText})
		return
	}
	if pp.card != "" { // a Settings change: refresh its card in place
		c.settingsApplied(w, s, pp)
		return
	}
	if pp.plan.Key == "" { // a flush or a server action: back to its page
		to := serverPageFor(pp.plan.Kind)
		if to == "" {
			to = "/keyspace" // now empty
		}
		w.Header().Set("HX-Redirect", to)
		c.renderFragment(w, "edit-message", editMessage{Text: "Done."})
		return
	}
	c.renderEdited(w, s.in(pp.db), shownKey(pp.plan))
}

// renameRefused reports whether p was a RENAMENX whose target name was taken
// (it replies 0 and changes nothing).
func renameRefused(p edit.Plan, res editResult) bool {
	return p.Kind == edit.KindRename && p.Commands[0][0] == "RENAMENX" &&
		len(res.Replies) == 1 && res.Replies[0].Type == ':' && res.Replies[0].Int == 0
}

// shownKey is the key the page should show after p ran: the new name after a
// rename, otherwise the plan's key.
func shownKey(p edit.Plan) string {
	if p.Kind == edit.KindRename {
		return p.Commands[0][2]
	}
	return p.Key
}

// renderEdited answers a successful confirm with the whole key view, read in
// the plan's database, which htmx swaps in place of the key page.
func (c *Console) renderEdited(w http.ResponseWriter, s dbReader, key string) {
	w.Header().Set("HX-Retarget", ".key-page")
	w.Header().Set("HX-Reswap", "outerHTML")
	kv, _, _ := c.buildKeyView(s, keyQuery{Key: key, Cursor: "0", Page: 1})
	if kv == nil {
		c.renderFragment(w, "key-gone", nil)
		return
	}
	c.renderFragment(w, "key", kv)
}

// findView is the data of the find-result fragment: at most one row, for the
// type of the key, or the name that was not found.
type findView struct {
	// Miss is the displayable name that was not found; empty when a row is set.
	Miss string
	Hash []hashRow
	Set  []setRow
	Zset []zsetRow
	// Geo is true when the sorted set is a geo index.
	Geo bool
}

// handleKeyFind looks one hash field, set member or sorted-set member up by
// name with HGET, SISMEMBER or ZSCORE, however large the key is, in the
// database named by the db parameter, and renders its editable row.
func (c *Console) handleKeyFind(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.editMsg(w, http.StatusServiceUnavailable, "edit-message", editMessage{Text: "No server session"})
		return
	}
	qs := r.URL.Query()
	key, err := decodeKey(qs.Get("k"))
	if err != nil || qs.Get("k") == "" {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: "Invalid key parameter"})
		return
	}
	db, ok := parseDB(qs.Get("db"))
	if !ok {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: invalidDBText})
		return
	}
	member := qs.Get("name")
	if member == "" {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: "Type a name to find"})
		return
	}
	fv, err := c.findRow(s.in(db), key, member)
	if err != nil {
		c.log.Warn("web key find", "err", err)
		c.editMsg(w, http.StatusInternalServerError, "edit-message", editMessage{Text: "Could not look that up"})
		return
	}
	c.renderFragment(w, "find-result", fv)
}

// findRow reads the element called name of the collection at key.
func (c *Console) findRow(s dbReader, key, name string) (findView, error) {
	miss := findView{Miss: displayName(name)}
	t, err := s.doOK("TYPE", key)
	if err != nil {
		return miss, err
	}
	nameVal := resp.Value{Type: '$', Str: []byte(name)}
	switch string(t.Str) {
	case "hash":
		v, err := s.doOK("HGET", key, name)
		if err != nil || v.Null || v.Type == '_' {
			return miss, err
		}
		return findView{Hash: []hashRow{newHashRow(key, s.db, nameVal, v)}}, nil
	case "set":
		v, err := s.doOK("SISMEMBER", key, name)
		if err != nil || v.Int != 1 {
			return miss, err
		}
		return findView{Set: []setRow{newSetRow(key, s.db, nameVal)}}, nil
	case "zset":
		return findZsetRow(s, key, name, miss)
	}
	return miss, nil
}

// findZsetRow reads one sorted-set member with its rank and, for a geo key,
// its position.
func findZsetRow(s dbReader, key, name string, miss findView) (findView, error) {
	sc, err := s.doOK("ZSCORE", key, name)
	if err != nil || sc.Null || sc.Type == '_' {
		return miss, err
	}
	rk, err := s.doOK("ZREVRANK", key, name)
	if err != nil || rk.Type != ':' {
		return miss, err
	}
	row, ok := newZsetRow(key, s.db, int(rk.Int)+1, resp.Value{Type: '$', Str: []byte(name)}, sc)
	if !ok {
		return miss, nil
	}
	zv := &zsetView{Rows: []zsetRow{row}, DB: s.db}
	geo, err := isGeo(s, key)
	if err != nil {
		return miss, err
	}
	if geo {
		if err := fillGeo(s, zv, key, []string{name}); err != nil {
			return miss, err
		}
	}
	return findView{Zset: zv.Rows, Geo: zv.Geo}, nil
}

// newKeyView is the data of the new-key form.
type newKeyView struct {
	// Types are the key types the form can create, in display order.
	Types []string
	// DB is the database the key is created in.
	DB int
}

// newKeyTypes are the types the new-key form offers.
var newKeyTypes = []string{"string", "hash", "list", "set", "zset", "stream", "hll"}

// handleKeysNew renders the new-key form, which posts to /key/edit.
func (c *Console) handleKeysNew(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.renderError(w, http.StatusServiceUnavailable, "No server session")
		return
	}
	p := page{Title: "New key", Active: "keys", Insecure: c.insecure(), NewKey: &newKeyView{Types: newKeyTypes, DB: int(s.selectedDB.Load())}}
	p.setSession(s)
	c.render(w, http.StatusOK, "layout.html", p)
}

// handleKeyspaceFlush builds a FLUSHDB or FLUSHALL plan from the keyspace
// page form (kind, db, typed), keeps it pending for the form's database and
// shows the commands and how many keys they remove. It runs nothing. A
// database the server does not have is refused here, not at Confirm.
func (c *Console) handleKeyspaceFlush(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.editMsg(w, http.StatusServiceUnavailable, "edit-message", editMessage{Text: "No server session"})
		return
	}
	kind := edit.Kind(r.PostFormValue("kind"))
	if kind != edit.KindFlushDB && kind != edit.KindFlushAll {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: "Unknown flush"})
		return
	}
	ch := edit.Change{Kind: kind, Args: map[string]string{"db": r.PostFormValue("db"), "typed": r.PostFormValue("typed")}}
	plan, err := edit.Build(ch)
	if err != nil {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: strings.TrimPrefix(err.Error(), edit.ErrInvalid.Error()+": ")})
		return
	}
	db, ok := parseDB(ch.Args["db"]) // Build checked it for FLUSHDB only
	if !ok {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: invalidDBText})
		return
	}
	n, err := databaseCount(s)
	if err != nil {
		c.log.Warn("web flush databases", "err", err)
		c.editMsg(w, http.StatusInternalServerError, "edit-message", editMessage{Text: "Could not read the keyspace"})
		return
	}
	if db >= n {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: fmt.Sprintf("There is no db%d: this server has %s (db0 to db%d).", db, plural(n, "database"), n-1)})
		return
	}
	dbs, _, err := loadDBs(s)
	if err != nil {
		c.log.Warn("web flush counts", "err", err)
		c.editMsg(w, http.StatusInternalServerError, "edit-message", editMessage{Text: "Could not read the keyspace"})
		return
	}
	view := editConfirmView{Commands: []string{quoteLine(plan.Commands[0])}, Removes: removesText(kind, db, dbs)}
	if kind == edit.KindFlushDB {
		view.Where = whereText(db)
	}
	view.ID = s.putPending(plan, db, time.Now())
	c.renderFragment(w, "edit-confirm", view)
}

// databaseCount reads the server's databases setting.
func databaseCount(s *session) (int, error) {
	var text string
	err := s.withData(func(db *server.Session) error {
		text = configValue(db, "databases")
		return nil
	})
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(text)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("CONFIG GET databases: %q", text)
	}
	return n, nil
}

// removesText words how many keys a flush deletes, from the per-database
// counts of INFO keyspace.
func removesText(kind edit.Kind, db int, dbs []dbOption) string {
	if kind == edit.KindFlushDB {
		var n int64
		for _, d := range dbs {
			if d.N == db {
				n = d.Keys
			}
		}
		return fmt.Sprintf("Removes %s in db%d", plural(int(n), "key"), db)
	}
	var keys, nonEmpty int64
	for _, d := range dbs {
		if d.Keys > 0 {
			keys += d.Keys
			nonEmpty++
		}
	}
	return fmt.Sprintf("Removes %s in %s", plural(int(keys), "key"), plural(int(nonEmpty), "database"))
}
