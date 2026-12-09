package ds

import "testing"

// pelGroup returns a group with one consumer and n pending entries delivered
// at time = their sequence.
func pelGroup(n int) (*ConsumerGroup, *Consumer) {
	g := &ConsumerGroup{PEL: map[StreamID]*PendingEntry{}, Consumers: map[string]*Consumer{}}
	c, _ := g.Consumer("c", 0, true)
	for i := 1; i <= n; i++ {
		g.AddPending(&PendingEntry{ID: StreamID{uint64(i), 0}, Consumer: c, DeliveryTime: int64(i), DeliveryCount: 1})
	}
	return g, c
}

// TestTimeIndexOrderAndStaleness checks TakeIdle yields entries by delivery
// time then ID, never a stale key (acknowledged or redelivered), and that
// OldestPending skips entries the stream no longer has.
func TestTimeIndexOrderAndStaleness(t *testing.T) {
	g, _ := pelGroup(5) // times 1..5
	if _, ok := g.OldestPending(func(StreamID) bool { return true }); !ok {
		t.Fatal("no oldest") // builds the index
	}
	g.RemovePending(StreamID{1, 0})
	g.SetDelivery(g.PEL[StreamID{2, 0}], 10) // redelivered: now the newest
	pe, ok := g.OldestPending(func(id StreamID) bool { return id.Ms != 3 })
	if !ok || pe.ID.Ms != 4 {
		t.Fatalf("oldest existing = %v %v, want 4", pe, ok)
	}
	got := g.TakeIdle(0, func(dt int64) bool { return dt <= 5 })
	if len(got) != 3 || got[0].ID.Ms != 3 || got[1].ID.Ms != 4 || got[2].ID.Ms != 5 {
		t.Fatalf("TakeIdle = %v", got)
	}
	for _, p := range got {
		g.Requeue(p)
	}
	if got := g.TakeIdle(2, func(int64) bool { return true }); len(got) != 2 || got[0].ID.Ms != 3 || got[1].ID.Ms != 4 {
		t.Fatalf("after requeue: %v", got)
	}
}

// BenchmarkPendingAddRemove measures delivering and acknowledging an entry,
// the XREADGROUP and XACK hot path, with no CLAIM index in use.
func BenchmarkPendingAddRemove(b *testing.B) {
	g, c := pelGroup(1000)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		id := StreamID{uint64(2000 + i%1000), 0}
		g.AddPending(&PendingEntry{ID: id, Consumer: c, DeliveryTime: 1, DeliveryCount: 1})
		g.RemovePending(id)
	}
}
