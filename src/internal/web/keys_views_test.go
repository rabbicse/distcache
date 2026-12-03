// Tests for the sorted-set, stream, geo and HyperLogLog key views.

package web

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// chartSVG returns the SVG element of the chart named name, or "".
func chartSVG(body, name string) string {
	start := strings.Index(body, `data-chart="`+name+`"`)
	if start < 0 {
		return ""
	}
	end := strings.Index(body[start:], "</svg>")
	if end < 0 {
		return body[start:]
	}
	return body[start : start+end]
}

// openKey fetches the key page for key and fails unless it answers 200.
func (e *consoleEnv) openKey(t *testing.T, key string) string {
	t.Helper()
	code, body := e.get("/key?k="+encodeKey(key), nil)
	if code != http.StatusOK {
		t.Fatalf("GET key %q: status %d", key, code)
	}
	return body
}

func TestKeyViews_ZsetBars(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "ZADD", "z", "1", "low", "2", "mid", "3", "high")
	body := e.openKey(t, "z")
	svg := chartSVG(body, "zset-bars")
	if svg == "" || !strings.Contains(body, `data-viewer="zset"`) {
		t.Fatalf("no zset-bars chart or zset viewer: %s", body)
	}
	hi, lo := strings.Index(svg, "high"), strings.Index(svg, "low")
	if hi < 0 || lo < 0 || hi > lo {
		t.Fatalf("highest score is not the first bar: %s", svg)
	}
	if strings.Contains(body, "geo-scatter") || strings.Contains(body, "<summary>Map") {
		t.Fatal("plain zset offers a Map tab")
	}
	if !strings.Contains(body, "<table") {
		t.Fatal("no member table")
	}
}

func TestKeyViews_ZsetInfiniteAndNegativeScores(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "ZADD", "z", "-inf", "a", "-5", "b", "0", "c", "+inf", "d")
	body := e.openKey(t, "z")
	svg := chartSVG(body, "zset-bars")
	if svg == "" {
		t.Fatal("no chart")
	}
	attr := regexp.MustCompile(`="[^"]*(NaN|Inf)[^"]*"`)
	if m := attr.FindString(body); m != "" {
		t.Fatalf("NaN/Inf inside an attribute: %s", m)
	}
	for _, w := range []string{"-inf", "inf"} {
		if !strings.Contains(svg, ": "+w+"<") {
			t.Fatalf("label %q missing: %s", w, svg)
		}
	}
	if strings.Contains(body, "+inf") {
		t.Fatal("+inf shown instead of inf")
	}
}

func TestKeyViews_StreamTimeline(t *testing.T) {
	e := newConsoleEnv(t)
	for i := range 5 {
		e.must(t, "XADD", "s", strconv.Itoa(1700000000000+i*1000)+"-0", "n", strconv.Itoa(i))
	}
	e.must(t, "XGROUP", "CREATE", "s", "workers", "0")
	e.must(t, "XREADGROUP", "GROUP", "workers", "c1", "COUNT", "2", "STREAMS", "s", ">")
	body := e.openKey(t, "s")
	svg := chartSVG(body, "stream-timeline")
	if svg == "" || !strings.Contains(body, `data-viewer="stream"`) {
		t.Fatalf("no timeline: %s", body)
	}
	if n := strings.Count(svg, "<circle"); n != 5 {
		t.Fatalf("%d marks, want 5", n)
	}
	if !strings.Contains(body, "workers") || !strings.Contains(body, `group-pending">2<`) {
		t.Fatalf("group row with 2 pending missing: %s", body)
	}
}

func TestKeyViews_StreamPaging(t *testing.T) {
	e := newConsoleEnv(t)
	for i := range 150 {
		e.must(t, "XADD", "s", strconv.Itoa(1700000000000+i)+"-0", "n", strconv.Itoa(i))
	}
	body := e.openKey(t, "s")
	m := regexp.MustCompile(`class="next" href="([^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no next link on a 150-entry stream")
	}
	code, body2 := e.get(strings.ReplaceAll(m[1], "&amp;", "&"), nil)
	if code != http.StatusOK {
		t.Fatalf("next page status %d", code)
	}
	if n := strings.Count(chartSVG(body2, "stream-timeline"), "<circle"); n != 50 {
		t.Fatalf("second page has %d entries, want 50", n)
	}
	if strings.Contains(body2, "1700000000099-0") && strings.Count(body2, "1700000000099-0") > 2 {
		t.Fatal("second page repeats the last ID of the first")
	}
}

func TestKeyViews_GeoScatter(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "GEOADD", "g", "2.35", "48.85", "paris", "13.40", "52.52", "berlin", "-0.12", "51.50", "london")
	body := e.openKey(t, "g")
	svg := chartSVG(body, "geo-scatter")
	if svg == "" || !strings.Contains(body, "<summary>Map") {
		t.Fatalf("no Map tab: %s", body)
	}
	if n := strings.Count(svg, "<circle"); n != 3 {
		t.Fatalf("%d marks, want 3", n)
	}
	if !strings.Contains(body, `data-viewer="zset"`) {
		t.Fatal("geo key lost the zset viewer marker")
	}
	e.must(t, "ZADD", "plain", "1", "a", "9007199254740993", "b")
	if b := e.openKey(t, "plain"); strings.Contains(b, "geo-scatter") {
		t.Fatal("zset with large scores treated as geo")
	}
}

func TestKeyViews_MillisecondScoresAreNotGeo(t *testing.T) {
	e := newConsoleEnv(t)
	now := time.Now().UnixMilli()
	for i := range 5 {
		e.must(t, "ZADD", "delayq", strconv.FormatInt(now+int64(i), 10), "job"+strconv.Itoa(i))
	}
	if b := e.openKey(t, "delayq"); strings.Contains(b, "geo-scatter") || strings.Contains(b, "<summary>Map") {
		t.Fatal("millisecond-scored zset offered a Map tab")
	}
	e.must(t, "GEOADD", "g", "2.35", "48.85", "paris")
	if b := e.openKey(t, "g"); !strings.Contains(b, "geo-scatter") {
		t.Fatal("real geo key lost its Map tab")
	}
}

func TestKeyViews_HLLCard(t *testing.T) {
	e := newConsoleEnv(t)
	args := []string{"PFADD", "h"}
	for i := range 1000 {
		args = append(args, "item"+strconv.Itoa(i))
	}
	e.must(t, args...)
	body := e.openKey(t, "h")
	if !strings.Contains(body, `data-viewer="hll"`) {
		t.Fatalf("no hll viewer: %s", body)
	}
	m := regexp.MustCompile(`pfcount">(\d+)<`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no PFCOUNT figure: %s", body)
	}
	n, _ := strconv.Atoi(m[1])
	if n < 980 || n > 1020 {
		t.Fatalf("PFCOUNT %d not within 2%% of 1000", n)
	}
	e.must(t, "SET", "notahll", "HYLX plain")
	if b := e.openKey(t, "notahll"); !strings.Contains(b, `data-viewer="string"`) {
		t.Fatal("plain string lost its viewer")
	}
}

func TestKeyViews_HostileMembersInCharts(t *testing.T) {
	e := newConsoleEnv(t)
	const evil = "<script>x</script>"
	e.must(t, "ZADD", "z", "1", evil)
	e.must(t, "GEOADD", "g", "2.35", "48.85", evil)
	e.must(t, "XADD", "s", "1700000000000-0", evil, evil)
	for _, k := range []string{"z", "g", "s"} {
		body := e.openKey(t, k)
		if strings.Contains(body, "<script>x") || strings.Contains(body, "<script>") && !strings.Contains(body, "src=") {
			t.Fatalf("%s: unescaped member in page", k)
		}
		if !strings.Contains(body, "&lt;script&gt;x&lt;/script&gt;") {
			t.Fatalf("%s: escaped member not shown", k)
		}
	}
	svg := chartSVG(e.openKey(t, "z"), "zset-bars")
	if !strings.Contains(svg, "<text") || strings.Contains(svg, "<script") {
		t.Fatalf("bad chart: %s", svg)
	}
}
