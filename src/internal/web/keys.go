// Key browser: the paged key list (GET /keys), the key page (GET /key) with
// its header card, and the string, hash, list and set viewers. Every read goes
// through the browser session's data server.Session, never the keyspace
// directly.
//
// Key names travel in URLs as base64url without padding (the k parameter), so
// any byte string round-trips. Names and values reach HTML only through
// html/template; binary data is shown as hex. The zset, stream, geo and HLL
// viewers live in keys_views.go and plug in at fillViewer.

package web

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/web/edit"
)

const (
	// pageSize is the number of elements shown per page of a collection.
	pageSize = 100
	// stringCap is the longest string prefix the key page loads and shows.
	stringCap = 64 << 10
	// scanCount is the SCAN COUNT hint used by the key list.
	scanCount = "200"
	// ttlBarSpan is the remaining time that fills the TTL bar completely.
	ttlBarSpan = 24 * time.Hour
	// cellRunes is the longest value shown in a table cell, in runes.
	cellRunes = 300
	// jsonMaxNodes and jsonMaxDepth bound the JSON tree built for a string.
	jsonMaxNodes = 5000
	jsonMaxDepth = 64
	// listStripWidth and hashChartWidth are SVG widths in user units.
	listStripWidth = 420
	hashChartWidth = 480
	// setSampleSize is the SRANDMEMBER sample shown on the first set page.
	setSampleSize = "20"
	// maxPagedElements is the largest hash or set paged through HSCAN/SSCAN.
	// The server answers those commands with the whole collection, so above
	// this size the page shows a random sample instead of paging.
	maxPagedElements = 10000
	// bigSampleSize is the sample size shown for a collection above that limit.
	bigSampleSize = 100
)

// scanTypes are the type names SCAN TYPE accepts from the filter form.
var scanTypes = []string{"string", "hash", "list", "set", "zset", "stream"}

// errNoSession reports a request with no usable server session.
var errNoSession = errors.New("web: no server session")

// errSessionClosed reports a request that reached the data session after its
// browser session ended.
var errSessionClosed = errors.New("web: session closed")

// do runs one command on the browser session's data session (never the
// console's, see session), first selecting the browser's database when the
// data session is on another one.
func (s *session) do(args ...string) (resp.Value, error) {
	var v resp.Value
	err := s.withData(func(db *server.Session) error {
		var err error
		v, err = db.Exec(args...)
		return err
	})
	return v, err
}

// withData runs fn on the data session under its lock, after selecting the
// browser's database. A database change made by fn (a SELECT) becomes the
// browser's selection, as a SELECT in the console does.
func (s *session) withData(fn func(db *server.Session) error) error {
	if s.data == nil {
		return errNoSession
	}
	s.dataMu.Lock()
	defer s.dataMu.Unlock()
	if s.closed {
		return errSessionClosed
	}
	if want := int(s.selectedDB.Load()); s.data.DB() != want {
		v, err := s.data.Exec("SELECT", strconv.Itoa(want))
		if err != nil {
			return err
		}
		if v.Type == '-' || v.Type == '!' {
			return fmt.Errorf("SELECT %d: %s", want, v.Str)
		}
	}
	before := s.data.DB()
	err := fn(s.data)
	if after := s.data.DB(); after != before {
		s.selectedDB.Store(int32(after))
	}
	return err
}

// withDataIn runs fn on the data session under its lock in database db,
// then returns the session to the browser's selected database. It never
// changes selectedDB: an edit or a key page read names its database, it does
// not inherit or move the browser's. A failed return SELECT is logged and
// otherwise harmless, since withData selects again before its next command.
func (s *session) withDataIn(db int, fn func(d *server.Session) error) error {
	if s.data == nil {
		return errNoSession
	}
	s.dataMu.Lock()
	defer s.dataMu.Unlock()
	if s.closed {
		return errSessionClosed
	}
	if s.data.DB() != db {
		if err := switchDB(s.data, db); err != nil {
			return err
		}
	}
	err := fn(s.data)
	if want := int(s.selectedDB.Load()); s.data.DB() != want {
		if rerr := switchDB(s.data, want); rerr != nil && s.log != nil {
			s.log.Warn("web data session: could not return to the selected database", "db", want, "err", rerr)
		}
	}
	return err
}

// dbReader runs commands on a session's data session in one named database,
// whatever the browser selects meanwhile. The key page and its edit forms
// read through it, so every row and form belongs to the database the page
// shows.
type dbReader struct {
	s  *session
	db int
}

// in returns a dbReader for database db of s.
func (s *session) in(db int) dbReader { return dbReader{s: s, db: db} }

// do runs one command in the reader's database.
func (d dbReader) do(args ...string) (resp.Value, error) {
	var v resp.Value
	err := d.s.withDataIn(d.db, func(db *server.Session) error {
		var err error
		v, err = db.Exec(args...)
		return err
	})
	return v, err
}

// doOK is do with error replies turned into Go errors.
func (d dbReader) doOK(args ...string) (resp.Value, error) {
	return checkReply(args, d.do)
}

// checkReply runs args with do and turns an error reply into a Go error.
func checkReply(args []string, do func(...string) (resp.Value, error)) (resp.Value, error) {
	v, err := do(args...)
	if err != nil {
		return v, err
	}
	if v.Type == '-' || v.Type == '!' {
		return v, fmt.Errorf("%s: %s", args[0], v.Str)
	}
	return v, nil
}

// parseDB parses the db parameter of an edit form or URL: the database the
// page showed. It reports false when v is missing or not a database number.
func parseDB(v string) (int, bool) {
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || strconv.Itoa(n) != v {
		return 0, false
	}
	return n, true
}

// doOK is do with error replies turned into Go errors.
func (s *session) doOK(args ...string) (resp.Value, error) {
	return checkReply(args, s.do)
}

// encodeKey encodes a key name for the k query parameter.
func encodeKey(k string) string { return base64.RawURLEncoding.EncodeToString([]byte(k)) }

// decodeKey reverses encodeKey.
func decodeKey(s string) (string, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	return string(b), err
}

// displayName returns a key or field name fit for display: the name itself
// when it is printable UTF-8, else "0x" followed by hex.
func displayName(k string) string {
	if isPrintable([]byte(k), false) {
		return k
	}
	return fmt.Sprintf("0x% x", k)
}

// keyHeader is the summary shown at the top of every key page.
type keyHeader struct {
	// Key is the raw key name.
	Key string
	// Type is the TYPE reply and Encoding the OBJECT ENCODING reply.
	Type, Encoding string
	// Memory is the MEMORY USAGE figure, formatted; MemBytes the same in
	// bytes, -1 when the server did not say.
	Memory   string
	MemBytes int64
	// Compression is the OBJECT COMPRESSION reply of a string ("none",
	// "lz4", "deflate"); empty for other types.
	Compression string
	// TTLms is the remaining time in milliseconds, or -1 without an expiry.
	TTLms int64
	// TTLBar is the remaining time as a percentage of 24 h, at most 100. The
	// original TTL is not stored, so it cannot be relative to that.
	TTLBar int
	// Count is the element count (bytes for a string).
	Count int64
}

// countCommand maps a type to the command that counts its elements.
var countCommand = map[string]string{
	"string": "STRLEN", "hash": "HLEN", "list": "LLEN",
	"set": "SCARD", "zset": "ZCARD", "stream": "XLEN",
}

// loadHeader gathers the header for key. The bool is false when the key no
// longer exists.
func loadHeader(s dbReader, key string) (keyHeader, bool, error) {
	h := keyHeader{Key: key, TTLms: -1, MemBytes: -1}
	v, err := s.doOK("TYPE", key)
	if err != nil {
		return h, false, err
	}
	h.Type = string(v.Str)
	if h.Type == "none" {
		return h, false, nil
	}
	if v, err = s.doOK("PTTL", key); err != nil {
		return h, false, err
	}
	if v.Int == -2 {
		return h, false, nil
	}
	if v.Int >= 0 {
		h.TTLms = v.Int
		h.TTLBar = int(min(100, v.Int*100/ttlBarSpan.Milliseconds()))
	}
	if v, err = s.doOK("OBJECT", "ENCODING", key); err != nil {
		return h, false, err
	}
	if !v.Null {
		h.Encoding = string(v.Str)
	}
	if v, err = s.doOK("MEMORY", "USAGE", key); err != nil {
		return h, false, err
	}
	if !v.Null {
		h.Memory, h.MemBytes = humanBytes(v.Int), v.Int
	}
	if h.Type == "string" {
		// GET and GETRANGE return the decompressed bytes; this says how the
		// value is held in memory.
		if v, err = s.do("OBJECT", "COMPRESSION", key); err == nil && v.Type != '-' && !v.Null {
			h.Compression = string(v.Str)
		}
	}
	cmd := countCommand[h.Type]
	if mt := moduleType(h.Type); cmd == "" && mt != nil {
		cmd = mt.CountCommand
	}
	if cmd != "" {
		if v, err = s.doOK(cmd, key); err != nil {
			return h, false, err
		}
		h.Count = v.Int
	}
	return h, true, nil
}

// formatTTL renders a remaining time in milliseconds compactly.
func formatTTL(ms int64) string {
	if ms < 0 {
		return "no expiry"
	}
	d := time.Duration(ms) * time.Millisecond
	switch {
	case d < time.Second:
		return fmt.Sprintf("%d ms", ms)
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d m %d s", int(d.Minutes()), int(d.Seconds())%60)
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h %d m", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d d %d h", int(d.Hours())/24, int(d.Hours())%24)
}

// keyRow is one line of the key list.
type keyRow struct {
	Name, Href, Type, TypeClass, TTL, Mem string
	// Empty marks a blank name, shown as a placeholder label.
	Empty bool
	// MemBytes is the MEMORY USAGE figure, -1 when the server did not say;
	// Bar is the same on memBar's log scale, 0 to 100.
	MemBytes int64
	Bar      int
	// Compression names the codec of a compressed string value ("lz4",
	// "deflate"); empty otherwise.
	Compression string
}

// The size bar runs on a log scale from memBarLow to memBarHigh, so keys of
// a few bytes and of many megabytes are both visible and two rows compare
// the same way on every page of the list.
const (
	memBarLow  = 32
	memBarHigh = 64 << 20
)

// memBar maps a memory figure to the size bar's width, 0 to 100. Any known
// size gets at least a sliver.
func memBar(n int64) int {
	if n <= 0 {
		return 0
	}
	f := math.Log2(float64(n)/memBarLow) / math.Log2(memBarHigh/memBarLow)
	return int(min(100, max(2, math.Round(f*100))))
}

// isBlankName reports whether a key name has nothing visible to show.
func isBlankName(k string) bool { return strings.TrimSpace(k) == "" }

// sampleNote explains a random sample shown in place of paging.
func sampleNote(count int64) string {
	return fmt.Sprintf("This collection has %d entries, too many to page here; this is a random sample of %d. Use the console (HSCAN, SSCAN, HGET and friends) for specific entries.", count, bigSampleSize)
}

// keysView is the data of the key list page and its rows fragment.
type keysView struct {
	Pattern, Type string
	Types         []string
	Rows          []keyRow
	// Next is the link that loads the following batch; empty at the end.
	Next string
	// Totals is the strip above the list, nil when INFO failed; it is only
	// loaded for the full page.
	Totals *keysTotals
	// Shown is the running total of the rows listed so far.
	Shown shownTotals
}

// handleKeys serves the key list, or only the rows when htmx asks.
func (c *Console) handleKeys(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.renderError(w, http.StatusServiceUnavailable, "No server session")
		return
	}
	q := r.URL.Query()
	kv := &keysView{Pattern: q.Get("pattern"), Type: q.Get("type"), Types: scanTypes, Shown: parseShown(q.Get("sn"), q.Get("sb"))}
	cursor := q.Get("cursor")
	if cursor == "" {
		cursor = "0"
	}
	if !isDigits(cursor) {
		c.renderError(w, http.StatusBadRequest, "Invalid cursor")
		return
	}
	if kv.Type != "" && !slices.Contains(scanTypes, kv.Type) {
		c.renderError(w, http.StatusBadRequest, "Unknown key type")
		return
	}
	args := []string{"SCAN", cursor}
	if kv.Pattern != "" && kv.Pattern != "*" {
		args = append(args, "MATCH", kv.Pattern)
	}
	args = append(args, "COUNT", scanCount)
	if kv.Type != "" {
		args = append(args, "TYPE", kv.Type)
	}
	v, err := s.doOK(args...)
	if err != nil || v.Type != '*' || len(v.Elems) != 2 {
		c.log.Warn("web keys scan", "err", err)
		c.renderError(w, http.StatusInternalServerError, "Could not list keys")
		return
	}
	for _, k := range v.Elems[1].Elems {
		row, ok, err := c.keyRow(s, string(k.Str))
		if err != nil {
			c.log.Warn("web keys row", "err", err)
			c.renderError(w, http.StatusInternalServerError, "Could not list keys")
			return
		}
		if ok {
			kv.Rows = append(kv.Rows, row)
			kv.Shown.Keys++
			kv.Shown.Bytes += max(0, row.MemBytes)
		}
	}
	if next := string(v.Elems[0].Str); next != "0" {
		kv.Next = "/keys?" + url.Values{"pattern": {kv.Pattern}, "type": {kv.Type}, "cursor": {next},
			"sn": {strconv.FormatInt(kv.Shown.Keys, 10)}, "sb": {strconv.FormatInt(kv.Shown.Bytes, 10)}}.Encode()
	}
	if r.Header.Get("HX-Request") == "" {
		if kv.Totals, err = loadKeysTotals(s); err != nil {
			c.log.Warn("web keys totals", "err", err)
		}
	}
	p := page{Title: "Keys", Active: "keys", Insecure: c.insecure(), Keys: kv}
	p.setSession(s)
	name := "layout.html"
	if r.Header.Get("HX-Request") != "" {
		name = "keyrows-fragment"
	}
	c.render(w, http.StatusOK, name, p)
}

// keyRow loads the list columns for one key; the bool is false when the key
// vanished since SCAN returned it.
func (c *Console) keyRow(s *session, k string) (keyRow, bool, error) {
	row := keyRow{Name: displayName(k), Href: "/key?k=" + encodeKey(k), Empty: isBlankName(k), MemBytes: -1}
	v, err := s.doOK("TYPE", k)
	if err != nil {
		return row, false, err
	}
	if row.Type = string(v.Str); row.Type == "none" {
		return row, false, nil
	}
	row.TypeClass = typeColor(row.Type)
	if v, err = s.doOK("PTTL", k); err != nil {
		return row, false, err
	}
	if v.Int == -2 {
		return row, false, nil
	}
	row.TTL = formatTTL(v.Int)
	if v, err = s.doOK("MEMORY", "USAGE", k); err != nil {
		return row, false, err
	}
	if !v.Null {
		row.Mem, row.MemBytes, row.Bar = humanBytes(v.Int), v.Int, memBar(v.Int)
	}
	if row.Type == "string" {
		// An error reply (compression unsupported or the key just went)
		// only leaves the badge off.
		if v, err = s.do("OBJECT", "COMPRESSION", k); err == nil && v.Type != '-' && !v.Null {
			if c := string(v.Str); c != "none" {
				row.Compression = c
			}
		}
	}
	return row, true, nil
}

// isDigits reports whether s is a non-empty run of ASCII digits.
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// keyView is the data of the key page.
type keyView struct {
	Header keyHeader
	// Name is the displayable key name; TypeClass the badge colour class.
	Name, TypeClass string
	// K is the encoded key name for the key-level edit forms.
	K string
	// DB is the database the page shows; every edit form and form URL
	// carries it, so an edit runs where the user looked.
	DB int
	// Empty marks a blank key name, shown as a placeholder label.
	Empty      bool
	TTLText    string
	CountLabel string
	// Size compares the value's own bytes with what it takes in memory.
	Size *sizeView
	// Viewer names the viewer template and fills data-viewer.
	Viewer string
	Str    *stringView
	Hash   *hashView
	List   *listView
	Set    *setView
	Zset   *zsetView
	Stream *streamView
	HLL    *hllView
	Module *moduleView
}

// TTLState is "expiring" when the key has an expiry and "persistent" when not;
// edit guards compare it against the live key.
func (kv *keyView) TTLState() string {
	if kv.Header.TTLms >= 0 {
		return "expiring"
	}
	return "persistent"
}

// keyQuery carries the paging parameters of a key page request.
type keyQuery struct {
	Key, Cursor, View string
	// After is the stream ID a stream page starts after; empty for the first page.
	After string
	Page  int
}

// hrefAfter builds a link to the same stream key starting after id.
func (q keyQuery) hrefAfter(id string) string {
	v := url.Values{"k": {encodeKey(q.Key)}}
	if id != "" {
		v.Set("after", id)
	}
	return "/key?" + v.Encode()
}

// href builds a link to the same key with the given paging parameters.
func (q keyQuery) href(cursor string, page int, view string) string {
	v := url.Values{"k": {encodeKey(q.Key)}}
	if cursor != "" && cursor != "0" {
		v.Set("cursor", cursor)
	}
	if page > 1 {
		v.Set("page", strconv.Itoa(page))
	}
	if view != "" {
		v.Set("view", view)
	}
	return "/key?" + v.Encode()
}

// handleKey serves the key page.
func (c *Console) handleKey(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.renderError(w, http.StatusServiceUnavailable, "No server session")
		return
	}
	qs := r.URL.Query()
	key, err := decodeKey(qs.Get("k"))
	if err != nil || !qs.Has("k") {
		c.renderError(w, http.StatusBadRequest, "Invalid key parameter")
		return
	}
	q := keyQuery{Key: key, Cursor: qs.Get("cursor"), View: qs.Get("view"), Page: 1}
	if q.Cursor == "" {
		q.Cursor = "0"
	}
	if after := qs.Get("after"); after != "" {
		if !streamAfterRe.MatchString(after) {
			c.renderError(w, http.StatusBadRequest, "Invalid stream ID")
			return
		}
		q.After = after
	}
	if n, err := strconv.Atoi(qs.Get("page")); err == nil && n > 1 {
		q.Page = n
	}
	if !isDigits(q.Cursor) {
		c.renderError(w, http.StatusBadRequest, "Invalid cursor")
		return
	}
	kv, status, msg := c.buildKeyView(s.in(int(s.selectedDB.Load())), q)
	if kv == nil {
		c.renderError(w, status, msg)
		return
	}
	p := page{Title: "Key", Active: "keys", Insecure: c.insecure(), Key: kv}
	p.setSession(s)
	c.render(w, http.StatusOK, "layout.html", p)
}

// buildKeyView loads the key page data for q from the database of s. It returns a nil view with an
// HTTP status and message when the key cannot be shown.
func (c *Console) buildKeyView(s dbReader, q keyQuery) (*keyView, int, string) {
	key := q.Key
	h, ok, err := loadHeader(s, key)
	if err != nil {
		c.log.Warn("web key header", "err", err)
		return nil, http.StatusInternalServerError, "Could not read the key"
	}
	if !ok {
		return nil, http.StatusNotFound, "Key not found; it may have expired or been deleted"
	}
	kv := &keyView{
		Header: h, K: encodeKey(key), DB: s.db, Name: displayName(key), Empty: isBlankName(key), TypeClass: typeColor(h.Type), Viewer: h.Type,
		TTLText: formatTTL(h.TTLms), CountLabel: "Elements",
	}
	if h.Type == "string" {
		kv.CountLabel = "Bytes"
	}
	kv.Size = buildSize(h)
	if err := fillViewer(s, kv, q); err != nil {
		c.log.Warn("web key viewer", "type", h.Type, "err", err)
		return nil, http.StatusInternalServerError, "Could not read the key"
	}
	return kv, http.StatusOK, ""
}

// fillViewer loads the type-specific part of the key page. A new viewer adds
// a case here and a template under key.html. A string holding a HyperLogLog
// switches kv.Viewer to "hll"; a registered module type uses the generic
// "module" viewer.
func fillViewer(s dbReader, kv *keyView, q keyQuery) error {
	var err error
	switch kv.Header.Type {
	case "string":
		var hll bool
		if hll, err = isHLL(s, kv.Header.Key); err == nil && hll {
			if kv.HLL, err = loadHLL(s, kv.Header.Key); err == nil && kv.HLL != nil {
				kv.Viewer = "hll"
				return nil
			}
		}
		if err == nil {
			kv.Str, err = loadString(s, kv.Header, q)
		}
	case "hash":
		kv.Hash, err = loadHash(s, kv.Header, q)
	case "list":
		kv.List, err = loadList(s, kv.Header, q)
	case "set":
		kv.Set, err = loadSet(s, kv.Header, q)
	case "zset":
		kv.Zset, err = loadZset(s, kv.Header, q)
	case "stream":
		kv.Stream, err = loadStream(s, kv.Header, q)
	default:
		if mt := moduleType(kv.Header.Type); mt != nil {
			kv.Viewer = "module"
			kv.Module = &moduleView{Display: cmp.Or(mt.Display, mt.Name), Command: mt.InfoCommand}
			kv.Module.Props, err = moduleProps(s.doOK, mt, kv.Header.Key)
		}
	}
	return err
}

// jsonNode is one node of the pretty-printed JSON tree.
type jsonNode struct {
	Name     string
	HasName  bool
	Kind     string // object, array, string, number, bool or null
	Text     string // scalar text
	Count    int    // children of a container
	Open     bool
	Children []jsonNode
}

// IsContainer reports whether the node is an object or array.
func (n jsonNode) IsContainer() bool { return n.Kind == "object" || n.Kind == "array" }

// parseJSONTree parses b into a tree, keeping key order. It reports false
// unless b is a single object or array within the node and depth limits.
func parseJSONTree(b []byte) (jsonNode, bool) {
	t := bytes.TrimSpace(b)
	if len(t) == 0 || (t[0] != '{' && t[0] != '[') || !json.Valid(t) {
		return jsonNode{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(t))
	dec.UseNumber()
	nodes := 0
	n, err := readJSON(dec, 0, &nodes)
	if err != nil {
		return jsonNode{}, false
	}
	n.Open = true
	return n, true
}

// errJSONLimit reports a document too large or deep for the tree view.
var errJSONLimit = errors.New("json tree limit")

// readJSON reads one value from dec.
func readJSON(dec *json.Decoder, depth int, nodes *int) (jsonNode, error) {
	if *nodes++; *nodes > jsonMaxNodes || depth > jsonMaxDepth {
		return jsonNode{}, errJSONLimit
	}
	tok, err := dec.Token()
	if err != nil {
		return jsonNode{}, err
	}
	switch t := tok.(type) {
	case json.Delim:
		n := jsonNode{Kind: "array"}
		if t == '{' {
			n.Kind = "object"
		}
		for dec.More() {
			name := ""
			if t == '{' {
				kt, err := dec.Token()
				if err != nil {
					return n, err
				}
				name, _ = kt.(string)
			}
			child, err := readJSON(dec, depth+1, nodes)
			if err != nil {
				return n, err
			}
			child.Name, child.HasName = name, t == '{'
			n.Children = append(n.Children, child)
		}
		if _, err := dec.Token(); err != nil { // closing delimiter
			return n, err
		}
		n.Count = len(n.Children)
		return n, nil
	case string:
		return jsonNode{Kind: "string", Text: t}, nil
	case json.Number:
		return jsonNode{Kind: "number", Text: t.String()}, nil
	case bool:
		return jsonNode{Kind: "bool", Text: strconv.FormatBool(t)}, nil
	}
	return jsonNode{Kind: "null", Text: "null"}, nil
}

// stringView is the string viewer: JSON tree, text or hex.
type stringView struct {
	// Mode is json, text or hex.
	Mode string
	Text string
	Tree *jsonNode
	// Note is set when the value was cut at stringCap.
	Note string
	// Views are the "View as" choices; ViewNote says why the chosen view
	// could not be used.
	Views    []viewLink
	ViewNote string
	// K is the encoded key name for edit forms.
	K string
	// FormURL loads the edit form, which carries the value and its checksum.
	FormURL string
	// Editable is set when the whole value is loaded and is text; EditNote
	// says why not otherwise.
	Editable bool
	EditNote string
	// ConsoleLink opens GET key in the console when the value is too large
	// to edit here.
	ConsoleLink string
}

// loadString reads at most stringCap bytes of the value.
func loadString(s dbReader, h keyHeader, q keyQuery) (*stringView, error) {
	v, err := s.doOK("GETRANGE", h.Key, "0", strconv.Itoa(stringCap-1))
	if err != nil {
		return nil, err
	}
	b := v.Str
	cut := h.Count > int64(len(b))
	sv := &stringView{K: encodeKey(h.Key)}
	switch {
	case cut:
		sv.EditNote = "too large to edit here"
		sv.ConsoleLink = consoleLink([]string{"GET", h.Key})
	case !formSafe(string(b)):
		sv.EditNote = "not editable here: binary or carriage-return value"
		sv.ConsoleLink = consoleLink([]string{"GET", h.Key})
	default:
		sv.Editable, sv.FormURL = true, formURL("string", h.Key, s.db)
	}
	if cut {
		sv.Note = fmt.Sprintf("showing %s of %s", humanBytes(int64(len(b))), humanBytes(h.Count))
	}
	sv.Mode, sv.ViewNote = pickStringView(b, cut, q.View, sv)
	if sv.Mode == "hex" {
		sv.Text = fmt.Sprintf("% x", b)
	} else if sv.Mode == "text" {
		sv.Text = strings.ToValidUTF8(string(b), "�")
	}
	cur := q.View
	if !slices.Contains(stringViews, cur) {
		cur = ""
	}
	for _, v := range stringViews {
		label := v
		if v == "" {
			label = "auto"
		}
		sv.Views = append(sv.Views, viewLink{Label: label, Href: q.href("", 1, v), Current: v == cur})
	}
	return sv, nil
}

// stringViews are the string viewer's "View as" choices; "" is automatic.
var stringViews = []string{"", "text", "json", "protobuf", "hex"}

// viewLink is one "View as" choice.
type viewLink struct {
	Label, Href string
	Current     bool
}

// pickStringView chooses how to show b: the requested view when the value
// fits it, else the automatic choice (JSON, then text, then protobuf, then
// hex) with a note saying why. It fills sv.Tree for json and protobuf.
func pickStringView(b []byte, cut bool, want string, sv *stringView) (mode, note string) {
	switch want {
	case "hex":
		return "hex", ""
	case "text":
		return "text", ""
	case "json":
		if !cut && jsonOK(b, sv) {
			return "json", ""
		}
		note = "Not a JSON object or array"
	case "protobuf":
		if !cut {
			if t, ok := decodeProtoTree(b); ok {
				sv.Tree = &t
				return "protobuf", ""
			}
		}
		note = "Does not parse as a protobuf message"
	}
	if cut && note != "" {
		note += " (only the first part of the value is loaded)"
	}
	switch {
	case !cut && jsonOK(b, sv):
		return "json", note
	case isPrintable(b, cut):
		return "text", note
	}
	if !cut {
		if t, ok := decodeProtoTree(b); ok {
			sv.Tree = &t
			return "protobuf", note
		}
	}
	return "hex", note
}

// jsonOK fills sv.Tree when b is a JSON object or array.
func jsonOK(b []byte, sv *stringView) bool {
	n, ok := parseJSONTree(b)
	if ok {
		sv.Tree = &n
	}
	return ok
}

// cellText renders a bulk reply for a table cell.
func cellText(v resp.Value) (string, bool) {
	rv := viewOf(v)
	return shorten(rv.Text, cellRunes), rv.Binary
}

// pager holds the previous and next links of a paged viewer.
type pager struct {
	Prev, Next string
	Page       int
}

// hashRow is one field of the hash viewer.
type hashRow struct {
	Field, Value string
	Binary       bool
	// FieldRaw is the field name bytes for edit forms. CanEdit and CanDelete
	// say whether the row round-trips through a form.
	FieldRaw           string
	CanEdit, CanDelete bool
	// FormURL loads the edit form, which carries the value and its checksum.
	FormURL string
	// K is the encoded key name and DB the database for the row's edit forms.
	K  string
	DB int
	// ConsoleLink opens HGET for the row in the console; shown when it cannot be edited.
	ConsoleLink string
}

// hashView is the hash viewer: a table plus a value-length chart.
type hashView struct {
	// Note is set when a random sample replaces paging.
	Note  string
	Rows  []hashRow
	Chart barsView
	// K is the encoded key name and DB the database for edit forms.
	K  string
	DB int
	pager
}

// scanPage reads one page of HSCAN/SSCAN (unit is 2 for hash, 1 for set). A
// server that answers the whole collection at cursor 0 is paged here instead,
// in sorted order so pages stay stable.
func scanPage(s dbReader, cmd string, unit int, q keyQuery) (elems []resp.Value, p pager, err error) {
	v, err := s.doOK(cmd, q.Key, q.Cursor, "COUNT", strconv.Itoa(pageSize))
	if err != nil {
		return nil, p, err
	}
	if v.Type != '*' || len(v.Elems) != 2 {
		return nil, p, fmt.Errorf("%s: unexpected reply", cmd)
	}
	next, items := string(v.Elems[0].Str), v.Elems[1].Elems
	p.Page = q.Page
	if q.Cursor != "0" || next != "0" {
		if next != "0" {
			p.Next = q.href(next, 1, "")
		}
		return items, p, nil
	}
	n := len(items) / unit
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	slices.SortFunc(idx, func(a, b int) int { return bytes.Compare(items[a*unit].Str, items[b*unit].Str) })
	start := min((q.Page-1)*pageSize, n)
	end := min(start+pageSize, n)
	for _, i := range idx[start:end] {
		elems = append(elems, items[i*unit:(i+1)*unit]...)
	}
	if q.Page > 1 {
		p.Prev = q.href("", q.Page-1, "")
	}
	if end < n {
		p.Next = q.href("", q.Page+1, "")
	}
	return elems, p, nil
}

// flattenPairs turns RESP3 [field, value] pair arrays into a flat field,
// value list; RESP2 replies are already flat.
func flattenPairs(in []resp.Value) []resp.Value {
	var out []resp.Value
	for _, e := range in {
		if e.Type == '*' {
			out = append(out, e.Elems...)
		} else {
			out = append(out, e)
		}
	}
	return out
}

// sortPairs sorts a flat field, value list by field.
func sortPairs(flat []resp.Value) {
	n := len(flat) / 2
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	slices.SortFunc(idx, func(a, b int) int { return bytes.Compare(flat[2*a].Str, flat[2*b].Str) })
	out := make([]resp.Value, 0, 2*n)
	for _, i := range idx {
		out = append(out, flat[2*i], flat[2*i+1])
	}
	copy(flat, out)
}

// newHashRow builds the viewer row for one field and value of key in
// database db.
func newHashRow(key string, db int, field, val resp.Value) hashRow {
	text, bin := cellText(val)
	raw, name := string(val.Str), string(field.Str)
	nameOK := formSafeName(name)
	return hashRow{
		Field: displayName(name), Value: text, Binary: bin, FieldRaw: name,
		CanDelete: nameOK, CanEdit: nameOK && editableText(raw, bin), K: encodeKey(key), DB: db,
		FormURL:     formURL("hash", key, db, "field", name),
		ConsoleLink: consoleLink([]string{"HGET", key, name}),
	}
}

// loadHash reads one page of fields.
func loadHash(s dbReader, h keyHeader, q keyQuery) (*hashView, error) {
	var elems []resp.Value
	hv := &hashView{K: encodeKey(h.Key), DB: s.db}
	if h.Count > maxPagedElements {
		v, err := s.doOK("HRANDFIELD", h.Key, strconv.Itoa(bigSampleSize), "WITHVALUES")
		if err != nil {
			return nil, err
		}
		elems = flattenPairs(v.Elems)
		sortPairs(elems)
		hv.Note = sampleNote(h.Count)
	} else {
		var err error
		if elems, hv.pager, err = scanPage(s, "HSCAN", 2, q); err != nil {
			return nil, err
		}
	}
	var items []barItem
	for i := 0; i+1 < len(elems); i += 2 {
		hv.Rows = append(hv.Rows, newHashRow(h.Key, s.db, elems[i], elems[i+1]))
		items = append(items, barItem{
			Label: displayName(string(elems[i].Str)), Text: fmt.Sprintf("%d bytes", len(elems[i+1].Str)),
			Value: float64(len(elems[i+1].Str)), Class: typeColor("hash"),
		})
	}
	hv.Chart = hbars("hash value length", items, hashChartWidth)
	return hv, nil
}

// listRow is one element of the list viewer.
type listRow struct {
	// Index is the absolute position in the list.
	Index  int
	Value  string
	Binary bool
	// OldSum is the checksum of the element as listed, which a delete checks;
	// CanEdit says whether it round-trips through a form.
	OldSum  string
	CanEdit bool
	// FormURL loads the edit form, which carries the element and its checksum.
	FormURL string
	// ConsoleLink opens LINDEX for the row in the console.
	ConsoleLink string
}

// listView is the list viewer: a table and a strip locating the page in the list.
type listView struct {
	Rows  []listRow
	Strip stackedView
	pager
	Range string
	// K is the encoded key name and DB the database for edit forms.
	K  string
	DB int
}

// loadList reads one page of elements.
func loadList(s dbReader, h keyHeader, q keyQuery) (*listView, error) {
	start := (q.Page - 1) * pageSize
	v, err := s.doOK("LRANGE", h.Key, strconv.Itoa(start), strconv.Itoa(start+pageSize-1))
	if err != nil {
		return nil, err
	}
	lv := &listView{pager: pager{Page: q.Page}, K: encodeKey(h.Key), DB: s.db}
	for i, e := range v.Elems {
		text, bin := cellText(e)
		lv.Rows = append(lv.Rows, listRow{
			Index: start + i, Value: text, Binary: bin, OldSum: edit.Sum(e.Str), FormURL: formURL("list", h.Key, s.db, "index", strconv.Itoa(start+i)),
			CanEdit:     editableText(string(e.Str), bin),
			ConsoleLink: consoleLink([]string{"LINDEX", h.Key, strconv.Itoa(start + i)}),
		})
	}
	shown := int64(len(lv.Rows))
	before := min(int64(start), h.Count)
	after := max(h.Count-before-shown, 0)
	if shown > 0 {
		lv.Range = fmt.Sprintf("items %d to %d of %d", start+1, start+int(shown), h.Count)
	} else {
		lv.Range = fmt.Sprintf("no items on this page (list has %d)", h.Count)
	}
	lv.Strip = stacked("list position", []barItem{
		{Label: "before", Text: fmt.Sprintf("%d items", before), Value: float64(before), Class: typeColor("")},
		{Label: "this page", Text: lv.Range, Value: float64(shown), Class: typeColor("list")},
		{Label: "after", Text: fmt.Sprintf("%d items", after), Value: float64(after), Class: typeColor("")},
	}, listStripWidth)
	if q.Page > 1 {
		lv.Prev = q.href("", q.Page-1, "")
	}
	if int64(start)+shown < h.Count {
		lv.Next = q.href("", q.Page+1, "")
	}
	return lv, nil
}

// setRow is one member of the set viewer.
type setRow struct {
	Member string
	Binary bool
	// Raw is the member name for edit forms and CanEdit whether it
	// round-trips through a form.
	Raw     string
	CanEdit bool
	// FormURL loads the edit form.
	FormURL string
	// K is the encoded key name for the row's edit forms.
	K string
	// ConsoleLink opens SISMEMBER for the row in the console.
	ConsoleLink string
}

// newSetRow builds the viewer row for one member of key in database db.
func newSetRow(key string, db int, member resp.Value) setRow {
	text, bin := cellText(member)
	m := string(member.Str)
	return setRow{
		Member: text, Binary: bin, Raw: m, K: encodeKey(key), FormURL: formURL("set", key, db, "member", m),
		CanEdit:     formSafeName(m) && editableText(m, bin),
		ConsoleLink: consoleLink([]string{"SISMEMBER", key, m}),
	}
}

// setView is the set viewer: a member table, plus a random sample on page 1.
type setView struct {
	// Note is set when a random sample replaces paging.
	Note   string
	Rows   []setRow
	Sample []setRow
	// K is the encoded key name and DB the database for edit forms.
	K  string
	DB int
	pager
}

// loadSet reads one page of members.
func loadSet(s dbReader, h keyHeader, q keyQuery) (*setView, error) {
	sv := &setView{K: encodeKey(h.Key), DB: s.db}
	var elems []resp.Value
	if h.Count > maxPagedElements {
		v, err := s.doOK("SRANDMEMBER", h.Key, strconv.Itoa(bigSampleSize))
		if err != nil {
			return nil, err
		}
		elems = v.Elems
		slices.SortFunc(elems, func(a, b resp.Value) int { return bytes.Compare(a.Str, b.Str) })
		sv.Note = sampleNote(h.Count)
	} else {
		var err error
		if elems, sv.pager, err = scanPage(s, "SSCAN", 1, q); err != nil {
			return nil, err
		}
	}
	for _, e := range elems {
		sv.Rows = append(sv.Rows, newSetRow(h.Key, s.db, e))
	}
	if sv.Note == "" && q.Cursor == "0" && q.Page == 1 {
		v, err := s.doOK("SRANDMEMBER", h.Key, setSampleSize)
		if err != nil {
			return nil, err
		}
		for _, e := range v.Elems {
			text, bin := cellText(e)
			sv.Sample = append(sv.Sample, setRow{Member: text, Binary: bin})
		}
	}
	return sv, nil
}

// formURL returns the URL that loads the edit form of one element of key in
// database db: kind is string, hash, list, set or zset and kv alternates
// parameter names and values that locate the element.
func formURL(kind, key string, db int, kv ...string) string {
	q := url.Values{"k": {encodeKey(key)}, "kind": {kind}, "db": {strconv.Itoa(db)}}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	return "/key/form?" + q.Encode()
}

// editableText reports whether a cell value can be edited in a form: shown in
// not binary and valid UTF-8 so it survives the round trip through HTML. The
// size limit is checked when the form is saved.
func editableText(raw string, binary bool) bool {
	return !binary && formSafe(raw)
}

// formSafe reports whether raw survives a round trip through an HTML form
// field: printable UTF-8 without a carriage return, which browsers rewrite.
func formSafe(raw string) bool {
	return isPrintable([]byte(raw), false) && !strings.Contains(raw, "\r")
}

// formSafeName is formSafe for a field or member name, which must also be
// non-empty and a single line (it travels in a hidden input).
func formSafeName(name string) bool {
	return name != "" && formSafe(name) && !strings.Contains(name, "\n")
}
