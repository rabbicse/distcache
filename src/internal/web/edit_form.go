// The row edit forms: GET /key/form reads the current element, in the
// database named by the db parameter, and returns its edit form, with the
// checksum of what was just read, for htmx to swap into the row. The key page
// carries no values, so it stays small.

package web

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/web/edit"
)

// editFormView is the data of the form-* fragments.
type editFormView struct {
	// K is the encoded key name and DB the database it was read from.
	K  string
	DB int
	// Field, Index and Member locate the element; Raw is its value.
	Field, Index, Member, Raw string
	// OldSum is the checksum of the element as just read.
	OldSum string
	// Score is the sorted-set score; Geo, Lon and Lat describe a geo member.
	Score, Lon, Lat string
	Geo             bool
	// FieldTTL describes a hash field's expiry ("none" or "expires in 5s").
	FieldTTL string
}

// consoleFormView is the data of the form-open-console fragment.
type consoleFormView struct {
	Why, Link string
	// DelKind is the delete edit kind offered beside the link ("" for none)
	// and Del the element it deletes.
	DelKind string
	Del     editFormView
}

// deleteKinds maps a form kind to the edit kind that deletes its element.
var deleteKinds = map[string]string{"hash": "hash-del", "list": "list-del", "set": "set-del", "zset": "zset-del"}

// changedText is shown when the element is gone or the key changed type.
const changedText = "changed since you opened it, reload"

// handleKeyForm answers GET /key/form with the edit form of one element, a
// console link when the value cannot go through a form, or the conflict text
// when the element no longer exists.
func (c *Console) handleKeyForm(w http.ResponseWriter, r *http.Request) {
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
	d := s.in(db)
	fv := editFormView{K: qs.Get("k"), DB: db}
	var read []string
	switch kind := qs.Get("kind"); kind {
	case "string":
		read = []string{"GET", key}
	case "hash":
		fv.Field = qs.Get("field")
		read = []string{"HGET", key, fv.Field}
	case "list":
		n, err := strconv.ParseInt(qs.Get("index"), 10, 64)
		if err != nil {
			c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: "Invalid index"})
			return
		}
		fv.Index = strconv.FormatInt(n, 10)
		read = []string{"LINDEX", key, fv.Index}
	case "set":
		fv.Member = qs.Get("member")
		read = []string{"SISMEMBER", key, fv.Member}
	case "zset":
		fv.Member = qs.Get("member")
		read = []string{"ZSCORE", key, fv.Member}
	default:
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: "Unknown form kind"})
		return
	}
	v, err := d.do(read...)
	if err != nil {
		c.log.Warn("web key form", "err", err)
		c.editMsg(w, http.StatusInternalServerError, "edit-message", editMessage{Text: "Could not read that element."})
		return
	}
	// An error reply (the key changed type) or a missing element is a conflict.
	if isErrReply(v) || v.Null || v.Type == '_' || (qs.Get("kind") == "set" && v.Int != 1) {
		c.conflict(w, key, "")
		return
	}
	c.renderEditForm(w, d, key, qs.Get("kind"), fv, v)
}

// renderEditForm fills fv from the element reply v and renders the form of
// the given kind, or the console link when the element is not form-safe.
func (c *Console) renderEditForm(w http.ResponseWriter, s dbReader, key, kind string, fv editFormView, v resp.Value) {
	console := func(why string) {
		args := append(readCommand(kind), key)
		if loc := fv.locator(); loc != "" {
			args = append(args, loc)
		}
		cv := consoleFormView{Why: why, Link: consoleLink(args)}
		// An element that cannot be edited here can still be deleted.
		nameOK := (kind == "hash" && formSafeName(fv.Field)) || kind == "list" ||
			((kind == "set" || kind == "zset") && formSafeName(fv.Member))
		if nameOK {
			fv.OldSum = edit.Sum(v.Str)
			cv.DelKind, cv.Del = deleteKinds[kind], fv
		}
		c.renderFragment(w, "form-open-console", cv)
	}
	switch kind {
	case "set":
		if !formSafeName(fv.Member) {
			console("this member is binary or multi-line")
			return
		}
	case "zset":
		if !formSafeName(fv.Member) {
			console("this member is binary or multi-line")
			return
		}
		_, label, ok := scoreOf(v)
		if !ok {
			c.editMsg(w, http.StatusInternalServerError, "edit-message", editMessage{Text: "Could not read that score."})
			return
		}
		fv.Score, fv.OldSum = label, edit.Sum(v.Str)
		geo, err := isGeo(s, key)
		if err == nil && geo {
			zv := &zsetView{Rows: []zsetRow{{}}}
			if err = fillGeo(s, zv, key, []string{fv.Member}); err == nil && zv.Rows[0].HasPos {
				fv.Geo, fv.Lon, fv.Lat = true, zv.Rows[0].Lon, zv.Rows[0].Lat
			}
		}
		if err != nil {
			c.log.Warn("web key form geo", "err", err)
			c.editMsg(w, http.StatusInternalServerError, "edit-message", editMessage{Text: "Could not read that element."})
			return
		}
	default:
		if kind == "hash" && !formSafeName(fv.Field) {
			console("this field name is binary or multi-line")
			return
		}
		if len(v.Str) > stringCap {
			console("too large to edit here")
			return
		}
		if !editableText(string(v.Str), viewOf(v).Binary) {
			console("this value is binary or has a carriage return")
			return
		}
		fv.Raw, fv.OldSum = string(v.Str), edit.Sum(v.Str)
		if kind == "hash" {
			ttl, err := hashFieldTTLText(s, key, fv.Field)
			if err != nil {
				c.log.Warn("web key form field ttl", "err", err)
				c.editMsg(w, http.StatusInternalServerError, "edit-message", editMessage{Text: "Could not read that element."})
				return
			}
			fv.FieldTTL = ttl
		}
	}
	c.renderFragment(w, "form-"+kind, fv)
}

// hashFieldTTLText describes the expiry of one hash field, read with HTTL: "none",
// or the seconds left.
func hashFieldTTLText(s dbReader, key, field string) (string, error) {
	v, err := s.doOK("HTTL", key, "FIELDS", "1", field)
	if err != nil {
		return "", err
	}
	if len(v.Elems) == 1 && v.Elems[0].Type == ':' && v.Elems[0].Int >= 0 {
		return "expires in " + strconv.FormatInt(v.Elems[0].Int, 10) + "s", nil
	}
	return "none", nil
}

// readCommand is the console command that reads one element of a kind.
func readCommand(kind string) []string {
	return []string{map[string]string{"string": "GET", "hash": "HGET", "list": "LINDEX", "set": "SISMEMBER", "zset": "ZSCORE"}[kind]}
}

// locator returns the field, index or member that locates the element, or ""
// for a string.
func (fv editFormView) locator() string {
	return strings.Join([]string{fv.Field, fv.Index, fv.Member}, "")
}
