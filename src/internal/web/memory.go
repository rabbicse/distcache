// The Memory page (GET /memory): where the memory of the selected database
// goes. A sample of keys, read with SCAN, TYPE, MEMORY USAGE and (for
// strings) OBJECT COMPRESSION, feeds a treemap by key prefix, the biggest
// keys, a size distribution and a compression summary. The page loads the
// report from GET /memory/report, so the sampling runs after the page shows.
//
// SCAN in DistCache returns whole shards, one per cursor step, so a key never
// comes back twice and the sampler keeps no set of seen names; a pass over a
// million keys holds only the aggregates.

package web

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
)

// memDepth is one choice of sample size on the Memory page.
type memDepth struct {
	// Param is the value of the n query parameter.
	Param  string
	Keys   int
	Budget time.Duration
	Label  string
}

// memDepths are the sample sizes offered; the first is the default. The
// budget caps the time a pass may take whatever the size. A sample can miss
// a few very large keys, which only the full pass is sure to find.
var memDepths = []memDepth{
	{"10k", 10_000, 2 * time.Second, "10,000 keys"},
	{"100k", 100_000, 8 * time.Second, "100,000 keys"},
	{"1m", 1_000_000, 30 * time.Second, "1,000,000 keys"},
	{"all", math.MaxInt, 60 * time.Second, "every key (up to 60 s)"},
}

const (
	// memScanCount is the COUNT hint for each SCAN; DistCache returns at
	// least one whole shard regardless.
	memScanCount = "1000"
	// memTopKeys is how many of the biggest keys the report lists.
	memTopKeys = 25
	// memTopCandidates is how many uncompressed large strings it lists.
	memTopCandidates = 8
	// memCandidateMin is the size from which an uncompressed string is
	// worth pointing at.
	memCandidateMin = 4 << 10
	// memMaxGroups and memMaxChildren cap the distinct prefixes tracked, so
	// keys with random first segments cannot grow the maps without bound.
	memMaxGroups   = 2000
	memMaxChildren = 200
	// otherName labels the folded remainder of a capped level.
	otherName = "(other prefixes)"
)

// memSizeBounds are the upper bounds of the size buckets; the last bucket
// is everything from the final bound up.
var memSizeBounds = []int64{64, 256, 1 << 10, 4 << 10, 16 << 10, 64 << 10, 1 << 20}

// memSizeLabels name the buckets of memSizeBounds.
var memSizeLabels = []string{"< 64 B", "64–256 B", "256 B–1 KiB", "1–4 KiB", "4–16 KiB", "16–64 KiB", "64 KiB–1 MiB", "≥ 1 MiB"}

// sizeBucket returns the memSizeBounds bucket of n bytes.
func sizeBucket(n int64) int {
	for i, b := range memSizeBounds {
		if n < b {
			return i
		}
	}
	return len(memSizeBounds)
}

// memKey is one key of the biggest-keys or candidates lists.
type memKey struct {
	Name, Type string
	Mem        int64
	// Comp is the codec of a compressed string, empty otherwise.
	Comp string
}

// memCount is a key count and the memory of those keys.
type memCount struct {
	Keys, Mem int64
}

// memNode is one prefix in the treemap: a group (the first segment) or a
// child (the first two segments, an id-like second segment folded to *).
type memNode struct {
	// Name is the prefix as shown; Pattern the MATCH pattern for its keys,
	// empty when there is none (no prefix, other).
	Name, Pattern string
	memCount
	// types is the memory per key type, for the tile colour.
	types    map[string]int64
	children map[string]*memNode
	// other folds children beyond memMaxChildren.
	other *memNode
	// self marks the treemap tile standing for a group's own keys, and
	// keyHref a tile that is one big key; both are set only on the
	// treemap's copies.
	self    bool
	keyHref string
}

// copyNode copies n with its own type map, so the treemap can carve big keys
// out without touching the sample.
func copyNode(n *memNode) *memNode {
	c := *n
	c.types = make(map[string]int64, len(n.types))
	for t, m := range n.types {
		c.types[t] = m
	}
	return &c
}

// add counts one key of type typ and mem bytes into n.
func (n *memNode) add(typ string, mem int64) {
	n.Keys++
	n.Mem += mem
	if n.types == nil {
		n.types = map[string]int64{}
	}
	n.types[typ] += mem
}

// mainType returns the type holding most of n's memory.
func (n *memNode) mainType() string {
	best, bt := int64(-1), ""
	for t, m := range n.types {
		if m > best || (m == best && t < bt) {
			best, bt = m, t
		}
	}
	return bt
}

// memSample is the result of one sampling pass.
type memSample struct {
	// Sampled is the keys inspected, DBSize the keys in the database.
	Sampled, DBSize int64
	// Mem is the memory of the sampled keys.
	Mem int64
	// Complete is set when the pass reached the end of the keyspace;
	// TimedOut when the budget stopped it first.
	Complete, TimedOut bool
	Elapsed            time.Duration
	Groups             map[string]*memNode
	// otherGroup folds groups beyond memMaxGroups.
	otherGroup *memNode
	ByType     map[string]memCount
	Sizes      []memCount
	Top        []memKey
	// Compressed counts compressed strings by codec; Candidates are the
	// biggest uncompressed strings of memCandidateMin and up, CandAll all
	// of them.
	Compressed map[string]memCount
	Candidates []memKey
	CandAll    memCount
}

// idLike reports whether a key segment looks like an identifier (all
// digits, or a long run of hex digits and dashes such as a UUID), which the
// treemap folds to * so user:1:x and user:2:x share a tile.
func idLike(seg string) bool {
	if seg == "" {
		return false
	}
	digits, hex := true, len(seg) >= 16
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		isDigit := c >= '0' && c <= '9'
		if !isDigit {
			digits = false
		}
		if !isDigit && !(c >= 'a' && c <= 'f') && !(c >= 'A' && c <= 'F') && c != '-' {
			hex = false
		}
	}
	return digits || hex
}

// prefixPath returns the treemap group and child of key k, with their MATCH
// patterns. A key without a colon has no group (noPrefix); a key with one
// colon is a direct key of its group (child "").
func prefixPath(k string) (group, gPat, child, cPat string) {
	segs := strings.SplitN(k, ":", 4)
	if len(segs) < 2 || segs[0] == "" {
		return noPrefix, "", "", ""
	}
	group, gPat = segs[0], escapeGlob(segs[0])+":*"
	if len(segs) == 2 {
		return group, gPat, "", gPat
	}
	if idLike(segs[1]) {
		// user:42:profile and user:7:profile:x both file as user:*:profile.
		child = segs[0] + ":*:" + segs[2]
		return group, gPat, child, escapeGlob(segs[0]) + ":*:" + escapeGlob(segs[2]) + "*"
	}
	child = segs[0] + ":" + segs[1]
	return group, gPat, child, escapeGlob(child) + ":*"
}

// addKey files one inspected key into the sample.
func (o *memSample) addKey(k, typ string, mem int64, comp string) {
	o.Sampled++
	o.Mem += mem
	t := o.ByType[typ]
	t.Keys++
	t.Mem += mem
	o.ByType[typ] = t
	b := sizeBucket(mem)
	o.Sizes[b].Keys++
	o.Sizes[b].Mem += mem

	group, gPat, child, cPat := prefixPath(k)
	g := o.Groups[group]
	if g == nil {
		if len(o.Groups) >= memMaxGroups {
			if o.otherGroup == nil {
				o.otherGroup = &memNode{Name: otherName}
			}
			o.otherGroup.add(typ, mem)
			goto lists
		}
		g = &memNode{Name: group, Pattern: gPat, children: map[string]*memNode{}}
		o.Groups[group] = g
	}
	g.add(typ, mem)
	if group != noPrefix {
		c := g.children[child]
		if c == nil {
			if len(g.children) >= memMaxChildren {
				if g.other == nil {
					g.other = &memNode{Name: otherName}
				}
				g.other.add(typ, mem)
				goto lists
			}
			c = &memNode{Name: child, Pattern: cPat}
			g.children[child] = c
		}
		c.add(typ, mem)
	}

lists:
	o.Top = keepTop(o.Top, memKey{Name: k, Type: typ, Mem: mem, Comp: comp}, memTopKeys)
	if typ == "string" {
		if comp != "" {
			c := o.Compressed[comp]
			c.Keys++
			c.Mem += mem
			o.Compressed[comp] = c
		} else if mem >= memCandidateMin {
			o.CandAll.Keys++
			o.CandAll.Mem += mem
			o.Candidates = keepTop(o.Candidates, memKey{Name: k, Type: typ, Mem: mem}, memTopCandidates)
		}
	}
}

// keepTop inserts k into list, kept sorted by memory (largest first, then
// by name) and at most n long.
func keepTop(list []memKey, k memKey, n int) []memKey {
	if len(list) == n {
		last := list[n-1]
		if k.Mem < last.Mem || (k.Mem == last.Mem && k.Name >= last.Name) {
			return list
		}
		list = list[:n-1]
	}
	i := len(list)
	for i > 0 && (list[i-1].Mem < k.Mem || (list[i-1].Mem == k.Mem && list[i-1].Name > k.Name)) {
		i--
	}
	list = append(list, memKey{})
	copy(list[i+1:], list[i:])
	list[i] = k
	return list
}

// sampleMemory walks the selected database with SCAN, inspecting up to
// maxKeys keys, until the budget measured by now is spent or ctx ends. A
// key that vanishes or cannot be read is skipped.
func sampleMemory(ctx context.Context, s *session, maxKeys int, budget time.Duration, now func() time.Time) (memSample, error) {
	o := memSample{Groups: map[string]*memNode{}, ByType: map[string]memCount{}, Compressed: map[string]memCount{},
		Sizes: make([]memCount, len(memSizeBounds)+1)}
	v, err := s.doOK("DBSIZE")
	if err != nil {
		return o, err
	}
	o.DBSize = v.Int
	start := now()
	stop := func() bool {
		if now().Sub(start) >= budget {
			o.TimedOut = true
			return true
		}
		return ctx.Err() != nil
	}
	cursor := "0"
	for first := true; first || cursor != "0"; first = false {
		if o.Sampled >= int64(maxKeys) || stop() {
			break
		}
		r, err := s.doOK("SCAN", cursor, "COUNT", memScanCount)
		if err != nil {
			return o, err
		}
		if len(r.Elems) != 2 {
			return o, fmt.Errorf("SCAN: unexpected reply")
		}
		cursor = string(r.Elems[0].Str)
		for i, e := range r.Elems[1].Elems {
			if o.Sampled >= int64(maxKeys) || (i%64 == 0 && stop()) {
				break
			}
			k := string(e.Str)
			typ, mem, comp, ok := inspectMem(s, k)
			if ok {
				o.addKey(k, typ, mem, comp)
			}
		}
		if cursor == "0" && o.Sampled < int64(maxKeys) && !o.TimedOut && ctx.Err() == nil {
			o.Complete = true
		}
	}
	if ctx.Err() != nil {
		return o, ctx.Err()
	}
	o.Elapsed = now().Sub(start)
	return o, nil
}

// inspectMem reads the type, memory and, for a string, the compression
// codec of k. The bool is false when the key is gone or unreadable.
func inspectMem(s *session, k string) (typ string, mem int64, comp string, ok bool) {
	v, err := s.doOK("TYPE", k)
	if err != nil || string(v.Str) == "none" {
		return "", 0, "", false
	}
	typ = string(v.Str)
	if v, err = s.doOK("MEMORY", "USAGE", k); err != nil || v.Null {
		return "", 0, "", false
	}
	mem = v.Int
	if typ == "string" {
		if v, err = s.do("OBJECT", "COMPRESSION", k); err == nil && v.Type != '-' && !v.Null {
			if c := string(v.Str); c != "none" {
				comp = c
			}
		}
	}
	return typ, mem, comp, true
}

// handleMemoryPage serves the Memory page shell; the report loads into it.
func (c *Console) handleMemoryPage(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.renderError(w, http.StatusServiceUnavailable, "No server session")
		return
	}
	d := pickDepth(r.URL.Query().Get("n"))
	p := page{Title: "Memory", Active: "memory", Insecure: c.insecure(), MemPage: &memPage{Depths: memDepths, Depth: d}}
	p.setSession(s)
	c.render(w, http.StatusOK, "layout.html", p)
}

// pickDepth returns the memDepths entry named n, else the default.
func pickDepth(n string) memDepth {
	for _, d := range memDepths {
		if d.Param == n {
			return d
		}
	}
	return memDepths[0]
}

// handleMemoryReport samples the database and renders the report fragment.
// One pass runs at a time per console, so repeated clicks on a deep sample
// cannot pile up scans.
func (c *Console) handleMemoryReport(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.renderFragment(w, "memory-report", &memReport{Error: "No server session."})
		return
	}
	if !c.memBusy.TryLock() {
		c.renderFragment(w, "memory-report", &memReport{Busy: true})
		return
	}
	defer c.memBusy.Unlock()
	d := pickDepth(r.URL.Query().Get("n"))
	smp, err := sampleMemory(r.Context(), s, d.Keys, d.Budget, c.now)
	if err != nil {
		if r.Context().Err() == nil {
			c.log.Warn("web memory sample", "err", err)
			c.renderFragment(w, "memory-report", &memReport{Error: "Could not read the keyspace."})
		}
		return
	}
	tot, err := loadKeysTotals(s)
	if err != nil {
		c.log.Warn("web memory totals", "err", err)
	}
	cfg := map[string]string{}
	for _, name := range []string{"value-compression", "value-compression-min-size"} {
		if v, err := s.doOK("CONFIG", "GET", name); err == nil && len(v.Elems) == 2 {
			cfg[name] = string(v.Elems[1].Str)
		}
	}
	c.renderFragment(w, "memory-report", buildMemReport(smp, d, tot, cfg))
}
