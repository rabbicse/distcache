// View models for the Explore page: they turn the key snapshots and diffs of
// a run into the rows, charts and bit grids that templates/explore.html
// prints. Diff marks come from the keyDiff; removed elements are appended to
// the after view so they can be shown struck through.

package web

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// exChartWidth is the width of the charts inside a before/after pane.
	exChartWidth = 420
	// exBitBytes is how many leading bytes the bit grid shows.
	exBitBytes = 64
)

// exRow is one table row of a key view; Mark is a diff class or "".
type exRow struct {
	Cells []string
	Mark  string
}

// exTable is one table of a key view.
type exTable struct {
	Title string
	Cols  []string
	Rows  []exRow
}

// bitCell is one bit of the bit grid.
type bitCell struct{ On, Changed bool }

// bitByte is one byte of the bit grid, most significant bit first.
type bitByte struct{ Cells []bitCell }

// exSide is the display form of one key snapshot.
type exSide struct {
	Key, Type, TypeClass, Encoding, TTL string
	Exists                              bool
	// Kind is one of none, text, json, bits, hll, table.
	Kind string
	// Text is a string value (hex when binary) and Binary marks that.
	Text   string
	Binary bool
	// Mark is the diff class of a whole-value change, or "".
	Mark   string
	Tree   jsonNode
	Bits   []bitByte
	Count  int64
	Tables []exTable
	Bars   *barsView
	Line   *timelineView
	Map    *scatterView
}

// exKeyView is one watched key of a run with both sides and its diff.
type exKeyView struct {
	Key, Summary  string
	Changed       bool
	Truncated     bool
	TruncatedNote string
	Items         []diffItem
	Before, After exSide
}

// exResultView is the data of the result fragment.
type exResultView struct {
	Steps  []stepResult
	Failed string
	Keys   []exKeyView
}

// buildResultView converts a run result into its template data. view is the
// example's View ("", "bits" or "geo").
func buildResultView(res runResult, view string) exResultView {
	out := exResultView{Steps: res.Steps, Failed: res.Failed}
	for i := range res.After {
		if i >= len(res.Before) || i >= len(res.Diffs) {
			break
		}
		b, a, d := res.Before[i], res.After[i], res.Diffs[i]
		kv := exKeyView{
			Key: showText(a.Key), Summary: d.Summary, Changed: !d.Empty(), Truncated: d.Truncated,
			TruncatedNote: fmt.Sprintf("compares only the first %d elements", snapMaxElems),
			Items:         d.Items,
			Before:        sideView(b, a, view, keyDiff{}, false),
			After:         sideView(a, b, view, d, true),
		}
		if kv.Summary == "" && !kv.Changed {
			kv.Summary = "no change"
		}
		out.Keys = append(out.Keys, kv)
	}
	return out
}

// diffMarks maps labels of added or changed items to their diff class.
func diffMarks(d keyDiff) map[string]string {
	m := map[string]string{}
	for _, it := range d.Items {
		if it.Mark != markRemoved {
			m[it.Label] = it.Mark
		}
	}
	return m
}

// sideView builds one pane. other is the snapshot on the opposite side (for
// changed bits); d and withDiff apply the diff marks and removed rows.
func sideView(s, other keySnap, view string, d keyDiff, withDiff bool) exSide {
	v := exSide{Key: showText(s.Key), Exists: s.Exists, Kind: "none", TTL: "none"}
	if !s.Exists {
		return v
	}
	v.Type, v.TypeClass, v.Encoding = s.Type, typeColor(s.Type), s.Encoding
	if s.TTL >= 0 {
		v.TTL = showTTL(s.TTL)
	}
	marks := map[string]string{}
	var removed []diffItem
	if withDiff {
		marks = diffMarks(d)
		for _, it := range d.Items {
			if it.Mark == markRemoved {
				removed = append(removed, it)
			}
		}
	}
	switch s.Type {
	case "string":
		v.stringView(s, other, view, marks)
	case "hash":
		rows := make([]exRow, len(s.Fields))
		for i, p := range s.Fields {
			l := showText(p.Field)
			rows[i] = exRow{Cells: []string{l, showText(p.Value)}, Mark: marks[l]}
		}
		v.addTable("", []string{"Field", "Value"}, rows, removed, false)
	case "list":
		rows := make([]exRow, len(s.Elems))
		for i, e := range s.Elems {
			l := fmt.Sprintf("[%d]", i)
			rows[i] = exRow{Cells: []string{l, showText(e)}, Mark: marks[l]}
		}
		v.addTable("", []string{"Index", "Value"}, rows, removed, false)
	case "set":
		rows := make([]exRow, len(s.Members))
		for i, m := range s.Members {
			l := showText(m)
			rows[i] = exRow{Cells: []string{l}, Mark: marks[l]}
		}
		v.addTable("", []string{"Member"}, rows, removed, true)
	case "zset":
		v.zsetView(s, view, marks, removed)
	case "stream":
		v.streamView(s, marks, removed)
	default:
		if mt := moduleType(s.Type); mt != nil && mt.InfoCommand != "" {
			rows := make([]exRow, len(s.Fields))
			for i, p := range s.Fields {
				l := showText(p.Field)
				rows[i] = exRow{Cells: []string{l, showText(p.Value)}, Mark: marks[l]}
			}
			v.addTable(mt.InfoCommand, []string{"Property", "Value"}, rows, removed, false)
			break
		}
		v.Kind, v.Text = "text", "(type "+showText(s.Type)+" is not shown)"
	}
	return v
}

// addTable appends a table of rows plus the removed items as struck-through
// rows. labelOnly makes removed rows carry only the label.
func (v *exSide) addTable(title string, cols []string, rows []exRow, removed []diffItem, labelOnly bool) {
	for _, it := range removed {
		if title != "" && strings.HasPrefix(it.Label, "group ") != (title == "Consumer groups") {
			continue
		}
		cells := []string{it.Label, it.Old}
		if labelOnly {
			cells = []string{it.Label}
		}
		rows = append(rows, exRow{Cells: cells, Mark: markRemoved})
	}
	v.Kind = "table"
	v.Tables = append(v.Tables, exTable{Title: title, Cols: cols, Rows: rows})
}

// stringView fills the text, JSON, bit-grid or HyperLogLog form of a string.
func (v *exSide) stringView(s, other keySnap, view string, marks map[string]string) {
	if s.Count > 0 || other.Count > 0 && len(s.Str) == 0 {
		v.Kind, v.Count, v.Mark = "hll", s.Count, marks["estimate"]
		return
	}
	v.Mark = marks["value"]
	if view == "bits" {
		v.Kind, v.Bits = "bits", bitGrid(s.Str, other.Str)
		return
	}
	if utf8.Valid(s.Str) {
		if tree, ok := parseJSONTree(s.Str); ok {
			v.Kind, v.Tree = "json", tree
			return
		}
	}
	rv := bytesView("bulk", s.Str)
	v.Kind, v.Text, v.Binary = "text", rv.Text, rv.Binary
}

// bitGrid lays out the first exBitBytes bytes of b, marking bits that differ
// from other (a missing byte counts as zero).
func bitGrid(b, other []byte) []bitByte {
	n := min(len(b), exBitBytes)
	if m := min(len(other), exBitBytes); m > n {
		n = m
	}
	at := func(s []byte, i int) byte {
		if i < len(s) {
			return s[i]
		}
		return 0
	}
	out := make([]bitByte, n)
	for i := range out {
		cur, old := at(b, i), at(other, i)
		for bit := 7; bit >= 0; bit-- {
			on := cur>>uint(bit)&1 == 1
			out[i].Cells = append(out[i].Cells, bitCell{On: on, Changed: on != (old>>uint(bit)&1 == 1)})
		}
	}
	return out
}

// zsetView fills a sorted set: bars, and for the geo view a map and
// position table.
func (v *exSide) zsetView(s keySnap, view string, marks map[string]string, removed []diffItem) {
	if view == "geo" && len(s.Geo) > 0 {
		pts := make([]geoPoint, len(s.Geo))
		rows := make([]exRow, len(s.Geo))
		for i, g := range s.Geo {
			l := showText(g.Member)
			pts[i] = geoPoint{Lon: g.Lon, Lat: g.Lat, Label: l + " " + geoText(g.Lon, g.Lat)}
			rows[i] = exRow{Cells: []string{l, geoText(g.Lon, g.Lat)}, Mark: marks[l]}
		}
		m := scatter("geo", pts, exChartWidth, 200)
		v.Map = &m
		v.addTable("", []string{"Member", "Position"}, rows, removed, false)
		return
	}
	items := make([]barItem, len(s.Scored))
	rows := make([]exRow, len(s.Scored))
	for i, m := range s.Scored {
		l := showText(m.Member)
		items[i] = barItem{Label: l, Text: scoreText(m.Score), Value: m.Score, Class: typeColor("zset")}
		rows[i] = exRow{Cells: []string{l, scoreText(m.Score)}, Mark: marks[l]}
	}
	b := hbars("zset", items, exChartWidth)
	v.Bars = &b
	v.addTable("", []string{"Member", "Score"}, rows, removed, false)
}

// streamView fills a stream: a timeline, the entries and the group table.
func (v *exSide) streamView(s keySnap, marks map[string]string, removed []diffItem) {
	var pts []timePoint
	rows := make([]exRow, len(s.Entries))
	for i, e := range s.Entries {
		rows[i] = exRow{Cells: []string{e.ID, entryText(e)}, Mark: marks[e.ID]}
		if ms, _, ok := strings.Cut(e.ID, "-"); ok {
			if n, err := strconv.ParseInt(ms, 10, 64); err == nil {
				pts = append(pts, timePoint{At: time.UnixMilli(n), Label: e.ID})
			}
		}
	}
	t := timeline("stream", pts, exChartWidth)
	v.Line = &t
	v.addTable("Entries", []string{"ID", "Fields"}, rows, removed, false)
	grows := make([]exRow, len(s.Groups))
	for i, g := range s.Groups {
		grows[i] = exRow{Cells: []string{showText(g.Name), groupText(g)}, Mark: marks["group "+showText(g.Name)]}
	}
	v.addTable("Consumer groups", []string{"Group", "State"}, grows, removed, false)
}
