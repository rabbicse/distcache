// Functional scenario: an event log on streams with consumer groups. Covers
// XADD, XREADGROUP, XACK, XPENDING and recovering a crashed consumer's
// entries with XCLAIM and XAUTOCLAIM.
package functional_test

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// entryIDs extracts entry IDs from the entry list of an XRANGE-style reply.
func entryIDs(v resp.Value) []string {
	out := make([]string, len(v.Elems))
	for i, e := range v.Elems {
		out[i] = string(e.Elems[0].Str)
	}
	return out
}

// readGroup runs XREADGROUP and returns the entry IDs delivered from the one
// stream, or nil if the reply was nil.
func readGroup(t *testing.T, c *testutil.Client, group, consumer string, count string) []string {
	t.Helper()
	v, err := c.Do("XREADGROUP", "GROUP", group, consumer, "COUNT", count, "STREAMS", "events", ">")
	if err != nil {
		t.Fatal(err)
	}
	if v.Null || len(v.Elems) == 0 {
		return nil
	}
	// RESP2: [[stream, [entries]]]; RESP3: map {stream: [entries]}.
	var entries resp.Value
	if v.Type == '%' {
		entries = v.Elems[1]
	} else {
		entries = v.Elems[0].Elems[1]
	}
	return entryIDs(entries)
}

func seedEvents(t *testing.T, c *testutil.Client, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		expect(t, c, `"`+itoa(i)+`-0"`, "XADD", "events", itoa(i)+"-0", "type", "click", "n", itoa(i))
	}
}

func TestStream_ConsumerGroupDelivery(t *testing.T) {
	c, addr := newClient(t)
	c2 := testutil.MustDial(t, addr)
	seedEvents(t, c, 6)
	expect(t, c, ":6", "XLEN", "events")
	expect(t, c, "+OK", "XGROUP", "CREATE", "events", "workers", "0")
	expect(t, c, `*[*["1-0", *["type", "click", "n", "1"]], *["2-0", *["type", "click", "n", "2"]]]`,
		"XRANGE", "events", "1", "2")

	// Two consumers share the stream: no entry is delivered twice.
	a := readGroup(t, c, "workers", "alice", "2")
	b := readGroup(t, c2, "workers", "bob", "3")
	if join(a) != "1-0,2-0" || join(b) != "3-0,4-0,5-0" {
		t.Fatalf("alice=%v bob=%v", a, b)
	}
	if rest := readGroup(t, c, "workers", "alice", "10"); join(rest) != "6-0" {
		t.Fatalf("rest = %v", rest)
	}
	if rest := readGroup(t, c, "workers", "alice", "10"); rest != nil {
		t.Fatalf("stream should be drained, got %v", rest)
	}

	// Everything is pending until acknowledged.
	expect(t, c, `*[:6, "1-0", "6-0", *[*["alice", "3"], *["bob", "3"]]]`, "XPENDING", "events", "workers")
	expect(t, c, ":2", "XACK", "events", "workers", "1-0", "2-0")
	expect(t, c, ":0", "XACK", "events", "workers", "1-0") // already acked
	expect(t, c, `*[:4, "3-0", "6-0", *[*["alice", "1"], *["bob", "3"]]]`, "XPENDING", "events", "workers")
	// Extended form lists individual entries for one consumer.
	v, err := c.Do("XPENDING", "events", "workers", "-", "+", "10", "bob")
	if err != nil || len(v.Elems) != 3 || string(v.Elems[0].Elems[0].Str) != "3-0" ||
		string(v.Elems[0].Elems[1].Str) != "bob" || v.Elems[0].Elems[3].Int != 1 {
		t.Fatalf("XPENDING ext = %s err %v", testutil.Render(v, false), err)
	}
	// A consumer re-reading its own history (ID 0) sees only its pending entries.
	v, err = c2.Do("XREADGROUP", "GROUP", "workers", "bob", "STREAMS", "events", "0")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	if v.Type == '%' {
		ids = entryIDs(v.Elems[1])
	} else {
		ids = entryIDs(v.Elems[0].Elems[1])
	}
	if join(ids) != "3-0,4-0,5-0" {
		t.Fatalf("bob history = %v", ids)
	}
}

func TestStream_ClaimCrashedConsumer(t *testing.T) {
	c, addr := newClient(t)
	rescuer := testutil.MustDial(t, addr)
	seedEvents(t, c, 4)
	expect(t, c, "+OK", "XGROUP", "CREATE", "events", "workers", "0")
	if got := readGroup(t, c, "workers", "crashy", "4"); join(got) != "1-0,2-0,3-0,4-0" {
		t.Fatalf("crashy got %v", got)
	}
	expect(t, c, ":1", "XACK", "events", "workers", "1-0") // finished one before dying

	// XCLAIM with min-idle 0 takes the named entries over; returns the entries.
	v, err := rescuer.Do("XCLAIM", "events", "workers", "rescuer", "0", "2-0")
	if err != nil || join(entryIDs(v)) != "2-0" {
		t.Fatalf("XCLAIM = %s err %v", testutil.Render(v, false), err)
	}
	expect(t, c, `*[:3, "2-0", "4-0", *[*["crashy", "2"], *["rescuer", "1"]]]`, "XPENDING", "events", "workers")

	// XAUTOCLAIM sweeps the rest: reply is [next-cursor, entries, deleted-ids].
	v, err = rescuer.Do("XAUTOCLAIM", "events", "workers", "rescuer", "0", "0-0", "COUNT", "10")
	if err != nil || len(v.Elems) < 2 {
		t.Fatalf("XAUTOCLAIM = %s err %v", testutil.Render(v, false), err)
	}
	if got := string(v.Elems[0].Str); got != "0-0" {
		t.Errorf("cursor = %s, want 0-0 (scan complete)", got)
	}
	if join(entryIDs(v.Elems[1])) != "2-0,3-0,4-0" {
		t.Fatalf("XAUTOCLAIM entries = %s", testutil.Render(v.Elems[1], false))
	}
	expect(t, c, `*[:3, "2-0", "4-0", *[*["rescuer", "3"]]]`, "XPENDING", "events", "workers")
	expect(t, c, ":3", "XACK", "events", "workers", "2-0", "3-0", "4-0")
	expect(t, c, `*[:0, (nil), (nil), (nil-array)]`, "XPENDING", "events", "workers")
	// A min-idle that nothing meets claims nothing.
	c.DoS("XADD", "events", "5-0", "a", "b")
	readGroup(t, c, "workers", "crashy", "1")
	v, _ = rescuer.Do("XAUTOCLAIM", "events", "workers", "rescuer", "3600000", "0-0")
	if len(v.Elems) < 2 || len(v.Elems[1].Elems) != 0 {
		t.Fatalf("recent entries must not be claimed: %s", testutil.Render(v, false))
	}
}

func TestStream_TrimAndTail(t *testing.T) {
	c, _ := newClient(t)
	seedEvents(t, c, 10)
	expect(t, c, ":6", "XTRIM", "events", "MAXLEN", "4")
	expect(t, c, ":4", "XLEN", "events")
	expect(t, c, `*[*["10-0", *["type", "click", "n", "10"]]]`, "XREVRANGE", "events", "+", "-", "COUNT", "1")
	expect(t, c, ":1", "XDEL", "events", "10-0")
	// Non-increasing IDs are rejected.
	if got := c.DoS("XADD", "events", "3-0", "a", "b"); got[:4] != "-ERR" {
		t.Fatalf("XADD with old id = %s", got)
	}
}
