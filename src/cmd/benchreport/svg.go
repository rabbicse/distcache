// SVG bar charts that GitHub shows as images: no script, no external font,
// one value axis starting at zero, thin horizontal bars with their values
// written at the end, a legend, and colors fixed per variant (DistCache
// blue, Redis orange, Redis with I/O threads aqua). The chart draws its own
// background card and switches it, the text and the bar steps with
// prefers-color-scheme, so it reads on GitHub's light and dark themes.

package main

import (
	"encoding/xml"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// Chart geometry, in pixels.
const (
	chartWidth   = 760.0
	chartPad     = 16.0
	barThickness = 10.0
	barGap       = 2.0 // between the bars of one row
	rowPadding   = 8.0 // above and below the bars of one row
	barRadius    = 3.0 // the rounded data end; the baseline end is square
	labelFont    = 12.0
	valueFont    = 11.0
)

// chartStyle holds the colors. The series steps are the light and dark steps
// of one validated categorical palette (checked with the dataviz palette
// validator: adjacent pairs clear the colour-blind separation target in both
// modes; the light orange and aqua sit below 3:1 on white, which the value
// labels on every bar and the table beside each chart make up for).
const chartStyle = `
text{font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Helvetica,Arial,sans-serif}
.bg{fill:#ffffff;stroke:#d0d7de}
.ink{fill:#1f2328}
.ink2{fill:#59636e}
.grid{stroke:#eaeef2;stroke-width:1}
.axis{stroke:#8c959f;stroke-width:1}
.dc1{fill:#257de0}.dc2{fill:#6a4ce2}.dc3{fill:#ee7fac}.dc4{fill:#008a17}
.rd{fill:#f47230}.rdio{fill:#00b894}.rc1{fill:#f2a600}.rc2{fill:#ec4647}
@media (prefers-color-scheme:dark){
.bg{fill:#151b23;stroke:#3d444d}
.ink{fill:#f0f6fc}
.ink2{fill:#9198a1}
.grid{stroke:#262c36}
.axis{stroke:#656c76}
.dc1{fill:#338ced}.dc2{fill:#9887ef}.dc3{fill:#e24d8b}.dc4{fill:#0aac23}
.rd{fill:#e76624}.rdio{fill:#00a888}.rc1{fill:#d28e05}.rc2{fill:#eb6263}
}
`

// seriesClasses gives every series its color class. Redis and Redis with I/O
// threads always get the same colors; the DistCache build under test (the
// last one) is always blue and earlier builds take the next steps, so a
// color means the same thing in every chart of every report.
func seriesClasses(series []string) map[string]string {
	out := map[string]string{}
	dc := []string{"dc1", "dc2", "dc3", "dc4"}
	clusters := []string{"rc1", "rc2"}
	nd, nc := 0, 0
	for i := len(series) - 1; i >= 0; i-- {
		s := series[i]
		if !isRedis(s) {
			out[s] = dc[min(nd, len(dc)-1)]
			nd++
		}
	}
	for _, s := range series {
		switch lower := strings.ToLower(s); {
		case lower == "redis":
			out[s] = "rd"
		case lower == "redis-io" || strings.Contains(lower, "io-threads"):
			out[s] = "rdio"
		case isRedis(s):
			out[s] = clusters[min(nc, len(clusters)-1)]
			nc++
		}
	}
	return out
}

// textWidth estimates the width of s in a sans-serif font of size px. SVG
// in an <img> cannot measure text, so the layout leaves room by this rule
// of thumb, which errs wide for digits and lower case.
func textWidth(s string, px float64) float64 {
	return float64(utf8.RuneCountInString(s)) * px * 0.6
}

// esc escapes s for XML text and attribute values.
func esc(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// niceStep returns a round tick step near raw: 1, 2, 2.5 or 5 times a power
// of ten.
func niceStep(raw float64) float64 {
	if raw <= 0 {
		return 1
	}
	pow := math.Pow(10, math.Floor(math.Log10(raw)))
	for _, m := range []float64{1, 2, 2.5, 5, 10} {
		if m*pow >= raw {
			return m * pow
		}
	}
	return 10 * pow
}

// renderChart draws the rows of one unit of a section as a horizontal bar
// chart: a row per load and test, a bar per series.
func renderChart(s *Section, u Unit, rows []*Row) []byte {
	classes := seriesClasses(s.Series)
	nSeries := float64(len(s.Series))

	// Scale: the largest median, rounded up to a tick.
	maxV := 0.0
	labelW, valueW := 0.0, 0.0
	for _, r := range rows {
		labelW = max(labelW, textWidth(r.Label(), labelFont))
		for _, ser := range s.Series {
			if c := r.Cell(ser); c != nil {
				maxV = max(maxV, c.Median())
				valueW = max(valueW, textWidth(formatValue(c.Median()), valueFont))
			}
		}
	}
	step := niceStep(maxV / 5)
	axisMax := math.Ceil(maxV/step) * step
	if axisMax == 0 {
		axisMax = 1
	}
	labelW = min(max(labelW+12, 60), 300)

	var b strings.Builder
	title := s.Title
	direction := "higher is better"
	if u.LowerBetter {
		direction = "lower is better"
	}
	subtitle := fmt.Sprintf("%s, %s. %s.", strings.ToUpper(u.Label[:1])+u.Label[1:], direction, runsPhrase(s))

	// Legend layout first: it may wrap, which moves the plot down.
	y := chartPad + 16
	titleY, subtitleY := y, y+20
	legendY := subtitleY + 24
	type legendItem struct {
		x, y  float64
		class string
		name  string
	}
	var legend []legendItem
	x := chartPad
	for _, ser := range s.Series {
		name := displayName(ser)
		w := 14 + textWidth(name, labelFont) + 18
		if x+w > chartWidth-chartPad && x > chartPad {
			x = chartPad
			legendY += 18
		}
		legend = append(legend, legendItem{x: x, y: legendY, class: classes[ser], name: name})
		x += w
	}
	plotTop := legendY + 18
	x0 := chartPad + labelW
	x1 := chartWidth - chartPad - max(valueW+8, 40)
	rowH := nSeries*(barThickness+barGap) - barGap + 2*rowPadding
	plotBottom := plotTop + rowH*float64(len(rows))
	height := plotBottom + 52

	scale := func(v float64) float64 { return x0 + v/axisMax*(x1-x0) }

	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%.0f" height="%.0f" viewBox="0 0 %.0f %.0f" role="img" aria-labelledby="t d">`+"\n",
		chartWidth, height, chartWidth, height)
	fmt.Fprintf(&b, "<title id=\"t\">%s</title>\n", esc(title))
	fmt.Fprintf(&b, "<desc id=\"d\">%s The table under the chart in the report has the same numbers.</desc>\n", esc(subtitle))
	fmt.Fprintf(&b, "<style>%s</style>\n", chartStyle)
	fmt.Fprintf(&b, `<rect class="bg" x="0.5" y="0.5" width="%.0f" height="%.0f" rx="6"/>`+"\n", chartWidth-1, height-1)
	fmt.Fprintf(&b, `<text class="ink" x="%.0f" y="%.1f" font-size="15" font-weight="600">%s</text>`+"\n", chartPad, titleY, esc(title))
	fmt.Fprintf(&b, `<text class="ink2" x="%.0f" y="%.1f" font-size="12">%s</text>`+"\n", chartPad, subtitleY, esc(subtitle))
	for _, it := range legend {
		fmt.Fprintf(&b, `<rect class="%s" x="%.1f" y="%.1f" width="10" height="10" rx="2"/>`, it.class, it.x, it.y-9)
		fmt.Fprintf(&b, `<text class="ink" x="%.1f" y="%.1f" font-size="12">%s</text>`+"\n", it.x+14, it.y, esc(it.name))
	}

	// Grid and tick labels: one axis, from zero.
	for v := 0.0; v <= axisMax+step/2; v += step {
		gx := scale(v)
		class := "grid"
		if v == 0 {
			class = "axis"
		}
		fmt.Fprintf(&b, `<line class="%s" x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f"/>`, class, gx, plotTop, gx, plotBottom)
		fmt.Fprintf(&b, `<text class="ink2" x="%.1f" y="%.1f" font-size="11" text-anchor="middle">%s</text>`+"\n",
			gx, plotBottom+15, esc(formatValue(v)))
	}

	for i, r := range rows {
		top := plotTop + float64(i)*rowH
		fmt.Fprintf(&b, `<text class="ink" x="%.1f" y="%.1f" font-size="12" text-anchor="end">%s</text>`+"\n",
			x0-8, top+rowH/2+4, esc(r.Label()))
		for j, ser := range s.Series {
			by := top + rowPadding + float64(j)*(barThickness+barGap)
			c := r.Cell(ser)
			if c == nil {
				fmt.Fprintf(&b, `<text class="ink2" x="%.1f" y="%.1f" font-size="11">n/a</text>`+"\n", x0+4, by+barThickness-1)
				continue
			}
			m := c.Median()
			xe := max(scale(m), x0+1)
			runs := make([]string, len(c.Runs))
			for k, v := range c.Runs {
				runs[k] = formatValue(v)
			}
			tip := fmt.Sprintf("%s, %s: %s (runs %s)", displayName(ser), r.Label(), formatValue(m), strings.Join(runs, " / "))
			fmt.Fprintf(&b, `<g><title>%s</title><path class="%s" d="%s"/></g>`, esc(tip), classes[ser], barPath(x0, by, xe, barThickness))
			fmt.Fprintf(&b, `<text class="ink" x="%.1f" y="%.1f" font-size="11">%s</text>`+"\n", xe+4, by+barThickness-1, esc(formatValue(m)))
		}
	}
	note := "Bars are medians and start at zero; open the SVG and hover a bar for its runs. Source: " + strings.Join(s.Sources, ", ")
	fmt.Fprintf(&b, `<text class="ink2" x="%.0f" y="%.1f" font-size="11">%s</text>`+"\n", chartPad, plotBottom+38, esc(note))
	b.WriteString("</svg>\n")
	return []byte(b.String())
}

// barPath is a horizontal bar from x0 to xe with its data end rounded and
// the baseline end square.
func barPath(x0, y, xe, h float64) string {
	r := min(barRadius, xe-x0, h/2)
	return fmt.Sprintf("M%.1f %.1fH%.1fQ%.1f %.1f %.1f %.1fV%.1fQ%.1f %.1f %.1f %.1fH%.1fZ",
		x0, y, xe-r, xe, y, xe, y+r, y+h-r, xe, y+h, xe-r, y+h, x0)
}
