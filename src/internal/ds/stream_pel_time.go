// A time-ordered index over a consumer group's pending list, for
// XREADGROUP CLAIM: the entries idle the longest come out first in
// O(log PEL) each, like Redis's pel_by_time.

package ds

// pelTimeKey orders pending entries by delivery time, then ID.
type pelTimeKey struct {
	time int64
	id   StreamID
}

func (a pelTimeKey) less(b pelTimeKey) bool {
	if a.time != b.time {
		return a.time < b.time
	}
	return a.id.Cmp(b.id) < 0
}

// timeIndex is a min-heap of pelTimeKey with lazy deletion: a key is live
// only while the group's PEL holds that ID with that delivery time, so
// acknowledging or redelivering an entry leaves a stale key behind that is
// dropped when it reaches the top, or by compaction. The heap is built on
// the first CLAIM and then maintained, so groups that never use CLAIM pay
// nothing for it, and it is never persisted.
type timeIndex struct {
	h []pelTimeKey
}

func (t *timeIndex) push(k pelTimeKey) {
	t.h = append(t.h, k)
	i := len(t.h) - 1
	for i > 0 {
		p := (i - 1) / 2
		if !t.h[i].less(t.h[p]) {
			break
		}
		t.h[i], t.h[p] = t.h[p], t.h[i]
		i = p
	}
}

func (t *timeIndex) pop() pelTimeKey {
	top := t.h[0]
	n := len(t.h) - 1
	t.h[0] = t.h[n]
	t.h = t.h[:n]
	t.down(0)
	return top
}

func (t *timeIndex) down(i int) {
	n := len(t.h)
	for {
		l := 2*i + 1
		if l >= n {
			return
		}
		m := l
		if r := l + 1; r < n && t.h[r].less(t.h[l]) {
			m = r
		}
		if !t.h[m].less(t.h[i]) {
			return
		}
		t.h[i], t.h[m] = t.h[m], t.h[i]
		i = m
	}
}

// buildTimeIndex heapifies the live keys of g's PEL.
func (g *ConsumerGroup) buildTimeIndex() {
	t := &timeIndex{h: make([]pelTimeKey, 0, len(g.PEL)+len(g.PEL)/2)}
	for id, pe := range g.PEL {
		t.h = append(t.h, pelTimeKey{pe.DeliveryTime, id})
	}
	for i := len(t.h)/2 - 1; i >= 0; i-- {
		t.down(i)
	}
	g.timeIdx = t
}

// indexPush records pe's current delivery time in the index, if one exists,
// compacting it when stale keys outnumber live ones two to one.
func (g *ConsumerGroup) indexPush(pe *PendingEntry) {
	t := g.timeIdx
	if t == nil {
		return
	}
	if len(t.h) > 2*len(g.PEL)+64 {
		g.buildTimeIndex()
		return // the rebuild holds pe's current key
	}
	t.push(pelTimeKey{pe.DeliveryTime, pe.ID})
}

// SetDelivery sets pe's delivery time, keeping the time index in step. It
// must be used instead of assigning DeliveryTime for entries in the PEL.
func (g *ConsumerGroup) SetDelivery(pe *PendingEntry, t int64) {
	pe.DeliveryTime = t
	g.indexPush(pe)
}

// live reports whether k still describes a pending entry of g.
func (g *ConsumerGroup) live(k pelTimeKey) (*PendingEntry, bool) {
	pe := g.PEL[k.id]
	return pe, pe != nil && pe.DeliveryTime == k.time
}

// OldestPending returns the pending entry delivered longest ago whose stream
// entry still exists (exists reports that), without changing anything. Entries
// whose stream entry is gone are skipped, as Redis does when it scans
// pel_by_time. It is O(log PEL) plus the number of skipped entries.
func (g *ConsumerGroup) OldestPending(exists func(StreamID) bool) (*PendingEntry, bool) {
	if g.timeIdx == nil {
		g.buildTimeIndex()
	}
	t := g.timeIdx
	var skipped []pelTimeKey
	var found *PendingEntry
	for len(t.h) > 0 {
		k := t.h[0]
		pe, ok := g.live(k)
		if !ok {
			t.pop()
			continue
		}
		if exists(k.id) {
			found = pe
			break
		}
		skipped = append(skipped, t.pop())
	}
	for _, k := range skipped {
		t.push(k)
	}
	return found, found != nil
}

// TakeIdle removes from the index and returns up to limit (0 = no limit)
// pending entries in delivery order for as long as take reports true for the
// entry's delivery time. The entries stay in the PEL; the caller must either
// change their delivery time with SetDelivery or give them back with
// Requeue. Cost: O((returned + stale) log PEL).
func (g *ConsumerGroup) TakeIdle(limit int, take func(deliveryTime int64) bool) []*PendingEntry {
	if g.timeIdx == nil {
		g.buildTimeIndex()
	}
	t := g.timeIdx
	var out []*PendingEntry
	for len(t.h) > 0 && (limit == 0 || len(out) < limit) {
		k := t.h[0]
		pe, ok := g.live(k)
		if !ok {
			t.pop()
			continue
		}
		if !take(k.time) {
			break
		}
		t.pop()
		// A duplicate live key for the same entry (same time pushed twice)
		// sorts next to it: skip it.
		if n := len(out); n > 0 && out[n-1] == pe {
			continue
		}
		out = append(out, pe)
	}
	return out
}

// Requeue puts an entry returned by TakeIdle and left unchanged back in the
// index.
func (g *ConsumerGroup) Requeue(pe *PendingEntry) { g.indexPush(pe) }
