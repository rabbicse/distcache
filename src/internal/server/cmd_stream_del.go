// XDELEX and XACKDEL (Redis 8.2): stream deletion that says what to do with
// the consumer groups still referencing the deleted entries.

package server

import (
	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/ds"
)

// Per-ID results of XDELEX and XACKDEL.
const (
	// delResNoID: XDELEX found no such entry; XACKDEL found it in no
	// pending list of the group.
	delResNoID = -1
	// delResDeleted: the entry was deleted (XACKDEL: acknowledged and
	// deleted, or acknowledged and already gone from the stream).
	delResDeleted = 1
	// delResReferenced: ACKED kept the entry because a consumer group still
	// references it (XACKDEL: it was acknowledged in this group).
	delResReferenced = 2
)

// delArgs are the parsed [KEEPREF | DELREF | ACKED] IDS numids id ...
// arguments of XDELEX and XACKDEL (Redis's streamAckDelArgs).
type delArgs struct {
	del ds.DeleteStrategy
	// first is the index of the first ID; there are n of them.
	first, n int
}

// parseDelArgs parses the XDELEX/XACKDEL options from argument start on, as
// Redis's streamParseAckDelArgsOrReply does: one of KEEPREF, DELREF or ACKED
// at most once, and IDS numids followed by numids IDs. Options may also
// follow the IDs and IDS may repeat (the last one counts); numids must be
// positive and at most the number of arguments left. The IDs themselves are
// not checked here. On error it replies and returns false.
func (c *Ctx) parseDelArgs(start int) (a delArgs, ok bool) {
	a.first = -1
	delSet := false
	for j := start; j < len(c.Args); {
		switch {
		case !delSet && c.Is(j, "keepref"):
			a.del, delSet = ds.KeepRef, true
			j++
		case !delSet && c.Is(j, "delref"):
			a.del, delSet = ds.DelRef, true
			j++
		case !delSet && c.Is(j, "acked"):
			a.del, delSet = ds.Acked, true
			j++
		case c.Is(j, "ids") && j+1 < len(c.Args):
			n, ok := parseInt(c.Args[j+1])
			if !ok || n < 1 {
				c.Err("ERR Number of IDs must be a positive integer")
				return a, false
			}
			if n > int64(len(c.Args)-j-2) {
				c.Err("ERR The `numids` parameter must match the number of arguments")
				return a, false
			}
			a.first, a.n = j+2, int(n)
			j = a.first + a.n
		default:
			c.SyntaxErr()
			return a, false
		}
	}
	if a.first < 0 {
		c.Err("ERR IDS option is required")
		return a, false
	}
	return a, true
}

// parseDelIDs parses the a.n IDs of a as strict stream IDs, replying with
// the error on the first invalid one, so the command runs all or nothing.
func (c *Ctx) parseDelIDs(a delArgs) ([]ds.StreamID, bool) {
	ids := make([]ds.StreamID, a.n)
	for j := range ids {
		id, ok := c.parseID(c.Args[a.first+j], 0)
		if !ok {
			return nil, false
		}
		ids[j] = id
	}
	return ids, true
}

// writeAllNoID replies with an array of n delResNoID, the answer for a
// missing key (or, for XACKDEL, a missing group).
func (c *Ctx) writeAllNoID(n int) {
	c.W.WriteArrayLen(n)
	for range n {
		c.W.WriteInt(delResNoID)
	}
}

// cmdXDelEx implements XDELEX key [KEEPREF | DELREF | ACKED] IDS numids id
// [id ...]. Each ID is answered with -1 (no such entry), 1 (deleted) or 2
// (kept by ACKED because a consumer group still references it). DELREF also
// removes the entry from every pending list, KEEPREF leaves them alone.
// Deleting entries counts one change each, fires the "xdel" event (the
// command's Event) and propagates the command as given, as Redis does.
func cmdXDelEx(c *Ctx) {
	key := c.Arg(1)
	s, ok := c.getStream(key)
	if !ok {
		return
	}
	a, ok := c.parseDelArgs(2)
	if !ok {
		return
	}
	if s == nil {
		c.writeAllNoID(a.n)
		return
	}
	ids, ok := c.parseDelIDs(a)
	if !ok {
		return
	}
	var deleted int64
	c.W.WriteArrayLen(len(ids))
	for _, id := range ids {
		res := delResNoID
		switch {
		case a.del == ds.Acked && s.EntryReferenced(id):
			res = delResReferenced
		default:
			if a.del == ds.DelRef {
				s.DropReferences(id)
			}
			if s.Delete(id) {
				deleted++
				res = delResDeleted
			}
		}
		c.W.WriteInt(int64(res))
	}
	c.Dirty(deleted)
}

// cmdXAckDel implements XACKDEL key group [KEEPREF | DELREF | ACKED] IDS
// numids id [id ...]: acknowledge each ID in the group, then delete it from
// the stream as the strategy allows. Each ID is answered with -1 (not
// pending in the group), 1 (acknowledged and deleted, or already gone from
// the stream) or 2 (acknowledged but kept by ACKED because another group
// still references it). Each acknowledgement counts one change, so the
// command propagates as given whenever it acknowledged something; the "xdel"
// event fires only when an entry was deleted, as in Redis.
func cmdXAckDel(c *Ctx) {
	key := c.Arg(1)
	s, ok := c.getStream(key)
	if !ok {
		return
	}
	a, ok := c.parseDelArgs(3)
	if !ok {
		return
	}
	var g *ds.ConsumerGroup
	if s != nil {
		g = s.Groups[c.Arg(2)]
	}
	if g == nil {
		c.writeAllNoID(a.n)
		return
	}
	ids, ok := c.parseDelIDs(a)
	if !ok {
		return
	}
	deleted := 0
	c.W.WriteArrayLen(len(ids))
	for _, id := range ids {
		if !g.RemovePending(id) {
			c.W.WriteInt(delResNoID)
			continue
		}
		c.Dirty(1)
		if a.del == ds.Acked && s.EntryReferenced(id) {
			c.W.WriteInt(delResReferenced)
			continue
		}
		if a.del == ds.DelRef {
			s.DropReferences(id)
		}
		if s.Delete(id) {
			deleted++
		}
		c.W.WriteInt(delResDeleted)
	}
	if deleted == 0 {
		// Acknowledgements alone are counted, so the command propagates, but
		// xackdelCommand signals the key only when it deleted an entry.
		c.noSignal = true
	}
	if deleted > 0 {
		// XACKDEL has no NotifyClass (see addCommand): the event is "xdel"
		// and fires only for a deletion, not for an acknowledgement.
		c.server.notify(config.NotifyStream, "xdel", key, c.DB.Idx)
	}
}
