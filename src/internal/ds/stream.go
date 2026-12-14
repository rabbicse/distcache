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

// StreamEntry is one entry with its flattened field/value pairs.
type StreamEntry struct {
	ID     StreamID
	Fields [][]byte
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

// Stream is an append-only log.
type Stream struct {
	Entries      []StreamEntry
	LastID       StreamID
	MaxDeletedID StreamID
	EntriesAdded uint64
	Groups       map[string]*ConsumerGroup
	bytes        int64
	// dead counts the slots before Entries[0] in its backing array, left
	// there by trims and deletes at the head (dropHead). It can overcount,
	// never undercount, which at worst compacts early.
	dead int
}

// NewStream creates an empty stream.
func NewStream() *Stream { return &Stream{} }

// Len returns the number of entries.
func (s *Stream) Len() int { return len(s.Entries) }

// Bytes returns estimated memory usage.
func (s *Stream) Bytes() int64 {
	b := s.bytes + int64(len(s.Entries))*40
	for _, g := range s.Groups {
		b += int64(len(g.PEL))*64 + int64(len(g.Consumers))*64
	}
	return b
}

// FirstID returns the first entry ID (0-0 if empty).
func (s *Stream) FirstID() StreamID {
	if len(s.Entries) == 0 {
		return StreamID{}
	}
	return s.Entries[0].ID
}

func entryBytes(e *StreamEntry) int64 {
	n := int64(16)
	for _, f := range e.Fields {
		n += int64(len(f)) + 8
	}
	return n
}

// Append adds an entry with an ID strictly greater than LastID.
func (s *Stream) Append(id StreamID, fields [][]byte) {
	e := StreamEntry{ID: id, Fields: fields}
	if len(s.Entries) == cap(s.Entries) {
		// append moves the live entries to a new array, without the dead
		// slots in front of them.
		s.dead = 0
	}
	s.Entries = append(s.Entries, e)
	s.bytes += entryBytes(&e)
	s.LastID = id
	s.EntriesAdded++
}

// Seek returns the index of the first entry with ID >= id.
func (s *Stream) Seek(id StreamID) int {
	return sort.Search(len(s.Entries), func(i int) bool { return s.Entries[i].ID.Cmp(id) >= 0 })
}

// Get returns the entry with the given ID.
func (s *Stream) Get(id StreamID) (*StreamEntry, bool) {
	i := s.Seek(id)
	if i < len(s.Entries) && s.Entries[i].ID == id {
		return &s.Entries[i], true
	}
	return nil, false
}

// Delete removes the entry with id; returns true if found. It shifts
// whichever side of the entry is shorter, so deleting the oldest entries (a
// consumer that XDELs what it has processed) costs O(1), not a copy of the
// whole stream.
func (s *Stream) Delete(id StreamID) bool {
	i := s.Seek(id)
	if i >= len(s.Entries) || s.Entries[i].ID != id {
		return false
	}
	s.bytes -= entryBytes(&s.Entries[i])
	if i < len(s.Entries)/2 {
		copy(s.Entries[1:i+1], s.Entries[:i])
		s.dropHead(1)
	} else {
		copy(s.Entries[i:], s.Entries[i+1:])
		s.Entries[len(s.Entries)-1] = StreamEntry{}
		s.Entries = s.Entries[:len(s.Entries)-1]
		s.compactIfSparse()
	}
	if id.Cmp(s.MaxDeletedID) > 0 {
		s.MaxDeletedID = id
	}
	return true
}

// TrimHead removes the first n entries (a KEEPREF trim). Like Redis's
// streamTrim, and unlike Delete, it leaves MaxDeletedID unchanged: trimming
// leaves no tombstone that consumer-group lag has to account for.
func (s *Stream) TrimHead(n int) {
	if n <= 0 {
		return
	}
	if n > len(s.Entries) {
		n = len(s.Entries)
	}
	for i := 0; i < n; i++ {
		s.bytes -= entryBytes(&s.Entries[i])
	}
	s.dropHead(n)
}

// dropHead removes the first n entries by slicing them off, which costs
// O(n) instead of a copy of the entries kept. A capped stream (XADD ...
// MAXLEN) trims on every add, and copying what remains each time made every
// such XADD O(length) with its shard lock held.
//
// The removed slots are cleared, so they keep no field data alive, and
// counted in dead. They stay in the backing array until Append outgrows it,
// which moves only the live entries, or until they outnumber the live
// entries, when dropHead moves the live entries to an array of their own.
// So at most about half of a trimmed array is dead, and each entry is moved
// O(1) times on average. A stream trimmed to nothing lets its array go.
func (s *Stream) dropHead(n int) {
	clear(s.Entries[:n])
	s.Entries = s.Entries[n:]
	s.dead += n
	s.compactIfSparse()
}

// compactIfSparse moves the live entries to an array of their own once the
// dead slots in front of them outnumber them (see dropHead).
func (s *Stream) compactIfSparse() {
	if s.dead <= len(s.Entries) {
		return
	}
	s.dead = 0
	if len(s.Entries) == 0 {
		s.Entries = nil
		return
	}
	live := make([]StreamEntry, len(s.Entries), len(s.Entries)+len(s.Entries)/4)
	copy(live, s.Entries)
	s.Entries = live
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
// when referenced entries kept the stream longer than maxlen. DistCache has
// no real nodes, so it keeps walking until the length is reached or the
// walk ends; the two differ only when that boundary node holds referenced
// entries.
func (s *Stream) TrimWithStrategy(d DeleteStrategy, stop func(id StreamID, length int) bool) int {
	n := len(s.Entries)
	minLast, hasGroups := s.minGroupLastID()
	kept, removed, i := 0, 0, 0
	for ; i < n; i++ {
		e := &s.Entries[i]
		if stop(e.ID, n-removed) {
			break
		}
		if d == Acked && hasGroups && e.ID.Cmp(minLast) > 0 {
			break
		}
		if d == Acked && s.pendingInAnyGroup(e.ID) {
			s.Entries[kept] = *e
			kept++
			continue
		}
		if d == DelRef {
			s.DropReferences(e.ID)
		}
		s.bytes -= entryBytes(e)
		removed++
	}
	if removed == 0 {
		return 0
	}
	// The kept entries were gathered at the front; move them up against the
	// rest of the stream and slice off the removed ones in front of them.
	copy(s.Entries[i-kept:i], s.Entries[:kept])
	s.dropHead(i - kept)
	return removed
}

// RangeHasTombstones mirrors streamRangeHasTombstones().
func (s *Stream) RangeHasTombstones(start, end *StreamID) bool {
	if len(s.Entries) == 0 || s.MaxDeletedID.IsZero() {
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
	if len(s.Entries) == 0 && id.Cmp(s.LastID) < 1 {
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
			return int64(s.EntriesAdded) - int64(len(s.Entries))
		} else if cmpFirst == 0 {
			return int64(s.EntriesAdded) - int64(len(s.Entries)) + 1
		}
	}
	return InvalidEntriesRead
}

// Lag computes the consumer group lag; ok=false when unknown (null).
func (s *Stream) Lag(g *ConsumerGroup) (int64, bool) {
	if s.EntriesAdded == 0 || len(s.Entries) == 0 {
		return 0, true
	}
	// A group behind the first entry has every remaining entry to read,
	// however many were removed before it got to them.
	if g.LastID.Cmp(s.FirstID()) < 0 {
		return int64(len(s.Entries)), true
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
	n := &Stream{LastID: s.LastID, MaxDeletedID: s.MaxDeletedID, EntriesAdded: s.EntriesAdded, bytes: s.bytes}
	n.Entries = make([]StreamEntry, len(s.Entries))
	for i, e := range s.Entries {
		f := make([][]byte, len(e.Fields))
		for j, b := range e.Fields {
			f[j] = append([]byte(nil), b...)
		}
		n.Entries[i] = StreamEntry{ID: e.ID, Fields: f}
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
