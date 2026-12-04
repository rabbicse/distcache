// Validation of decoded values: the checks a DUMP payload, snapshot, AOF
// preamble or full-sync value must pass before it enters the keyspace
// (audit finding M2, spec 6.6).

package storage

import (
	"errors"

	"github.com/rabbicse/distcache/src/internal/ds"
)

// ErrInvalidValue reports a value whose checksum is fine but whose content is
// not: truncated, or breaking an invariant of its type.
var ErrInvalidValue = errors.New("snapshot: invalid value")

// emptyCollection reports whether v is a list, set, zset or hash with no
// elements. Such a key cannot exist in Redis, so RESTORE refuses it. An
// empty stream is valid (XADD then XDEL leaves one) and is not reported.
func emptyCollection(v any) bool {
	switch x := v.(type) {
	case *ds.List:
		return x.Len() == 0
	case *ds.Set:
		return x.Len() == 0
	case *ds.ZSet:
		return x.Len() == 0
	case *ds.Hash:
		return x.RawLen() == 0
	}
	return false
}

// decodedConsumer is a consumer as read from the input, before validation.
type decodedConsumer struct {
	name   string
	seen   int64
	active int64
}

// decodedPending is a PEL entry as read from the input, before validation.
type decodedPending struct {
	id            ds.StreamID
	consumer      string
	deliveryTime  int64
	deliveryCount int64
}

// decodedGroup is a consumer group as read from the input, before
// validation; readStream builds the ds.ConsumerGroup only once it passes.
type decodedGroup struct {
	name        string
	lastID      ds.StreamID
	entriesRead int64
	consumers   []decodedConsumer
	pending     []decodedPending
}

// validateStream checks the invariants of a decoded stream: entry IDs above
// 0-0 and strictly increasing, a non-zero even field count per entry,
// LastID at or above the last entry, MaxDeletedID at or below LastID,
// EntriesAdded at least the entry count, unique group names, and groups that
// pass validateGroup. It returns ErrInvalidValue for the first violation.
func validateStream(s *ds.Stream, groups []decodedGroup) error {
	var prev ds.StreamID
	for i, e := range s.Entries {
		if e.ID.IsZero() || (i > 0 && e.ID.Cmp(prev) <= 0) {
			return ErrInvalidValue
		}
		if len(e.Fields) == 0 || len(e.Fields)%2 != 0 {
			return ErrInvalidValue
		}
		prev = e.ID
	}
	if len(s.Entries) > 0 && s.LastID.Cmp(prev) < 0 {
		return ErrInvalidValue
	}
	if s.MaxDeletedID.Cmp(s.LastID) > 0 || s.EntriesAdded < uint64(len(s.Entries)) {
		return ErrInvalidValue
	}
	names := make(map[string]struct{}, len(groups))
	for i := range groups {
		g := &groups[i]
		if _, dup := names[g.name]; dup {
			return ErrInvalidValue
		}
		names[g.name] = struct{}{}
		if err := validateGroup(g); err != nil {
			return err
		}
	}
	return nil
}

// validateGroup checks one consumer group: unique consumer names, and PEL
// entries in strictly ascending ID order, each owned by a declared consumer.
// The encoder writes the PEL in order, and the order keeps buildGroups
// linear: ds.AddPending inserts sorted, which costs O(n) per entry for input
// in any other order. A PEL ID need not be in the stream (XDEL keeps the
// pending entries of deleted messages) and may be above the group's
// last-delivered ID (XGROUP SETID backwards, XCLAIM FORCE), as in Redis.
func validateGroup(g *decodedGroup) error {
	consumers := make(map[string]struct{}, len(g.consumers))
	for _, c := range g.consumers {
		if _, dup := consumers[c.name]; dup {
			return ErrInvalidValue
		}
		consumers[c.name] = struct{}{}
	}
	for i, p := range g.pending {
		if _, ok := consumers[p.consumer]; !ok {
			return ErrInvalidValue
		}
		if i > 0 && p.id.Cmp(g.pending[i-1].id) <= 0 {
			return ErrInvalidValue
		}
	}
	return nil
}

// buildGroups adds groups to s. validateStream must have accepted them, so
// every group and consumer name is unique and every PEL consumer exists.
func buildGroups(s *ds.Stream, groups []decodedGroup) {
	for _, dg := range groups {
		g, _ := s.CreateGroup(dg.name, dg.lastID, dg.entriesRead)
		for _, dc := range dg.consumers {
			c, _ := g.Consumer(dc.name, dc.seen, true)
			c.ActiveTime = dc.active
		}
		for _, dp := range dg.pending {
			g.AddPending(&ds.PendingEntry{ID: dp.id, Consumer: g.Consumers[dp.consumer],
				DeliveryTime: dp.deliveryTime, DeliveryCount: dp.deliveryCount})
		}
	}
}
