// Tests for the packed stream node: encoding, deletion, compaction and the
// Fields view.

package ds

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

// itemsOf returns f's items as strings, for comparison.
func itemsOf(f Fields) []string {
	var out []string
	for _, b := range f.Items() {
		out = append(out, string(b))
	}
	return out
}

// strs converts items to strings.
func strs(items [][]byte) []string {
	var out []string
	for _, b := range items {
		out = append(out, string(b))
	}
	return out
}

// bs builds an item list from strings.
func bs(items ...string) [][]byte {
	out := make([][]byte, len(items))
	for i, s := range items {
		out[i] = []byte(s)
	}
	return out
}

// TestNode_AppendDecode checks that entries with the master's names and with
// other names decode back to their IDs and items.
func TestNode_AppendDecode(t *testing.T) {
	type ent struct {
		id    StreamID
		items [][]byte
	}
	ents := []ent{
		{StreamID{1000, 0}, bs("f", "v")},
		{StreamID{1000, 1}, bs("f", "w")},
		{StreamID{1001, 0}, bs("g", "v", "h", "")},
		{StreamID{1 << 40, 7}, bs("f", "")},
		{StreamID{1 << 40, 8}, bs("f", "x", "f", "y")},
		{StreamID{1 << 40, 1<<64 - 1}, bs("", "")},
	}
	n := newNode(ents[0].id, ents[0].items)
	var cost int64
	for _, e := range ents {
		n.append(e.id, e.items)
		cost += fieldsCost(e.items)
	}
	if n.live != len(ents) || len(n.offs) != len(ents) || n.cost != cost {
		t.Fatalf("live %d offs %d cost %d, want %d %d %d", n.live, len(n.offs), n.cost, len(ents), len(ents), cost)
	}
	for i, e := range ents {
		id, f := n.entryAt(i)
		if id != e.id || n.idAt(i) != e.id {
			t.Fatalf("entry %d: id %v / %v, want %v", i, id, n.idAt(i), e.id)
		}
		if got, want := fmt.Sprint(itemsOf(f)), fmt.Sprint(strs(e.items)); got != want || f.Len() != len(e.items) {
			t.Fatalf("entry %d: items %s (len %d), want %s", i, got, f.Len(), want)
		}
		if f.cost() != fieldsCost(e.items) {
			t.Fatalf("entry %d: cost %d, want %d", i, f.cost(), fieldsCost(e.items))
		}
	}
	if _, f := n.entryAt(1); !f.same {
		t.Fatal("an entry with the master's names should share them")
	}
	if _, f := n.entryAt(2); f.same {
		t.Fatal("an entry with other names should carry them")
	}
}

// TestNode_ItemsAreCapped checks that appending to an item cannot overwrite
// the next item in the node.
func TestNode_ItemsAreCapped(t *testing.T) {
	n := newNode(StreamID{1, 0}, bs("a", "b"))
	n.append(StreamID{1, 0}, bs("a", "b"))
	n.append(StreamID{1, 1}, bs("a", "c"))
	_, f := n.entryAt(0)
	items := f.Items()
	_ = append(items[1], 'X')
	if _, f := n.entryAt(1); fmt.Sprint(itemsOf(f)) != "[a c]" {
		t.Fatalf("next entry changed: %v", itemsOf(f))
	}
}

// TestNode_Full checks the entry and byte limits.
func TestNode_Full(t *testing.T) {
	n := newNode(StreamID{1, 0}, bs("f", "v"))
	for i := 0; !n.full(); i++ {
		n.append(StreamID{1, uint64(i)}, bs("f", "v"))
	}
	if len(n.offs) != streamNodeMaxEntries {
		t.Fatalf("small entries: %d per node, want %d", len(n.offs), streamNodeMaxEntries)
	}
	if cap(n.data) < len(n.data) || cap(n.offs) != streamNodeMaxEntries {
		t.Fatalf("caps %d/%d", cap(n.data), cap(n.offs))
	}
	big := bs("f", string(bytes.Repeat([]byte("x"), 1000)))
	n = newNode(StreamID{1, 0}, big)
	for i := 0; !n.full(); i++ {
		n.append(StreamID{1, uint64(i)}, big)
	}
	if len(n.offs) != 5 {
		t.Fatalf("1 KB entries: %d per node, want 5", len(n.offs))
	}
	// The last entry starts below the byte limit, so its offset fits in 16 bits.
	if int(n.offs[len(n.offs)-1]) >= streamNodeMaxBytes {
		t.Fatalf("last offset %d", n.offs[len(n.offs)-1])
	}
}

// TestNode_Seal checks that sealing a node whose entries came out smaller
// than its first one trims the unused capacity, and keeps the entries.
func TestNode_Seal(t *testing.T) {
	n := newNode(StreamID{1, 0}, bs("f", "a long first value"))
	for i := 0; !n.full(); i++ {
		n.append(StreamID{1, uint64(i)}, bs("f", fmt.Sprint(i%10)))
	}
	_, view := n.entryAt(3)
	if cap(n.data) <= len(n.data) {
		t.Fatalf("expected slack: cap %d len %d", cap(n.data), len(n.data))
	}
	n.seal()
	if cap(n.data) != len(n.data) || cap(n.offs) != len(n.offs) {
		t.Fatalf("after seal: data %d/%d offs %d/%d", len(n.data), cap(n.data), len(n.offs), cap(n.offs))
	}
	for i := range n.offs {
		if id, f := n.entryAt(i); id != (StreamID{1, uint64(i)}) || fmt.Sprint(itemsOf(f)) != fmt.Sprintf("[f %d]", i%10) {
			t.Fatalf("entry %d: %v %v", i, id, itemsOf(f))
		}
	}
	if fmt.Sprint(itemsOf(view)) != "[f 3]" {
		t.Fatal("an earlier view changed")
	}
}

// TestNode_RemoveCompact checks that removal keeps views valid and that
// compaction keeps exactly the live entries.
func TestNode_RemoveCompact(t *testing.T) {
	for _, tail := range []bool{false, true} {
		n := newNode(StreamID{5, 0}, bs("f", "v"))
		for i := 0; i < 20; i++ {
			n.append(StreamID{5 + uint64(i/3), uint64(i)}, bs("f", fmt.Sprint(i)))
		}
		_, view := n.entryAt(4)
		total := n.cost
		var removed int64
		for i := 0; i < 20; i++ {
			if i%3 != 0 {
				removed += n.remove(i)
			}
		}
		if n.cost != total-removed || n.live != 7 || !n.sparse() {
			t.Fatalf("cost %d live %d sparse %v", n.cost, n.live, n.sparse())
		}
		if !n.deleted(4) || n.deleted(3) {
			t.Fatal("wrong deleted flags")
		}
		n.compact(tail)
		if len(n.offs) != 7 || n.live != 7 {
			t.Fatalf("after compact: %d entries", len(n.offs))
		}
		for j := 0; j < 7; j++ {
			i := 3 * j
			id, f := n.entryAt(j)
			if id != (StreamID{5 + uint64(i/3), uint64(i)}) || fmt.Sprint(itemsOf(f)) != fmt.Sprintf("[f %d]", i) {
				t.Fatalf("tail %v entry %d: %v %v", tail, j, id, itemsOf(f))
			}
		}
		if got := fmt.Sprint(itemsOf(view)); got != "[f 4]" {
			t.Fatalf("an earlier view changed: %s", got)
		}
	}
}

// TestNode_Clone checks that a clone shares no bytes with the original.
func TestNode_Clone(t *testing.T) {
	n := newNode(StreamID{1, 0}, bs("f", "v"))
	n.append(StreamID{1, 0}, bs("f", "v"))
	c := n.clone()
	n.remove(0)
	n.append(StreamID{1, 1}, bs("f", "w"))
	if c.deleted(0) || len(c.offs) != 1 || c.live != 1 {
		t.Fatal("clone changed with the original")
	}
}

// TestFieldsOf checks the view over a plain item list.
func TestFieldsOf(t *testing.T) {
	f := FieldsOf(bs("a", "", "ccc", "d"))
	if f.Len() != 4 || fmt.Sprint(itemsOf(f)) != "[a  ccc d]" {
		t.Fatalf("%d %v", f.Len(), itemsOf(f))
	}
	if FieldsOf(nil).Len() != 0 || len(FieldsOf(nil).Items()) != 0 {
		t.Fatal("empty")
	}
}

// TestNode_RandomRoundTrip appends random entries, removes some, compacts,
// and checks every live entry against a plain copy.
func TestNode_RandomRoundTrip(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	word := func() string { return string(bytes.Repeat([]byte{byte('a' + r.Intn(3))}, r.Intn(4))) }
	for round := 0; round < 200; round++ {
		type ent struct {
			id    StreamID
			items [][]byte
			gone  bool
		}
		var ents []ent
		id := StreamID{uint64(r.Int63n(1 << 50)), 0}
		var n *node
		for n == nil || !n.full() {
			k := 2 * (1 + r.Intn(3))
			items := make([][]byte, k)
			for i := range items {
				items[i] = []byte(word())
			}
			if n == nil {
				n = newNode(id, items)
			}
			n.append(id, items)
			ents = append(ents, ent{id: id, items: items})
			if r.Intn(2) == 0 {
				id.Ms += uint64(r.Intn(1000))
				id.Seq = 0
			} else {
				id.Seq++
			}
		}
		for i := range ents {
			if r.Intn(3) == 0 {
				n.remove(i)
				ents[i].gone = true
			}
		}
		var live []ent
		var cost int64
		for _, e := range ents {
			if !e.gone {
				live = append(live, e)
				cost += fieldsCost(e.items)
			}
		}
		n.compact(r.Intn(2) == 0)
		if len(n.offs) != len(live) || n.live != len(live) || n.cost != cost {
			t.Fatalf("round %d: %d entries, live %d, cost %d; want %d, %d", round, len(n.offs), n.live, n.cost, len(live), cost)
		}
		for i, e := range live {
			id, f := n.entryAt(i)
			if id != e.id || fmt.Sprint(itemsOf(f)) != fmt.Sprint(strs(e.items)) {
				t.Fatalf("round %d entry %d: %v %v, want %v %v", round, i, id, itemsOf(f), e.id, strs(e.items))
			}
		}
	}
}
