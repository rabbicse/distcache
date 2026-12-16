// The live chart, rendered on the server as SVG: ops per second against
// load seconds, one line per target. No script draws it, so it works under
// the page's strict content security policy and re-renders by plain swap.

package web

import (
	"fmt"
	"html"
	"html/template"
	"math"
	"slices"
	"strconv"
	"strings"
)

// chartPalette is the line colours, given to targets in sorted label order.
// The colours are only told apart; none means better or worse.
var chartPalette = []string{"#22d3ee", "#a78bfa", "#fcd34d", "#f472b6", "#94a3b8", "#fb923c"}

// Chart margins in pixels: room for the y labels on the left and the x
// labels and legend below.
const (
	chartLeft   = 64
	chartRight  = 16
	chartTop    = 12
	chartBottom = 58
	chartTicks  = 5
)

// ChartSVG draws series (target label -> ops per second, one value per
// second) as an SVG line chart of width by height pixels: one polyline per
// target in a fixed palette order (sorted labels), a y axis from 0 to the
// largest value with 5 labelled ticks, x in load seconds, and a legend
// naming every target. With no values it draws the empty axes and says so.
func ChartSVG(series map[string][]float64, width, height int) template.HTML {
	labels := make([]string, 0, len(series))
	for l := range series {
		labels = append(labels, l)
	}
	slices.Sort(labels)

	maxY, maxN := 0.0, 0
	for _, vs := range series {
		maxN = max(maxN, len(vs))
		for _, v := range vs {
			if v > maxY && !math.IsInf(v, 0) {
				maxY = v
			}
		}
	}
	top := maxY
	if top <= 0 {
		top = 1
	}
	plotW := float64(width - chartLeft - chartRight)
	plotH := float64(height - chartTop - chartBottom)
	xAt := func(i int) float64 {
		if maxN <= 1 {
			return chartLeft + plotW/2
		}
		return chartLeft + plotW*float64(i)/float64(maxN-1)
	}
	yAt := func(v float64) float64 {
		return chartTop + plotH - plotH*v/top
	}

	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" class="chart-svg" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-label="ops per second per target over load seconds">`,
		width, height, width, height)
	// Grid and y labels.
	for i := range chartTicks {
		v := top * float64(i) / float64(chartTicks-1)
		y := yAt(v)
		fmt.Fprintf(&b, `<line class="chart-grid" x1="%d" y1="%s" x2="%d" y2="%s" stroke="#23262e"/>`,
			chartLeft, coord(y), width-chartRight, coord(y))
		label := "0"
		if maxY > 0 {
			label = tickLabel(v, top)
		}
		fmt.Fprintf(&b, `<text class="chart-label" x="%d" y="%s" text-anchor="end" fill="#979ca7" font-size="11">%s</text>`,
			chartLeft-8, coord(y+4), label)
	}
	// X axis labels: first and last second.
	axisY := chartTop + plotH
	if maxN > 0 {
		fmt.Fprintf(&b, `<text class="chart-label" x="%s" y="%s" text-anchor="middle" fill="#979ca7" font-size="11">1</text>`,
			coord(xAt(0)), coord(axisY+16))
		if maxN > 1 {
			fmt.Fprintf(&b, `<text class="chart-label" x="%s" y="%s" text-anchor="middle" fill="#979ca7" font-size="11">%d</text>`,
				coord(xAt(maxN-1)), coord(axisY+16), maxN)
		}
	}
	fmt.Fprintf(&b, `<text class="chart-label" x="%s" y="%s" text-anchor="middle" fill="#979ca7" font-size="11">load seconds</text>`,
		coord(chartLeft+plotW/2), coord(axisY+16))
	if len(labels) == 0 || maxN == 0 {
		fmt.Fprintf(&b, `<text class="chart-empty" x="%s" y="%s" text-anchor="middle" fill="#7c828d" font-size="13">No samples yet</text>`,
			coord(chartLeft+plotW/2), coord(chartTop+plotH/2))
	}

	// One line per target.
	for i, l := range labels {
		colour := chartPalette[i%len(chartPalette)]
		vs := series[l]
		if len(vs) == 1 {
			fmt.Fprintf(&b, `<circle cx="%s" cy="%s" r="3" fill="%s"/>`, coord(xAt(0)), coord(yAt(clampY(vs[0]))), colour)
		}
		pts := make([]string, len(vs))
		for j, v := range vs {
			pts[j] = coord(xAt(j)) + "," + coord(yAt(clampY(v)))
		}
		fmt.Fprintf(&b, `<polyline fill="none" stroke="%s" stroke-width="2" stroke-linejoin="round" points="%s"><title>%s</title></polyline>`,
			colour, strings.Join(pts, " "), html.EscapeString(l))
	}

	// Legend below the x labels.
	x, y := float64(chartLeft), float64(height-12)
	for i, l := range labels {
		colour := chartPalette[i%len(chartPalette)]
		fmt.Fprintf(&b, `<rect x="%s" y="%s" width="12" height="3" fill="%s"/>`, coord(x), coord(y-4), colour)
		fmt.Fprintf(&b, `<text class="chart-legend" x="%s" y="%s" fill="#e6e8ec" font-size="12">%s</text>`,
			coord(x+18), coord(y), html.EscapeString(l))
		x += 18 + 7.5*float64(len(l)) + 24
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

// clampY maps values the y axis cannot show (negative, NaN, infinite) to 0.
func clampY(v float64) float64 {
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// coord formats a pixel coordinate with at most one decimal.
func coord(v float64) string {
	return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64)
}

// tickLabel formats a y tick value: whole numbers when the axis top is at
// least 100, else three significant digits.
func tickLabel(v, top float64) string {
	if top >= 100 {
		return strconv.FormatFloat(math.Round(v), 'f', 0, 64)
	}
	return strconv.FormatFloat(v, 'g', 3, 64)
}
