// Tests for the server-rendered SVG charts: bar scaling, degenerate and
// non-finite inputs, scatter clamping, escaping of hostile labels, the fixed
// per-type colours and label shortening.

package web

import (
	"bytes"
	"html/template"
	"math"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// chartTmpl parses only the chart templates so tests render them directly.
func chartTmpl(t *testing.T) *template.Template {
	t.Helper()
	tm, err := template.ParseFS(templateFS, "templates/charts.html")
	if err != nil {
		t.Fatalf("parse charts.html: %v", err)
	}
	return tm
}

func renderChart(t *testing.T, name string, data any) string {
	t.Helper()
	var b bytes.Buffer
	if err := chartTmpl(t).ExecuteTemplate(&b, name, data); err != nil {
		t.Fatalf("render %s: %v", name, err)
	}
	return b.String()
}

func TestCharts_BarsScale(t *testing.T) {
	v := hbars("scale", []barItem{{Label: "a", Value: 10}, {Label: "b", Value: 5}, {Label: "c", Value: 0}}, 200)
	if len(v.Bars) != 3 {
		t.Fatalf("bars: %d", len(v.Bars))
	}
	want := float64(200 - barLabelGutter)
	if v.Bars[0].W != want || v.Bars[1].W != want/2 || v.Bars[2].W != 0 {
		t.Errorf("widths: %v %v %v, want %v %v 0", v.Bars[0].W, v.Bars[1].W, v.Bars[2].W, want, want/2)
	}
	for i, l := range []string{"a", "b", "c"} {
		if v.Bars[i].Label != l {
			t.Errorf("order: bar %d is %q", i, v.Bars[i].Label)
		}
	}
	out := renderChart(t, "hbars", v)
	if !strings.Contains(out, `data-chart="scale"`) || !strings.Contains(out, `role="img"`) {
		t.Errorf("missing svg attributes: %s", out)
	}
}

func TestCharts_BarsNegativeAndInf(t *testing.T) {
	v := hbars("neg", []barItem{{Label: "p", Value: 4}, {Label: "n", Value: -4}, {Label: "i", Value: math.Inf(1)}, {Label: "m", Value: math.Inf(-1)}}, 300)
	zero := v.Bars[0].X
	if v.Bars[1].X+v.Bars[1].W != zero {
		t.Errorf("negative bar should end at the zero line: %+v", v.Bars[1])
	}
	for _, b := range v.Bars {
		if b.X < float64(barLabelGutter) || b.X+b.W > 300 {
			t.Errorf("bar outside chart: %+v", b)
		}
	}
}

var nonFinite = regexp.MustCompile(`NaN|Inf`)

func TestCharts_DegenerateInputsStayFinite(t *testing.T) {
	nan, inf := math.NaN(), math.Inf(1)
	now := time.Unix(1700000000, 0)
	cases := map[string]struct {
		name string
		data any
	}{
		"hbars-empty":   {"hbars", hbars("c", nil, 200)},
		"hbars-zero":    {"hbars", hbars("c", []barItem{{Label: "a"}, {Label: "b"}}, 200)},
		"hbars-weird":   {"hbars", hbars("c", []barItem{{Label: "a", Value: nan}, {Label: "b", Value: inf}, {Label: "c", Value: -inf}}, 200)},
		"hbars-tiny-w":  {"hbars", hbars("c", []barItem{{Label: "a", Value: 1}}, 0)},
		"stacked-empty": {"stacked", stacked("c", nil, 200)},
		"stacked-zero":  {"stacked", stacked("c", []barItem{{Label: "a"}}, 200)},
		"stacked-weird": {"stacked", stacked("c", []barItem{{Label: "a", Value: nan}, {Label: "b", Value: inf}, {Label: "c", Value: 3}}, 200)},
		"timeline-none": {"timeline", timeline("c", nil, 200)},
		"timeline-one":  {"timeline", timeline("c", []timePoint{{At: now, Label: "x"}}, 200)},
		"timeline-same": {"timeline", timeline("c", []timePoint{{At: now}, {At: now}}, 200)},
		"scatter-none":  {"scatter", scatter("c", nil, 200, 100)},
		"scatter-same":  {"scatter", scatter("c", []geoPoint{{Lon: 5, Lat: 5}, {Lon: 5, Lat: 5}}, 200, 100)},
		"scatter-nan":   {"scatter", scatter("c", []geoPoint{{Lon: nan, Lat: inf}, {Lon: -inf, Lat: nan}}, 200, 100)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			out := renderChart(t, tc.name, tc.data)
			if nonFinite.MatchString(out) {
				t.Errorf("non-finite value in output: %s", out)
			}
			if !strings.Contains(out, "data-chart=") {
				t.Errorf("data-chart missing: %s", out)
			}
		})
	}
}

func TestCharts_ScatterClamp(t *testing.T) {
	v := scatter("geo", []geoPoint{{Lon: 179.9, Lat: 85}, {Lon: -179.9, Lat: -85}}, 400, 200)
	if v.MinLon < -180 || v.MaxLon > 180 || v.MinLat < -85.05113 || v.MaxLat > 85.05113 {
		t.Errorf("box out of limits: %+v", v)
	}
	for _, p := range v.Points {
		if p.X < 0 || p.X > 400 || p.Y < 0 || p.Y > 200 {
			t.Errorf("point outside canvas: %+v", p)
		}
	}
	same := scatter("geo", []geoPoint{{Lon: 1, Lat: 1}}, 400, 200)
	if same.MaxLon-same.MinLon < 0.00999 || same.MaxLat-same.MinLat < 0.00999 {
		t.Errorf("box too small: %+v", same)
	}
}

func TestCharts_HostileLabelsEscaped(t *testing.T) {
	hostile := []string{`<script>alert(1)</script>`, `"><img onerror=x>`}
	var items []barItem
	var pts []timePoint
	var geo []geoPoint
	for _, h := range hostile {
		items = append(items, barItem{Label: h, Text: h, Href: "/k?x=" + h, Class: "t-hash", Value: 1})
		pts = append(pts, timePoint{At: time.Unix(1700000000, 0), Label: h})
		geo = append(geo, geoPoint{Lon: 1, Lat: 1, Label: h})
	}
	for name, out := range map[string]string{
		"hbars":    renderChart(t, "hbars", hbars("h", items, 300)),
		"stacked":  renderChart(t, "stacked", stacked("h", items, 300)),
		"timeline": renderChart(t, "timeline", timeline("h", pts, 300)),
		"scatter":  renderChart(t, "scatter", scatter("h", geo, 300, 200)),
	} {
		if !strings.Contains(out, "&lt;script&gt;") {
			t.Errorf("%s: label not escaped: %s", name, out)
		}
		if strings.Contains(out, "<img") || strings.Contains(out, "<script") {
			t.Errorf("%s: raw markup leaked: %s", name, out)
		}
		if strings.Contains(out, "style=") || strings.Contains(out, "<style") {
			t.Errorf("%s: inline style", name)
		}
	}
}

func TestCharts_TypeColorsStable(t *testing.T) {
	for _, typ := range []string{"string", "hash", "list", "set", "zset", "stream", "geo", "hll"} {
		if got := typeColor(typ); got != "t-"+typ {
			t.Errorf("typeColor(%q) = %q", typ, got)
		}
	}
	for _, typ := range []string{"", "weird", "ReJSON-RL"} {
		if got := typeColor(typ); got != "t-other" {
			t.Errorf("typeColor(%q) = %q, want t-other", typ, got)
		}
	}
}

func TestCharts_LongBarLabelShortened(t *testing.T) {
	long := strings.Repeat("éü", 5) + strings.Repeat("k", 50)
	v := hbars("long", []barItem{{Label: long, Value: 1}}, 300)
	short := v.Bars[0].Short
	if !utf8.ValidString(short) || !strings.HasSuffix(short, "…") || utf8.RuneCountInString(short) > barLabelRunes {
		t.Errorf("bad short label %q", short)
	}
	out := renderChart(t, "hbars", v)
	if !strings.Contains(out, ">"+short+"<title>") {
		t.Errorf("visible text not shortened: %s", out)
	}
	if !strings.Contains(out, "<title>"+long) {
		t.Errorf("full label missing from title: %s", out)
	}
}
