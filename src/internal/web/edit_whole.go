// The whole-value editor's web side: GET /key/whole reads a small key, in
// the database named by the db parameter, and returns its editor, loadWhole is the read shared with the Confirm guard,
// and wholeConfirmView turns a Saved text into the diff shown for approval.

package web

import (
	"net/http"
	"strconv"
	"unicode/utf8"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/web/edit"
)

// wholeRefusal says why a key cannot be edited as text.
type wholeRefusal int

// The reasons loadWhole gives.
const (
	wholeOK       wholeRefusal = iota
	wholeGone                  // the key is missing or not a string, hash, list, set or sorted set
	wholeTooBig                // over the element or byte limit
	wholeBinary                // a value is not valid UTF-8 (or a string is not form-safe)
	wholeFieldTTL              // a hash with field expiries
)

// Texts shown when the editor is refused.
const (
	wholeTooBigText  = "This key is too large to edit as text (limit 1,000 elements and 64 KB)."
	wholeGeoText     = "Edit places on the map rows instead."
	wholeFieldTTLTxt = "This hash has field expiries, which rewriting it would drop."
)

// wholeLoad is a key read for the whole-value editor.
type wholeLoad struct {
	Refusal wholeRefusal
	Whole   edit.Whole
	// Text is the canonical editor text and Sum its checksum.
	Text, Sum string
	// ExpireAt is the key's PEXPIRETIME when read: ms, or -1 for none.
	ExpireAt int64
}

// execFunc runs one command on a data session.
type execFunc func(args ...string) (resp.Value, error)

// wholeLen maps a key type to the command that counts it and the limit.
var wholeLen = map[string]string{"string": "STRLEN", "hash": "HLEN", "list": "LLEN", "set": "SCARD", "zset": "ZCARD"}

// loadWhole reads key for the editor: the type, then the size, then the whole
// value, which it renders. It refuses a key over the limits before reading it.
func loadWhole(exec execFunc, key string) (wholeLoad, error) {
	t, err := exec("TYPE", key)
	if err != nil {
		return wholeLoad{}, err
	}
	typ := string(t.Str)
	lenCmd, ok := wholeLen[typ]
	if !ok || isErrReply(t) {
		return wholeLoad{Refusal: wholeGone}, nil
	}
	n, err := exec(lenCmd, key)
	if err != nil {
		return wholeLoad{}, err
	}
	limit := int64(edit.MaxWholeElements)
	if typ == "string" {
		limit = edit.MaxWholeBytes
	}
	if n.Type != ':' || n.Int > limit {
		return wholeLoad{Refusal: wholeTooBig}, nil
	}
	w, err := readWhole(exec, key, typ)
	if err != nil {
		return wholeLoad{}, err
	}
	if w == nil {
		return wholeLoad{Refusal: wholeGone}, nil
	}
	if !wholeUTF8(*w) {
		return wholeLoad{Refusal: wholeBinary}, nil
	}
	if typ == "string" && !formSafe(w.Str) {
		return wholeLoad{Refusal: wholeBinary}, nil
	}
	if typ == "hash" {
		if ttl, err := hashHasFieldTTL(exec, key, *w); err != nil {
			return wholeLoad{}, err
		} else if ttl {
			return wholeLoad{Refusal: wholeFieldTTL}, nil
		}
	}
	text := edit.RenderWhole(*w)
	if len(text) > edit.MaxWholeBytes {
		return wholeLoad{Refusal: wholeTooBig}, nil
	}
	pt, err := exec("PEXPIRETIME", key)
	if err != nil {
		return wholeLoad{}, err
	}
	if pt.Type != ':' || pt.Int == -2 || isErrReply(pt) {
		return wholeLoad{Refusal: wholeGone}, nil
	}
	return wholeLoad{Whole: *w, Text: text, Sum: edit.Sum([]byte(text)), ExpireAt: pt.Int}, nil
}

// wholeUTF8 reports whether every string of w is valid UTF-8, so it survives
// JSON.
func wholeUTF8(w edit.Whole) bool {
	if !utf8.ValidString(w.Str) {
		return false
	}
	for _, p := range w.Pairs {
		if !utf8.ValidString(p[0]) || !utf8.ValidString(p[1]) {
			return false
		}
	}
	for _, s := range w.Items {
		if !utf8.ValidString(s) {
			return false
		}
	}
	return true
}

// readWhole reads all of key, of type typ. It returns nil when the key
// vanished or the reply is not the expected shape.
func readWhole(exec execFunc, key, typ string) (*edit.Whole, error) {
	w := &edit.Whole{Type: typ}
	var cmd []string
	switch typ {
	case "string":
		cmd = []string{"GET", key}
	case "hash":
		cmd = []string{"HGETALL", key}
	case "list":
		cmd = []string{"LRANGE", key, "0", "-1"}
	case "set":
		cmd = []string{"SMEMBERS", key}
	default:
		cmd = []string{"ZRANGE", key, "0", "-1", "WITHSCORES"}
	}
	v, err := exec(cmd...)
	if err != nil {
		return nil, err
	}
	if isErrReply(v) || v.Null || v.Type == '_' {
		return nil, nil
	}
	switch typ {
	case "string":
		w.Str = string(v.Str)
	case "hash":
		for i := 0; i+1 < len(v.Elems); i += 2 {
			w.Pairs = append(w.Pairs, [2]string{string(v.Elems[i].Str), string(v.Elems[i+1].Str)})
		}
	case "zset":
		if len(v.Elems) > 0 && v.Elems[0].Type == '*' { // RESP3 pairs
			for _, e := range v.Elems {
				if len(e.Elems) != 2 {
					return nil, nil
				}
				_, label, ok := scoreOf(e.Elems[1])
				if !ok {
					return nil, nil
				}
				w.Pairs = append(w.Pairs, [2]string{string(e.Elems[0].Str), label})
			}
			break
		}
		for i := 0; i+1 < len(v.Elems); i += 2 {
			_, label, ok := scoreOf(v.Elems[i+1])
			if !ok {
				return nil, nil
			}
			w.Pairs = append(w.Pairs, [2]string{string(v.Elems[i].Str), label})
		}
	default:
		for _, e := range v.Elems {
			w.Items = append(w.Items, string(e.Str))
		}
	}
	return w, nil
}

// hashHasFieldTTL reports whether any field of the hash has an expiry (HTTL
// of 0 or more).
func hashHasFieldTTL(exec execFunc, key string, w edit.Whole) (bool, error) {
	if len(w.Pairs) == 0 {
		return false, nil
	}
	cmd := []string{"HTTL", key, "FIELDS", strconv.Itoa(len(w.Pairs))}
	for _, p := range w.Pairs {
		cmd = append(cmd, p[0])
	}
	v, err := exec(cmd...)
	if err != nil {
		return false, err
	}
	for _, e := range v.Elems {
		if e.Type == ':' && e.Int >= 0 {
			return true, nil
		}
	}
	return false, nil
}

// wholeGuardRead is the GuardWhole read of the confirm run: the canonical
// text of the key as a bulk reply, or an error reply when the key is gone,
// over the limits, changed type or no longer editable, so the guard fails.
func wholeGuardRead(exec execFunc, p edit.Plan) (resp.Value, error) {
	l, err := loadWhole(exec, p.Key)
	if err != nil {
		return resp.Value{}, err
	}
	if l.Refusal != wholeOK || l.Whole.Type != p.WholeType {
		return resp.Value{Type: '-', Str: []byte("ERR whole value changed")}, nil
	}
	return resp.Value{Type: '$', Str: []byte(l.Sum + "@" + strconv.FormatInt(l.ExpireAt, 10))}, nil
}

// wholeEditorView is the data of the whole-editor fragment.
type wholeEditorView struct {
	K, Type, Text, OldSum string
	ExpireAt              int64
	// DB is the database the key was read from.
	DB int
}

// handleKeyWhole answers GET /key/whole with the editor for the key, or the
// reason it cannot be edited as text.
func (c *Console) handleKeyWhole(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.editMsg(w, http.StatusServiceUnavailable, "edit-message", editMessage{Text: "No server session"})
		return
	}
	enc := r.URL.Query().Get("k")
	key, err := decodeKey(enc)
	if err != nil || enc == "" {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: "Invalid key parameter"})
		return
	}
	db, ok := parseDB(r.URL.Query().Get("db"))
	if !ok {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: invalidDBText})
		return
	}
	d := s.in(db)
	l, err := loadWhole(d.do, key)
	if err != nil {
		c.log.Warn("web key whole", "err", err)
		c.editMsg(w, http.StatusInternalServerError, "edit-message", editMessage{Text: "Could not read that key."})
		return
	}
	switch l.Refusal {
	case wholeGone:
		c.conflict(w, key, "")
	case wholeTooBig:
		c.editMsg(w, http.StatusOK, "edit-message", editMessage{Text: wholeTooBigText})
	case wholeFieldTTL:
		c.editMsg(w, http.StatusOK, "edit-message", editMessage{Text: wholeFieldTTLTxt})
	case wholeBinary:
		cv := consoleFormView{Why: "a value is binary, multi-line text we cannot show, or not UTF-8",
			Link: consoleLink([]string{"TYPE", key})}
		c.renderFragment(w, "form-open-console", cv)
	default:
		if l.Whole.Type == "zset" {
			if geo, err := isGeo(d, key); err != nil {
				c.log.Warn("web key whole geo", "err", err)
				c.editMsg(w, http.StatusInternalServerError, "edit-message", editMessage{Text: "Could not read that key."})
				return
			} else if geo {
				c.editMsg(w, http.StatusOK, "edit-message", editMessage{Text: wholeGeoText})
				return
			}
		}
		c.renderFragment(w, "whole-editor", wholeEditorView{K: enc, DB: db, Type: l.Whole.Type, Text: l.Text, OldSum: l.Sum, ExpireAt: l.ExpireAt})
	}
}

// wholeDiffMax is how many diff lines the confirm panel shows.
const wholeDiffMax = 200

// wholeConfirm prepares the confirm view of a Saved replace plan: the diff of
// the posted text against the key as it is now, and one summary line per
// command. It returns a message instead when the key changed or nothing does.
func (c *Console) wholeConfirm(s *session, db int, plan edit.Plan, oldSum, expireAt, text string) (*editConfirmView, string, int) {
	l, err := loadWhole(s.in(db).do, plan.Key)
	if err != nil {
		c.log.Warn("web key whole", "err", err)
		return nil, "The change could not be prepared.", http.StatusInternalServerError
	}
	if l.Refusal != wholeOK || l.Sum+"@"+strconv.FormatInt(l.ExpireAt, 10) != oldSum+"@"+expireAt || l.Whole.Type != plan.WholeType {
		return nil, changedText, http.StatusConflict
	}
	nw, err := edit.ParseWhole(plan.WholeType, text)
	if err != nil {
		return nil, err.Error(), http.StatusBadRequest
	}
	diff := edit.DiffWhole(l.Whole, nw)
	if len(diff) == 0 {
		return nil, "No changes to save.", http.StatusOK
	}
	view := &editConfirmView{}
	for i, d := range diff {
		if i == wholeDiffMax {
			view.DiffMore = len(diff) - wholeDiffMax
			break
		}
		view.Diff = append(view.Diff, diffRow{Op: string(d.Op), Text: d.Text})
	}
	for _, cmd := range plan.Commands {
		view.Commands = append(view.Commands, summarizeCommand(cmd))
	}
	return view, "", 0
}

// summarizeCommand shows a command, abbreviating a long rebuild to its name,
// key and argument count.
func summarizeCommand(cmd []string) string {
	if len(cmd) <= 3 {
		return quoteLine(cmd)
	}
	return quoteLine(cmd[:2]) + " … (" + strconv.Itoa(len(cmd)-2) + " more arguments)"
}
