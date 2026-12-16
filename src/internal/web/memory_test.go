// Tests for the Memory page: the squarified layout, prefix folding, the
// biggest-keys list, the sampler's limits and the rendered report.

package web

import (
	"context"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSquarify_FillsAndKeepsProportions(t *testing.T) {
	vals := []float64{6, 6, 4, 3, 2, 2, 1}
	r := tmRect{0, 0, 600, 400}
	out := squarify(vals, r)
	area := 0.0
	for i, o := range out {
		a := o.W * o.H
		area += a
		if want := vals[i] / 24 * 600 * 400; math.Abs(a-want) > 1e-6 {
			t.Errorf("tile %d: area %.2f, want %.2f", i, a, want)
		}
		if o.X < -1e-9 || o.Y < -1e-9 || o.X+o.W > 600+1e-6 || o.Y+o.H > 400+1e-6 {
			t.Errorf("tile %d outside: %+v", i, o)
		}
	}
	if math.Abs(area-600*400) > 1e-6 {
		t.Fatalf("tiles cover %.2f, want %d", area, 600*400)
	}
	// The first row of the classic example is two squares-ish tiles, not
	// slivers: aspect ratio at most 3.
	for i, o := range out[:2] {
		if ar := max(o.W/o.H, o.H/o.W); ar > 3 {
			t.Errorf("tile %d aspect %.2f", i, ar)
		}
	}
	if got := squarify([]float64{0}, r); got[0] != (tmRect{}) {
		t.Fatalf("zero total: got %+v", got)
	}
}

func TestPrefixPath(t *testing.T) {
	for _, c := range []struct{ key, group, gPat, child, cPat string }{
		{"plain", noPrefix, "", "", ""},
		{":x", noPrefix, "", "", ""},
		{"user:42", "user", "user:*", "", "user:*"},
		{"user:session:abc", "user", "user:*", "user:session", "user:session:*"},
		{"user:42:cart", "user", "user:*", "user:*:cart", "user:*:cart*"},
		{"user:550e8400-e29b-41d4-a716-446655440000:cart:x", "user", "user:*", "user:*:cart", "user:*:cart*"},
		{"we*rd:a:b", "we*rd", `we\*rd:*`, "we*rd:a", `we\*rd:a:*`},
	} {
		g, gp, ch, cp := prefixPath(c.key)
		if g != c.group || gp != c.gPat || ch != c.child || cp != c.cPat {
			t.Errorf("%q: got %q %q %q %q, want %q %q %q %q", c.key, g, gp, ch, cp, c.group, c.gPat, c.child, c.cPat)
		}
	}
	if idLike("abc") || !idLike("12345") || !idLike("deadbeefdeadbeef") || idLike("session") {
		t.Fatal("idLike")
	}
}

func TestKeepTop(t *testing.T) {
	var l []memKey
	for i, m := range []int64{5, 1, 9, 3, 9, 7} {
		l = keepTop(l, memKey{Name: "k" + strconv.Itoa(i), Mem: m}, 3)
	}
	got := []string{}
	for _, k := range l {
		got = append(got, k.Name+"="+strconv.FormatInt(k.Mem, 10))
	}
	if strings.Join(got, ",") != "k2=9,k4=9,k5=7" {
		t.Fatalf("got %v", got)
	}
}

func TestMemSample_CapsPrefixes(t *testing.T) {
	o := memSample{Groups: map[string]*memNode{}, ByType: map[string]memCount{}, Compressed: map[string]memCount{}, Sizes: make([]memCount, len(memSizeBounds)+1)}
	for i := range memMaxGroups + 50 {
		o.addKey("g"+strconv.Itoa(i)+":x", "string", 100, "")
	}
	for i := range memMaxChildren + 10 {
		o.addKey("g0:c"+strconv.Itoa(i)+":x", "hash", 10, "")
	}
	if len(o.Groups) != memMaxGroups || o.otherGroup == nil || o.otherGroup.Keys != 50 {
		t.Fatalf("groups %d, other %+v", len(o.Groups), o.otherGroup)
	}
	if g := o.Groups["g0"]; len(g.children) != memMaxChildren || g.other == nil || g.other.Keys != 11 {
		t.Fatalf("children %d, other %+v", len(g.children), g.other)
	}
	tm := buildTreemap(o, 1)
	if tm == nil || len(tm.Groups) != tmMaxGroups+1 {
		t.Fatalf("treemap groups: %+v", tm)
	}
}

func TestMemReport_GapAndDeeper(t *testing.T) {
	o := memSample{Sampled: 100, DBSize: 1000, Mem: 10_000, Groups: map[string]*memNode{}, ByType: map[string]memCount{"string": {100, 10_000}},
		Compressed: map[string]memCount{}, Sizes: make([]memCount, len(memSizeBounds)+1)}
	o.Sizes[2] = memCount{100, 10_000}
	tot := &keysTotals{Keys: 1000, AllKeys: 1000, Dataset: 500_000, Memory: "488.3 KiB"}
	r := buildMemReport(o, memDepths[0], tot, nil)
	if r.Estimate != "97.7 KiB" || !strings.Contains(r.Gap, "The server counts 488.3 KiB") || r.Deeper == nil || r.Deeper.Param != "100k" {
		t.Fatalf("got estimate %q gap %q deeper %+v", r.Estimate, r.Gap, r.Deeper)
	}
	tot.Dataset = 100_000
	if r = buildMemReport(o, memDepths[0], tot, nil); r.Gap != "" {
		t.Fatalf("close estimate: gap %q", r.Gap)
	}
	tot.Dataset, tot.AllKeys = 500_000, 5000
	if r = buildMemReport(o, memDepths[0], tot, nil); r.Gap != "" {
		t.Fatal("other databases hold keys: no gap note")
	}
	if pickDepth("all").Keys != math.MaxInt || pickDepth("bogus").Param != "10k" {
		t.Fatal("pickDepth")
	}
}

func TestSizeInsight(t *testing.T) {
	o := memSample{Sampled: 100, Mem: 1000, Sizes: make([]memCount, len(memSizeBounds)+1)}
	o.Sizes[0] = memCount{Keys: 98, Mem: 200}
	o.Sizes[5] = memCount{Keys: 2, Mem: 800}
	if got := sizeInsight(o); got != "Keys of 16.0 KiB and up are 2.0% of keys and hold 80% of the memory." {
		t.Fatalf("got %q", got)
	}
	// Most keys in one mid bucket plus one giant: name the giant.
	o = memSample{Sampled: 1000, Mem: 1000, Sizes: make([]memCount, len(memSizeBounds)+1)}
	o.Sizes[1] = memCount{Keys: 999, Mem: 720}
	o.Sizes[7] = memCount{Keys: 1, Mem: 280}
	if got := sizeInsight(o); got != "1 key of 1.0 MiB or more holds 28% of the memory." {
		t.Fatalf("giant: got %q", got)
	}
	o.Sizes[7] = memCount{Keys: 1, Mem: 5}
	o.Sizes[1].Mem = 995
	if got := sizeInsight(o); got != "" {
		t.Fatalf("even spread: got %q", got)
	}
}

func TestTreemap_CarvesBigKeys(t *testing.T) {
	o := memSample{Groups: map[string]*memNode{}, ByType: map[string]memCount{}, Compressed: map[string]memCount{}, Sizes: make([]memCount, len(memSizeBounds)+1)}
	for i := range 100 {
		o.addKey("k"+strconv.Itoa(i), "string", 100, "")
	}
	o.addKey("myhash", "hash", 5000, "")
	tm := buildTreemap(o, 1)
	var hash *tmTile
	for i := range tm.Tiles {
		if tm.Tiles[i].Class == "t-hash" {
			hash = &tm.Tiles[i]
		}
	}
	if hash == nil || hash.Href != "/key?k="+encodeKey("myhash") || !strings.Contains(hash.Title, "one hash key") {
		t.Fatalf("no tile for myhash: %+v", tm.Tiles)
	}
	if g := o.Groups[noPrefix]; g.Mem != 15000 || g.types["hash"] != 5000 {
		t.Fatalf("sample changed: %+v", g)
	}
	area := 0.0
	for _, x := range tm.Tiles {
		area += (x.W + 1) * (x.H + 1)
	}
	if math.Abs(area-(tmWidth-2*tmPad)*(tmHeight-tmHeader-tmPad)) > 1 && math.Abs(area-(tmWidth-2*tmPad)*(tmHeight-2*tmPad)) > 1 {
		t.Fatalf("tiles cover %.1f", area)
	}
}

func TestMemory_PageAndReport(t *testing.T) {
	e := newConsoleEnv(t)
	_, body := e.get("/memory/report", nil)
	if !strings.Contains(body, "This database is empty") {
		t.Fatalf("empty db: %s", body)
	}
	for i := range 40 {
		e.must(t, "SET", "user:"+strconv.Itoa(i)+":profile", strings.Repeat("p", 200))
		e.must(t, "HSET", "user:session:"+strconv.Itoa(i), "f", "v")
	}
	e.must(t, "SET", "blob:big", strings.Repeat("x", 9000))
	e.must(t, "SET", "loose", "v")

	code, page := e.get("/memory", nil)
	if code != 200 || !strings.Contains(page, `hx-get="/memory/report?n=10k"`) || !strings.Contains(page, `href="/memory" aria-current="page"`) {
		t.Fatalf("page: %d %s", code, page)
	}
	_, body = e.get("/memory/report?n=all", nil)
	for _, w := range []string{"Every key: 82 keys", `class="treemap"`, "user:*:profile", "session", "blob:big", "Biggest keys",
		"By key size", "Large strings stored as is", "Value compression is <strong>off</strong>", "pattern=user%3A%2A%3Aprofile%2A"} {
		if !strings.Contains(body, w) {
			t.Fatalf("report lacks %q:\n%s", w, body)
		}
	}
	if strings.Contains(body, "<html") {
		t.Fatal("report is a full page")
	}
	if i, j := strings.Index(body, "blob:big"), strings.Index(body, "loose"); i < 0 || (j >= 0 && j < i) {
		t.Fatal("biggest key not listed first")
	}

	// A held lock reports busy instead of starting a second pass.
	e.c.memBusy.Lock()
	_, body = e.get("/memory/report", nil)
	e.c.memBusy.Unlock()
	if !strings.Contains(body, "Another memory analysis is running") {
		t.Fatalf("busy: %s", body)
	}
}

func TestSampleMemory_StopsAtLimitAndBudget(t *testing.T) {
	e := newConsoleEnv(t)
	for i := range 300 {
		e.must(t, "SET", "k"+strconv.Itoa(i), "v")
	}
	o, err := sampleMemory(context.Background(), e.s, 50, time.Minute, time.Now)
	if err != nil || o.Sampled != 50 || o.Complete || o.DBSize != 300 {
		t.Fatalf("limit: %+v %v", o.Sampled, err)
	}
	// A clock that jumps past the budget stops the pass early.
	base := time.Now()
	calls := 0
	clock := func() time.Time { calls++; return base.Add(time.Duration(calls) * time.Second) }
	o, err = sampleMemory(context.Background(), e.s, 1000, 2*time.Second, clock)
	if err != nil || !o.TimedOut || o.Complete {
		t.Fatalf("budget: timedOut=%v complete=%v err=%v", o.TimedOut, o.Complete, err)
	}
	o, err = sampleMemory(context.Background(), e.s, 1000, time.Minute, time.Now)
	if err != nil || !o.Complete || o.Sampled != 300 {
		t.Fatalf("full: %+v %v", o.Sampled, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = sampleMemory(ctx, e.s, 1000, time.Minute, time.Now); err == nil {
		t.Fatal("cancelled context: want an error")
	}
}
