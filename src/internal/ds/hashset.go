// Hash (with per-field expiry) and Set value types.

package ds

import (
	"maps"
	"slices"
)

// HashFieldOverhead and SetMemberOverhead are estimated per-entry overheads.
const (
	HashFieldOverhead = 48
	SetMemberOverhead = 40
)

// hashSmallMax is the most fields a hash finds by scanning their hashes;
// past that it builds an index map.
const hashSmallMax = 128

// Hash is a field/value map with optional per-field expiration (Redis 7.4
// HEXPIRE family).
//
// Fields and values live in two parallel slices. A small hash keeps them in
// insertion order and finds a field by scanning an array of field hashes,
// like a Redis listpack; most hashes are small, and this costs a few
// allocations instead of a map. A large one indexes the slices with a map
// and fills a removed field's slot with the last field. Either way a field
// that is set again keeps its stored name, so updating it allocates nothing.
type Hash struct {
	fields []string
	values [][]byte
	hashes []uint32         // small hashes only: memberHash of each field
	index  map[string]int   // large hashes only: field -> position
	exp    map[string]int64 // field -> absolute unix ms
	bytes  int64
}

// NewHash returns an empty hash.
func NewHash() *Hash { return &Hash{} }

// Bytes returns the estimated memory usage.
func (h *Hash) Bytes() int64 {
	return h.bytes + int64(len(h.fields))*HashFieldOverhead + int64(len(h.exp))*24
}

// find returns the position of field f, or -1.
func (h *Hash) find(f string) int {
	if h.index != nil {
		if i, ok := h.index[f]; ok {
			return i
		}
		return -1
	}
	x := memberHash(f)
	for i, y := range h.hashes {
		if y == x && h.fields[i] == f {
			return i
		}
	}
	return -1
}

// firstField is the storage of a hash's first field: one element for each of
// its three slices.
type firstField struct {
	name  [1]string
	value [1][]byte
	hash  [1]uint32
}

// add appends a field the hash does not have.
func (h *Hash) add(f string, v []byte) {
	if cap(h.fields) == 0 && h.index == nil {
		// One block instead of three allocations, and an update of a
		// one-field hash finds name, value and hash next to each other.
		// The next field outgrows all three slices at once, which frees
		// the block.
		first := new(firstField)
		h.fields, h.values, h.hashes = first.name[:0], first.value[:0], first.hash[:0]
	}
	h.fields = append(h.fields, f)
	h.values = append(h.values, v)
	h.bytes += int64(len(f) + len(v))
	if h.index != nil {
		h.index[f] = len(h.fields) - 1
		return
	}
	h.hashes = append(h.hashes, memberHash(f))
	if len(h.fields) > hashSmallMax {
		h.index = make(map[string]int, len(h.fields))
		for i, name := range h.fields {
			h.index[name] = i
		}
		h.hashes = nil
	}
}

// removeAt deletes the field at position i.
func (h *Hash) removeAt(i int) {
	f := h.fields[i]
	h.bytes -= int64(len(f) + len(h.values[i]))
	if h.exp != nil {
		delete(h.exp, f)
	}
	if h.index == nil {
		h.fields = slices.Delete(h.fields, i, i+1)
		h.values = slices.Delete(h.values, i, i+1)
		h.hashes = slices.Delete(h.hashes, i, i+1)
		return
	}
	delete(h.index, f)
	last := len(h.fields) - 1
	if i != last {
		h.fields[i], h.values[i] = h.fields[last], h.values[last]
		h.index[h.fields[i]] = i
	}
	h.fields[last], h.values[last] = "", nil
	h.fields, h.values = h.fields[:last], h.values[:last]
}

// setAt replaces the value at position i.
func (h *Hash) setAt(i int, v []byte) {
	h.bytes += int64(len(v) - len(h.values[i]))
	h.values[i] = v
}

func (h *Hash) expired(f string, now int64) bool {
	if h.exp == nil {
		return false
	}
	t, ok := h.exp[f]
	return ok && t <= now
}

// Get returns the value of field f unless missing or expired.
func (h *Hash) Get(f string, now int64) ([]byte, bool) {
	i := h.find(f)
	if i < 0 || h.expired(f, now) {
		return nil, false
	}
	return h.values[i], true
}

// Set stores f=v, clearing any field TTL. Returns true when f is new.
func (h *Hash) Set(f string, v []byte, now int64) bool {
	if found, fresh := h.Replace(f, v, now); found {
		return fresh
	}
	h.add(f, v)
	return true
}

// Replace is Set for a field the hash already has: it stores v, clears the
// field's TTL and reports found, and fresh when the field had expired (so
// it counts as new). It keeps the stored field name rather than f, so the
// caller may pass a temporary string. It changes nothing when f is missing.
func (h *Hash) Replace(f string, v []byte, now int64) (found, fresh bool) {
	i := h.find(f)
	if i < 0 {
		return false, false
	}
	fresh = h.expired(f, now)
	h.setAt(i, v)
	if h.exp != nil {
		delete(h.exp, f)
	}
	return true, fresh
}

// SetKeepTTL stores f=v keeping any existing field TTL.
func (h *Hash) SetKeepTTL(f string, v []byte) {
	if i := h.find(f); i >= 0 {
		h.setAt(i, v)
		return
	}
	h.add(f, v)
}

// Del removes f. Returns true if it existed (and was not expired).
func (h *Hash) Del(f string, now int64) bool {
	i := h.find(f)
	if i < 0 {
		return false
	}
	live := !h.expired(f, now)
	h.removeAt(i)
	return live
}

// Len returns the number of live fields.
func (h *Hash) Len(now int64) int {
	n := len(h.fields)
	for _, t := range h.exp {
		if t <= now {
			n--
		}
	}
	return n
}

// RawLen returns the number of stored fields including expired ones.
func (h *Hash) RawLen() int { return len(h.fields) }

// Purge removes expired fields and returns how many were removed.
func (h *Hash) Purge(now int64) int {
	n := 0
	for f, t := range h.exp {
		if t <= now {
			if i := h.find(f); i >= 0 {
				h.removeAt(i)
			} else {
				delete(h.exp, f)
			}
			n++
		}
	}
	return n
}

// ForEach iterates live fields; stop by returning false. A small hash
// yields its fields in insertion order, as Redis does for a listpack.
func (h *Hash) ForEach(now int64, fn func(f string, v []byte) bool) {
	for i, f := range h.fields {
		if h.expired(f, now) {
			continue
		}
		if !fn(f, h.values[i]) {
			return
		}
	}
}

// TTL returns the field's absolute expiry (ms), 0 if none, and whether the
// field exists.
func (h *Hash) TTL(f string, now int64) (int64, bool) {
	if h.find(f) < 0 || h.expired(f, now) {
		return 0, false
	}
	if h.exp == nil {
		return 0, true
	}
	return h.exp[f], true
}

// SetTTL sets the field's absolute expiry in ms (0 removes it).
func (h *Hash) SetTTL(f string, at int64) {
	if at == 0 {
		if h.exp != nil {
			delete(h.exp, f)
			if len(h.exp) == 0 {
				h.exp = nil
			}
		}
		return
	}
	if h.exp == nil {
		h.exp = make(map[string]int64)
	}
	h.exp[f] = at
}

// HasTTLs reports whether any field has a TTL.
func (h *Hash) HasTTLs() bool { return len(h.exp) > 0 }

// MinTTL returns the earliest field expiry (0 when none).
func (h *Hash) MinTTL() int64 {
	var m int64
	for _, t := range h.exp {
		if m == 0 || t < m {
			m = t
		}
	}
	return m
}

// Clone returns a deep copy.
func (h *Hash) Clone() *Hash {
	n := &Hash{
		fields: slices.Clone(h.fields),
		values: make([][]byte, len(h.values)),
		hashes: slices.Clone(h.hashes),
		bytes:  h.bytes,
	}
	for i, v := range h.values {
		n.values[i] = append([]byte(nil), v...)
	}
	if h.index != nil {
		n.index = maps.Clone(h.index)
	}
	if h.exp != nil {
		n.exp = maps.Clone(h.exp)
	}
	return n
}

// Set is an unordered collection of unique strings.
type Set struct {
	m     map[string]int // member -> position in pool, when there is one
	bytes int64
	pool  *popPool // nil until Pop needs it
}

// NewSet returns an empty set.
func NewSet() *Set { return &Set{m: make(map[string]int)} }

// Bytes returns the estimated memory usage.
func (s *Set) Bytes() int64 {
	return s.bytes + int64(len(s.m))*SetMemberOverhead + s.pool.bytes()
}

// Add inserts m; returns true if it was new.
func (s *Set) Add(m string) bool {
	if _, ok := s.m[m]; ok {
		return false
	}
	at := 0
	if s.pool != nil {
		at = len(s.pool.members)
		s.pool.members = append(s.pool.members, m)
	}
	s.m[m] = at
	s.bytes += int64(len(m))
	return true
}

// Rem removes m; returns true if it existed.
func (s *Set) Rem(m string) bool {
	i, ok := s.m[m]
	if !ok {
		return false
	}
	s.remove(m, i)
	return true
}

// Has reports membership.
func (s *Set) Has(m string) bool { _, ok := s.m[m]; return ok }

// Len returns the cardinality.
func (s *Set) Len() int { return len(s.m) }

// ForEach iterates members; stop by returning false.
func (s *Set) ForEach(fn func(m string) bool) {
	for m := range s.m {
		if !fn(m) {
			return
		}
	}
}

// Members returns all members.
func (s *Set) Members() []string {
	out := make([]string, 0, len(s.m))
	for m := range s.m {
		out = append(out, m)
	}
	return out
}

// Clone returns a copy.
func (s *Set) Clone() *Set {
	n := &Set{m: make(map[string]int, len(s.m)), bytes: s.bytes}
	for m := range s.m {
		n.m[m] = 0 // the copy has no pool
	}
	return n
}
