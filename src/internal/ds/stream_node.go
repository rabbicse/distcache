// Packed stream nodes: up to streamNodeMaxEntries entries in one
// pointer-free byte slice, the way Redis keeps a stream in listpacks.

package ds

import "encoding/binary"

// A node holds a run of consecutive entries of a stream. Like a Redis
// listpack node it stores each entry's ID as a delta from the node's first
// ID, and the field names once when an entry has the same names as the
// node's first entry (the master entry), so an entry like "f v" takes a few
// bytes instead of three heap objects. Its bytes hold no pointers, so the
// garbage collector does not scan them.
//
// An entry in data is
//
//	flags        1 byte: entryDeleted, entrySameFields
//	ms delta     uvarint, ID.Ms - first.Ms
//	seq          uvarint, ID.Seq
//	same fields: one value per master name, each uvarint length + bytes
//	otherwise:   uvarint item count, then every field and value, each
//	             uvarint length + bytes
//
// offs holds where each entry starts. An entry is appended only while data
// is shorter than streamNodeMaxBytes, so every offset fits in 16 bits.
// Deleting an entry sets its flag; the bytes are never rewritten in place,
// so a Fields view taken earlier stays valid. A node that becomes mostly
// deleted entries is compacted into new slices (compact).

const (
	// streamNodeMaxEntries and streamNodeMaxBytes close a node, as Redis's
	// stream-node-max-entries and stream-node-max-bytes defaults do.
	streamNodeMaxEntries = 100
	streamNodeMaxBytes   = 4096

	entryDeleted    = 1 << 0
	entrySameFields = 1 << 1

	// streamEntryOverhead is what Bytes counts for an entry besides one byte
	// of length per item and the items: its flags, ID deltas and offset. The
	// count depends only on the entry, never on the node it sits in, so a
	// stream rebuilt entry by entry accounts the same as the original.
	streamEntryOverhead = 6
)

// node is one packed run of entries; see the comment above.
type node struct {
	first  StreamID // the master ID: the ID of the node's first entry
	names  []byte   // the master entry's field names, each uvarint length + bytes
	nnames int      // how many names are in names
	data   []byte
	offs   []uint16
	live   int   // entries not deleted
	cost   int64 // Bytes's share of the live entries (fieldsCost)
}

// fieldsCost is what Bytes counts for an entry with these fields.
func fieldsCost(fields [][]byte) int64 {
	n := int64(streamEntryOverhead)
	for _, f := range fields {
		n += int64(len(f)) + 1
	}
	return n
}

// uvarintLen is the encoded length of v.
func uvarintLen(v uint64) int {
	n := 1
	for v >= 0x80 {
		v >>= 7
		n++
	}
	return n
}

// encodedSize estimates the encoded size of an entry like id with fields in
// a node whose master entry it is: the flags, a one-byte ms delta, the
// sequence, and the values (or, with an odd count, all items).
func encodedSize(id StreamID, fields [][]byte) int {
	n := 2 + uvarintLen(id.Seq)
	step := 2
	if len(fields)%2 != 0 {
		n += uvarintLen(uint64(len(fields)))
		step = 1
	}
	for i := step - 1; i < len(fields); i += step {
		n += uvarintLen(uint64(len(fields[i]))) + len(fields[i])
	}
	return n
}

// newNode returns an empty node whose master entry will be id with fields.
// Its slices are sized for streamNodeMaxEntries entries like this one, up to
// streamNodeMaxBytes, so a node of similar entries is allocated once; seal
// trims what was not used.
func newNode(id StreamID, fields [][]byte) *node {
	n := &node{first: id}
	if len(fields)%2 == 0 {
		size := 0
		for i := 0; i < len(fields); i += 2 {
			size += uvarintLen(uint64(len(fields[i]))) + len(fields[i])
		}
		n.names = make([]byte, 0, size)
		for i := 0; i < len(fields); i += 2 {
			n.names = binary.AppendUvarint(n.names, uint64(len(fields[i])))
			n.names = append(n.names, fields[i]...)
		}
		n.nnames = len(fields) / 2
	}
	sz := encodedSize(id, fields)
	room := min(streamNodeMaxEntries, streamNodeMaxBytes/sz+1)
	n.data = make([]byte, 0, min(room*sz, streamNodeMaxBytes+sz))
	n.offs = make([]uint16, 0, room)
	return n
}

// full reports whether the node takes no more entries.
func (n *node) full() bool {
	return len(n.offs) >= streamNodeMaxEntries || len(n.data) >= streamNodeMaxBytes
}

// seal is called when the node is full and a new tail node starts. If more
// than an eighth of the data's capacity went unused, it moves the data to a
// slice of its exact size, so a stream holds about its packed bytes. Fields
// views keep the old slice, which is unchanged.
func (n *node) seal() {
	if cap(n.data)-len(n.data) > len(n.data)/8 {
		n.data = append(make([]byte, 0, len(n.data)), n.data...)
	}
	if cap(n.offs)-len(n.offs) > len(n.offs)/8 {
		n.offs = append(make([]uint16, 0, len(n.offs)), n.offs...)
	}
}

// sameNames reports whether fields has the master entry's field names.
func (n *node) sameNames(fields [][]byte) bool {
	if n.nnames == 0 || len(fields) != 2*n.nnames {
		return false
	}
	p := n.names
	for i := 0; i < len(fields); i += 2 {
		l, k := binary.Uvarint(p)
		p = p[k:]
		if int(l) != len(fields[i]) || string(p[:l]) != string(fields[i]) {
			return false
		}
		p = p[l:]
	}
	return true
}

// append adds the entry id with fields, copying their bytes. id must not be
// below the node's first ID.
func (n *node) append(id StreamID, fields [][]byte) {
	same := n.sameNames(fields)
	flags := byte(0)
	if same {
		flags = entrySameFields
	}
	n.offs = append(n.offs, uint16(len(n.data)))
	n.data = append(n.data, flags)
	n.data = binary.AppendUvarint(n.data, id.Ms-n.first.Ms)
	n.data = binary.AppendUvarint(n.data, id.Seq)
	if same {
		for i := 1; i < len(fields); i += 2 {
			n.data = binary.AppendUvarint(n.data, uint64(len(fields[i])))
			n.data = append(n.data, fields[i]...)
		}
	} else {
		n.data = binary.AppendUvarint(n.data, uint64(len(fields)))
		for _, f := range fields {
			n.data = binary.AppendUvarint(n.data, uint64(len(f)))
			n.data = append(n.data, f...)
		}
	}
	n.live++
	n.cost += fieldsCost(fields)
}

// span returns where entry i starts and ends in data.
func (n *node) span(i int) (start, end int) {
	start = int(n.offs[i])
	if i+1 < len(n.offs) {
		return start, int(n.offs[i+1])
	}
	return start, len(n.data)
}

// deleted reports whether entry i is deleted.
func (n *node) deleted(i int) bool { return n.data[n.offs[i]]&entryDeleted != 0 }

// idAt decodes the ID of entry i.
func (n *node) idAt(i int) StreamID {
	p := n.data[int(n.offs[i])+1:]
	ms, k := binary.Uvarint(p)
	seq, _ := binary.Uvarint(p[k:])
	return StreamID{n.first.Ms + ms, seq}
}

// entryAt decodes entry i.
func (n *node) entryAt(i int) (StreamID, Fields) {
	start, end := n.span(i)
	p := n.data[start+1 : end]
	ms, k := binary.Uvarint(p)
	p = p[k:]
	seq, k := binary.Uvarint(p)
	p = p[k:]
	id := StreamID{n.first.Ms + ms, seq}
	if n.data[start]&entrySameFields != 0 {
		return id, Fields{nd: n, body: p, n: 2 * n.nnames, same: true}
	}
	cnt, k := binary.Uvarint(p)
	return id, Fields{body: p[k:], n: int(cnt)}
}

// remove marks the live entry i deleted and returns its fieldsCost.
func (n *node) remove(i int) int64 {
	_, f := n.entryAt(i)
	c := f.cost()
	n.data[n.offs[i]] |= entryDeleted
	n.live--
	n.cost -= c
	return c
}

// sparse reports whether deleted entries outnumber live ones, so compact
// would reclaim at least half the node.
func (n *node) sparse() bool { return len(n.offs)-n.live > n.live }

// compact moves the live entries into new slices, dropping the deleted ones.
// The entries keep their encoding, which is relative to first and names,
// both unchanged. Fields views taken before still point into the old slice.
// tail keeps the old capacity, since more entries may follow.
func (n *node) compact(tail bool) {
	size := 0
	for i := range n.offs {
		if !n.deleted(i) {
			s, e := n.span(i)
			size += e - s
		}
	}
	dataCap, offsCap := size, n.live
	if tail {
		dataCap, offsCap = max(size, cap(n.data)), max(n.live, cap(n.offs))
	}
	data := make([]byte, 0, dataCap)
	offs := make([]uint16, 0, offsCap)
	for i := range n.offs {
		if n.deleted(i) {
			continue
		}
		s, e := n.span(i)
		offs = append(offs, uint16(len(data)))
		data = append(data, n.data[s:e]...)
	}
	n.data, n.offs = data, offs
}

// clone returns a deep copy of n.
func (n *node) clone() *node {
	c := *n
	c.names = append([]byte(nil), n.names...)
	c.data = append(make([]byte, 0, cap(n.data)), n.data...)
	c.offs = append(make([]uint16, 0, cap(n.offs)), n.offs...)
	return &c
}

// Fields is a read-only view of one entry's fields and values, in order
// (field, value, field, value ...), inside the node that stores it. It stays
// valid after the entry is deleted or its node compacted, as long as it is
// used under the lock that guards the stream, before the next write.
type Fields struct {
	nd   *node // the node, whose names an entry with the same fields uses
	body []byte
	n    int
	same bool
}

// FieldsOf returns a Fields view of a plain list of items, for callers that
// build an entry's reply from data that is not in a stream.
func FieldsOf(items [][]byte) Fields {
	var b []byte
	for _, it := range items {
		b = binary.AppendUvarint(b, uint64(len(it)))
		b = append(b, it...)
	}
	return Fields{body: b, n: len(items)}
}

// Len returns the number of items, fields and values together.
func (f Fields) Len() int { return f.n }

// Iter returns an iterator over the items.
func (f Fields) Iter() FieldIter {
	it := FieldIter{body: f.body, n: f.n, same: f.same}
	if f.same {
		it.names = f.nd.names
	}
	return it
}

// Items returns the items as slices of the node's bytes, capped so that an
// append cannot write into the node. They must not be modified.
func (f Fields) Items() [][]byte {
	out := make([][]byte, 0, f.n)
	it := f.Iter()
	for b, ok := it.Next(); ok; b, ok = it.Next() {
		out = append(out, b)
	}
	return out
}

// cost returns fieldsCost of the items.
func (f Fields) cost() int64 {
	c := int64(streamEntryOverhead)
	it := f.Iter()
	for b, ok := it.Next(); ok; b, ok = it.Next() {
		c += int64(len(b)) + 1
	}
	return c
}

// FieldIter walks the items of a Fields.
type FieldIter struct {
	names, body []byte
	i, n        int
	same        bool
}

// Next returns the next item, or false after the last one.
func (it *FieldIter) Next() ([]byte, bool) {
	if it.i >= it.n {
		return nil, false
	}
	src := &it.body
	if it.same && it.i%2 == 0 {
		src = &it.names
	}
	l, k := binary.Uvarint(*src)
	end := k + int(l)
	b := (*src)[k:end:end]
	*src = (*src)[end:]
	it.i++
	return b, true
}
