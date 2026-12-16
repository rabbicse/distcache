// This file builds the dashboard's two figures of what the server holds and
// does: the command mix (which commands run, how often and how fast, from
// the sampler's newest two snapshots) and the keyspace glance (memory by
// type, expiry spread and top prefixes, sampled through the browser
// session when the page opens and on Resample, GET /keyspace/glance).

package web

import (
	"cmp"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
)

// mixRows is the number of commands the command mix lists.
const mixRows = 8

// mixView is the command mix: the busiest commands of the last second, or of
// the whole uptime when the server did nothing in the last second.
type mixView struct {
	Title string // "last second" or "since start"
	Rows  []mixRow
	// Others sums the commands past the listed ones, e.g. "+12 more · 40/s".
	Others string
	Empty  bool
}

// mixRow is one command of the mix: a bar as wide as its share of the
// busiest command's calls.
type mixRow struct {
	Name  string
	Calls string // per second, or a total since start
	Mean  string // mean run time per call
	Pct   float64
	Write bool
}

// buildMix ranks the commands by calls between prev and cur; with no calls
// in that interval it ranks them by totals since start, so an idle server
// still shows what it has been used for.
func buildMix(cur, prev *server.StatsSnapshot) mixView {
	if cur == nil {
		return mixView{Title: "last second", Empty: true}
	}
	type delta struct {
		name         string
		calls, nanos int64
		write        bool
	}
	before := map[string]server.CmdStat{}
	if prev != nil {
		for _, c := range prev.Cmds {
			before[c.Name] = c
		}
	}
	var live, total []delta
	secs := 1.0
	if prev != nil {
		secs = max(1, cur.Time.Sub(prev.Time).Seconds())
	}
	for _, c := range cur.Cmds {
		total = append(total, delta{c.Name, c.Calls, c.Nanos, c.Write})
		if prev == nil {
			continue
		}
		b := before[c.Name]
		if d := counterDelta(b.Calls, c.Calls); d > 0 {
			live = append(live, delta{c.Name, d, counterDelta(b.Nanos, c.Nanos), c.Write})
		}
	}
	v := mixView{Title: "last second"}
	rows, perSec := live, true
	if len(rows) == 0 {
		v.Title, rows, perSec = "since start", total, false
	}
	if len(rows) == 0 {
		v.Empty = true
		return v
	}
	slices.SortFunc(rows, func(a, b delta) int {
		return cmp.Or(cmp.Compare(b.calls, a.calls), strings.Compare(a.name, b.name))
	})
	top := float64(rows[0].calls)
	rate := func(n int64) string {
		if perSec {
			return fmtCount(float64(n)/secs) + "/s"
		}
		return fmtCount(float64(n))
	}
	for _, d := range rows[:min(len(rows), mixRows)] {
		v.Rows = append(v.Rows, mixRow{
			Name:  strings.ToUpper(d.name),
			Calls: rate(d.calls),
			Mean:  fmtMicros(float64(d.nanos) / float64(d.calls) / 1e3),
			Pct:   round2(math.Max(1, 100*float64(d.calls)/top)),
			Write: d.write,
		})
	}
	if rest := rows[min(len(rows), mixRows):]; len(rest) > 0 {
		var n int64
		for _, d := range rest {
			n += d.calls
		}
		v.Others = fmt.Sprintf("+%d more · %s", len(rest), rate(n))
	}
	return v
}

// Keyspace glance sampling: smaller than the keyspace page's, because it
// runs on every dashboard load.
const (
	glanceMaxKeys = 2000
	glanceBudget  = 150 * time.Millisecond
	glancePrefix  = 5
)

// glanceView is the keyspace glance fragment.
type glanceView struct {
	Empty bool
	Error string
	DB    int
	Note  string // what was sampled
	// Donut is memory by type; Total its centre label.
	Donut []donutSeg
	Total string
	Keys  string
	// Types is the legend beside the donut, largest first.
	Types []glanceType
	// Expiry is one segmented bar of keys by remaining time.
	Expiry []expirySeg
	// Prefixes are the top prefixes by memory.
	Prefixes []glancePrefixRow
}

// donutSeg is one arc of the donut, on a circle of pathLength 100: Len is
// its share and Off where it starts, both in percent.
type donutSeg struct {
	Class, Label string
	Len, Off     float64
}

// glanceType is one legend line of the donut.
type glanceType struct {
	Type, Class, Mem, Keys, Share, Href string
}

// expirySeg is one part of the expiry bar, on a 0..100 axis.
type expirySeg struct {
	Label, Text, Class string
	X, W               float64
}

// glancePrefixRow is one top prefix: a bar as wide as its share of the
// largest prefix.
type glancePrefixRow struct {
	Name, Mem, Href string
	Pct             float64
}

// buildGlance lays out a sample for the dashboard.
func buildGlance(smp keyspaceSample, db int) glanceView {
	g := glanceView{DB: db, Empty: smp.DBSize == 0}
	if g.Empty {
		return g
	}
	g.Note = fmt.Sprintf("db%d · sampled %s of %s keys", db, fmtCount(float64(smp.Sampled)), fmtCount(float64(smp.DBSize)))
	approx := ""
	if smp.Estimated {
		approx = "~"
	}
	type tm struct {
		t  string
		tt typeTotals
	}
	var types []tm
	var mem, keys int64
	for t, tt := range smp.ByType {
		types = append(types, tm{t, tt})
		mem += tt.Mem
		keys += tt.Keys
	}
	slices.SortFunc(types, func(a, b tm) int { return cmp.Or(cmp.Compare(b.tt.Mem, a.tt.Mem), strings.Compare(a.t, b.t)) })
	g.Total = approx + humanBytes(mem)
	g.Keys = approx + fmtCount(float64(keys)) + " keys"
	off := 0.0
	for _, x := range types {
		share := 0.0
		if mem > 0 {
			share = 100 * float64(x.tt.Mem) / float64(mem)
		}
		cls := typeColor(x.t)
		if share > 0 {
			// A 0.6-unit gap between arcs separates neighbours of similar hue.
			g.Donut = append(g.Donut, donutSeg{Class: cls, Label: fmt.Sprintf("%s: %s, %s", x.t, humanBytes(x.tt.Mem), fmtPct(share)),
				Len: round2(max(0.4, share-0.6)), Off: round2(-off)})
		}
		off += share
		g.Types = append(g.Types, glanceType{Type: x.t, Class: cls, Mem: approx + humanBytes(x.tt.Mem), Keys: approx + fmtCount(float64(x.tt.Keys)),
			Share: fmtPct(share), Href: "/keys?" + url.Values{"type": {x.t}}.Encode()})
	}
	var all int64
	for _, n := range smp.Expiry {
		all += n
	}
	x := 0.0
	for i, n := range smp.Expiry {
		if n == 0 || all == 0 {
			continue
		}
		w := 100 * float64(n) / float64(all)
		g.Expiry = append(g.Expiry, expirySeg{Label: expiryLabels[i], Text: approx + fmtCount(float64(n)) + " keys · " + fmtPct(w),
			Class: "exp-" + strconv.Itoa(i), X: round2(x), W: round2(w)})
		x += w
	}
	ps := smp.Prefixes[:min(len(smp.Prefixes), glancePrefix)]
	for _, p := range ps {
		row := glancePrefixRow{Name: displayName(p.Prefix), Mem: approx + humanBytes(p.Mem), Pct: round2(math.Max(1, 100*float64(p.Mem)/float64(max(1, ps[0].Mem))))}
		if p.Prefix != noPrefix {
			row.Href = "/keys?" + url.Values{"pattern": {escapeGlob(p.Prefix) + ":*"}}.Encode()
		}
		g.Prefixes = append(g.Prefixes, row)
	}
	return g
}

// handleGlance serves the keyspace glance fragment for the dashboard.
func (c *Console) handleGlance(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.renderFragment(w, "glance", glanceView{Error: "No server session."})
		return
	}
	_, cur, err := loadDBs(s)
	if err != nil {
		c.renderFragment(w, "glance", glanceView{Error: "Could not read the keyspace."})
		return
	}
	smp, err := sampleKeyspace(s, glanceMaxKeys, glanceBudget, c.now)
	if err != nil {
		c.log.Warn("web keyspace glance", "err", err)
		c.renderFragment(w, "glance", glanceView{Error: "Could not read the keyspace."})
		return
	}
	c.renderFragment(w, "glance", buildGlance(smp, cur))
}
