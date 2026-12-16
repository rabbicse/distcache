// View model of the Memory page: the treemap layout, the biggest keys, the
// size distribution, memory by type and the compression summary, built from
// a memSample (memory.go).

package web

import (
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// memPage is the Memory page shell.
type memPage struct {
	Depths []memDepth
	Depth  memDepth
}

// ReportURL is the fragment the shell loads.
func (p *memPage) ReportURL() string { return "/memory/report?n=" + p.Depth.Param }

// memReport is the report fragment.
type memReport struct {
	// Busy is set when another pass was running, Error when the pass
	// failed; nothing else is filled then.
	Busy  bool
	Error string
	// Empty is set when the database has no keys.
	Empty bool
	// Scope describes the sample, Note qualifies it (estimates, time limit).
	Scope, Note string
	// SampleMem is the memory of the sampled keys; Estimate the database
	// total scaled from it, empty when the sample covered every key.
	SampleMem, Estimate string
	// Measured is the server's own figure for all databases, PerKey the
	// average over all their keys; both empty when INFO failed.
	Measured, PerKey string
	// Deeper links to a bigger sample when this one was partial.
	Deeper *memDepth
	// Gap warns that the estimate falls well short of the server's own
	// count, which points at large keys the sample missed.
	Gap string
	Map *treemap
	// Top is the biggest keys; the first memTopShown are shown, the rest
	// sit behind a Show more.
	Top   []topRow
	Types []shareRow
	Sizes []shareRow
	// SizeInsight says where most of the memory sits.
	SizeInsight string
	Comp        compSection
}

// memTopShown is how many of the biggest keys show before Show more.
const memTopShown = 10

// TopShown and TopMore split Top for the template.
func (r *memReport) TopShown() []topRow { return r.Top[:min(len(r.Top), memTopShown)] }
func (r *memReport) TopMore() []topRow  { return r.Top[min(len(r.Top), memTopShown):] }

// SampleLabel heads the first summary figure.
func (r *memReport) SampleLabel() string {
	if r.Estimate == "" {
		return "All keys"
	}
	return "Sampled keys"
}

// shareRow is one row of a share table: a type or a size bucket.
type shareRow struct {
	Label, Class string
	Keys, Mem    string
	// KeysPct and MemPct are shares of the sample, 0 to 100.
	KeysPct, MemPct float64
}

// MemPctText renders MemPct for the table.
func (r shareRow) MemPctText() string { return pctText(r.MemPct) }

// KeysPctText renders KeysPct for the table.
func (r shareRow) KeysPctText() string { return pctText(r.KeysPct) }

// pctText renders a share with one decimal under 10%, none above.
func pctText(p float64) string {
	switch {
	case p == 0:
		return "0%"
	case p < 0.1:
		return "< 0.1%"
	case p < 10:
		return fmt.Sprintf("%.1f%%", p)
	}
	return fmt.Sprintf("%.0f%%", p)
}

// topRow is one of the biggest keys.
type topRow struct {
	Name, Href, Type, Class, Mem, Comp string
	// Share is the key's part of the sampled memory; Bar its size against
	// the biggest key, 0 to 100.
	Share string
	Bar   float64
}

// compSection is the compression part of the report.
type compSection struct {
	// On and MinSize are the value-compression settings; Known is false
	// when CONFIG GET failed.
	On, Known bool
	MinSize   string
	// Totals are the exact counters over all databases, nil without any
	// compressed value.
	Totals *compTotals
	// Codecs lists the sampled compressed strings per codec.
	Codecs []shareRow
	// Candidates are the biggest uncompressed strings; CandText sums all of
	// them up.
	Candidates []topRow
	CandText   string
}

// treemap is the SVG treemap of memory by prefix.
type treemap struct {
	W, H   float64
	Groups []tmGroup
	Tiles  []tmTile
}

// tmGroup frames one first-level prefix.
type tmGroup struct {
	X, Y, W, H float64
	// Label is drawn in the frame's header band when there is room.
	Label, Href string
	ShowLabel   bool
}

// tmTile is one leaf of the treemap.
type tmTile struct {
	X, Y, W, H   float64
	Class, Href  string
	Title        string
	Label, Sub   string
	ShowLabel    bool
	ShowSub      bool
	TextX, TextY float64
}

// tmBigKeyShare: a key holding 1/tmBigKeyShare of the memory or more gets
// its own treemap tile.
const tmBigKeyShare = 50

// memGapShare sets when the estimate counts as short of the server's
// figure: by more than 1/memGapShare of the estimate.
const memGapShare = 8

const (
	tmWidth      = 1000.0
	tmHeight     = 520.0
	tmMaxGroups  = 14
	tmMaxTiles   = 10
	tmHeader     = 20.0
	tmPad        = 2.0
	tmCharWidth  = 7.0
	tmMinLabelW  = 64.0
	tmMinLabelH  = 22.0
	tmMinSubH    = 36.0
	tmMinHeaderW = 80.0
)

// tmRect is a rectangle of the layout.
type tmRect struct{ X, Y, W, H float64 }

// squarify lays vals (sorted largest first, all positive) out in r with the
// squarified treemap algorithm (Bruls, Huizing and van Wijk), keeping tiles
// close to square.
func squarify(vals []float64, r tmRect) []tmRect {
	out := make([]tmRect, len(vals))
	total := 0.0
	for _, v := range vals {
		total += v
	}
	if total <= 0 || r.W <= 0 || r.H <= 0 {
		return out
	}
	scale := r.W * r.H / total
	areas := make([]float64, len(vals))
	for i, v := range vals {
		areas[i] = v * scale
	}
	worst := func(row []float64, side float64) float64 {
		s, mx, mn := 0.0, 0.0, math.Inf(1)
		for _, a := range row {
			s += a
			mx, mn = max(mx, a), min(mn, a)
		}
		return max(side*side*mx/(s*s), s*s/(side*side*mn))
	}
	for i := 0; i < len(areas); {
		side := min(r.W, r.H)
		j := i + 1
		for j < len(areas) && worst(areas[i:j+1], side) <= worst(areas[i:j], side) {
			j++
		}
		s := 0.0
		for _, a := range areas[i:j] {
			s += a
		}
		if r.W >= r.H {
			w := s / r.H
			y := r.Y
			for k, a := range areas[i:j] {
				h := a / w
				out[i+k] = tmRect{r.X, y, w, h}
				y += h
			}
			r.X, r.W = r.X+w, r.W-w
		} else {
			h := s / r.W
			x := r.X
			for k, a := range areas[i:j] {
				w := a / h
				out[i+k] = tmRect{x, r.Y, w, h}
				x += w
			}
			r.Y, r.H = r.Y+h, r.H-h
		}
		i = j
	}
	return out
}

// sortedNodes returns the nodes of m by memory, largest first, then name.
func sortedNodes(m map[string]*memNode) []*memNode {
	list := make([]*memNode, 0, len(m))
	for _, n := range m {
		if n.Mem > 0 {
			list = append(list, n)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Mem != list[j].Mem {
			return list[i].Mem > list[j].Mem
		}
		return list[i].Name < list[j].Name
	})
	return list
}

// foldNodes keeps the first n of list and merges the rest, plus extra, into
// one node named otherName.
func foldNodes(list []*memNode, n int, extra *memNode) []*memNode {
	var rest []*memNode
	if len(list) > n {
		list, rest = list[:n], list[n:]
	}
	if extra != nil && extra.Mem > 0 {
		rest = append(rest, extra)
	}
	if len(rest) == 0 {
		return list
	}
	o := &memNode{Name: otherName, types: map[string]int64{}}
	for _, r := range rest {
		o.Keys += r.Keys
		o.Mem += r.Mem
		for t, m := range r.types {
			o.types[t] += m
		}
	}
	return append(list, o)
}

// fitText cuts s to what fits in w units of the map.
func fitText(s string, w float64) string {
	n := int((w - 10) / tmCharWidth)
	r := []rune(s)
	if n <= 1 {
		return ""
	}
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// keysHref links the key list filtered by pattern; empty without one.
func keysHref(pattern string) string {
	if pattern == "" {
		return ""
	}
	return "/keys?pattern=" + url.QueryEscape(pattern)
}

// buildTreemap lays out the groups and children of the sample.
func buildTreemap(o memSample, scaleBy float64) *treemap {
	groups := foldNodes(sortedNodes(o.Groups), tmMaxGroups, o.otherGroup)
	if len(groups) == 0 {
		return nil
	}
	tm := &treemap{W: tmWidth, H: tmHeight}
	// Keys holding tmBigKeyShare or more of the memory get their own tile,
	// so one huge hash does not hide inside a box of small keys.
	big := map[string][]memKey{}
	for _, k := range o.Top {
		if k.Mem*tmBigKeyShare >= o.Mem {
			g, _, _, _ := prefixPath(k.Name)
			big[g] = append(big[g], k)
		}
	}
	vals := make([]float64, len(groups))
	for i, g := range groups {
		vals[i] = float64(g.Mem)
	}
	total := float64(o.Mem)
	for i, gr := range squarify(vals, tmRect{0, 0, tmWidth, tmHeight}) {
		g := groups[i]
		frame := tmGroup{X: gr.X, Y: gr.Y, W: gr.W, H: gr.H, Href: keysHref(g.Pattern)}
		inner := tmRect{gr.X + tmPad, gr.Y + tmPad, gr.W - 2*tmPad, gr.H - 2*tmPad}
		name := g.Name
		if g.Pattern != "" {
			name += ":"
		}
		if gr.W >= tmMinHeaderW && gr.H >= 2*tmHeader+tmMinLabelH {
			frame.ShowLabel = true
			frame.Label = fitText(fmt.Sprintf("%s  %s", name, pctText(100*float64(g.Mem)/total)), gr.W)
			inner.Y += tmHeader - tmPad
			inner.H -= tmHeader - tmPad
		}
		tm.Groups = append(tm.Groups, frame)
		kids := groupTiles(g, big[g.Name])
		kv := make([]float64, len(kids))
		for j, k := range kids {
			kv[j] = float64(k.Mem)
		}
		for j, kr := range squarify(kv, inner) {
			k := kids[j]
			label := k.Name
			switch {
			case k.keyHref != "":
				label = displayName(k.Name)
			case k.self:
				label = name
			case k.Name == "":
				label = name + "<id>"
			case strings.HasPrefix(k.Name, g.Name+":"):
				label = strings.TrimPrefix(k.Name, g.Name+":")
			}
			full := label
			if !k.self && k.keyHref == "" && k.Name != otherName && k.Name != "" {
				full = k.Name
			}
			t := tmTile{X: kr.X, Y: kr.Y, W: max(0, kr.W-1), H: max(0, kr.H-1), Class: typeColor(k.mainType()),
				Href: keysHref(k.Pattern), TextX: kr.X + 6, TextY: kr.Y + 15}
			if k.keyHref != "" {
				t.Href = k.keyHref
			}
			if t.Href == "" {
				t.Href = frame.Href
			}
			share := pctText(100 * float64(k.Mem) / total)
			if k.keyHref != "" {
				// One real key: its own size, not scaled.
				t.Title = fmt.Sprintf("%s: one %s key, %s (%s of memory)", full, k.mainType(), humanBytes(k.Mem), share)
				if kr.W >= tmMinLabelW && kr.H >= tmMinLabelH {
					t.ShowLabel, t.Label = true, fitText(label, kr.W)
					if kr.H >= tmMinSubH {
						t.ShowSub, t.Sub = true, fitText(humanBytes(k.Mem)+" · "+share+" · one key", kr.W)
					}
				}
				tm.Tiles = append(tm.Tiles, t)
				continue
			}
			t.Title = fmt.Sprintf("%s: %s keys, %s%s (%s of memory), mostly %s", full, approxCount(k.Keys, scaleBy), approxPrefix(scaleBy), humanBytes(scaled(k.Mem, scaleBy)), share, k.mainType())
			if kr.W >= tmMinLabelW && kr.H >= tmMinLabelH {
				t.ShowLabel, t.Label = true, fitText(label, kr.W)
				if kr.H >= tmMinSubH {
					t.ShowSub, t.Sub = true, fitText(approxPrefix(scaleBy)+humanBytes(scaled(k.Mem, scaleBy))+" · "+share, kr.W)
				}
			}
			tm.Tiles = append(tm.Tiles, t)
		}
	}
	return tm
}

// groupTiles returns the tiles inside group g: its children (or g's own
// keys when it has none), with the keys in bigKeys carved out into tiles of
// their own, largest first.
func groupTiles(g *memNode, bigKeys []memKey) []*memNode {
	copies := map[string]*memNode{}
	if len(g.children) == 0 {
		rest := copyNode(g)
		rest.self, rest.children, rest.other = true, nil, nil
		copies[""] = rest
	} else {
		for n, c := range g.children {
			copies[n] = copyNode(c)
		}
	}
	var keys []*memNode
	for _, k := range bigKeys {
		_, _, child, _ := prefixPath(k.Name)
		from := copies[child]
		if from == nil || from.Mem < k.Mem {
			continue // folded into other: leave it there
		}
		from.Keys--
		from.Mem -= k.Mem
		from.types[k.Type] -= k.Mem
		keys = append(keys, &memNode{Name: k.Name, memCount: memCount{Keys: 1, Mem: k.Mem},
			types: map[string]int64{k.Type: k.Mem}, keyHref: "/key?k=" + encodeKey(k.Name)})
	}
	var tiles []*memNode
	if len(g.children) == 0 {
		if r := copies[""]; r.Mem > 0 {
			tiles = append(tiles, r)
		}
	} else {
		tiles = foldNodes(sortedNodes(copies), tmMaxTiles, g.other)
	}
	tiles = append(tiles, keys...)
	sort.SliceStable(tiles, func(i, j int) bool { return tiles[i].Mem > tiles[j].Mem })
	if len(tiles) == 0 {
		return []*memNode{g}
	}
	return tiles
}

// scaled multiplies n by f, rounding.
func scaled(n int64, f float64) int64 { return int64(float64(n)*f + 0.5) }

// approxPrefix marks scaled figures as estimates.
func approxPrefix(f float64) string {
	if f != 1 {
		return "≈ "
	}
	return ""
}

// approxCount renders a scaled key count with thousands separators.
func approxCount(n int64, f float64) string {
	return approxPrefix(f) + groupDigits(scaled(n, f))
}

// buildMemReport turns a sample into the report. tot may be nil; cfg holds
// the CONFIG GET replies that were read.
func buildMemReport(o memSample, d memDepth, tot *keysTotals, cfg map[string]string) *memReport {
	rep := &memReport{}
	if tot != nil {
		rep.Measured, rep.PerKey = tot.Memory, tot.PerKey
	}
	if o.Sampled == 0 {
		rep.Empty = true
		return rep
	}
	f := 1.0
	if !o.Complete && o.DBSize > o.Sampled {
		f = float64(o.DBSize) / float64(o.Sampled)
	}
	secs := o.Elapsed.Round(10 * time.Millisecond)
	if o.Complete {
		rep.Scope = fmt.Sprintf("Every key: %s keys read in %s.", groupDigits(o.Sampled), secs)
	} else {
		rep.Scope = fmt.Sprintf("Sample: %s of %s keys (%s) read in %s.", groupDigits(o.Sampled), groupDigits(o.DBSize), pctText(100*float64(o.Sampled)/float64(max(1, o.DBSize))), secs)
		rep.Note = "Figures marked ≈ are scaled up from the sample; the biggest keys are the biggest the sample met."
		if o.TimedOut {
			rep.Note = "The time limit ended the pass early. " + rep.Note
		}
		for i := range memDepths {
			if memDepths[i].Keys > d.Keys && (memDepths[i].Keys >= int(o.DBSize) || i == len(memDepths)-1) {
				rep.Deeper = &memDepths[i]
				break
			}
		}
		if rep.Deeper == nil && !o.TimedOut {
			rep.Deeper = &memDepths[len(memDepths)-1]
		}
	}
	rep.SampleMem = humanBytes(o.Mem)
	if f != 1 {
		est := scaled(o.Mem, f)
		rep.Estimate = humanBytes(est)
		// Only comparable when this database holds every key.
		if tot != nil && tot.AllKeys == tot.Keys && tot.Dataset > est+est/memGapShare {
			rep.Gap = fmt.Sprintf("The server counts %s, %s more than this estimate. A few very large keys the sample did not reach usually explain the difference; a pass over every key finds them.",
				tot.Memory, humanBytes(tot.Dataset-est))
		}
	}
	rep.Map = buildTreemap(o, f)

	total := float64(max(1, o.Mem))
	for _, k := range o.Top {
		rep.Top = append(rep.Top, topRow{Name: displayName(k.Name), Href: "/key?k=" + encodeKey(k.Name), Type: k.Type,
			Class: typeColor(k.Type), Mem: humanBytes(k.Mem), Comp: k.Comp,
			Share: pctText(100 * float64(k.Mem) / total), Bar: 100 * float64(k.Mem) / float64(max(1, o.Top[0].Mem))})
	}

	types := make([]string, 0, len(o.ByType))
	for t := range o.ByType {
		types = append(types, t)
	}
	sort.Slice(types, func(i, j int) bool {
		a, b := o.ByType[types[i]], o.ByType[types[j]]
		if a.Mem != b.Mem {
			return a.Mem > b.Mem
		}
		return types[i] < types[j]
	})
	for _, t := range types {
		c := o.ByType[t]
		rep.Types = append(rep.Types, shareRow{Label: t, Class: typeColor(t), Keys: approxCount(c.Keys, f),
			Mem:     approxPrefix(f) + humanBytes(scaled(c.Mem, f)),
			KeysPct: 100 * float64(c.Keys) / float64(o.Sampled), MemPct: 100 * float64(c.Mem) / total})
	}

	for i, c := range o.Sizes {
		rep.Sizes = append(rep.Sizes, shareRow{Label: memSizeLabels[i], Keys: approxCount(c.Keys, f),
			Mem:     approxPrefix(f) + humanBytes(scaled(c.Mem, f)),
			KeysPct: 100 * float64(c.Keys) / float64(o.Sampled), MemPct: 100 * float64(c.Mem) / total})
	}
	rep.SizeInsight = sizeInsight(o)
	rep.Comp = buildCompSection(o, f, tot, cfg)
	return rep
}

// sizeInsight finds the smallest size from which keys hold at least half of
// the memory and says how few keys that is. Empty when the smallest bucket
// already gets there.
//
// When that size takes in most of the keys the sentence says nothing, so it
// falls back to the largest size bucket in use if few keys there hold a
// real share of the memory.
func sizeInsight(o memSample) string {
	var keys, mem int64
	for i := len(o.Sizes) - 1; i > 0; i-- {
		keys += o.Sizes[i].Keys
		mem += o.Sizes[i].Mem
		if 2*mem >= o.Mem {
			if 2*keys > o.Sampled {
				break
			}
			return fmt.Sprintf("Keys of %s and up are %s of keys and hold %s of the memory.",
				humanBytes(memSizeBounds[i-1]), pctText(100*float64(keys)/float64(o.Sampled)), pctText(100*float64(mem)/float64(max(1, o.Mem))))
		}
	}
	for i := len(o.Sizes) - 1; i > 0; i-- {
		c := o.Sizes[i]
		if c.Keys == 0 {
			continue
		}
		if 10*c.Mem < o.Mem || 100*c.Keys > o.Sampled {
			return ""
		}
		noun, verb := "keys", "hold"
		if c.Keys == 1 {
			noun, verb = "key", "holds"
		}
		return fmt.Sprintf("%s %s of %s or more %s %s of the memory.", groupDigits(c.Keys), noun, humanBytes(memSizeBounds[i-1]), verb, pctText(100*float64(c.Mem)/float64(max(1, o.Mem))))
	}
	return ""
}

// buildCompSection fills the compression part of the report.
func buildCompSection(o memSample, f float64, tot *keysTotals, cfg map[string]string) compSection {
	c := compSection{}
	if v, ok := cfg["value-compression"]; ok {
		c.Known, c.On = true, v == "yes"
	}
	if v, err := strconv.ParseInt(cfg["value-compression-min-size"], 10, 64); err == nil {
		c.MinSize = humanBytes(v)
	}
	if tot != nil {
		c.Totals = tot.Comp
	}
	codecs := make([]string, 0, len(o.Compressed))
	for k := range o.Compressed {
		codecs = append(codecs, k)
	}
	sort.Strings(codecs)
	for _, k := range codecs {
		n := o.Compressed[k]
		c.Codecs = append(c.Codecs, shareRow{Label: k, Keys: approxCount(n.Keys, f), Mem: approxPrefix(f) + humanBytes(scaled(n.Mem, f))})
	}
	for _, k := range o.Candidates {
		c.Candidates = append(c.Candidates, topRow{Name: displayName(k.Name), Href: "/key?k=" + encodeKey(k.Name), Type: k.Type, Class: typeColor(k.Type), Mem: humanBytes(k.Mem)})
	}
	if o.CandAll.Keys > 0 {
		noun := "strings"
		if scaled(o.CandAll.Keys, f) == 1 {
			noun = "string"
		}
		c.CandText = fmt.Sprintf("%s uncompressed %s of %s or more take %s%s.", approxCount(o.CandAll.Keys, f), noun, humanBytes(memCandidateMin), approxPrefix(f), humanBytes(scaled(o.CandAll.Mem, f)))
	}
	return c
}
