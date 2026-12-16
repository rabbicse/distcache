// End-to-end test of streams kept in packed nodes: entries with differing
// field names and sizes, deletes spread over many nodes, and range reads in
// both directions checked against a model.
package server_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// idPair parses a stream ID "ms-seq" into its two numbers.
func idPair(id string) [2]uint64 {
	ms, seq, _ := strings.Cut(id, "-")
	a, _ := strconv.ParseUint(ms, 10, 64)
	b, _ := strconv.ParseUint(seq, 10, 64)
	return [2]uint64{a, b}
}

// pairLess orders IDs parsed by idPair.
func pairLess(a, b [2]uint64) bool { return a[0] < b[0] || a[0] == b[0] && a[1] < b[1] }

// TestStreamNodes_MixedEntriesAndScatteredDeletes adds entries whose field
// names differ from their node's first entry now and then, some of them
// large enough to close a node by bytes, deletes every third entry in the
// middle, and checks XRANGE and XREVRANGE (with and without COUNT, from
// several bounds), XLEN, XINFO's first and last entries, and checkTrimmed.
func TestStreamNodes_MixedEntriesAndScatteredDeletes(t *testing.T) {
	srv, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)

	type entry struct {
		id    string
		items []string
	}
	var model []entry
	for i := 1; i <= 1000; i++ {
		items := []string{"f", strconv.Itoa(i)}
		switch {
		case i%17 == 0:
			items = []string{"a", "1", "b", strconv.Itoa(i), "c", ""}
		case i%41 == 0:
			items = []string{"f", strings.Repeat("x", 300+i)}
		case i%97 == 0:
			items = []string{"f", "dup", "f", "dup2"}
		}
		id := fmt.Sprintf("%d-%d", 1000+i/4, i%4)
		args := append([]string{"XADD", "s", id}, items...)
		if got := c.DoS(args...); got != strconv.Quote(id) {
			t.Fatalf("%v = %s", args[:3], got)
		}
		model = append(model, entry{id, items})
	}
	var kept []entry
	var del []string
	for i, e := range model {
		if i >= 200 && i < 700 && i%3 == 0 {
			del = append(del, e.id)
			continue
		}
		kept = append(kept, e)
	}
	if got := c.DoS(append([]string{"XDEL", "s"}, del...)...); got != ":"+strconv.Itoa(len(del)) {
		t.Fatalf("XDEL = %s", got)
	}
	model = kept

	render := func(es []entry) string {
		var b strings.Builder
		for _, e := range es {
			b.WriteString(e.id + ":" + strings.Join(e.items, ",") + ";")
		}
		return b.String()
	}
	read := func(args ...string) string {
		t.Helper()
		v, err := c.Do(args...)
		if err != nil {
			t.Fatal(err)
		}
		var es []entry
		for _, e := range v.Elems {
			en := entry{id: string(e.Elems[0].Str)}
			for _, f := range e.Elems[1].Elems {
				en.items = append(en.items, string(f.Str))
			}
			es = append(es, en)
		}
		return render(es)
	}
	reversed := func(es []entry) []entry {
		out := make([]entry, len(es))
		for i, e := range es {
			out[len(es)-1-i] = e
		}
		return out
	}

	if got := read("XRANGE", "s", "-", "+"); got != render(model) {
		t.Fatal("XRANGE - + differs from the model")
	}
	if got := read("XREVRANGE", "s", "+", "-"); got != render(reversed(model)) {
		t.Fatal("XREVRANGE + - differs from the model")
	}
	if got := c.DoS("XLEN", "s"); got != ":"+strconv.Itoa(len(model)) {
		t.Fatalf("XLEN = %s", got)
	}
	for _, lo := range []int{0, 37, 199, 350, 640, len(model) - 1} {
		for _, n := range []int{1, 10, 150} {
			hi := min(lo+n, len(model))
			if got := read("XRANGE", "s", model[lo].id, "+", "COUNT", strconv.Itoa(n)); got != render(model[lo:hi]) {
				t.Fatalf("XRANGE %s + COUNT %d differs", model[lo].id, n)
			}
			from := max(lo-n+1, 0)
			if got := read("XREVRANGE", "s", model[lo].id, "-", "COUNT", strconv.Itoa(n)); got != render(reversed(model[from:lo+1])) {
				t.Fatalf("XREVRANGE %s - COUNT %d differs", model[lo].id, n)
			}
			if got := read("XRANGE", "s", "("+model[lo].id, model[hi-1].id); got != render(model[lo+1:hi]) {
				t.Fatalf("XRANGE (%s %s differs", model[lo].id, model[hi-1].id)
			}
		}
	}
	// Deleted IDs as bounds: the entries left between them.
	var between []entry
	lo, hi := idPair(del[10]), idPair(del[20])
	for _, e := range model {
		if p := idPair(e.id); !pairLess(p, lo) && !pairLess(hi, p) {
			between = append(between, e)
		}
	}
	if got := read("XRANGE", "s", del[10], del[20]); got != render(between) || len(between) == 0 {
		t.Fatalf("XRANGE between deleted IDs = %s", got)
	}
	if got := read("XREVRANGE", "s", del[20], del[10]); got != render(reversed(between)) {
		t.Fatalf("XREVRANGE between deleted IDs = %s", got)
	}
	info := c.DoS("XINFO", "STREAM", "s")
	first := model[0]
	last := model[len(model)-1]
	if !strings.Contains(info, first.id) || !strings.Contains(info, last.id) {
		t.Fatalf("XINFO STREAM lacks the first or last entry: %s", info)
	}
	checkTrimmed(t, srv, c, false)
}
