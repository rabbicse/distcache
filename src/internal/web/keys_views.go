// Key viewers for sorted sets (with geo detection), streams and HyperLogLog
// strings. Like the viewers in keys.go they read only through the browser
// session and hand every member name and value to html/template.

package web

import (
	"bytes"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

const (
	// zsetChartWidth, streamChartWidth, geoMapWidth and geoMapHeight are SVG
	// sizes in user units.
	zsetChartWidth   = 480
	streamChartWidth = 480
	geoMapWidth      = 480
	geoMapHeight     = 280
	// geoProbeMembers is how many members geo detection checks with GEOPOS.
	geoProbeMembers = 10
	// geoScoreLimit is the exclusive upper bound of a geohash score (2^52).
	geoScoreLimit = float64(1 << 52)
	// geoScoreFloor is the smallest score treated as a geohash. A lower one
	// decodes to the far south-west corner of the map (west of 174W, south of
	// 82S), where no real data lives, so it is much more likely an ordinary
	// small score such as a rank or a count.
	geoScoreFloor = float64(1 << 40)
	// geoCornerLon and geoCornerLat bound that corner for the probe check:
	// Unix-millisecond timestamps decode to lon < -170 and lat < -80.
	geoCornerLon, geoCornerLat = -170.0, -80.0
	// hllMagic is the header every HyperLogLog string starts with.
	hllMagic = "HYLL"
)

// streamAfterRe matches a stream ID given as the after paging parameter.
var streamAfterRe = regexp.MustCompile(`^\d+(-\d+)?$`)

// scoreOf reads a ZRANGE score reply (bulk in RESP2, double in RESP3). The
// label spells infinities "inf" and "-inf".
func scoreOf(v resp.Value) (float64, string, bool) {
	var f float64
	if v.Type == ',' {
		f = v.Float
	} else {
		var err error
		if f, err = strconv.ParseFloat(string(v.Str), 64); err != nil {
			return 0, "", false
		}
	}
	switch {
	case math.IsNaN(f):
		return 0, "", false
	case math.IsInf(f, 1):
		return f, "inf", true
	case math.IsInf(f, -1):
		return f, "-inf", true
	}
	return f, strconv.FormatFloat(f, 'g', -1, 64), true
}

// zsetRow is one member of the sorted-set viewer.
type zsetRow struct {
	Rank          int
	Member, Score string
	Binary        bool
	// Lon and Lat are set for a geo key; HasPos is false when GEOPOS had none.
	Lon, Lat string
	HasPos   bool
	// Geo is true when the key is a geo index, so the row has a position column.
	Geo bool
	// K is the encoded key name for edit forms; MemberRaw the member bytes;
	// CanEdit says whether the member round-trips through a form.
	K, MemberRaw string
	CanEdit      bool
	// DB is the database of the key, carried by the row's forms.
	DB int
	// FormURL loads the edit forms, which carry the score and its checksum.
	FormURL string
	// ConsoleLink opens ZSCORE for the row in the console.
	ConsoleLink string
}

// newZsetRow builds the viewer row for one member and score of key in
// database db.
func newZsetRow(key string, db, rank int, member, score resp.Value) (zsetRow, bool) {
	text, bin := cellText(member)
	_, label, ok := scoreOf(score)
	if !ok {
		return zsetRow{}, false
	}
	m := string(member.Str)
	return zsetRow{
		Rank: rank, Member: text, Binary: bin, Score: label, K: encodeKey(key), MemberRaw: m, DB: db,
		CanEdit: formSafeName(m) && !bin, FormURL: formURL("zset", key, db, "member", m),
		ConsoleLink: consoleLink([]string{"ZSCORE", key, m}),
	}, true
}

// zsetView is the sorted-set viewer: bar chart and table, plus a map for geo keys.
type zsetView struct {
	Rows  []zsetRow
	Chart barsView
	// Geo is true when the key looks like a geo index and Map is filled.
	Geo bool
	Map scatterView
	// K is the encoded key name and DB the database for edit forms.
	K  string
	DB int
	pager
}

// loadZset reads one page of members, highest score first.
func loadZset(s dbReader, h keyHeader, q keyQuery) (*zsetView, error) {
	start := (q.Page - 1) * pageSize
	v, err := s.doOK("ZRANGE", h.Key, strconv.Itoa(start), strconv.Itoa(start+pageSize-1), "REV", "WITHSCORES")
	if err != nil {
		return nil, err
	}
	flat := flattenPairs(v.Elems)
	zv := &zsetView{pager: pager{Page: q.Page}, K: encodeKey(h.Key), DB: s.db}
	var items []barItem
	var members []string
	for i := 0; i+1 < len(flat); i += 2 {
		f, label, ok := scoreOf(flat[i+1])
		row, rowOK := newZsetRow(h.Key, s.db, start+i/2+1, flat[i], flat[i+1])
		if !ok || !rowOK {
			return nil, fmt.Errorf("ZRANGE: bad score for member %d", start+i/2)
		}
		rank := row.Rank
		zv.Rows = append(zv.Rows, row)
		items = append(items, barItem{
			Label: fmt.Sprintf("#%d %s", rank, displayName(string(flat[i].Str))), Text: label,
			Value: f, Class: typeColor("zset"),
		})
		members = append(members, string(flat[i].Str))
	}
	zv.Chart = hbars("zset-bars", items, zsetChartWidth)
	if q.Page > 1 {
		zv.Prev = q.href("", q.Page-1, "")
	}
	if int64(start+len(zv.Rows)) < h.Count {
		zv.Next = q.href("", q.Page+1, "")
	}
	geo, err := isGeo(s, h.Key)
	if err != nil {
		return nil, err
	}
	if geo && len(members) > 0 {
		if err := fillGeo(s, zv, h.Key, members); err != nil {
			return nil, err
		}
	}
	return zv, nil
}

// isGeo guesses whether key is a geo index. A geo key is an ordinary sorted
// set, so there is no exact test; this is a heuristic that can be wrong. It
// requires the lowest and highest scores to be integers in [geoScoreFloor,
// 2^52) and rejects keys whose first geoProbeMembers members all decode into
// the far south-west corner (lon < -170, lat < -80), where Unix-millisecond
// timestamps land. Known false positive: sets scored with microsecond
// timestamps (about 1.7e15) still pass and show a meaningless map. Only the
// minimum and maximum score are checked, not every score.
func isGeo(s dbReader, key string) (bool, error) {
	for _, rev := range [][]string{nil, {"REV"}} {
		args := append([]string{"ZRANGE", key, "0", "0"}, rev...)
		v, err := s.doOK(append(args, "WITHSCORES")...)
		if err != nil {
			return false, err
		}
		flat := flattenPairs(v.Elems)
		if len(flat) < 2 {
			return false, nil
		}
		f, _, ok := scoreOf(flat[1])
		if !ok || f < geoScoreFloor || f >= geoScoreLimit || f != math.Trunc(f) {
			return false, nil
		}
	}
	v, err := s.doOK("ZRANGE", key, "0", strconv.Itoa(geoProbeMembers-1))
	if err != nil {
		return false, err
	}
	args := []string{"GEOPOS", key}
	for _, m := range v.Elems {
		args = append(args, string(m.Str))
	}
	pos, err := s.doOK(args...)
	if err != nil || len(pos.Elems) != len(v.Elems) {
		return false, err
	}
	corner := true
	for _, p := range pos.Elems {
		if p.Null || p.Type == '_' || len(p.Elems) != 2 {
			return false, nil
		}
		lon, ok1 := coordOf(p.Elems[0])
		lat, ok2 := coordOf(p.Elems[1])
		if !ok1 || !ok2 {
			return false, nil
		}
		corner = corner && lon < geoCornerLon && lat < geoCornerLat
	}
	return !corner, nil
}

// coordOf parses one GEOPOS coordinate (bulk in RESP2, double in RESP3).
func coordOf(v resp.Value) (float64, bool) {
	if v.Type == ',' {
		return v.Float, finite(v.Float)
	}
	f, err := strconv.ParseFloat(string(v.Str), 64)
	return f, err == nil && finite(f)
}

// fillGeo adds coordinates for the page's members and the scatter map.
// Members without a position are left out of the map.
func fillGeo(s dbReader, zv *zsetView, key string, members []string) error {
	v, err := s.doOK(append([]string{"GEOPOS", key}, members...)...)
	if err != nil {
		return err
	}
	if len(v.Elems) != len(members) {
		return fmt.Errorf("GEOPOS: %d positions for %d members", len(v.Elems), len(members))
	}
	var pts []geoPoint
	for i, p := range v.Elems {
		if p.Null || p.Type == '_' || len(p.Elems) != 2 {
			continue
		}
		lon, ok1 := coordOf(p.Elems[0])
		lat, ok2 := coordOf(p.Elems[1])
		if !ok1 || !ok2 {
			continue
		}
		zv.Rows[i].HasPos = true
		zv.Rows[i].Lon = strconv.FormatFloat(lon, 'f', 5, 64)
		zv.Rows[i].Lat = strconv.FormatFloat(lat, 'f', 5, 64)
		pts = append(pts, geoPoint{Lon: lon, Lat: lat, Label: displayName(members[i])})
	}
	for i := range zv.Rows {
		zv.Rows[i].Geo = true
	}
	zv.Geo = true
	zv.Map = scatter("geo-scatter", pts, geoMapWidth, geoMapHeight)
	return nil
}

// streamField is one field and value of a stream entry.
type streamField struct {
	Name, Value string
	Binary      bool
}

// streamRow is one entry of the stream viewer.
type streamRow struct {
	ID     string
	Fields []streamField
}

// groupRow is one consumer group of the stream viewer.
type groupRow struct {
	Name, Consumers, Pending, LastID, Lag string
}

// streamView is the stream viewer: a timeline, an entry table and the groups.
type streamView struct {
	Timeline timelineView
	// K is the encoded key name and DB the database for edit forms.
	K      string
	DB     int
	Rows   []streamRow
	Groups []groupRow
	// Next and First are paging links; either may be empty.
	Next, First string
}

// idMillis returns the millisecond part of a stream ID.
func idMillis(id string) (int64, bool) {
	ms, _, _ := strings.Cut(id, "-")
	n, err := strconv.ParseInt(ms, 10, 64)
	return n, err == nil
}

// loadStream reads one page of entries after q.After, plus the groups.
func loadStream(s dbReader, h keyHeader, q keyQuery) (*streamView, error) {
	start := "-"
	if q.After != "" {
		start = "(" + q.After
	}
	v, err := s.doOK("XRANGE", h.Key, start, "+", "COUNT", strconv.Itoa(pageSize))
	if err != nil {
		return nil, err
	}
	sv := &streamView{K: encodeKey(h.Key), DB: s.db}
	var pts []timePoint
	for _, e := range v.Elems {
		if e.Type != '*' || len(e.Elems) != 2 {
			return nil, fmt.Errorf("XRANGE: unexpected entry")
		}
		id := string(e.Elems[0].Str)
		row := streamRow{ID: id}
		fl := flattenPairs(e.Elems[1].Elems)
		for i := 0; i+1 < len(fl); i += 2 {
			text, bin := cellText(fl[i+1])
			row.Fields = append(row.Fields, streamField{Name: displayName(string(fl[i].Str)), Value: text, Binary: bin})
		}
		sv.Rows = append(sv.Rows, row)
		if ms, ok := idMillis(id); ok {
			pts = append(pts, timePoint{At: time.UnixMilli(ms), Label: id})
		}
	}
	sv.Timeline = timeline("stream-timeline", pts, streamChartWidth)
	if len(sv.Rows) == pageSize {
		sv.Next = q.hrefAfter(sv.Rows[len(sv.Rows)-1].ID)
	}
	if q.After != "" {
		sv.First = q.hrefAfter("")
	}
	if sv.Groups, err = loadGroups(s, h.Key); err != nil {
		return nil, err
	}
	return sv, nil
}

// replyMap indexes a RESP2 flat array or RESP3 map of name, value pairs.
func replyMap(v resp.Value) map[string]resp.Value {
	m := map[string]resp.Value{}
	for i := 0; i+1 < len(v.Elems); i += 2 {
		m[string(v.Elems[i].Str)] = v.Elems[i+1]
	}
	return m
}

// plainText renders a scalar reply for a table cell; "-" for nil.
func plainText(v resp.Value) string {
	switch {
	case v.Null || v.Type == '_':
		return "-"
	case v.Type == ':':
		return strconv.FormatInt(v.Int, 10)
	}
	return shorten(string(bytes.ToValidUTF8(v.Str, []byte("�"))), cellRunes)
}

// loadGroups reads the consumer groups of a stream.
func loadGroups(s dbReader, key string) ([]groupRow, error) {
	v, err := s.doOK("XINFO", "GROUPS", key)
	if err != nil {
		return nil, err
	}
	var out []groupRow
	for _, g := range v.Elems {
		m := replyMap(g)
		out = append(out, groupRow{
			Name: plainText(m["name"]), Consumers: plainText(m["consumers"]), Pending: plainText(m["pending"]),
			LastID: plainText(m["last-delivered-id"]), Lag: plainText(m["lag"]),
		})
	}
	return out, nil
}

// hllView is the HyperLogLog card.
type hllView struct {
	// Count is the PFCOUNT estimate.
	Count int64
	// K is the encoded key name and DB the database for edit forms.
	K  string
	DB int
}

// loadHLL returns the card for a string key, or nil when the value is not a
// valid HyperLogLog (PFCOUNT refuses it) so the string viewer takes over.
func loadHLL(s dbReader, key string) (*hllView, error) {
	v, err := s.do("PFCOUNT", key)
	if err != nil {
		return nil, err
	}
	if v.Type != ':' {
		return nil, nil
	}
	return &hllView{Count: v.Int, K: encodeKey(key), DB: s.db}, nil
}

// isHLL reports whether the string at key starts with the HyperLogLog magic.
// Only its first four bytes are read.
func isHLL(s dbReader, key string) (bool, error) {
	v, err := s.doOK("GETRANGE", key, "0", "3")
	return err == nil && string(v.Str) == hllMagic, err
}
