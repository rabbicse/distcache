// Charts: view structs and layout maths for the console's server-drawn SVG
// charts. Every chart is plain SVG emitted by html/template (templates/charts.html);
// there is no chart library and no script. Layout is done here in Go so that
// templates only print finite numbers and strings, and colour comes from CSS
// classes (static/app.css) because the CSP forbids inline styles.

package web

import (
	"math"
	"sort"
	"time"
)

// Layout constants shared by the charts, in SVG user units.
const (
	barLabelGutter = 120 // width reserved left of horizontal bars for labels
	barHeight      = 18  // height of one horizontal bar
	barRowHeight   = 24  // vertical pitch of horizontal bars
	stackHeight    = 20  // height of a stacked bar
	timelineHeight = 56  // height of the timeline canvas
	chartPad       = 12  // inner padding for timeline and scatter
	barLabelRunes  = 18  // longest bar label shown, in runes, at 12px in the gutter
	minChartWidth  = barLabelGutter + 20

	maxMercatorLat = 85.05113 // latitude limit shared with GEO commands
	minGeoSpan     = 0.01     // smallest scatter box edge, in degrees
)

// typeColor returns the CSS class carrying the fixed colour of a key type.
// Unknown types map to t-other so a new type never renders unstyled.
func typeColor(typ string) string {
	switch typ {
	case "string", "hash", "list", "set", "zset", "stream", "geo", "hll":
		return "t-" + typ
	}
	return "t-other"
}

// finite reports whether f is neither NaN nor an infinity.
func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// clamp limits f to [lo, hi]; non-finite input becomes lo.
func clamp(f, lo, hi float64) float64 {
	if !finite(f) {
		return lo
	}
	return math.Max(lo, math.Min(hi, f))
}

// round2 rounds to two decimals so attributes stay short and stable.
func round2(f float64) float64 { return math.Round(f*100) / 100 }

// barItem is one input row for hbars and stacked.
type barItem struct {
	Label, Text, Href, Class string
	Value                    float64
}

// barRow is one laid-out horizontal bar.
type barRow struct {
	Label, Text, Href, Class string
	X, Y, W, H               float64
	LabelY                   float64
	// Short is Label truncated to fit the label gutter.
	Short string
}

// barsView is a laid-out horizontal bar chart.
type barsView struct {
	Chart string
	W, H  int
	// Zero is the x coordinate of the zero line.
	Zero float64
	Bars []barRow
}

// hbars lays out horizontal bars scaled to the largest finite value. Negative
// values extend left of a zero line. Infinite values are clamped to the chart
// edge on their side and NaN counts as zero; labels are always kept.
func hbars(chart string, items []barItem, w int) barsView {
	if w < minChartWidth {
		w = minChartWidth
	}
	area := float64(w - barLabelGutter)
	var pos, neg float64
	var posInf, negInf bool
	for _, it := range items {
		switch {
		case math.IsInf(it.Value, 1):
			posInf = true
		case math.IsInf(it.Value, -1):
			negInf = true
		case finite(it.Value) && it.Value > pos:
			pos = it.Value
		case finite(it.Value) && -it.Value > neg:
			neg = -it.Value
		}
	}
	// An infinite bar needs room on its side even if nothing finite is there.
	if posInf && pos == 0 {
		pos = 1
	}
	if negInf && neg == 0 {
		neg = 1
	}
	span := pos + neg
	scale := 0.0
	if span > 0 {
		scale = area / span
	}
	zero := float64(barLabelGutter) + neg*scale
	v := barsView{Chart: chart, W: w, H: len(items) * barRowHeight, Zero: round2(zero)}
	for i, it := range items {
		x, bw := zero, 0.0
		switch {
		case math.IsInf(it.Value, 1):
			bw = float64(w) - zero
		case math.IsInf(it.Value, -1):
			x, bw = float64(barLabelGutter), zero-float64(barLabelGutter)
		case finite(it.Value) && it.Value > 0:
			bw = it.Value * scale
		case finite(it.Value) && it.Value < 0:
			bw = -it.Value * scale
			x = zero - bw
		}
		y := float64(i * barRowHeight)
		v.Bars = append(v.Bars, barRow{
			Label: it.Label, Short: shorten(it.Label, barLabelRunes), Text: it.Text, Href: it.Href, Class: it.Class,
			X: round2(x), Y: y + (barRowHeight-barHeight)/2, W: round2(bw), H: barHeight,
			LabelY: y + barRowHeight/2,
		})
	}
	return v
}

// stackPart is one laid-out segment of a stacked bar.
type stackPart struct {
	Label, Text, Href, Class string
	X, W                     float64
}

// stackedView is a laid-out single stacked bar.
type stackedView struct {
	Chart string
	W, H  int
	Parts []stackPart
}

// stacked lays out items as proportional segments of one bar w units wide.
// Only finite positive values take space; the rest are dropped.
func stacked(chart string, items []barItem, w int) stackedView {
	if w < 1 {
		w = 1
	}
	v := stackedView{Chart: chart, W: w, H: stackHeight}
	var total float64
	for _, it := range items {
		if finite(it.Value) && it.Value > 0 {
			total += it.Value
		}
	}
	if total <= 0 || !finite(total) {
		return v
	}
	x := 0.0
	for _, it := range items {
		if !finite(it.Value) || it.Value <= 0 {
			continue
		}
		pw := it.Value / total * float64(w)
		v.Parts = append(v.Parts, stackPart{
			Label: it.Label, Text: it.Text, Href: it.Href, Class: it.Class,
			X: round2(x), W: round2(pw),
		})
		x += pw
	}
	return v
}

// timePoint is one input event for timeline.
type timePoint struct {
	At          time.Time
	Label, Href string
}

// timeMark is one laid-out timeline event.
type timeMark struct {
	Label, Href string
	X, Y        float64
}

// timelineView is a laid-out event timeline.
type timelineView struct {
	Chart string
	W, H  int
	// Start and End are the formatted first and last event times.
	Start, End string
	Points     []timeMark
}

// timeline places events along a time axis, oldest at the left. A single event
// (or events sharing one instant) sit in the middle.
func timeline(chart string, pts []timePoint, w int) timelineView {
	if w < 2*chartPad+1 {
		w = 2*chartPad + 1
	}
	v := timelineView{Chart: chart, W: w, H: timelineHeight}
	if len(pts) == 0 {
		return v
	}
	sorted := append([]timePoint(nil), pts...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].At.Before(sorted[j].At) })
	first, last := sorted[0].At, sorted[len(sorted)-1].At
	v.Start, v.End = first.UTC().Format(time.RFC3339), last.UTC().Format(time.RFC3339)
	span := last.Sub(first).Seconds()
	usable := float64(w - 2*chartPad)
	for _, p := range sorted {
		x := float64(w) / 2
		if span > 0 {
			x = chartPad + p.At.Sub(first).Seconds()/span*usable
		}
		v.Points = append(v.Points, timeMark{Label: p.Label, Href: p.Href, X: round2(clamp(x, 0, float64(w))), Y: timelineHeight / 2})
	}
	return v
}

// geoPoint is one input coordinate for scatter.
type geoPoint struct {
	Lon, Lat float64
	Label    string
}

// geoMark is one laid-out scatter dot.
type geoMark struct {
	Label string
	X, Y  float64
}

// scatterView is a laid-out lon/lat scatter plot. The Min/Max fields give the
// geographic box that fills the canvas.
type scatterView struct {
	Chart                          string
	W, H                           int
	MinLon, MaxLon, MinLat, MaxLat float64
	Points                         []geoMark
}

// scatter plots coordinates in a box fitted to the points with 5% padding, at
// least minGeoSpan degrees on each side and within lon ±180 and lat ±85.05113.
// Points with non-finite coordinates are dropped.
func scatter(chart string, pts []geoPoint, w, h int) scatterView {
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	v := scatterView{Chart: chart, W: w, H: h, MinLon: -180, MaxLon: 180, MinLat: -maxMercatorLat, MaxLat: maxMercatorLat}
	var ok []geoPoint
	for _, p := range pts {
		if finite(p.Lon) && finite(p.Lat) {
			p.Lon = clamp(p.Lon, -180, 180)
			p.Lat = clamp(p.Lat, -maxMercatorLat, maxMercatorLat)
			ok = append(ok, p)
		}
	}
	if len(ok) == 0 {
		return v
	}
	minLon, maxLon, minLat, maxLat := ok[0].Lon, ok[0].Lon, ok[0].Lat, ok[0].Lat
	for _, p := range ok {
		minLon, maxLon = math.Min(minLon, p.Lon), math.Max(maxLon, p.Lon)
		minLat, maxLat = math.Min(minLat, p.Lat), math.Max(maxLat, p.Lat)
	}
	v.MinLon, v.MaxLon = fitSpan(minLon, maxLon, -180, 180)
	v.MinLat, v.MaxLat = fitSpan(minLat, maxLat, -maxMercatorLat, maxMercatorLat)
	for _, p := range ok {
		x := (p.Lon - v.MinLon) / (v.MaxLon - v.MinLon) * float64(w)
		y := (v.MaxLat - p.Lat) / (v.MaxLat - v.MinLat) * float64(h)
		v.Points = append(v.Points, geoMark{Label: p.Label, X: round2(clamp(x, 0, float64(w))), Y: round2(clamp(y, 0, float64(h)))})
	}
	v.MinLon, v.MaxLon, v.MinLat, v.MaxLat = round6(v.MinLon), round6(v.MaxLon), round6(v.MinLat), round6(v.MaxLat)
	return v
}

// round6 rounds to six decimals, enough for degrees.
func round6(f float64) float64 { return math.Round(f*1e6) / 1e6 }

// fitSpan pads [lo, hi] by 5% per side, widens it to at least minGeoSpan and
// shifts it back inside [limLo, limHi].
func fitSpan(lo, hi, limLo, limHi float64) (float64, float64) {
	pad := (hi - lo) * 0.05
	lo, hi = lo-pad, hi+pad
	if hi-lo < minGeoSpan {
		mid := (lo + hi) / 2
		lo, hi = mid-minGeoSpan/2, mid+minGeoSpan/2
	}
	if lo < limLo {
		hi, lo = math.Min(hi+limLo-lo, limHi), limLo
	}
	if hi > limHi {
		lo, hi = math.Max(lo-(hi-limHi), limLo), limHi
	}
	return lo, hi
}

// shorten truncates s to at most n runes, ending in an ellipsis when cut. It
// never splits a multi-byte rune.
func shorten(s string, n int) string {
	r := []rune(s)
	if len(r) <= n || n < 1 {
		return s
	}
	return string(r[:n-1]) + "…"
}
