// Keyspace overview: GET /keyspace samples the selected database and draws
// keys and memory by type, memory by key prefix and the expiry spread, plus
// a database selector (POST /keyspace/db) and per-database key counts. The
// sample is bounded in keys and time and is taken only when the page is
// loaded; a large database is scaled up and marked as an estimate. Every read
// goes through the browser session's data session, and key names reach HTML only through
// html/template.
package web

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// keyspaceMaxKeys is the most keys one overview samples.
	keyspaceMaxKeys = 10000
	// keyspaceBudget is the longest one overview spends sampling.
	keyspaceBudget = 500 * time.Millisecond
	// keyspaceScanCount is the SCAN COUNT hint of the sampler.
	keyspaceScanCount = "500"
	// topPrefixes is the number of key prefixes charted.
	topPrefixes = 15
	// noPrefix labels keys that have no text before a colon.
	noPrefix = "(no prefix)"
	// keyspaceChartWidth is the SVG width of the overview charts.
	keyspaceChartWidth = 560
)

// expiryLabels name the Expiry buckets of a keyspaceSample, in order.
var expiryLabels = [5]string{"no TTL", "< 1 min", "< 1 h", "< 1 day", "later"}

// keyspaceAfterScan is a test hook called with each SCAN reply's keys after
// they are read and before they are inspected.
var keyspaceAfterScan func([]string)

// typeTotals is the key count and memory of one key type.
type typeTotals struct {
	Keys, Mem int64
}

// prefixTotal is the key count and memory of one key prefix.
type prefixTotal struct {
	Prefix    string
	Keys, Mem int64
}

// keyspaceSample is the result of sampling one database. Counts are scaled to
// the whole database when only part of it was sampled.
type keyspaceSample struct {
	// Sampled is the number of keys inspected; DBSize the keys in the database.
	Sampled, DBSize int64
	// Estimated is set when the figures were scaled up from a partial sample.
	Estimated bool
	ByType    map[string]typeTotals
	// Prefixes holds the top prefixes by memory.
	Prefixes []prefixTotal
	// Expiry counts keys by remaining time, in expiryLabels order.
	Expiry [5]int64
}

// expiryBucket returns the Expiry index for a PTTL reply that is not -2.
func expiryBucket(pttl int64) int {
	switch {
	case pttl < 0:
		return 0
	case pttl < time.Minute.Milliseconds():
		return 1
	case pttl < time.Hour.Milliseconds():
		return 2
	case pttl < 24*time.Hour.Milliseconds():
		return 3
	}
	return 4
}

// keyPrefix returns the text before the first colon of k.
func keyPrefix(k string) string {
	if i := strings.IndexByte(k, ':'); i > 0 {
		return k[:i]
	}
	return noPrefix
}

// sampleKeyspace walks the selected database with SCAN and inspects up to
// maxKeys keys, stopping when the budget measured by now is spent. A key that
// vanishes, or whose inspection fails, is skipped.
func sampleKeyspace(s *session, maxKeys int, budget time.Duration, now func() time.Time) (keyspaceSample, error) {
	out := keyspaceSample{ByType: map[string]typeTotals{}}
	v, err := s.doOK("DBSIZE")
	if err != nil {
		return out, err
	}
	out.DBSize = v.Int
	start := now()
	expired := func() bool { return now().Sub(start) >= budget }
	prefixes := map[string]*prefixTotal{}
	seen := map[string]struct{}{}
	cursor := "0"
scan:
	for first := true; first || cursor != "0"; first = false {
		if out.Sampled >= int64(maxKeys) || expired() {
			break
		}
		r, err := s.doOK("SCAN", cursor, "COUNT", keyspaceScanCount)
		if err != nil {
			return out, err
		}
		if len(r.Elems) != 2 {
			return out, fmt.Errorf("SCAN: unexpected reply")
		}
		cursor = string(r.Elems[0].Str)
		var keys []string
		for _, e := range r.Elems[1].Elems {
			keys = append(keys, string(e.Str))
		}
		if room := maxKeys - int(out.Sampled); len(keys) > room {
			keys = keys[:room]
		}
		if keyspaceAfterScan != nil {
			keyspaceAfterScan(keys)
		}
		for _, k := range keys {
			if expired() {
				break scan
			}
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			typ, mem, pttl, ok := inspectKey(s, k)
			if !ok {
				continue
			}
			out.Sampled++
			t := out.ByType[typ]
			t.Keys++
			t.Mem += mem
			out.ByType[typ] = t
			p := prefixes[keyPrefix(k)]
			if p == nil {
				p = &prefixTotal{Prefix: keyPrefix(k)}
				prefixes[p.Prefix] = p
			}
			p.Keys++
			p.Mem += mem
			out.Expiry[expiryBucket(pttl)]++
		}
	}
	list := make([]prefixTotal, 0, len(prefixes))
	for _, p := range prefixes {
		list = append(list, *p)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Mem != list[j].Mem {
			return list[i].Mem > list[j].Mem
		}
		return list[i].Prefix < list[j].Prefix
	})
	if len(list) > topPrefixes {
		list = list[:topPrefixes]
	}
	out.Prefixes = list
	if out.Sampled < out.DBSize {
		out.Estimated = true
		if out.Sampled > 0 {
			scaleSample(&out)
		}
	}
	return out, nil
}

// scaleSample multiplies the sampled figures by DBSize / Sampled.
func scaleSample(o *keyspaceSample) {
	f := float64(o.DBSize) / float64(o.Sampled)
	sc := func(n int64) int64 { return int64(float64(n)*f + 0.5) }
	for k, t := range o.ByType {
		o.ByType[k] = typeTotals{Keys: sc(t.Keys), Mem: sc(t.Mem)}
	}
	for i := range o.Prefixes {
		o.Prefixes[i].Keys, o.Prefixes[i].Mem = sc(o.Prefixes[i].Keys), sc(o.Prefixes[i].Mem)
	}
	for i := range o.Expiry {
		o.Expiry[i] = sc(o.Expiry[i])
	}
}

// inspectKey reads the type, memory and remaining time of k. The bool is
// false when the key is gone or could not be read.
func inspectKey(s *session, k string) (typ string, mem, pttl int64, ok bool) {
	v, err := s.doOK("TYPE", k)
	if err != nil || string(v.Str) == "none" {
		return "", 0, 0, false
	}
	typ = string(v.Str)
	if v, err = s.doOK("MEMORY", "USAGE", k); err != nil || v.Null {
		return "", 0, 0, false
	}
	mem = v.Int
	if v, err = s.doOK("PTTL", k); err != nil || v.Int == -2 {
		return "", 0, 0, false
	}
	return typ, mem, v.Int, true
}

// dbOption is one entry of the database selector.
type dbOption struct {
	N        int
	Keys     int64
	Selected bool
}

// legendItem is one line of a stacked bar's legend.
type legendItem struct {
	Label, Text, Href, Class string
}

// keyspaceView is the data of the keyspace page.
type keyspaceView struct {
	// DB is the database of the browser session.
	DB int
	// ConsoleBehind is set when the console session is on another database,
	// ConsoleDB: it was busy or inside a transaction when the selector
	// switched, so it was left alone.
	ConsoleBehind bool
	ConsoleDB     int
	// CSRF is the session token for the database selector form.
	CSRF  string
	DBs   []dbOption
	Empty bool
	// Note describes the sample; Estimated adds the estimate marks.
	Note      string
	Estimated bool
	Types     stackedView
	Memory    stackedView
	// TypeLegend and MemoryLegend list the segments of the stacked bars.
	TypeLegend, MemoryLegend []legendItem
	Prefixes, Expiry         barsView
	// DBCounts is drawn only when more than one database holds keys.
	DBCounts   barsView
	HasDBCount bool
}

var infoDBRe = regexp.MustCompile(`(?m)^db(\d+):keys=(\d+)`)

// loadDBs lists the databases holding keys, plus the current one.
func loadDBs(s *session) ([]dbOption, int, error) {
	v, err := s.doOK("CLIENT", "INFO")
	if err != nil {
		return nil, 0, err
	}
	cur := 0
	for _, f := range strings.Fields(string(v.Str)) {
		if n, ok := strings.CutPrefix(f, "db="); ok {
			cur, _ = strconv.Atoi(n)
		}
	}
	if v, err = s.doOK("INFO", "keyspace"); err != nil {
		return nil, 0, err
	}
	var dbs []dbOption
	for _, m := range infoDBRe.FindAllStringSubmatch(string(v.Str), -1) {
		n, _ := strconv.Atoi(m[1])
		k, _ := strconv.ParseInt(m[2], 10, 64)
		dbs = append(dbs, dbOption{N: n, Keys: k})
	}
	if !hasDB(dbs, cur) {
		dbs = append(dbs, dbOption{N: cur})
	}
	sort.Slice(dbs, func(i, j int) bool { return dbs[i].N < dbs[j].N })
	for i := range dbs {
		dbs[i].Selected = dbs[i].N == cur
	}
	return dbs, cur, nil
}

// hasDB reports whether dbs lists database n.
func hasDB(dbs []dbOption, n int) bool {
	for _, d := range dbs {
		if d.N == n {
			return true
		}
	}
	return false
}

// escapeGlob escapes the glob metacharacters of s for a MATCH pattern.
func escapeGlob(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(`\*?[]`, s[i]) >= 0 {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// count formats n, marked as approximate when est is set.
func count(n int64, est bool, unit string) string {
	if est {
		return fmt.Sprintf("~%d %s (estimate)", n, unit)
	}
	return fmt.Sprintf("%d %s", n, unit)
}

// buildKeyspace lays out the charts of one sample.
func buildKeyspace(smp keyspaceSample, dbs []dbOption, cur int) *keyspaceView {
	kv := &keyspaceView{DB: cur, DBs: dbs, Empty: smp.DBSize == 0, Estimated: smp.Estimated}
	if smp.Estimated {
		kv.Note = fmt.Sprintf("Sampled %d of %d keys; the figures below are estimates scaled to the whole database.", smp.Sampled, smp.DBSize)
	} else {
		kv.Note = fmt.Sprintf("Sampled %d of %d keys.", smp.Sampled, smp.DBSize)
	}
	types := make([]string, 0, len(smp.ByType))
	for t := range smp.ByType {
		types = append(types, t)
	}
	sort.Strings(types)
	var keyItems, memItems []barItem
	for _, t := range types {
		tt := smp.ByType[t]
		href := "/keys?" + url.Values{"type": {t}}.Encode()
		keyItems = append(keyItems, barItem{Label: t, Text: count(tt.Keys, smp.Estimated, "keys"), Href: href, Class: typeColor(t), Value: float64(tt.Keys)})
		memItems = append(memItems, barItem{Label: t, Text: humanBytes(tt.Mem), Href: href, Class: typeColor(t), Value: float64(tt.Mem)})
	}
	kv.Types = stacked("keyspace-types", keyItems, keyspaceChartWidth)
	kv.Memory = stacked("keyspace-memory", memItems, keyspaceChartWidth)
	kv.TypeLegend, kv.MemoryLegend = legend(keyItems), legend(memItems)
	var pItems []barItem
	for _, p := range smp.Prefixes {
		it := barItem{Label: displayName(p.Prefix), Text: humanBytes(p.Mem) + ", " + count(p.Keys, smp.Estimated, "keys"), Class: typeColor(""), Value: float64(p.Mem)}
		if p.Prefix != noPrefix {
			it.Href = "/keys?" + url.Values{"pattern": {escapeGlob(p.Prefix) + ":*"}}.Encode()
		}
		pItems = append(pItems, it)
	}
	kv.Prefixes = hbars("keyspace-prefixes", pItems, keyspaceChartWidth)
	var eItems []barItem
	for i, n := range smp.Expiry {
		eItems = append(eItems, barItem{Label: expiryLabels[i], Text: count(n, smp.Estimated, "keys"), Class: typeColor(""), Value: float64(n)})
	}
	kv.Expiry = hbars("keyspace-expiry", eItems, keyspaceChartWidth)
	nonEmpty := 0
	var dItems []barItem
	for _, d := range dbs {
		if d.Keys > 0 {
			nonEmpty++
			dItems = append(dItems, barItem{Label: "db" + strconv.Itoa(d.N), Text: fmt.Sprintf("%d keys", d.Keys), Class: typeColor(""), Value: float64(d.Keys)})
		}
	}
	if nonEmpty > 1 {
		kv.HasDBCount = true
		kv.DBCounts = hbars("keyspace-dbs", dItems, keyspaceChartWidth)
	}
	return kv
}

// legend turns stacked-bar items into legend lines.
func legend(items []barItem) []legendItem {
	out := make([]legendItem, 0, len(items))
	for _, it := range items {
		out = append(out, legendItem{Label: it.Label, Text: it.Text, Href: it.Href, Class: it.Class})
	}
	return out
}

// handleKeyspace serves the keyspace overview.
func (c *Console) handleKeyspace(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.renderError(w, http.StatusServiceUnavailable, "No server session")
		return
	}
	dbs, cur, err := loadDBs(s)
	if err != nil {
		c.log.Warn("web keyspace dbs", "err", err)
		c.renderError(w, http.StatusInternalServerError, "Could not read the keyspace")
		return
	}
	smp, err := sampleKeyspace(s, keyspaceMaxKeys, keyspaceBudget, c.now)
	if err != nil {
		c.log.Warn("web keyspace sample", "err", err)
		c.renderError(w, http.StatusInternalServerError, "Could not read the keyspace")
		return
	}
	p := page{Title: "Keyspace", Active: "keyspace", Insecure: c.insecure(), Keyspace: buildKeyspace(smp, dbs, cur)}
	if cdb := int(s.consoleDB.Load()); cdb != cur {
		p.Keyspace.ConsoleDB, p.Keyspace.ConsoleBehind = cdb, true
	}
	p.CSRF, p.HXHeaders = s.csrf, hxHeaders(s.csrf)
	p.Keyspace.CSRF = s.csrf
	c.render(w, http.StatusOK, "layout.html", p)
}

// handleKeyspaceDB switches the browser session to another database. The
// data session always follows. The console session follows only when it is
// idle and has no open transaction: a SELECT sent during MULTI would be
// queued into the user's transaction, and a blocking console command holds
// the console lock. Otherwise the console is left alone and the keyspace
// page says so (see keyspaceView.ConsoleBehind).
func (c *Console) handleKeyspaceDB(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.renderError(w, http.StatusServiceUnavailable, "No server session")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		c.renderError(w, http.StatusBadRequest, "Request too large")
		return
	}
	db := r.PostFormValue("db")
	if !isDigits(db) || len(db) > 4 {
		c.renderError(w, http.StatusBadRequest, "Invalid database number")
		return
	}
	if v, err := s.do("SELECT", db); err != nil || v.Type == '-' {
		c.renderError(w, http.StatusBadRequest, "No such database")
		return
	}
	n, _ := strconv.Atoi(db) // isDigits and the length check keep it in range
	if s.mu.TryLock() {
		if !s.inMulti && s.console.DB() != n {
			if v, err := s.console.Exec("SELECT", db); err == nil && v.Type == '+' {
				s.consoleDB.Store(int32(n))
			}
		}
		s.mu.Unlock()
	}
	http.Redirect(w, r, "/keyspace", http.StatusSeeOther)
}
