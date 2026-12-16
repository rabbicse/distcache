// Tests for the key list's totals strip, size bars, compression badges and
// the running total carried through Load more.

package web

import (
	"html"
	"strings"
	"testing"
)

func TestKeysTotals_Build(t *testing.T) {
	mem := "# Memory\r\nused_memory:9000\r\nused_memory_dataset:4000\r\ncompressed_values:2\r\ncompressed_bytes_original:40000\r\ncompressed_bytes_stored:10000\r\n"
	ks := "# Keyspace\r\ndb0:keys=30,expires=0,avg_ttl=0\r\ndb3:keys=10,expires=1,avg_ttl=5\r\n"
	got := buildKeysTotals(mem, ks, 0)
	if got.Keys != 30 || got.AllKeys != 40 || got.Memory != "3.9 KiB" || got.PerKey != "100 B" {
		t.Fatalf("got %+v", got)
	}
	c := got.Comp
	if c == nil || c.Values != 2 || c.Saved != "29.3 KiB" || c.Pct != "75%" || c.Ratio != "4.0×" || c.Bar != 25 {
		t.Fatalf("compression: got %+v", c)
	}
	if none := buildKeysTotals("used_memory_dataset:0\r\ncompressed_values:0\r\n", "", 2); none.Comp != nil || none.PerKey != "" || none.Keys != 0 {
		t.Fatalf("empty: got %+v", none)
	}
}

func TestKeysTotals_MemBarAndShown(t *testing.T) {
	for _, c := range []struct {
		n    int64
		want int
	}{{-1, 0}, {0, 0}, {1, 2}, {32, 2}, {64 << 20, 100}, {1 << 40, 100}} {
		if got := memBar(c.n); got != c.want {
			t.Errorf("memBar(%d) = %d, want %d", c.n, got, c.want)
		}
	}
	if memBar(1024) >= memBar(1<<20) {
		t.Fatal("bar not monotonic")
	}
	if s := parseShown("12", "3400"); s != (shownTotals{12, 3400}) || s.Text() != "Listed so far: 12 keys, 3.3 KiB in memory" {
		t.Fatalf("got %+v %q", s, s.Text())
	}
	for _, bad := range [][2]string{{"", ""}, {"-1", "2"}, {"1", "x"}, {"99999999999999999999", "1"}} {
		if s := parseShown(bad[0], bad[1]); s != (shownTotals{}) {
			t.Errorf("parseShown(%q, %q) = %+v, want zero", bad[0], bad[1], s)
		}
	}
	if (shownTotals{Keys: 1}).Text() != "Listed so far: 1 key, 0 B in memory" {
		t.Fatal("singular")
	}
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 3975442: "3,975,442", -12345: "-12,345"} {
		if got := groupDigits(n); got != want {
			t.Errorf("groupDigits(%d) = %q, want %q", n, got, want)
		}
	}
	if (&compTotals{Values: 1}).ValuesText() != "1 value" || (&compTotals{Values: 1204}).ValuesText() != "1,204 values" {
		t.Fatal("ValuesText")
	}
}

func TestKeys_TotalsStripAndBadges(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SET", "plain", "v")
	_, body := e.get("/keys", nil)
	for _, w := range []string{`class="keys-totals"`, "Memory, all keys", "No values compressed", "settings-compression", `class="mem-bar"`, "Listed so far: 1 key"} {
		if !strings.Contains(body, w) {
			t.Fatalf("plain list: missing %q", w)
		}
	}
	if strings.Contains(body, "comp-badge") {
		t.Fatal("plain value got a compression badge")
	}

	e.must(t, "CONFIG", "SET", "value-compression", "yes")
	e.must(t, "CONFIG", "SET", "value-compression-min-size", "0")
	e.must(t, "SET", "big", strings.Repeat("compress me please ", 2000))
	_, body = e.get("/keys", nil)
	for _, w := range []string{"saved", "1 value:", "smaller", `class="comp-bars"`, `class="badge comp-badge"`} {
		if !strings.Contains(body, w) {
			t.Fatalf("compressed list: missing %q", w)
		}
	}

	// The fragment carries no strip, but updates the running total.
	_, frag := e.get("/keys?sn=5&sb=1000", map[string]string{"HX-Request": "true"})
	if strings.Contains(frag, "keys-totals") || !strings.Contains(frag, `hx-swap-oob="true"`) || !strings.Contains(frag, "Listed so far: 7 keys") {
		t.Fatalf("fragment: got %s", frag)
	}
}

func TestKeys_LoadMoreCarriesRunningTotal(t *testing.T) {
	e := newConsoleEnv(t)
	for i := range 300 {
		e.must(t, "SET", "k:"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+strings.Repeat("0", i/26), "v")
	}
	_, body := e.get("/keys", nil)
	m := moreRe.FindStringSubmatch(body)
	if m == nil {
		t.Skip("all keys fit in one batch")
	}
	next := html.UnescapeString(m[1])
	if !strings.Contains(next, "sn=") || !strings.Contains(next, "sb=") {
		t.Fatalf("Load more link lacks the running total: %s", next)
	}
}
