// Key snapshots and diffs for the explorer. A snapshot captures one key's
// type, TTL and contents with cheap, capped reads; a diff compares the
// snapshots taken before and after a command and lists only what changed.

package web

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
)

const (
	// snapMaxElems caps the elements a snapshot keeps per key.
	snapMaxElems = 200
	// snapMaxBytes caps the value bytes a snapshot keeps for a string.
	snapMaxBytes = 65536
	// snapTTLSlackMS is how far two TTLs may differ before it counts as a
	// change; time passes between the two snapshots.
	snapTTLSlackMS = 1000
	// Diff marks, matching the CSS classes of the page.
	markAdded   = "diff-added"
	markRemoved = "diff-removed"
	markChanged = "diff-changed"
)

// snapPair is a field and value of a hash or stream entry.
type snapPair struct{ Field, Value string }

// snapScored is a sorted-set member with its score.
type snapScored struct {
	Member string
	Score  float64
}

// snapEntry is one stream entry.
type snapEntry struct {
	ID     string
	Fields []snapPair
}

// snapConsumer is one consumer of a group with its pending-entry count.
type snapConsumer struct {
	Name    string
	Pending int64
}

// snapGroup is one consumer group of a stream.
type snapGroup struct {
	Name, LastID string
	Pending      int64
	// Consumers are sorted by name.
	Consumers []snapConsumer
}

// snapGeo is the position of one member of a geo index.
type snapGeo struct {
	Member   string
	Lon, Lat float64
}

// keySnap is the captured state of one key.
type keySnap struct {
	Key            string
	Exists         bool
	Type, Encoding string
	// TTL is the remaining time to live in milliseconds, -1 for none.
	TTL int64
	// Str is a string value (empty for HyperLogLog, which uses Count).
	Str []byte
	// Fields is a hash sorted by field, or the info command properties of
	// a module type in reply order.
	Fields []snapPair
	// FieldTTL maps hash fields that have a time to live to its remaining
	// milliseconds; fields without one are absent.
	FieldTTL map[string]int64
	// Elems is a list in order.
	Elems []string
	// Members is a set, sorted.
	Members []string
	// Scored is a sorted set by score, then member.
	Scored []snapScored
	// Entries is a stream in ID order.
	Entries []snapEntry
	// Groups are the consumer groups of a stream.
	Groups []snapGroup
	// Count is the HyperLogLog estimate.
	Count int64
	// Geo holds member positions, filled only when the view is "geo".
	Geo []snapGeo
	// Truncated is set when a cap cut the value short.
	Truncated bool
}

// capBytes returns how many leading items of a collection fit in the
// snapMaxBytes value budget, where size gives the bytes of item i. The first
// item that would overflow, and everything after it, is dropped.
func capBytes(n int, size func(i int) int) int {
	total := 0
	for i := 0; i < n; i++ {
		total += size(i)
		if total > snapMaxBytes {
			return i
		}
	}
	return n
}

// snapExec runs one command and turns an error reply into an error.
func snapExec(db *server.Session, args ...string) (resp.Value, error) {
	v, err := db.Exec(args...)
	if err != nil {
		return v, err
	}
	if v.Type == '-' || v.Type == '!' {
		return v, fmt.Errorf("%s: %s", args[0], v.Str)
	}
	return v, nil
}

// snapshotKey captures key through db. view is "geo" to also read member
// positions of a sorted set. A missing key gives Exists false and no error.
func snapshotKey(db *server.Session, key, view string) (keySnap, error) {
	s := keySnap{Key: key, TTL: -1}
	v, err := snapExec(db, "TYPE", key)
	if err != nil {
		return s, err
	}
	s.Type = string(v.Str)
	if s.Type == "none" || s.Type == "" {
		s.Type = ""
		return s, nil
	}
	s.Exists = true
	if v, err = snapExec(db, "PTTL", key); err != nil {
		return s, err
	}
	if v.Int >= 0 {
		s.TTL = v.Int
	}
	if v, err = snapExec(db, "OBJECT", "ENCODING", key); err == nil {
		s.Encoding = string(v.Str)
	}
	switch s.Type {
	case "string":
		err = snapString(db, &s)
	case "hash":
		err = snapHash(db, &s)
	case "list":
		err = snapList(db, &s)
	case "set":
		err = snapSet(db, &s)
	case "zset":
		err = snapZset(db, &s, view)
	case "stream":
		err = snapStream(db, &s)
	default:
		if mt := moduleType(s.Type); mt != nil {
			s.Fields, err = moduleProps(func(args ...string) (resp.Value, error) { return snapExec(db, args...) }, mt, key)
		}
	}
	return s, err
}

// snapString reads a string value, or the estimate of a HyperLogLog.
func snapString(db *server.Session, s *keySnap) error {
	v, err := snapExec(db, "GETRANGE", s.Key, "0", strconv.Itoa(snapMaxBytes))
	if err != nil {
		return err
	}
	if len(v.Str) >= 4 && string(v.Str[:4]) == hllMagic {
		c, err := snapExec(db, "PFCOUNT", s.Key)
		if err == nil && c.Type == ':' {
			s.Count = c.Int
			return nil
		}
	}
	str := v.Str
	if len(str) > snapMaxBytes {
		str, s.Truncated = str[:snapMaxBytes], true
	}
	s.Str = append([]byte(nil), str...)
	return nil
}

// snapHash reads a hash, sorted by field.
func snapHash(db *server.Session, s *keySnap) error {
	v, err := snapExec(db, "HGETALL", s.Key)
	if err != nil {
		return err
	}
	flat := flattenPairs(v.Elems)
	for i := 0; i+1 < len(flat); i += 2 {
		s.Fields = append(s.Fields, snapPair{string(flat[i].Str), string(flat[i+1].Str)})
	}
	slices.SortFunc(s.Fields, func(a, b snapPair) int { return strings.Compare(a.Field, b.Field) })
	if len(s.Fields) > snapMaxElems {
		s.Fields, s.Truncated = s.Fields[:snapMaxElems], true
	}
	if n := capBytes(len(s.Fields), func(i int) int { return len(s.Fields[i].Field) + len(s.Fields[i].Value) }); n < len(s.Fields) {
		s.Fields, s.Truncated = s.Fields[:n], true
	}
	return snapFieldTTL(db, s)
}

// snapFieldTTL fills FieldTTL with the remaining time to live of the hash
// fields that have one.
func snapFieldTTL(db *server.Session, s *keySnap) error {
	if len(s.Fields) == 0 {
		return nil
	}
	args := []string{"HPTTL", s.Key, "FIELDS", strconv.Itoa(len(s.Fields))}
	for _, p := range s.Fields {
		args = append(args, p.Field)
	}
	v, err := snapExec(db, args...)
	if err != nil || len(v.Elems) != len(s.Fields) {
		return err
	}
	for i, e := range v.Elems {
		if e.Int >= 0 {
			if s.FieldTTL == nil {
				s.FieldTTL = map[string]int64{}
			}
			s.FieldTTL[s.Fields[i].Field] = e.Int
		}
	}
	return nil
}

// snapList reads the first elements of a list.
func snapList(db *server.Session, s *keySnap) error {
	v, err := snapExec(db, "LRANGE", s.Key, "0", strconv.Itoa(snapMaxElems))
	if err != nil {
		return err
	}
	for _, e := range v.Elems {
		s.Elems = append(s.Elems, string(e.Str))
	}
	if len(s.Elems) > snapMaxElems {
		s.Elems, s.Truncated = s.Elems[:snapMaxElems], true
	}
	if n := capBytes(len(s.Elems), func(i int) int { return len(s.Elems[i]) }); n < len(s.Elems) {
		s.Elems, s.Truncated = s.Elems[:n], true
	}
	return nil
}

// snapSet reads a set, sorted. The cap applies after sorting so the sample is
// stable between snapshots.
func snapSet(db *server.Session, s *keySnap) error {
	v, err := snapExec(db, "SMEMBERS", s.Key)
	if err != nil {
		return err
	}
	for _, e := range v.Elems {
		s.Members = append(s.Members, string(e.Str))
	}
	slices.Sort(s.Members)
	if len(s.Members) > snapMaxElems {
		s.Members, s.Truncated = s.Members[:snapMaxElems], true
	}
	if n := capBytes(len(s.Members), func(i int) int { return len(s.Members[i]) }); n < len(s.Members) {
		s.Members, s.Truncated = s.Members[:n], true
	}
	return nil
}

// snapZset reads the lowest-scored members of a sorted set and, for the geo
// view, their positions.
func snapZset(db *server.Session, s *keySnap, view string) error {
	v, err := snapExec(db, "ZRANGE", s.Key, "0", strconv.Itoa(snapMaxElems), "WITHSCORES")
	if err != nil {
		return err
	}
	flat := flattenPairs(v.Elems)
	for i := 0; i+1 < len(flat); i += 2 {
		f, _, ok := scoreOf(flat[i+1])
		if !ok {
			return fmt.Errorf("ZRANGE: bad score for %q", flat[i].Str)
		}
		s.Scored = append(s.Scored, snapScored{string(flat[i].Str), f})
	}
	if len(s.Scored) > snapMaxElems {
		s.Scored, s.Truncated = s.Scored[:snapMaxElems], true
	}
	if n := capBytes(len(s.Scored), func(i int) int { return len(s.Scored[i].Member) }); n < len(s.Scored) {
		s.Scored, s.Truncated = s.Scored[:n], true
	}
	if view != "geo" || len(s.Scored) == 0 {
		return nil
	}
	args := []string{"GEOPOS", s.Key}
	for _, m := range s.Scored {
		args = append(args, m.Member)
	}
	pos, err := snapExec(db, args...)
	if err != nil || len(pos.Elems) != len(s.Scored) {
		return err
	}
	for i, p := range pos.Elems {
		if p.Null || p.Type == '_' || len(p.Elems) != 2 {
			continue
		}
		lon, ok1 := coordOf(p.Elems[0])
		lat, ok2 := coordOf(p.Elems[1])
		if ok1 && ok2 {
			s.Geo = append(s.Geo, snapGeo{s.Scored[i].Member, lon, lat})
		}
	}
	return nil
}

// snapStream reads the first entries of a stream and its consumer groups.
func snapStream(db *server.Session, s *keySnap) error {
	v, err := snapExec(db, "XRANGE", s.Key, "-", "+", "COUNT", strconv.Itoa(snapMaxElems+1))
	if err != nil {
		return err
	}
	for _, e := range v.Elems {
		if e.Type != '*' || len(e.Elems) != 2 {
			return fmt.Errorf("XRANGE: unexpected entry")
		}
		en := snapEntry{ID: string(e.Elems[0].Str)}
		fl := flattenPairs(e.Elems[1].Elems)
		for i := 0; i+1 < len(fl); i += 2 {
			en.Fields = append(en.Fields, snapPair{string(fl[i].Str), string(fl[i+1].Str)})
		}
		s.Entries = append(s.Entries, en)
	}
	if len(s.Entries) > snapMaxElems {
		s.Entries, s.Truncated = s.Entries[:snapMaxElems], true
	}
	if n := capBytes(len(s.Entries), func(i int) int {
		total := len(s.Entries[i].ID)
		for _, f := range s.Entries[i].Fields {
			total += len(f.Field) + len(f.Value)
		}
		return total
	}); n < len(s.Entries) {
		s.Entries, s.Truncated = s.Entries[:n], true
	}
	g, err := snapExec(db, "XINFO", "GROUPS", s.Key)
	if err != nil {
		return err
	}
	for _, e := range g.Elems {
		m := replyMap(e)
		grp := snapGroup{Name: string(m["name"].Str), LastID: string(m["last-delivered-id"].Str), Pending: m["pending"].Int}
		c, err := snapExec(db, "XINFO", "CONSUMERS", s.Key, grp.Name)
		if err != nil {
			return err
		}
		for _, ce := range c.Elems {
			cm := replyMap(ce)
			grp.Consumers = append(grp.Consumers, snapConsumer{string(cm["name"].Str), cm["pending"].Int})
		}
		slices.SortFunc(grp.Consumers, func(a, b snapConsumer) int { return strings.Compare(a.Name, b.Name) })
		s.Groups = append(s.Groups, grp)
	}
	return nil
}

// diffItem is one changed element of a key; Old or New is empty when the
// element was added or removed.
type diffItem struct {
	Label, Old, New, Mark string
}

// keyDiff is the difference between two snapshots of one key.
type keyDiff struct {
	Key                                       string
	Created, Deleted, TypeChanged, TTLChanged bool
	// Items holds only the changed elements.
	Items []diffItem
	// Summary is a short human description of the change.
	Summary string
	// Truncated is true when either snapshot was cut by a cap, so the
	// comparison covers only the captured part.
	Truncated bool
}

// Empty reports whether nothing changed.
func (d keyDiff) Empty() bool {
	return !d.Created && !d.Deleted && !d.TypeChanged && !d.TTLChanged && len(d.Items) == 0
}

// showBytes renders a value for a diff cell: text, or hex when binary.
func showBytes(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return fmt.Sprintf("%x", b)
}

// showText renders a string element for a diff cell, as showBytes does.
func showText(s string) string { return showBytes([]byte(s)) }

// plural returns "+n word" style counts: word with an s unless n is 1.
func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// countSummary joins added/removed counts, for example "+2 members, −1 member".
func countSummary(added, removed int, word string) string {
	var parts []string
	if added > 0 {
		parts = append(parts, "+"+plural(added, word))
	}
	if removed > 0 {
		parts = append(parts, "−"+plural(removed, word))
	}
	return strings.Join(parts, ", ")
}

// numberDelta renders "old → new (+delta)" when both are numbers.
func numberDelta(old, cur string) (string, bool) {
	a, errA := strconv.ParseInt(old, 10, 64)
	b, errB := strconv.ParseInt(cur, 10, 64)
	if errA == nil && errB == nil {
		return fmt.Sprintf("%d → %d (%+d)", a, b, b-a), true
	}
	x, errX := strconv.ParseFloat(old, 64)
	y, errY := strconv.ParseFloat(cur, 64)
	if errX == nil && errY == nil && !math.IsNaN(x) && !math.IsNaN(y) && !math.IsInf(x, 0) && !math.IsInf(y, 0) {
		return fmt.Sprintf("%s → %s (%+g)", old, cur, y-x), true
	}
	return "", false
}

// ttlDiffers reports whether two TTLs (ms, -1 for none) differ meaningfully.
func ttlDiffers(a, b int64) bool {
	if (a < 0) != (b < 0) {
		return true
	}
	if a < 0 {
		return false
	}
	d := a - b
	if d < 0 {
		d = -d
	}
	return d > snapTTLSlackMS
}

// showTTL renders a TTL for a diff cell.
func showTTL(ms int64) string {
	if ms < 0 {
		return "none"
	}
	return fmt.Sprintf("%d ms", ms)
}

// diffSnap compares the snapshots of one key taken before and after a command.
func diffSnap(before, after keySnap) keyDiff {
	d := keyDiff{Key: after.Key, Truncated: before.Truncated || after.Truncated}
	if d.Key == "" {
		d.Key = before.Key
	}
	switch {
	case !before.Exists && !after.Exists:
		return d
	case !before.Exists:
		d.Created = true
		before = keySnap{Key: after.Key, Type: after.Type, TTL: -1}
		d.Summary = "created"
	case !after.Exists:
		d.Deleted = true
		after = keySnap{Key: before.Key, Type: before.Type, TTL: -1}
		d.Summary = "deleted"
	case before.Type != after.Type:
		d.TypeChanged = true
		d.Summary = fmt.Sprintf("type %s → %s", before.Type, after.Type)
		return d
	default:
		if ttlDiffers(before.TTL, after.TTL) {
			d.TTLChanged = true
			d.Items = append(d.Items, diffItem{Label: "ttl", Old: showTTL(before.TTL), New: showTTL(after.TTL), Mark: markChanged})
		}
	}
	var sum string
	switch after.Type {
	case "string":
		sum = d.diffString(before, after)
	case "hash":
		sum = d.diffHash(before, after)
	case "list":
		sum = d.diffList(before, after)
	case "set":
		sum = d.diffSet(before, after)
	case "zset":
		if len(before.Geo) > 0 || len(after.Geo) > 0 {
			sum = d.diffGeo(before, after)
		} else {
			sum = d.diffZset(before, after)
		}
	case "stream":
		sum = d.diffStream(before, after)
	default:
		if moduleType(after.Type) != nil {
			sum = d.diffHash(before, after)
		}
	}
	switch {
	case d.Summary == "" || sum == "":
		if sum != "" {
			d.Summary = sum
		}
	default:
		d.Summary += " (" + sum + ")"
	}
	if d.Summary == "" && d.TTLChanged {
		d.Summary = "ttl " + showTTL(before.TTL) + " → " + showTTL(after.TTL)
	}
	return d
}

// diffString compares string values and HyperLogLog estimates.
func (d *keyDiff) diffString(before, after keySnap) string {
	if before.Count != after.Count {
		d.Items = append(d.Items, diffItem{Label: "estimate", Old: strconv.FormatInt(before.Count, 10), New: strconv.FormatInt(after.Count, 10), Mark: markChanged})
		return fmt.Sprintf("%d → %d (%+d)", before.Count, after.Count, after.Count-before.Count)
	}
	if bytes.Equal(before.Str, after.Str) {
		return ""
	}
	it := diffItem{Label: "value", Old: showBytes(before.Str), New: showBytes(after.Str), Mark: markChanged}
	d.Items = append(d.Items, it)
	if s, ok := numberDelta(string(before.Str), string(after.Str)); ok && before.Exists && after.Exists {
		return s
	}
	return ""
}

// diffHash compares hashes field by field.
func (d *keyDiff) diffHash(before, after keySnap) string {
	old := map[string]string{}
	for _, p := range before.Fields {
		old[p.Field] = p.Value
	}
	seen := map[string]bool{}
	var added, removed, changed int
	for _, p := range after.Fields {
		seen[p.Field] = true
		ov, ok := old[p.Field]
		switch {
		case !ok:
			added++
			d.Items = append(d.Items, diffItem{Label: showText(p.Field), New: showText(p.Value), Mark: markAdded})
		case ov != p.Value:
			changed++
			d.Items = append(d.Items, diffItem{Label: showText(p.Field), Old: showText(ov), New: showText(p.Value), Mark: markChanged})
		}
	}
	for _, p := range before.Fields {
		if !seen[p.Field] {
			removed++
			d.Items = append(d.Items, diffItem{Label: showText(p.Field), Old: showText(p.Value), Mark: markRemoved})
		}
	}
	ttls := 0
	for _, p := range after.Fields {
		if _, ok := old[p.Field]; !ok {
			continue
		}
		ob, nb := fieldTTL(before, p.Field), fieldTTL(after, p.Field)
		if ttlDiffers(ob, nb) {
			ttls++
			d.Items = append(d.Items, diffItem{Label: showText(p.Field) + " ttl", Old: showTTL(ob), New: showTTL(nb), Mark: markChanged})
		}
	}
	sum := countSummary(added, removed, "field")
	if changed > 0 {
		if sum != "" {
			sum += ", "
		}
		sum += fmt.Sprintf("%d changed", changed)
	}
	if ttls > 0 {
		if sum != "" {
			sum += ", "
		}
		sum += fmt.Sprintf("%d field ttl changed", ttls)
	}
	return sum
}

// fieldTTL returns the remaining milliseconds of a hash field's expiry in a
// snapshot, -1 when it has none.
func fieldTTL(s keySnap, field string) int64 {
	if ms, ok := s.FieldTTL[field]; ok {
		return ms
	}
	return -1
}

// diffList compares lists with a longest-common-subsequence match, so a push
// or pop shows only the elements that came or went.
func (d *keyDiff) diffList(before, after keySnap) string {
	a, b := before.Elems, after.Elems
	lcs := make([][]int, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var added, removed int
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			i++
			j++
		case j < len(b) && (i == len(a) || lcs[i][j+1] >= lcs[i+1][j]):
			added++
			d.Items = append(d.Items, diffItem{Label: fmt.Sprintf("[%d]", j), New: showText(b[j]), Mark: markAdded})
			j++
		default:
			removed++
			d.Items = append(d.Items, diffItem{Label: fmt.Sprintf("[%d]", i), Old: showText(a[i]), Mark: markRemoved})
			i++
		}
	}
	return countSummary(added, removed, "element")
}

// diffSet compares sets by member.
func (d *keyDiff) diffSet(before, after keySnap) string {
	var added, removed int
	for _, m := range after.Members {
		if !slices.Contains(before.Members, m) {
			added++
			d.Items = append(d.Items, diffItem{Label: showText(m), New: showText(m), Mark: markAdded})
		}
	}
	for _, m := range before.Members {
		if !slices.Contains(after.Members, m) {
			removed++
			d.Items = append(d.Items, diffItem{Label: showText(m), Old: showText(m), Mark: markRemoved})
		}
	}
	return countSummary(added, removed, "member")
}

// zrank maps each member to its 1-based rank, highest score first.
func zrank(s []snapScored) map[string]int {
	r := make(map[string]int, len(s))
	for i, m := range s {
		r[m.Member] = len(s) - i
	}
	return r
}

// scoreText formats a score for a diff cell.
func scoreText(f float64) string { return strconv.FormatFloat(f, 'g', -1, 64) }

// diffZset compares sorted sets, reporting score changes with rank moves.
func (d *keyDiff) diffZset(before, after keySnap) string {
	oldScore := map[string]float64{}
	for _, m := range before.Scored {
		oldScore[m.Member] = m.Score
	}
	oldRank, newRank := zrank(before.Scored), zrank(after.Scored)
	seen := map[string]bool{}
	var added, removed int
	var moves []string
	for _, m := range after.Scored {
		seen[m.Member] = true
		os, ok := oldScore[m.Member]
		name := showText(m.Member)
		switch {
		case !ok:
			added++
			d.Items = append(d.Items, diffItem{Label: name, New: scoreText(m.Score), Mark: markAdded})
		case os != m.Score:
			d.Items = append(d.Items, diffItem{Label: name, Old: scoreText(os), New: scoreText(m.Score), Mark: markChanged})
			moves = append(moves, fmt.Sprintf("%s: %s → %s, rank %d → %d", name, scoreText(os), scoreText(m.Score), oldRank[m.Member], newRank[m.Member]))
		}
	}
	for _, m := range before.Scored {
		if !seen[m.Member] {
			removed++
			d.Items = append(d.Items, diffItem{Label: showText(m.Member), Old: scoreText(m.Score), Mark: markRemoved})
		}
	}
	if cs := countSummary(added, removed, "member"); cs != "" {
		moves = append(moves, cs)
	}
	return strings.Join(moves, "; ")
}

// geoText formats a position for a diff cell.
func geoText(lon, lat float64) string { return fmt.Sprintf("%.5f, %.5f", lon, lat) }

// diffGeo compares geo indexes by position instead of by raw geohash score.
func (d *keyDiff) diffGeo(before, after keySnap) string {
	old := map[string]snapGeo{}
	for _, g := range before.Geo {
		old[g.Member] = g
	}
	seen := map[string]bool{}
	var added, removed int
	var moved []string
	for _, g := range after.Geo {
		seen[g.Member] = true
		name := showText(g.Member)
		o, ok := old[g.Member]
		switch {
		case !ok:
			added++
			d.Items = append(d.Items, diffItem{Label: name, New: geoText(g.Lon, g.Lat), Mark: markAdded})
		case geoText(o.Lon, o.Lat) != geoText(g.Lon, g.Lat):
			moved = append(moved, name+" moved")
			d.Items = append(d.Items, diffItem{Label: name, Old: geoText(o.Lon, o.Lat), New: geoText(g.Lon, g.Lat), Mark: markChanged})
		}
	}
	for _, g := range before.Geo {
		if !seen[g.Member] {
			removed++
			d.Items = append(d.Items, diffItem{Label: showText(g.Member), Old: geoText(g.Lon, g.Lat), Mark: markRemoved})
		}
	}
	if cs := countSummary(added, removed, "member"); cs != "" {
		moved = append(moved, cs)
	}
	return strings.Join(moved, "; ")
}

// entryText renders a stream entry's fields for a diff cell.
func entryText(e snapEntry) string {
	parts := make([]string, len(e.Fields))
	for i, f := range e.Fields {
		parts[i] = showText(f.Field) + "=" + showText(f.Value)
	}
	return strings.Join(parts, " ")
}

// groupText renders a consumer group for a diff cell.
func groupText(g snapGroup) string {
	cons := make([]string, len(g.Consumers))
	for i, c := range g.Consumers {
		cons[i] = fmt.Sprintf("%s:%d", showText(c.Name), c.Pending)
	}
	return fmt.Sprintf("last %s, pending %d, consumers [%s]", g.LastID, g.Pending, strings.Join(cons, " "))
}

// diffStream compares stream entries by ID and consumer groups by name.
func (d *keyDiff) diffStream(before, after keySnap) string {
	oldEntry := map[string]bool{}
	for _, e := range before.Entries {
		oldEntry[e.ID] = true
	}
	seen := map[string]bool{}
	var added, removed int
	for _, e := range after.Entries {
		seen[e.ID] = true
		if !oldEntry[e.ID] {
			added++
			d.Items = append(d.Items, diffItem{Label: e.ID, New: entryText(e), Mark: markAdded})
		}
	}
	for _, e := range before.Entries {
		if !seen[e.ID] {
			removed++
			d.Items = append(d.Items, diffItem{Label: e.ID, Old: entryText(e), Mark: markRemoved})
		}
	}
	oldGroup := map[string]snapGroup{}
	for _, g := range before.Groups {
		oldGroup[g.Name] = g
	}
	gseen := map[string]bool{}
	var gchanged int
	for _, g := range after.Groups {
		gseen[g.Name] = true
		label := "group " + showText(g.Name)
		og, ok := oldGroup[g.Name]
		switch {
		case !ok:
			gchanged++
			d.Items = append(d.Items, diffItem{Label: label, New: groupText(g), Mark: markAdded})
		case groupText(og) != groupText(g):
			gchanged++
			d.Items = append(d.Items, diffItem{Label: label, Old: groupText(og), New: groupText(g), Mark: markChanged})
		}
	}
	for _, g := range before.Groups {
		if !gseen[g.Name] {
			gchanged++
			d.Items = append(d.Items, diffItem{Label: "group " + showText(g.Name), Old: groupText(g), Mark: markRemoved})
		}
	}
	sum := countSummary(added, removed, "entry")
	if gchanged > 0 {
		if sum != "" {
			sum += ", "
		}
		sum += plural(gchanged, "group") + " changed"
	}
	return sum
}
