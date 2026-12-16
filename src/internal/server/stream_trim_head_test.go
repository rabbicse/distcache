// Tests of trimmed and head-deleted streams end to end: what MAXLEN, MINID
// and XDEL leave, the memory accounted for the key, and that DUMP/RESTORE and
// a snapshot reload rebuild the same stream.
package server_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// streamIDList returns the IDs XRANGE key - + lists.
func streamIDList(t *testing.T, c *testutil.Client, key string) []string {
	t.Helper()
	v, err := c.Do("XRANGE", key, "-", "+")
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(v.Elems))
	for i, e := range v.Elems {
		ids[i] = string(e.Elems[0].Str)
	}
	return ids
}

// wantIDs returns "<ms>-0" for ms from first to last.
func wantIDs(first, last int) []string {
	var out []string
	for ms := first; ms <= last; ms++ {
		out = append(out, fmt.Sprintf("%d-0", ms))
	}
	return out
}

// memUsage returns MEMORY USAGE key.
func memUsage(t *testing.T, c *testutil.Client, key string) int64 {
	t.Helper()
	v, err := c.Do("MEMORY", "USAGE", key)
	if err != nil || v.Type != ':' {
		t.Fatalf("MEMORY USAGE %s = %+v, %v", key, v, err)
	}
	return v.Int
}

// checkTrimmed checks stream s, the only key, after trims and deletes: the
// memory accounted for it (Entry.Mem, summed in UsedMemory) is what MEMORY
// USAGE computes from the value, a copy rebuilt entry by entry with XADD
// accounts the same, DUMP/RESTORE gives the same entries and memory, and so
// does a snapshot reload.
func checkTrimmed(t *testing.T, srv *server.Server, c *testutil.Client, groups bool) {
	t.Helper()
	ids := streamIDList(t, c, "s")
	usage := memUsage(t, c, "s")
	if used := srv.Keyspace().UsedMemory(); used != usage {
		t.Fatalf("accounted memory %d, MEMORY USAGE s %d", used, usage)
	}
	if !groups {
		// Rebuild the stream entry by entry under a name of the same length.
		v, _ := c.Do("XRANGE", "s", "-", "+")
		for _, e := range v.Elems {
			args := []string{"XADD", "c", string(e.Elems[0].Str)}
			for _, f := range e.Elems[1].Elems {
				args = append(args, string(f.Str))
			}
			if got := c.DoS(args...); strings.HasPrefix(got, "-") {
				t.Fatalf("%v = %s", args, got)
			}
		}
		if len(ids) > 0 {
			if got := memUsage(t, c, "c"); got != usage {
				t.Fatalf("MEMORY USAGE: trimmed stream %d, rebuilt %d", usage, got)
			}
		}
		c.DoS("DEL", "c")
	}
	dump, err := c.Do("DUMP", "s")
	if err != nil || dump.Null {
		t.Fatalf("DUMP s = %+v, %v", dump, err)
	}
	if got := c.DoS("RESTORE", "r", "0", string(dump.Str)); got != "+OK" {
		t.Fatalf("RESTORE = %s", got)
	}
	if got := streamIDList(t, c, "r"); strings.Join(got, " ") != strings.Join(ids, " ") {
		t.Fatalf("restored IDs %v, want %v", got, ids)
	}
	if got := c.DoS("XINFO", "STREAM", "r"); got != c.DoS("XINFO", "STREAM", "s") {
		t.Fatalf("XINFO STREAM of the restored copy = %s, original %s", got, c.DoS("XINFO", "STREAM", "s"))
	}
	if got := memUsage(t, c, "r"); got != usage {
		t.Fatalf("MEMORY USAGE: restored %d, original %d", got, usage)
	}
	c.DoS("DEL", "r")
	info := c.DoS("XINFO", "STREAM", "s", "FULL")
	if got := c.DoS("DEBUG", "RELOAD"); got != "+OK" {
		t.Fatalf("DEBUG RELOAD = %s", got)
	}
	if got := c.DoS("XINFO", "STREAM", "s", "FULL"); got != info {
		t.Fatalf("XINFO STREAM FULL after a reload = %s, before %s", got, info)
	}
	if got := memUsage(t, c, "s"); got != usage {
		t.Fatalf("MEMORY USAGE after a reload %d, before %d", got, usage)
	}
	if used := srv.Keyspace().UsedMemory(); used != usage {
		t.Fatalf("accounted memory after a reload %d, MEMORY USAGE %d", used, usage)
	}
}

// TestStreamTrim_HeadRemoval runs exact and approximate MAXLEN and MINID
// trims, from XADD (pipelined, so batched) and XTRIM, and XDEL at the front,
// the back and the middle, checking the entries left and checkTrimmed after
// each phase.
func TestStreamTrim_HeadRemoval(t *testing.T) {
	srv, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	xadd := func(ms int, opts ...string) []string {
		return append(append([]string{"XADD", "s"}, opts...), fmt.Sprintf("%d-0", ms), "f", strconv.Itoa(ms))
	}
	expect := func(want []string) {
		t.Helper()
		if got := streamIDList(t, c, "s"); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Fatalf("IDs = %v\nwant %v", got, want)
		}
	}

	// A capped stream: an exact MAXLEN on every add.
	var cmds [][]string
	for ms := 1; ms <= 1000; ms++ {
		cmds = append(cmds, xadd(ms, "MAXLEN", "300"))
	}
	batchPipeline(t, c, cmds)
	expect(wantIDs(701, 1000))
	checkTrimmed(t, srv, c, false)

	cmds = cmds[:0]
	for ms := 1001; ms <= 1500; ms++ {
		cmds = append(cmds, xadd(ms, "MAXLEN", "=", "50"))
	}
	batchPipeline(t, c, cmds)
	expect(wantIDs(1451, 1500))
	checkTrimmed(t, srv, c, false)

	// Approximate: whole runs of 100 entries only.
	for ms := 1501; ms <= 1800; ms++ {
		c.DoS(xadd(ms, "MAXLEN", "~", "120")...)
	}
	if n := len(streamIDList(t, c, "s")); n < 120 || n >= 220 {
		t.Fatalf("XLEN after MAXLEN ~ 120 = %d", n)
	}
	checkTrimmed(t, srv, c, false)

	// MINID, exact and approximate.
	if got := c.DoS("XTRIM", "s", "MINID", "1750"); !strings.HasPrefix(got, ":") {
		t.Fatalf("XTRIM MINID = %s", got)
	}
	expect(wantIDs(1750, 1800))
	c.DoS(xadd(1801, "MINID", "~", "1790")...)
	checkTrimmed(t, srv, c, false)

	// XDEL at the front (the slice is shifted from the front), the back and
	// the middle, then trims over the holes.
	c.DoS("XTRIM", "s", "MINID", "0") // nothing
	before := streamIDList(t, c, "s")
	del := []string{before[0], before[1], before[len(before)-1], before[len(before)/2], before[3]}
	if got := c.DoS(append([]string{"XDEL", "s"}, del...)...); got != ":5" {
		t.Fatalf("XDEL = %s", got)
	}
	var left []string
	for _, id := range before {
		if !strings.Contains(" "+strings.Join(del, " ")+" ", " "+id+" ") {
			left = append(left, id)
		}
	}
	expect(left)
	checkTrimmed(t, srv, c, false)
	c.DoS("XTRIM", "s", "MAXLEN", "10")
	expect(left[len(left)-10:])
	checkTrimmed(t, srv, c, false)

	// Trimmed to nothing, the key stays as an empty stream and takes adds.
	c.DoS("XTRIM", "s", "MAXLEN", "0")
	expect(nil)
	if got := c.DoS("XLEN", "s"); got != ":0" {
		t.Fatalf("XLEN of the emptied stream = %s", got)
	}
	checkTrimmed(t, srv, c, false)
	c.DoS(xadd(5000)...)
	expect([]string{"5000-0"})
	checkTrimmed(t, srv, c, false)
}

// TestStreamTrim_WithGroups trims with KEEPREF, DELREF and ACKED while a
// consumer group has entries pending: the entries and pending lists left
// must be the ones the strategy says, and checkTrimmed must hold.
func TestStreamTrim_WithGroups(t *testing.T) {
	srv, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	for ms := 1; ms <= 100; ms++ {
		c.DoS("XADD", "s", fmt.Sprintf("%d-0", ms), "f", strconv.Itoa(ms))
	}
	c.DoS("XGROUP", "CREATE", "s", "g", "0")
	// Deliver 1..60; acknowledge 1..40, so 41..60 stay pending.
	c.DoS("XREADGROUP", "GROUP", "g", "a", "COUNT", "60", "STREAMS", "s", ">")
	var ack []string
	for ms := 1; ms <= 40; ms++ {
		ack = append(ack, fmt.Sprintf("%d-0", ms))
	}
	c.DoS(append([]string{"XACK", "s", "g"}, ack...)...)

	// ACKED keeps pending entries and anything not yet delivered.
	c.DoS("XTRIM", "s", "MAXLEN", "10", "ACKED")
	expect := wantIDs(41, 100)
	if got := streamIDList(t, c, "s"); strings.Join(got, " ") != strings.Join(expect, " ") {
		t.Fatalf("after ACKED: %v", got)
	}
	checkTrimmed(t, srv, c, true)

	// KEEPREF drops entries whatever references them; the pending list keeps
	// the IDs.
	c.DoS("XTRIM", "s", "MINID", "51")
	if got := streamIDList(t, c, "s"); strings.Join(got, " ") != strings.Join(wantIDs(51, 100), " ") {
		t.Fatalf("after KEEPREF: %v", got)
	}
	if got := c.DoS("XPENDING", "s", "g"); !strings.HasPrefix(got, "*[:20,") {
		t.Fatalf("XPENDING after KEEPREF = %s", got)
	}
	checkTrimmed(t, srv, c, true)

	// DELREF drops the entries and their pending references.
	c.DoS("XTRIM", "s", "MAXLEN", "45", "DELREF")
	if got := streamIDList(t, c, "s"); strings.Join(got, " ") != strings.Join(wantIDs(56, 100), " ") {
		t.Fatalf("after DELREF: %v", got)
	}
	if got := c.DoS("XPENDING", "s", "g"); !strings.HasPrefix(got, "*[:15,") {
		t.Fatalf("XPENDING after DELREF = %s", got)
	}
	checkTrimmed(t, srv, c, true)
}
