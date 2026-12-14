// Stream value type: entry IDs, entries, consumer groups and pending lists.

package ds

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

// StreamID identifies a stream entry (<ms>-<seq>).
type StreamID struct{ Ms, Seq uint64 }

// MaxStreamID is the largest possible ID.
var MaxStreamID = StreamID{math.MaxUint64, math.MaxUint64}

// StreamIDMaxLen is the longest text form of an ID: two 20-digit numbers and
// the dash between them.
const StreamIDMaxLen = 41

// String formats the ID as <ms>-<seq>.
func (a StreamID) String() string {
	var b [StreamIDMaxLen]byte
	return string(a.AppendTo(b[:0]))
}

// AppendTo appends the ID's text form, <ms>-<seq>, to dst. Unlike a
// fmt-based format it does not box the two numbers, so formatting into a
// buffer with room allocates nothing.
func (a StreamID) AppendTo(dst []byte) []byte {
	dst = strconv.AppendUint(dst, a.Ms, 10)
	dst = append(dst, '-')
	return strconv.AppendUint(dst, a.Seq, 10)
}

// Cmp compares two IDs.
func (a StreamID) Cmp(b StreamID) int {
	switch {
	case a.Ms < b.Ms:
		return -1
	case a.Ms > b.Ms:
		return 1
	case a.Seq < b.Seq:
		return -1
	case a.Seq > b.Seq:
		return 1
	}
	return 0
}

// IsZero reports 0-0.
func (a StreamID) IsZero() bool { return a.Ms == 0 && a.Seq == 0 }

// Incr returns the next ID; ok=false on overflow.
func (a StreamID) Incr() (StreamID, bool) {
	if a.Seq == math.MaxUint64 {
		if a.Ms == math.MaxUint64 {
			return a, false
		}
		return StreamID{a.Ms + 1, 0}, true
	}
	return StreamID{a.Ms, a.Seq + 1}, true
}

// Decr returns the previous ID; ok=false on underflow.
func (a StreamID) Decr() (StreamID, bool) {
	if a.Seq == 0 {
		if a.Ms == 0 {
			return a, false
		}
		return StreamID{a.Ms - 1, math.MaxUint64}, true
	}
	return StreamID{a.Ms, a.Seq - 1}, true
}

// ParseStreamID parses "ms-seq" or "ms". When seq is missing it is set to
// missingSeq. seqGiven reports whether the sequence part was present, and
// seqAuto whether it was "*".
func ParseStreamID(s string, missingSeq uint64) (id StreamID, seqGiven, seqAuto bool, ok bool) {
	if s == "" || len(s) > 127 {
		return id, false, false, false
	}
	msPart, seqPart, has := strings.Cut(s, "-")
	ms, err := strconv.ParseUint(msPart, 10, 64)
	if err != nil {
		return id, false, false, false
	}
	id.Ms = ms
	if !has {
		id.Seq = missingSeq
		return id, false, false, true
	}
	if seqPart == "*" {
		return id, true, true, true
	}
	seq, err := strconv.ParseUint(seqPart, 10, 64)
	if err != nil {
		return id, false, false, false
	}
	id.Seq = seq
	return id, true, false, true
}

// StreamEntry is one entry: its ID and a view of its field/value pairs.
type StreamEntry struct {
	ID     StreamID
	Fields Fields
}

// PendingEntry is a PEL item.
type PendingEntry struct {
	ID            StreamID
	Consumer      *Consumer
	DeliveryTime  int64
	DeliveryCount int64
}

// Consumer is a member of a consumer group.
type Consumer struct {
	Name       string
	SeenTime   int64
	ActiveTime int64
	PEL        map[StreamID]*PendingEntry
}

// ConsumerGroup is a stream consumer group.
type ConsumerGroup struct {
	Name        string
	LastID      StreamID
	EntriesRead int64 // -1 when unknown
	PEL         map[StreamID]*PendingEntry
	pelOrder    []StreamID
	timeIdx     *timeIndex // delivery-time order of the PEL, built on first CLAIM
	Consumers   map[string]*Consumer
}

// InvalidEntriesRead marks an unknown entries-read counter.
const InvalidEntriesRead = -1

// Stream is an append-only log. Its entries live in packed nodes (see node),
// oldest first; every node holds at least one entry that is not deleted.
type Stream struct {
	LastID       StreamID
	MaxDeletedID StreamID
	EntriesAdded uint64
	Groups       map[string]*ConsumerGroup
	nodes        []*node
	// deadNodes counts the slots before nodes[0] in its backing array, left
	// there by removing nodes at the head (removeNodes). It can overcount,
	// never undercount, which at worst compacts early.
	deadNodes int
	length    int   // entries not deleted
	bytes     int64 // fieldsCost of those entries
}

// NewStream creates an empty stream.
func NewStream() *Stream { return &Stream{} }

// Len returns the number of entries.
func (s *Stream) Len() int { return s.length }

// Bytes returns estimated memory usage. An entry counts fieldsCost, which
// is close to what its packed bytes take and does not depend on the node it
// sits in, so a copy of a stream rebuilt with XADD counts the same.
func (s *Stream) Bytes() int64 {
	b := s.bytes
	for _, g := range s.Groups {
		b += int64(len(g.PEL))*64 + int64(len(g.Consumers))*64
	}
	return b
}

// FirstID returns the first entry ID (0-0 if empty).
func (s *Stream) FirstID() StreamID {
	e, _ := s.FirstEntry()
	return e.ID
}

// FirstEntry returns the oldest entry; ok is false when the stream is empty.
func (s *Stream) FirstEntry() (e StreamEntry, ok bool) {
	if len(s.nodes) == 0 {
		return e, false
	}
	nd := s.nodes[0]
	for i := range nd.offs {
		if !nd.deleted(i) {
			e.ID, e.Fields = nd.entryAt(i)
			return e, true
		}
	}
	return e, false
}

// LastEntry returns the newest entry; ok is false when the stream is empty.
func (s *Stream) LastEntry() (e StreamEntry, ok bool) {
	if len(s.nodes) == 0 {
		return e, false
	}
	nd := s.nodes[len(s.nodes)-1]
	for i := len(nd.offs) - 1; i >= 0; i-- {
		if !nd.deleted(i) {
			e.ID, e.Fields = nd.entryAt(i)
			return e, true
		}
	}
	return e, false
}

// LastEntryID returns the ID of the newest entry, which is below LastID
// when the newest entries were deleted; ok is false when the stream is empty.
func (s *Stream) LastEntryID() (StreamID, bool) {
	if len(s.nodes) == 0 {
		return StreamID{}, false
	}
	nd := s.nodes[len(s.nodes)-1]
	for i := len(nd.offs) - 1; i >= 0; i-- {
		if !nd.deleted(i) {
			return nd.idAt(i), true
		}
	}
	return StreamID{}, false
}

// Append adds an entry with an ID strictly greater than LastID. The stream
// copies the bytes of fields, so the caller may reuse them.
func (s *Stream) Append(id StreamID, fields [][]byte) {
	var tail *node
	if k := len(s.nodes); k > 0 {
		tail = s.nodes[k-1]
	}
	if tail == nil || tail.full() {
		if tail != nil {
			tail.seal()
		}
		tail = newNode(id, fields)
		if len(s.nodes) == cap(s.nodes) {
			// append moves the nodes to a new array, without the dead slots
			// in front of them.
			s.deadNodes = 0
		}
		s.nodes = append(s.nodes, tail)
	}
	before := tail.cost
	tail.append(id, fields)
	s.bytes += tail.cost - before
	s.length++
	s.LastID = id
	s.EntriesAdded++
}

// nodeFor returns the index of the last node whose first ID is at most id,
// or 0 when there is none. The stream must not be empty.
func (s *Stream) nodeFor(id StreamID) int {
	lo, hi := 0, len(s.nodes)
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if s.nodes[m].first.Cmp(id) <= 0 {
			lo = m + 1
		} else {
			hi = m
		}
	}
	return max(lo-1, 0)
}

// search returns the index of the first entry of n, deleted or not, whose
// ID is at least id (or above it, with after).
func (n *node) search(id StreamID, after bool) int {
	lo, hi := 0, len(n.offs)
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		c := n.idAt(m).Cmp(id)
		if c < 0 || (after && c == 0) {
			lo = m + 1
		} else {
			hi = m
		}
	}
	return lo
}

// Range calls fn for each entry with start <= ID <= end, oldest first, or
// newest first with rev, until fn returns false. The Fields it passes stay
// valid under the stream's lock until the next write to the stream, which
// may delete or compact what they point into but never changes those bytes
// (see node).
func (s *Stream) Range(start, end StreamID, rev bool, fn func(StreamID, Fields) bool) {
	if s.length == 0 || start.Cmp(end) > 0 {
		return
	}
	if !rev {
		ni := s.nodeFor(start)
		i := s.nodes[ni].search(start, false)
		for ; ni < len(s.nodes); ni, i = ni+1, 0 {
			nd := s.nodes[ni]
			for ; i < len(nd.offs); i++ {
				if nd.deleted(i) {
					continue
				}
				id, f := nd.entryAt(i)
				if id.Cmp(end) > 0 || !fn(id, f) {
					return
				}
			}
		}
		return
	}
	ni := s.nodeFor(end)
	i := s.nodes[ni].search(end, true) - 1
	for ni >= 0 {
		nd := s.nodes[ni]
		for ; i >= 0; i-- {
			if nd.deleted(i) {
				continue
			}
			id, f := nd.entryAt(i)
			if id.Cmp(start) < 0 || !fn(id, f) {
				return
			}
		}
		if ni--; ni >= 0 {
			i = len(s.nodes[ni].offs) - 1
		}
	}
}

// find returns the node and index of the entry with id, which may be
// deleted; ok is false when there is no such entry.
func (s *Stream) find(id StreamID) (ni, i int, ok bool) {
	if s.length == 0 {
		return 0, 0, false
	}
	ni = s.nodeFor(id)
	nd := s.nodes[ni]
	i = nd.search(id, false)
	return ni, i, i < len(nd.offs) && nd.idAt(i) == id
}

// Get returns the entry with the given ID.
func (s *Stream) Get(id StreamID) (StreamEntry, bool) {
	ni, i, ok := s.find(id)
	if !ok || s.nodes[ni].deleted(i) {
		return StreamEntry{}, false
	}
	var e StreamEntry
	e.ID, e.Fields = s.nodes[ni].entryAt(i)
	return e, true
}

// Has reports whether the stream holds an entry with the given ID.
func (s *Stream) Has(id StreamID) bool {
	ni, i, ok := s.find(id)
	return ok && !s.nodes[ni].deleted(i)
}

// Seek returns the number of entries with an ID below id. It walks the
// nodes from the head, so it costs O(nodes below id).
func (s *Stream) Seek(id StreamID) int {
	count := 0
	for ni, nd := range s.nodes {
		if ni+1 < len(s.nodes) && s.nodes[ni+1].first.Cmp(id) <= 0 {
			count += nd.live
			continue
		}
		for i := range nd.offs {
			if nd.idAt(i).Cmp(id) >= 0 {
				break
			}
			if !nd.deleted(i) {
				count++
			}
		}
		break
	}
	return count
}

// Delete removes the entry with id; returns true if found. It marks the
// entry deleted in its node, then drops the node once it is empty or
// compacts it once most of it is deleted, so a delete costs O(log n) plus,
// amortised, O(1) bytes moved.
func (s *Stream) Delete(id StreamID) bool {
	ni, i, ok := s.find(id)
	if !ok || s.nodes[ni].deleted(i) {
		return false
	}
	nd := s.nodes[ni]
	s.bytes -= nd.remove(i)
	s.length--
	if nd.live == 0 {
		s.removeNodes(ni, ni+1)
	} else if nd.sparse() {
		nd.compact(ni == len(s.nodes)-1)
	}
	if id.Cmp(s.MaxDeletedID) > 0 {
		s.MaxDeletedID = id
	}
	return true
}

// TrimHead removes the first n entries (a KEEPREF trim). Like Redis's
// streamTrim, and unlike Delete, it leaves MaxDeletedID unchanged: trimming
// leaves no tombstone that consumer-group lag has to account for. Whole
// nodes go without looking at their entries, so a trim costs O(nodes
// removed) plus at most one node's entries.
func (s *Stream) TrimHead(n int) {
	n = min(n, s.length)
	if n <= 0 {
		return
	}
	whole := 0
	for whole < len(s.nodes) && s.nodes[whole].live <= n {
		nd := s.nodes[whole]
		n -= nd.live
		s.length -= nd.live
		s.bytes -= nd.cost
		whole++
	}
	s.removeNodes(0, whole)
	if n == 0 {
		return
	}
	// The head node keeps the trimmed entries, marked deleted, until it is
	// dropped: compacting it as a capped stream trims it entry by entry
	// would copy it several times over for at most one node's bytes.
	nd := s.nodes[0]
	for i := 0; n > 0; i++ {
		if !nd.deleted(i) {
			s.bytes -= nd.remove(i)
			s.length--
			n--
		}
	}
}

// removeNodes removes nodes[i:j]. At the head it slices them off, which
// costs O(j) instead of a copy of the nodes kept: a capped stream (XADD ...
// MAXLEN) trims on every add. The slots are cleared, so they keep no node
// alive, and counted in deadNodes. They stay in the backing array until
// Append outgrows it, which moves only the live nodes, or until they
// outnumber the live nodes, when the live ones move to an array of their
// own; so each node is moved O(1) times on average. A stream left empty lets
// its array go.
func (s *Stream) removeNodes(i, j int) {
	if i >= j {
		return
	}
	clear(s.nodes[i:j])
	if i > 0 {
		k := copy(s.nodes[i:], s.nodes[j:])
		clear(s.nodes[i+k:])
		s.nodes = s.nodes[:i+k]
		return
	}
	s.nodes = s.nodes[j:]
	s.deadNodes += j
	if s.deadNodes <= len(s.nodes) {
		return
	}
	s.deadNodes = 0
	if len(s.nodes) == 0 {
		s.nodes = nil
		return
	}
	live := make([]*node, len(s.nodes), len(s.nodes)+len(s.nodes)/4)
	copy(live, s.nodes)
	s.nodes = live
}

// sweep tidies nodes[:upTo+1] after entries in them were deleted: it drops
// the nodes left empty and compacts the ones mostly deleted.
func (s *Stream) sweep(upTo int) {
	lead := 0
	for lead <= upTo && lead < len(s.nodes) && s.nodes[lead].live == 0 {
		lead++
	}
	s.removeNodes(0, lead)
	end := min(upTo+1-lead, len(s.nodes))
	w := 0
	for i := 0; i < end; i++ {
		nd := s.nodes[i]
		if nd.live == 0 {
			continue
		}
		if nd.sparse() {
			nd.compact(i == len(s.nodes)-1)
		}
		s.nodes[w] = nd
		w++
	}
	s.removeNodes(w, end)
}

// DeleteStrategy says how deleting or trimming stream entries treats the
// consumer groups that still reference them (the KEEPREF, DELREF and ACKED
// options of XADD, XTRIM, XDELEX and XACKDEL, Redis 8.2).
type DeleteStrategy uint8

const (
	// KeepRef deletes entries and leaves pending-list references to them
	// in place. It is the default and the behaviour before Redis 8.2.
	KeepRef DeleteStrategy = iota
	// DelRef deletes entries and removes them from every group's pending
	// list.
	DelRef
	// Acked deletes only entries no consumer group still references (see
	// EntryReferenced).
	Acked
)

// String returns the option token for d, as Redis spells it.
func (d DeleteStrategy) String() string {
	switch d {
	case DelRef:
		return "DELREF"
	case Acked:
		return "ACKED"
	}
	return "KEEPREF"
}

// EntryReferenced reports whether a consumer group still references id:
// some group has not been delivered it yet (its last-delivered ID is below
// id) or it is pending in some group's PEL. It mirrors Redis's
// streamEntryIsReferenced(), and costs one comparison and one map lookup per
// group.
func (s *Stream) EntryReferenced(id StreamID) bool {
	for _, g := range s.Groups {
		if g.LastID.Cmp(id) < 0 {
			return true
		}
		if _, ok := g.PEL[id]; ok {
			return true
		}
	}
	return false
}

// minGroupLastID returns the smallest last-delivered ID over all consumer
// groups; ok is false when there are none.
func (s *Stream) minGroupLastID() (lowest StreamID, ok bool) {
	for _, g := range s.Groups {
		if !ok || g.LastID.Cmp(lowest) < 0 {
			lowest, ok = g.LastID, true
		}
	}
	return lowest, ok
}

// pendingInAnyGroup reports whether id is in some consumer group's PEL.
func (s *Stream) pendingInAnyGroup(id StreamID) bool {
	for _, g := range s.Groups {
		if _, ok := g.PEL[id]; ok {
			return true
		}
	}
	return false
}

// DropReferences removes id from the pending list of every consumer group
// (and of the consumer owning it), as Redis's streamCleanupEntryCGroupRefs()
// does for DELREF.
func (s *Stream) DropReferences(id StreamID) {
	for _, g := range s.Groups {
		g.RemovePending(id)
	}
}

// TrimWithStrategy trims the stream from the head the way Redis's streamTrim()
// does for an exact trim with the DelRef or Acked strategy: it walks entries
// oldest first until stop reports true for an entry's ID and the current
// length, deleting each one it passes. With Acked an entry a consumer group
// still references (EntryReferenced) is kept and the walk goes on, so the
// trim can leave holes; with DelRef each deleted entry is also removed from
// every pending list. It returns the number of entries deleted. Like Redis's
// trimming, and unlike Delete, it leaves MaxDeletedID unchanged.
//
// With Acked the walk ends at the first entry past the smallest
// last-delivered ID of all groups: that entry and every later one has not
// been delivered to some group yet, so all would be kept. That makes an
// ACKED trim cost O(deletable prefix × groups), not O(stream length).
//
// Known difference from Redis: Redis trims listpack nodes, and with Acked
// and MAXLEN it stops after the node in which the length limit falls even
// when referenced entries kept the stream longer than maxlen. DistCache
// keeps walking until the length is reached or the walk ends; the two differ
// only when that boundary node holds referenced entries.
func (s *Stream) TrimWithStrategy(d DeleteStrategy, stop func(id StreamID, length int) bool) int {
	minLast, hasGroups := s.minGroupLastID()
	removed, last := 0, -1
walk:
	for ni, nd := range s.nodes {
		for i := range nd.offs {
			if nd.deleted(i) {
				continue
			}
			id := nd.idAt(i)
			if stop(id, s.length) {
				break walk
			}
			if d == Acked && hasGroups && id.Cmp(minLast) > 0 {
				break walk
			}
			last = ni
			if d == Acked && s.pendingInAnyGroup(id) {
				continue
			}
			if d == DelRef {
				s.DropReferences(id)
			}
			s.bytes -= nd.remove(i)
			s.length--
			removed++
		}
	}
	if removed > 0 {
		s.sweep(last)
	}
	return removed
}

// RangeHasTombstones mirrors streamRangeHasTombstones().
func (s *Stream) RangeHasTombstones(start, end *StreamID) bool {
	if s.length == 0 || s.MaxDeletedID.IsZero() {
		return false
	}
	st := StreamID{}
	if start != nil {
		st = *start
	}
	en := MaxStreamID
	if end != nil {
		en = *end
	}
	return st.Cmp(s.MaxDeletedID) <= 0 && s.MaxDeletedID.Cmp(en) <= 0
}

// EstimateDistance mirrors streamEstimateDistanceFromFirstEverEntry().
func (s *Stream) EstimateDistance(id StreamID) int64 {
	if s.EntriesAdded == 0 {
		return 0
	}
	if s.length == 0 && id.Cmp(s.LastID) < 1 {
		return int64(s.EntriesAdded)
	}
	cmpLast := id.Cmp(s.LastID)
	if cmpLast == 0 {
		return int64(s.EntriesAdded)
	} else if cmpLast > 0 {
		return InvalidEntriesRead
	}
	first := s.FirstID()
	cmpFirst := id.Cmp(first)
	if s.MaxDeletedID.IsZero() || s.MaxDeletedID.Cmp(first) < 0 {
		if cmpFirst < 0 {
			return int64(s.EntriesAdded) - int64(s.length)
		} else if cmpFirst == 0 {
			return int64(s.EntriesAdded) - int64(s.length) + 1
		}
	}
	return InvalidEntriesRead
}

// Lag computes the consumer group lag; ok=false when unknown (null).
func (s *Stream) Lag(g *ConsumerGroup) (int64, bool) {
	if s.EntriesAdded == 0 || s.length == 0 {
		return 0, true
	}
	// A group behind the first entry has every remaining entry to read,
	// however many were removed before it got to them.
	if g.LastID.Cmp(s.FirstID()) < 0 {
		return int64(s.length), true
	}
	if g.EntriesRead != InvalidEntriesRead && !s.RangeHasTombstones(&g.LastID, nil) {
		return int64(s.EntriesAdded) - g.EntriesRead, true
	}
	er := s.EstimateDistance(g.LastID)
	if er != InvalidEntriesRead {
		return int64(s.EntriesAdded) - er, true
	}
	return 0, false
}

// CreateGroup adds a group; returns false if it exists.
func (s *Stream) CreateGroup(name string, last StreamID, entriesRead int64) (*ConsumerGroup, bool) {
	if s.Groups == nil {
		s.Groups = make(map[string]*ConsumerGroup)
	}
	if _, ok := s.Groups[name]; ok {
		return nil, false
	}
	g := &ConsumerGroup{Name: name, LastID: last, EntriesRead: entriesRead,
		PEL: make(map[StreamID]*PendingEntry), Consumers: make(map[string]*Consumer)}
	s.Groups[name] = g
	return g, true
}

// GroupNames returns group names sorted (Redis rax order).
func (s *Stream) GroupNames() []string {
	names := make([]string, 0, len(s.Groups))
	for n := range s.Groups {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// ConsumerNames returns consumer names sorted.
func (g *ConsumerGroup) ConsumerNames() []string {
	names := make([]string, 0, len(g.Consumers))
	for n := range g.Consumers {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Consumer looks up or creates a consumer. created reports creation.
func (g *ConsumerGroup) Consumer(name string, now int64, create bool) (*Consumer, bool) {
	if c, ok := g.Consumers[name]; ok {
		return c, false
	}
	if !create {
		return nil, false
	}
	c := &Consumer{Name: name, SeenTime: now, ActiveTime: -1, PEL: make(map[StreamID]*PendingEntry)}
	g.Consumers[name] = c
	return c, true
}

// AddPending inserts into the group PEL (keeps order).
func (g *ConsumerGroup) AddPending(pe *PendingEntry) {
	if _, ok := g.PEL[pe.ID]; !ok {
		i := sort.Search(len(g.pelOrder), func(i int) bool { return g.pelOrder[i].Cmp(pe.ID) >= 0 })
		g.pelOrder = append(g.pelOrder, StreamID{})
		copy(g.pelOrder[i+1:], g.pelOrder[i:])
		g.pelOrder[i] = pe.ID
	}
	g.PEL[pe.ID] = pe
	pe.Consumer.PEL[pe.ID] = pe
	g.indexPush(pe)
}

// RemovePending deletes id from the group and owning consumer PEL.
func (g *ConsumerGroup) RemovePending(id StreamID) bool {
	pe, ok := g.PEL[id]
	if !ok {
		return false
	}
	delete(g.PEL, id)
	delete(pe.Consumer.PEL, id)
	i := sort.Search(len(g.pelOrder), func(i int) bool { return g.pelOrder[i].Cmp(id) >= 0 })
	if i < len(g.pelOrder) && g.pelOrder[i] == id {
		g.pelOrder = append(g.pelOrder[:i], g.pelOrder[i+1:]...)
	}
	return true
}

// PendingRange iterates PEL entries with start <= id <= end in order.
func (g *ConsumerGroup) PendingRange(start, end StreamID, fn func(pe *PendingEntry) bool) {
	i := sort.Search(len(g.pelOrder), func(i int) bool { return g.pelOrder[i].Cmp(start) >= 0 })
	for ; i < len(g.pelOrder); i++ {
		id := g.pelOrder[i]
		if id.Cmp(end) > 0 {
			return
		}
		if !fn(g.PEL[id]) {
			return
		}
	}
}

// PendingIDs returns the ordered PEL IDs.
func (g *ConsumerGroup) PendingIDs() []StreamID { return g.pelOrder }

// Clone deep-copies the stream including groups.
func (s *Stream) Clone() *Stream {
	n := &Stream{LastID: s.LastID, MaxDeletedID: s.MaxDeletedID, EntriesAdded: s.EntriesAdded,
		length: s.length, bytes: s.bytes}
	if len(s.nodes) > 0 {
		n.nodes = make([]*node, len(s.nodes))
		for i, nd := range s.nodes {
			n.nodes[i] = nd.clone()
		}
	}
	for name, g := range s.Groups {
		ng, _ := n.CreateGroup(name, g.LastID, g.EntriesRead)
		for cname, c := range g.Consumers {
			nc, _ := ng.Consumer(cname, c.SeenTime, true)
			nc.ActiveTime = c.ActiveTime
		}
		for _, id := range g.pelOrder {
			pe := g.PEL[id]
			ng.AddPending(&PendingEntry{ID: id, Consumer: ng.Consumers[pe.Consumer.Name],
				DeliveryTime: pe.DeliveryTime, DeliveryCount: pe.DeliveryCount})
		}
	}
	return n
}
