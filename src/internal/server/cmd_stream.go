// Stream commands: XADD, XRANGE, XREAD, consumer groups and trimming.

package server

import (
	"math"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/ds"
	"github.com/rabbicse/distcache/src/internal/resp"
)

const (
	errInvalidStreamID = "ERR Invalid stream ID specified as stream command argument"
	streamNodeEntries  = 100
)

func (c *Ctx) getStream(key string) (*ds.Stream, bool) {
	e := c.Lookup(key)
	if e == nil {
		return nil, true
	}
	s, ok := e.Value.(*ds.Stream)
	if !ok {
		c.WrongType()
		return nil, false
	}
	return s, true
}

// parseID parses a strict stream ID (used for XADD explicit IDs etc).
func (c *Ctx) parseID(b []byte, missingSeq uint64) (ds.StreamID, bool) {
	id, _, auto, ok := ds.ParseStreamID(string(b), missingSeq)
	if !ok || auto {
		c.Err(errInvalidStreamID)
		return id, false
	}
	return id, true
}

// parseRangeID parses XRANGE bounds: '-', '+', optional '(' exclusive.
func (c *Ctx) parseRangeID(b []byte, isStart bool) (ds.StreamID, bool) {
	s := string(b)
	if s == "-" {
		return ds.StreamID{}, true
	}
	if s == "+" {
		return ds.MaxStreamID, true
	}
	ex := false
	if strings.HasPrefix(s, "(") {
		ex = true
		s = s[1:]
	}
	missing := uint64(0)
	if !isStart {
		missing = math.MaxUint64
	}
	id, _, auto, ok := ds.ParseStreamID(s, missing)
	if !ok || auto {
		c.Err(errInvalidStreamID)
		return id, false
	}
	if ex {
		var ok2 bool
		if isStart {
			id, ok2 = id.Incr()
			if !ok2 {
				c.Err("ERR invalid start ID for the interval")
				return id, false
			}
		} else {
			id, ok2 = id.Decr()
			if !ok2 {
				c.Err("ERR invalid end ID for the interval")
				return id, false
			}
		}
	}
	return id, true
}

// writeEntry writes one stream entry as [id, [field, value, ...]]. The ID is
// formatted on the stack, so an XRANGE or XREAD reply does not allocate per
// entry for it.
func writeEntry(w *resp.Writer, e *ds.StreamEntry) {
	w.WriteArrayLen(2)
	var id [ds.StreamIDMaxLen]byte
	w.WriteBulk(e.ID.AppendTo(id[:0]))
	writeFields(w, e.Fields)
}

// writeFields writes an entry's fields and values as an array of bulk
// strings, straight from the stream node that holds them.
func writeFields(w *resp.Writer, f ds.Fields) {
	w.WriteArrayLen(f.Len())
	it := f.Iter()
	for b, ok := it.Next(); ok; b, ok = it.Next() {
		w.WriteBulk(b)
	}
}

// trimSpec holds the parsed XADD/XTRIM trimming options (Redis's
// streamAddTrimArgs).
type trimSpec struct {
	set    bool // MAXLEN or MINID was given
	minid  bool // the strategy is MINID (else MAXLEN)
	approx bool // the threshold was preceded by ~
	maxlen int64
	minID  ds.StreamID
	// limit caps how many entries an approximate trim removes; 0 means no
	// cap. It is always 0 for an exact trim.
	limit int64
	// del is the KEEPREF / DELREF / ACKED choice (KeepRef by default).
	del ds.DeleteStrategy
}

// xaddOptions are the XADD-only options parsed along with the trim options.
type xaddOptions struct {
	noMkStream bool
	// idPos is the index of the ID argument, len(Args) when it is missing.
	idPos int
	// id and seqAuto are the parsed ID when it is not "*" (seqAuto: the
	// <ms>-* form).
	id      ds.StreamID
	seqAuto bool
}

// approxTrimLimit is the LIMIT Redis applies to a ~ trim that does not give
// one: 100 radix-tree nodes (100 * stream-node-max-entries).
const approxTrimLimit = 100 * streamNodeEntries

// parseAddOrTrim parses the options of XADD (xadd true) or XTRIM starting at
// argument 2, the way Redis's streamParseAddOrTrimArgsOrReply does: options
// come in any order; MAXLEN or MINID [=|~] threshold may be given once;
// LIMIT n anywhere; one of KEEPREF, DELREF or ACKED once (a repeat is not an
// option, so XADD reads it as the ID); and for XADD, NOMKSTREAM. XADD stops
// at the first other argument, which is the ID. On error it replies and
// returns false.
func (c *Ctx) parseAddOrTrim(xadd bool) (t trimSpec, xo xaddOptions, ok bool) {
	delSet, limitGiven := false, false
	i := 2
loop:
	for ; i < len(c.Args); i++ {
		more := len(c.Args) - 1 - i
		opt := c.Args[i]
		switch {
		case xadd && len(opt) == 1 && opt[0] == '*':
			break loop
		case xadd && len(opt) > 0 && opt[0] >= '0' && opt[0] <= '9':
			// Fast path for an explicit ID: no option starts with a digit.
			if !c.parseXAddID(opt, &xo) {
				return t, xo, false
			}
			break loop
		case more > 0 && (c.Is(i, "maxlen") || c.Is(i, "minid")):
			if t.set {
				c.Err("ERR syntax error, MAXLEN and MINID options at the same time are not compatible")
				return t, xo, false
			}
			t.set, t.minid, t.approx = true, c.Is(i, "minid"), false
			if next := string(c.Args[i+1]); more >= 2 && (next == "~" || next == "=") {
				t.approx = next == "~"
				i++
			}
			if t.minid {
				id, ok := c.parseID(c.Args[i+1], 0)
				if !ok {
					return t, xo, false
				}
				t.minID = id
			} else {
				n, ok := c.Int(i + 1)
				if !ok {
					return t, xo, false
				}
				if n < 0 {
					c.Err("ERR The MAXLEN argument must be >= 0.")
					return t, xo, false
				}
				t.maxlen = n
			}
			i++
		case more > 0 && c.Is(i, "limit"):
			n, ok := c.Int(i + 1)
			if !ok {
				return t, xo, false
			}
			if n < 0 {
				c.Err("ERR The LIMIT argument must be >= 0.")
				return t, xo, false
			}
			t.limit, limitGiven = n, true
			i++
		case !delSet && c.Is(i, "keepref"):
			t.del, delSet = ds.KeepRef, true
		case !delSet && c.Is(i, "delref"):
			t.del, delSet = ds.DelRef, true
		case !delSet && c.Is(i, "acked"):
			t.del, delSet = ds.Acked, true
		case xadd && c.Is(i, "nomkstream"):
			xo.noMkStream = true
		case xadd:
			if !c.parseXAddID(opt, &xo) {
				return t, xo, false
			}
			break loop
		default:
			c.SyntaxErr()
			return t, xo, false
		}
	}
	xo.idPos = i
	if t.limit != 0 && !t.set {
		c.Err("ERR syntax error, LIMIT cannot be used without specifying a trimming strategy")
		return t, xo, false
	}
	if !xadd && !t.set {
		c.Err("ERR syntax error, XTRIM must be called with a trimming strategy")
		return t, xo, false
	}
	switch {
	case !limitGiven && !t.approx:
		t.limit = 0
	case c.isMaster || c.server.loading.Load():
		// Redis never caps the work of a trim from its master or the AOF
		// (mustObeyClient); what they send is exact anyway (propagateTrim).
		t.limit = 0
	case limitGiven:
		if !t.approx {
			c.Err("ERR syntax error, LIMIT cannot be used without the special ~ option")
			return t, xo, false
		}
	default:
		t.limit = approxTrimLimit
	}
	return t, xo, true
}

// parseXAddID parses the XADD ID argument b (not "*") into xo, replying with
// Redis's error when it is invalid.
func (c *Ctx) parseXAddID(b []byte, xo *xaddOptions) bool {
	id, _, seqAuto, ok := ds.ParseStreamID(string(b), 0)
	if !ok {
		c.Err(errInvalidStreamID)
		return false
	}
	xo.id, xo.seqAuto = id, seqAuto
	return true
}

// applyTrim trims s as t says and returns the number of entries removed.
//
// DistCache has no radix-tree nodes, so it counts them as runs of
// streamNodeEntries entries from the head, the last one possibly shorter. As
// in Redis 8.4, with KEEPREF an approximate (~) trim removes only whole
// nodes. With DELREF or ACKED it goes entry by entry like an exact trim
// (ds.Stream.TrimWithStrategy). Either way the LIMIT stops it before a node
// that would take the number removed past the limit.
func applyTrim(s *ds.Stream, t *trimSpec) int64 {
	if t.del != ds.KeepRef {
		var stop func(id ds.StreamID, length int) bool
		if t.minid {
			stop = func(id ds.StreamID, _ int) bool { return id.Cmp(t.minID) >= 0 }
		} else {
			stop = func(_ ds.StreamID, length int) bool { return int64(length) <= t.maxlen }
		}
		if t.limit > 0 {
			reached, total, seen := stop, s.Len(), 0
			stop = func(id ds.StreamID, length int) bool {
				if seen%streamNodeEntries == 0 && int64(total-length+min(streamNodeEntries, total-seen)) > t.limit {
					return true
				}
				seen++
				return reached(id, length)
			}
		}
		return int64(s.TrimWithStrategy(t.del, stop))
	}
	var remove int
	if t.minid {
		remove = s.Seek(t.minID)
	} else if int64(s.Len()) > t.maxlen {
		remove = s.Len() - int(t.maxlen)
	}
	if remove <= 0 {
		return 0
	}
	if t.approx {
		// Only whole nodes go away; the short last node is whole when every
		// entry is to be removed.
		if remove < s.Len() {
			remove = remove / streamNodeEntries * streamNodeEntries
		}
		if t.limit > 0 && int64(remove) > t.limit {
			remove = int(t.limit) / streamNodeEntries * streamNodeEntries
		}
	}
	if remove <= 0 {
		return 0
	}
	s.TrimHead(remove)
	return int64(remove)
}

// propagateTrim queues the exact XTRIM that replays a trim of key on a
// replica or from the AOF. A KEEPREF trim removes a prefix, so it is sent as
// MINID = <new first ID> (MAXLEN = 0 once the stream is empty), which is
// deterministic whatever the approximation was. DELREF and ACKED trims
// depend on consumer-group state the replica shares, so they are sent as an
// exact trim with the strategy. An approximate one may have stopped at its
// LIMIT, so it is sent as MAXLEN = <the length it left>.
func (c *Ctx) propagateTrim(key string, s *ds.Stream, t *trimSpec) {
	switch {
	case t.del == ds.KeepRef && s.Len() > 0:
		c.RewriteStrings("XTRIM", key, "MINID", "=", s.FirstID().String())
	case t.del == ds.KeepRef:
		c.RewriteStrings("XTRIM", key, "MAXLEN", "=", "0")
	case t.approx:
		c.RewriteStrings("XTRIM", key, "MAXLEN", "=", strconv.Itoa(s.Len()), t.del.String())
	case t.minid:
		c.RewriteStrings("XTRIM", key, "MINID", "=", t.minID.String(), t.del.String())
	default:
		c.RewriteStrings("XTRIM", key, "MAXLEN", "=", strconv.FormatInt(t.maxlen, 10), t.del.String())
	}
}

// cmdXAdd implements XADD key [NOMKSTREAM] [MAXLEN|MINID [=|~] threshold
// [LIMIT count]] [KEEPREF|DELREF|ACKED] <* | id> field value [field value ...].
func cmdXAdd(c *Ctx) {
	key := c.Arg(1)
	trim, xo, ok := c.parseAddOrTrim(true)
	if !ok {
		return
	}
	nomk := xo.noMkStream
	i := xo.idPos
	if i >= len(c.Args) {
		c.WrongArgs()
		return
	}
	idArg := c.Arg(i)
	fields := c.Args[i+1:]
	if len(fields) == 0 || len(fields)%2 != 0 {
		c.WrongArgs()
		return
	}
	var id ds.StreamID
	auto := idArg == "*"
	var seqAuto bool
	if !auto {
		id, seqAuto = xo.id, xo.seqAuto
		if !seqAuto && id.IsZero() {
			c.Err("ERR The ID specified in XADD must be greater than 0-0")
			return
		}
	}
	s, ok := c.getStream(key)
	if !ok {
		return
	}
	if s == nil {
		if nomk {
			c.W.WriteNull()
			return
		}
		s = ds.NewStream()
		c.DB.Add(key, s)
	}
	last := s.LastID
	switch {
	case auto:
		ms := uint64(c.NowMs())
		if ms > last.Ms {
			id = ds.StreamID{Ms: ms}
		} else {
			nid, ok := last.Incr()
			if !ok {
				c.Err("ERR The stream has exhausted the last possible ID, unable to add more items")
				c.cleanupEmptyStream(key, s)
				return
			}
			id = nid
		}
	case seqAuto:
		if id.Ms == last.Ms {
			if last.Seq == math.MaxUint64 {
				c.Err("ERR The ID specified in XADD is equal or smaller than the target stream top item")
				c.cleanupEmptyStream(key, s)
				return
			}
			id.Seq = last.Seq + 1
		} else if id.Ms > last.Ms {
			id.Seq = 0
		} else {
			c.Err("ERR The ID specified in XADD is equal or smaller than the target stream top item")
			c.cleanupEmptyStream(key, s)
			return
		}
	default:
		if id.Cmp(last) <= 0 {
			c.Err("ERR The ID specified in XADD is equal or smaller than the target stream top item")
			c.cleanupEmptyStream(key, s)
			return
		}
	}
	s.Append(id, fields) // copies the bytes into the stream's node
	c.Dirty(1)
	// The ID's bytes serve both the reply and the propagated XADD, which
	// names the ID so that a replica or the AOF makes the same one.
	idb := id.AppendTo(make([]byte, 0, ds.StreamIDMaxLen))
	prop := make([][]byte, 3, 3+len(fields))
	prop[0], prop[1], prop[2] = []byte("XADD"), c.Args[1], idb
	prop = append(prop, fields...)
	c.Rewrite(prop...)
	// XADD has no NotifyClass (see addCommand): it fires its events here,
	// "xadd" and then "xtrim" when the trim removed entries, as Redis does.
	c.server.notify(config.NotifyStream, "xadd", key, c.DB.Idx)
	if trim.set {
		trimmed := applyTrim(s, &trim) > 0
		if trimmed {
			c.Dirty(1)
			c.server.notify(config.NotifyStream, "xtrim", key, c.DB.Idx)
		}
		// A KEEPREF trim is always sent, as before 8.2; a DELREF or ACKED
		// one only when it removed entries (otherwise it was a no-op).
		if trimmed || trim.del == ds.KeepRef {
			c.propagateTrim(key, s, &trim)
		}
	}
	c.W.WriteBulk(idb)
}

func (c *Ctx) cleanupEmptyStream(key string, s *ds.Stream) {
	if s.Len() == 0 && s.EntriesAdded == 0 && len(s.Groups) == 0 {
		c.DB.Delete(key)
	}
}

func cmdXLen(c *Ctx) {
	s, ok := c.getStream(c.Arg(1))
	if !ok {
		return
	}
	if s == nil {
		c.W.WriteInt(0)
		return
	}
	c.W.WriteInt(int64(s.Len()))
}

func xrangeGeneric(c *Ctx, rev bool) {
	startArg, endArg := c.Args[2], c.Args[3]
	if rev {
		startArg, endArg = endArg, startArg
	}
	start, ok := c.parseRangeID(startArg, true)
	if !ok {
		return
	}
	end, ok := c.parseRangeID(endArg, false)
	if !ok {
		return
	}
	count := int64(-1)
	for i := 4; i < len(c.Args); i++ {
		if c.Is(i, "count") && i+1 < len(c.Args) {
			n, ok := c.Int(i + 1)
			if !ok {
				return
			}
			if n < 0 {
				n = 0
			}
			count = n
			i++
		} else {
			c.SyntaxErr()
			return
		}
	}
	s, ok := c.getStream(c.Arg(1))
	if !ok {
		return
	}
	if s == nil {
		c.W.WriteArrayLen(0)
		return
	}
	if count == 0 {
		c.W.WriteNullArray()
		return
	}
	ents := streamRange(s, start, end, count, rev)
	c.W.WriteArrayLen(len(ents))
	for i := range ents {
		writeEntry(c.W, &ents[i])
	}
}

// streamRange returns the entries of s with start <= ID <= end, oldest
// first or newest first with rev, at most count of them (count < 0: all).
// Their Fields point into s's nodes, so the reply must be written before the
// stream is written to again.
func streamRange(s *ds.Stream, start, end ds.StreamID, count int64, rev bool) []ds.StreamEntry {
	if count == 0 {
		return nil
	}
	var out []ds.StreamEntry
	s.Range(start, end, rev, func(id ds.StreamID, f ds.Fields) bool {
		out = append(out, ds.StreamEntry{ID: id, Fields: f})
		return count < 0 || int64(len(out)) < count
	})
	return out
}

func cmdXRange(c *Ctx)    { xrangeGeneric(c, false) }
func cmdXRevRange(c *Ctx) { xrangeGeneric(c, true) }

func cmdXDel(c *Ctx) {
	ids := make([]ds.StreamID, 0, len(c.Args)-2)
	for _, a := range c.Args[2:] {
		id, ok := c.parseID(a, 0)
		if !ok {
			return
		}
		ids = append(ids, id)
	}
	s, ok := c.getStream(c.Arg(1))
	if !ok {
		return
	}
	if s == nil {
		c.W.WriteInt(0)
		return
	}
	var n int64
	for _, id := range ids {
		if s.Delete(id) {
			n++
		}
	}
	c.Dirty(n)
	c.W.WriteInt(n)
}

func cmdXTrim(c *Ctx) {
	t, _, ok := c.parseAddOrTrim(false)
	if !ok {
		return
	}
	s, ok := c.getStream(c.Arg(1))
	if !ok {
		return
	}
	if s == nil {
		c.W.WriteInt(0)
		return
	}
	n := applyTrim(s, &t)
	if n > 0 {
		c.Dirty(n)
		c.propagateTrim(c.Arg(1), s, &t)
	}
	c.W.WriteInt(n)
}

func cmdXSetID(c *Ctx) {
	id, ok := c.parseID(c.Args[2], 0)
	if !ok {
		return
	}
	var entriesAdded int64 = -1
	var maxDel ds.StreamID
	maxDelSet := false
	for i := 3; i < len(c.Args); i++ {
		switch {
		case c.Is(i, "entriesadded") && i+1 < len(c.Args):
			n, ok := c.Int(i + 1)
			if !ok {
				return
			}
			if n < 0 {
				c.Err("ERR entries_added must be positive")
				return
			}
			entriesAdded = n
			i++
		case c.Is(i, "maxdeletedid") && i+1 < len(c.Args):
			d, ok := c.parseID(c.Args[i+1], 0)
			if !ok {
				return
			}
			if id.Cmp(d) < 0 {
				c.Err("ERR The ID specified in XSETID is smaller than the provided max_deleted_entry_id")
				return
			}
			maxDel, maxDelSet = d, true
			i++
		default:
			c.SyntaxErr()
			return
		}
	}
	s, ok := c.getStream(c.Arg(1))
	if !ok {
		return
	}
	if s == nil {
		c.Err(errNoSuchKey)
		return
	}
	if entriesAdded >= 0 && uint64(s.Len()) > uint64(entriesAdded) {
		c.Err("ERR The entries_added specified in XSETID is smaller than the target stream length")
		return
	}
	if s.Len() > 0 && id.Cmp(s.LastID) < 0 {
		c.Err("ERR The ID specified in XSETID is smaller than the target stream top item")
		return
	}
	s.LastID = id
	if entriesAdded >= 0 {
		s.EntriesAdded = uint64(entriesAdded)
	}
	if maxDelSet {
		s.MaxDeletedID = maxDel
	}
	c.Dirty(1)
	c.W.WriteOK()
}

// ---- XREAD / XREADGROUP ----

type xreadState struct {
	ids []ds.StreamID
}

// scanXReadOptions walks the XREAD/XREADGROUP options the way xreadGeneric
// does: COUNT n, BLOCK ms, CLAIM ms, GROUP group consumer and NOACK precede the
// STREAMS keyword, and option values are never taken for keywords. It
// returns the index of STREAMS (-1 when absent or the options are malformed)
// and the last BLOCK value, which is the one the handler honours.
func scanXReadOptions(args [][]byte) (streamsPos int, block []byte, hasBlock bool) {
	for i := 1; i < len(args); i++ {
		left := len(args) - i - 1
		switch opt := strings.ToLower(string(args[i])); {
		case (opt == "count" || opt == "block" || opt == "claim") && left >= 1:
			if opt == "block" {
				block, hasBlock = args[i+1], true
			}
			i++
		case opt == "streams" && left >= 1:
			return i, block, hasBlock
		case opt == "group" && left >= 2:
			i += 2
		case opt == "noack":
		default:
			return -1, block, hasBlock
		}
	}
	return -1, block, hasBlock
}

// XReadBlockArg returns the BLOCK value XREAD or XREADGROUP would use for
// args (command name first), if any.
func XReadBlockArg(args []string) (string, bool) {
	argv := make([][]byte, len(args))
	for i, a := range args {
		argv[i] = []byte(a)
	}
	_, block, ok := scanXReadOptions(argv)
	return string(block), ok
}

func xreadKeys(args [][]byte) ([]int, bool) {
	i, _, _ := scanXReadOptions(args)
	if i < 0 {
		return nil, false
	}
	rest := len(args) - i - 1
	if rest%2 != 0 {
		return nil, false
	}
	pos := make([]int, 0, rest/2)
	for j := 0; j < rest/2; j++ {
		pos = append(pos, i+1+j)
	}
	return pos, false
}

func cmdXRead(c *Ctx)      { xreadGeneric(c, false) }
func cmdXReadGroup(c *Ctx) { xreadGeneric(c, true) }

func xreadGeneric(c *Ctx, group bool) {
	count := int64(0)
	blockMs := int64(-1)
	noack := false
	minIdle := int64(-1) // CLAIM min-idle-time; -1 when absent
	var groupName, consumer string
	streamsPos := -1
	for i := 1; i < len(c.Args); i++ {
		left := len(c.Args) - i - 1
		switch {
		case c.Is(i, "claim") && left >= 1:
			if !group {
				c.Err("ERR The CLAIM option is only supported by XREADGROUP. You called XREAD instead.")
				return
			}
			n, ok := parseInt(c.Args[i+1])
			if !ok {
				c.Err("ERR min-idle-time is not an integer or out of range")
				return
			}
			if n < 0 {
				c.Err("ERR min-idle-time must be a positive integer")
				return
			}
			minIdle = n
			i++
		case c.Is(i, "count") && left >= 1:
			n, ok := c.Int(i + 1)
			if !ok {
				return
			}
			if n < 0 {
				n = 0
			}
			count = n
			i++
		case c.Is(i, "block") && left >= 1:
			n, ok := parseInt(c.Args[i+1])
			if !ok {
				c.Err("ERR timeout is not an integer or out of range")
				return
			}
			if n < 0 {
				c.Err(errNegTimeout)
				return
			}
			blockMs = n
			i++
		case c.Is(i, "streams") && left >= 1:
			streamsPos = i
			i = len(c.Args)
		case group && c.Is(i, "group") && left >= 2:
			groupName = c.Arg(i + 1)
			consumer = c.Arg(i + 2)
			i += 2
		case group && c.Is(i, "noack"):
			noack = true
		default:
			c.SyntaxErr()
			return
		}
	}
	if streamsPos < 0 {
		c.SyntaxErr()
		return
	}
	rest := len(c.Args) - streamsPos - 1
	name := "xread"
	if group {
		name = "xreadgroup"
	}
	if rest%2 != 0 {
		c.Err("ERR Unbalanced '" + name + "' list of streams: for each stream key an ID, '+', or '$' must be specified.")
		return
	}
	if group && groupName == "" {
		c.Err("ERR Missing GROUP option for XREADGROUP")
		return
	}
	n := rest / 2
	keys := argStrings(c.Args[streamsPos+1 : streamsPos+1+n])
	idArgs := c.Args[streamsPos+1+n:]

	// Resolve IDs once (so '$' keeps its meaning across blocking retries).
	st, _ := c.blockState.(*xreadState)
	var deadline int64
	if st == nil {
		st = &xreadState{ids: make([]ds.StreamID, n)}
		for j, a := range idArgs {
			as := string(a)
			s, ok := c.getStream(keys[j])
			if !ok {
				return
			}
			switch {
			case as == "$":
				if group {
					c.Err("ERR The $ ID is meaningless in the context of XREADGROUP: you want to read the history of this consumer by specifying a proper ID, or use the > ID to get new messages. The $ ID would just return an empty result set.")
					return
				}
				if s != nil {
					st.ids[j] = s.LastID
				}
			case as == ">":
				if !group {
					c.Err("ERR The > ID can be specified only when calling XREADGROUP using the GROUP <group> <consumer> option.")
					return
				}
				st.ids[j] = ds.MaxStreamID // marker
			case as == "+" && !group:
				if s != nil && s.Len() > 0 {
					last, _ := s.LastEntryID()
					prev, _ := last.Decr()
					st.ids[j] = prev
				} else if s != nil {
					st.ids[j] = s.LastID
				}
			default:
				id, ok := c.parseID(a, 0)
				if !ok {
					return
				}
				st.ids[j] = id
			}
			if group {
				if s == nil || s.Groups[groupName] == nil {
					c.Err("NOGROUP No such key '" + keys[j] + "' or consumer group '" + groupName + "' in XREADGROUP with GROUP option")
					return
				}
			}
		}
		if blockMs > 0 {
			deadline = c.NowMs() + blockMs
		}
		c.blockState = st
		c.blockDeadlineMs = deadline
	} else {
		deadline = c.blockDeadlineMs
	}

	type result struct {
		key  string
		ents []ds.StreamEntry
		nils []bool
		// meta holds each entry's idle time and delivery count when the
		// reply uses four-element entries (XREADGROUP CLAIM).
		meta [][2]int64
	}
	var results []result
	// minPel is the oldest delivery time of a pending entry still in its
	// stream across the streams read, for the CLAIM wake-up time.
	minPel := int64(math.MaxInt64)
	for j, key := range keys {
		s, ok := c.getStream(key)
		if !ok {
			return
		}
		if group && (s == nil || s.Groups[groupName] == nil) {
			c.Err("NOGROUP No such key '" + key + "' or consumer group '" + groupName + "' in XREADGROUP with GROUP option")
			return
		}
		if s == nil {
			continue
		}
		if !group {
			start, ok := st.ids[j].Incr()
			if !ok {
				continue
			}
			ents := streamRange(s, start, ds.MaxStreamID, nonZero(count), false)
			if len(ents) > 0 {
				results = append(results, result{key: key, ents: ents})
			}
			continue
		}
		g := s.Groups[groupName]
		now := c.NowMs()
		cons, _ := g.Consumer(consumer, now, true)
		cons.SeenTime = now
		history := st.ids[j] != ds.MaxStreamID
		claimable := false
		if minIdle >= 0 {
			if oldest, ok := oldestExistingPending(s, g); ok {
				minPel = min(minPel, oldest)
				claimable = uint64(now-oldest) >= uint64(minIdle)
			}
		}
		if history {
			// Like Redis, CLAIM is ignored once a stream is served from
			// history, for the streams after it as well.
			minIdle = -1
		} else {
			last, nonEmpty := s.LastEntryID()
			hasNew := nonEmpty && last.Cmp(g.LastID) > 0
			if !hasNew && !claimable {
				continue
			}
			var ents []ds.StreamEntry
			var meta [][2]int64
			lastAtStart := g.LastID
			dirty := false
			if minIdle >= 0 {
				ents, meta = c.claimIdlePending(s, g, cons, key, groupName, now, minIdle, count, lastAtStart)
				dirty = len(ents) > 0
			}
			var claims [][]byte
			if hasNew && (count == 0 || int64(len(ents)) < count) {
				start, _ := g.LastID.Incr()
				limit := int64(-1)
				if count > 0 {
					limit = count - int64(len(ents))
				}
				newEnts := streamRange(s, start, ds.MaxStreamID, limit, false)
				if len(newEnts) > 0 {
					cons.ActiveTime = now
					dirty = true
				}
				for _, e := range newEnts {
					if e.ID.Cmp(g.LastID) > 0 {
						if g.EntriesRead != ds.InvalidEntriesRead && !s.RangeHasTombstones(&e.ID, nil) {
							g.EntriesRead++
						} else if s.EntriesAdded > 0 {
							g.EntriesRead = s.EstimateDistance(e.ID)
						}
						g.LastID = e.ID
					}
					if !noack {
						if old, exists := g.PEL[e.ID]; exists {
							delete(old.Consumer.PEL, e.ID)
							old.Consumer = cons
							g.SetDelivery(old, now)
							old.DeliveryCount = 1
							cons.PEL[e.ID] = old
						} else {
							g.AddPending(&ds.PendingEntry{ID: e.ID, Consumer: cons, DeliveryTime: now, DeliveryCount: 1})
						}
						claims = append(claims, []byte(e.ID.String()))
					}
					ents = append(ents, e)
					if minIdle >= 0 {
						meta = append(meta, [2]int64{0, 0})
					}
				}
			}
			if dirty {
				c.Dirty(1)
			}
			for _, id := range claims {
				c.Rewrite([]byte("XCLAIM"), []byte(key), []byte(groupName), []byte(consumer), []byte("0"), id,
					[]byte("TIME"), formatInt(now), []byte("RETRYCOUNT"), []byte("1"), []byte("FORCE"),
					[]byte("JUSTID"), []byte("LASTID"), []byte(g.LastID.String()))
			}
			if hasNew {
				c.RewriteStrings("XGROUP", "SETID", key, groupName, g.LastID.String(), "ENTRIESREAD", strconv.FormatInt(g.EntriesRead, 10))
			}
			results = append(results, result{key: key, ents: ents, meta: meta})
			continue
		}
		// History of this consumer's PEL strictly after the given ID, like
		// Redis's xreadCommand (streamIncrID before the range).
		var ents []ds.StreamEntry
		var nils []bool
		from, more := st.ids[j].Incr()
		g.PendingRange(from, ds.MaxStreamID, func(pe *ds.PendingEntry) bool {
			if !more {
				return false
			}
			if pe.Consumer != cons {
				return true
			}
			if count > 0 && int64(len(ents)) >= count {
				return false
			}
			if e, ok := s.Get(pe.ID); ok {
				ents = append(ents, e)
				nils = append(nils, false)
			} else {
				ents = append(ents, ds.StreamEntry{ID: pe.ID})
				nils = append(nils, true)
			}
			pe.DeliveryCount++
			g.SetDelivery(pe, now)
			return true
		})
		results = append(results, result{key: key, ents: ents, nils: nils})
	}
	if len(results) == 0 {
		if blockMs >= 0 && c.canBlock {
			// XREADGROUP with explicit IDs never blocks.
			canBlockHere := true
			if group {
				for _, id := range st.ids {
					if id != ds.MaxStreamID {
						canBlockHere = false
					}
				}
			}
			if canBlockHere {
				c.Block(keys, deadline, nullArrayReply)
				if minIdle >= 0 {
					// Wake when the oldest pending entry becomes claimable.
					oldest := minPel
					if oldest == math.MaxInt64 {
						oldest = c.NowMs()
					}
					if oldest > math.MaxInt64-minIdle {
						c.blockWakeMs = math.MaxInt64 // no timer will fire that late
					} else {
						c.blockWakeMs = oldest + minIdle
					}
				}
				return
			}
		}
		c.W.WriteNullArray()
		return
	}
	if c.W.Proto >= 3 {
		c.W.WriteMapLen(len(results))
	} else {
		c.W.WriteArrayLen(len(results))
	}
	for _, r := range results {
		if c.W.Proto < 3 {
			c.W.WriteArrayLen(2)
		}
		c.W.WriteBulkString(r.key)
		c.W.WriteArrayLen(len(r.ents))
		for i := range r.ents {
			if r.nils != nil && r.nils[i] {
				c.W.WriteArrayLen(2)
				c.W.WriteBulkString(r.ents[i].ID.String())
				c.W.WriteNullArray()
				continue
			}
			if r.meta != nil {
				c.W.WriteArrayLen(4)
				c.W.WriteBulkString(r.ents[i].ID.String())
				writeFields(c.W, r.ents[i].Fields)
				c.W.WriteInt(r.meta[i][0])
				c.W.WriteInt(r.meta[i][1])
				continue
			}
			writeEntry(c.W, &r.ents[i])
		}
	}
}

// oldestExistingPending returns the oldest delivery time among g's pending
// entries whose stream entry still exists, as Redis's scan of pel_by_time
// does for XREADGROUP CLAIM. It costs O(log PEL) through the group's time
// index.
func oldestExistingPending(s *ds.Stream, g *ds.ConsumerGroup) (int64, bool) {
	pe, ok := g.OldestPending(s.Has)
	if !ok {
		return 0, false
	}
	return pe.DeliveryTime, true
}

// claimIdlePending is the claim phase of XREADGROUP CLAIM (Redis's
// streamReplyWithRange with min_idle_time): the pending entries of g idle for
// at least minIdle ms, oldest delivery first and at most count of them
// (0 = all) even when some are gone from the stream, move to cons with their
// delivery time set to now and delivery count raised. It returns the entries
// still in the stream with their idle time and the delivery count before the
// claim, and propagates each as an absolute XCLAIM with lastID as LASTID.
// It walks only the claimed entries, in the group's time index.
func (c *Ctx) claimIdlePending(s *ds.Stream, g *ds.ConsumerGroup, cons *ds.Consumer, key, group string, now, minIdle, count int64, lastID ds.StreamID) ([]ds.StreamEntry, [][2]int64) {
	eligible := g.TakeIdle(int(count), func(dt int64) bool { return uint64(now-dt) >= uint64(minIdle) })
	var ents []ds.StreamEntry
	var meta [][2]int64
	for _, pe := range eligible {
		e, ok := s.Get(pe.ID)
		if !ok {
			g.Requeue(pe)
			continue
		}
		ents = append(ents, e)
		meta = append(meta, [2]int64{now - pe.DeliveryTime, pe.DeliveryCount})
		delete(pe.Consumer.PEL, pe.ID)
		pe.Consumer = cons
		g.SetDelivery(pe, now)
		pe.DeliveryCount++
		cons.PEL[pe.ID] = pe
		cons.ActiveTime = now
		c.RewriteStrings("XCLAIM", key, group, cons.Name, "0", pe.ID.String(),
			"TIME", strconv.FormatInt(now, 10),
			"RETRYCOUNT", strconv.FormatInt(pe.DeliveryCount, 10),
			"FORCE", "JUSTID", "LASTID", lastID.String())
	}
	return ents, meta
}

func nonZero(n int64) int64 {
	if n == 0 {
		return -1
	}
	return n
}

// ---- consumer groups ----

func (c *Ctx) getGroup(key, group, cmd string) (*ds.Stream, *ds.ConsumerGroup, bool) {
	s, ok := c.getStream(key)
	if !ok {
		return nil, nil, false
	}
	if s == nil || s.Groups[group] == nil {
		c.Err("NOGROUP No such key '" + key + "' or consumer group '" + group + "'" + cmd)
		return nil, nil, false
	}
	return s, s.Groups[group], true
}

// errXGroupNoKey is Redis's reply when an XGROUP subcommand targets a
// missing key.
const errXGroupNoKey = "ERR The XGROUP subcommand requires the key to exist. Note that for CREATE you may want to use the MKSTREAM option to create an empty stream automatically."

// xgroupGroup looks up the stream and group for XGROUP SETID, CREATECONSUMER
// and DELCONSUMER, replying with xgroupCommand's own errors (which differ
// from the NOGROUP text other stream commands use).
func (c *Ctx) xgroupGroup(key, group string) (*ds.Stream, *ds.ConsumerGroup, bool) {
	s, ok := c.getStream(key)
	if !ok {
		return nil, nil, false
	}
	if s == nil {
		c.Err(errXGroupNoKey)
		return nil, nil, false
	}
	g := s.Groups[group]
	if g == nil {
		c.Err("NOGROUP No such consumer group '" + group + "' for key name '" + key + "'")
		return nil, nil, false
	}
	return s, g, true
}

func cmdXGroup(c *Ctx) {
	sub := strings.ToLower(c.Arg(1))
	if sub == "help" {
		c.writeHelp("XGROUP", []string{
			"CREATE <key> <groupname> <id|$> [option]", "    Create a new consumer group. Options are:",
			"    * MKSTREAM", "      Create the empty stream if it does not exist.",
			"    * ENTRIESREAD entries_read", "      Set the group's entries_read counter (internal use).",
			"CREATECONSUMER <key> <groupname> <consumer>", "    Create a new consumer in the specified group.",
			"DELCONSUMER <key> <groupname> <consumer>", "    Remove the specified consumer.",
			"DESTROY <key> <groupname>", "    Remove the specified group.",
			"SETID <key> <groupname> <id|$> [ENTRIESREAD entries_read]", "    Set the current group ID and entries_read counter.",
		})
		return
	}
	if len(c.Args) < 4 {
		c.WrongSubArgs()
		return
	}
	key, group := c.Arg(2), c.Arg(3)
	switch sub {
	case "create":
		if len(c.Args) < 5 {
			c.WrongSubArgs()
			return
		}
		mk := false
		var er int64 = ds.InvalidEntriesRead
		for i := 5; i < len(c.Args); i++ {
			switch {
			case c.Is(i, "mkstream"):
				mk = true
			case c.Is(i, "entriesread") && i+1 < len(c.Args):
				n, ok := c.Int(i + 1)
				if !ok {
					return
				}
				if n < 0 && n != ds.InvalidEntriesRead {
					c.Err("ERR value for ENTRIESREAD must be positive or -1")
					return
				}
				er = n
				i++
			default:
				c.SyntaxErr()
				return
			}
		}
		s, ok := c.getStream(key)
		if !ok {
			return
		}
		var id ds.StreamID
		if c.Arg(4) == "$" {
			if s != nil {
				id = s.LastID
			}
		} else {
			parsed, ok := c.parseID(c.Args[4], 0)
			if !ok {
				return
			}
			id = parsed
		}
		if s == nil {
			if !mk {
				c.Err(errXGroupNoKey)
				return
			}
			s = ds.NewStream()
			c.DB.Add(key, s)
		}
		if _, ok := s.CreateGroup(group, id, er); !ok {
			c.Err("BUSYGROUP Consumer Group name already exists")
			return
		}
		c.Dirty(1)
		c.W.WriteOK()
	case "setid":
		if len(c.Args) != 5 && len(c.Args) != 7 {
			c.WrongSubArgs()
			return
		}
		s, g, ok := c.xgroupGroup(key, group)
		if !ok {
			return
		}
		var id ds.StreamID
		if c.Arg(4) == "$" {
			id = s.LastID
		} else {
			parsed, ok := c.parseID(c.Args[4], 0)
			if !ok {
				return
			}
			id = parsed
		}
		var er int64 = ds.InvalidEntriesRead
		if len(c.Args) == 7 {
			if !c.Is(5, "entriesread") {
				c.SyntaxErr()
				return
			}
			n, ok := c.Int(6)
			if !ok {
				return
			}
			er = n
		}
		g.LastID = id
		g.EntriesRead = er
		c.Dirty(1)
		c.W.WriteOK()
	case "destroy":
		if len(c.Args) != 4 {
			c.WrongSubArgs()
			return
		}
		s, ok := c.getStream(key)
		if !ok {
			return
		}
		if s == nil {
			c.Err(errXGroupNoKey)
			return
		}
		if s.Groups[group] == nil {
			c.W.WriteInt(0)
			return
		}
		delete(s.Groups, group)
		c.Dirty(1)
		c.W.WriteInt(1)
	case "createconsumer":
		if len(c.Args) != 5 {
			c.WrongSubArgs()
			return
		}
		_, g, ok := c.xgroupGroup(key, group)
		if !ok {
			return
		}
		if _, created := g.Consumer(c.Arg(4), c.NowMs(), true); created {
			c.Dirty(1)
			c.W.WriteInt(1)
		} else {
			c.W.WriteInt(0)
		}
	case "delconsumer":
		if len(c.Args) != 5 {
			c.WrongSubArgs()
			return
		}
		_, g, ok := c.xgroupGroup(key, group)
		if !ok {
			return
		}
		cons, _ := g.Consumer(c.Arg(4), 0, false)
		if cons == nil {
			c.W.WriteInt(0)
			return
		}
		n := len(cons.PEL)
		for id := range cons.PEL {
			g.RemovePending(id)
		}
		delete(g.Consumers, cons.Name)
		c.Dirty(1)
		c.W.WriteInt(int64(n))
	default:
		c.UnknownSub()
	}
}

func cmdXAck(c *Ctx) {
	ids := make([]ds.StreamID, 0, len(c.Args)-3)
	for _, a := range c.Args[3:] {
		id, ok := c.parseID(a, 0)
		if !ok {
			return
		}
		ids = append(ids, id)
	}
	s, ok := c.getStream(c.Arg(1))
	if !ok {
		return
	}
	if s == nil || s.Groups[c.Arg(2)] == nil {
		c.W.WriteInt(0)
		return
	}
	g := s.Groups[c.Arg(2)]
	var n int64
	for _, id := range ids {
		if g.RemovePending(id) {
			n++
		}
	}
	c.Dirty(n)
	// xackCommand counts the acknowledgements but never signals the key.
	c.noSignal = true
	c.W.WriteInt(n)
}

func cmdXPending(c *Ctx) {
	key, group := c.Arg(1), c.Arg(2)
	extended := len(c.Args) > 3
	var minIdle int64
	var start, end ds.StreamID
	var count int64
	var consumer string
	if extended {
		i := 3
		if c.Is(i, "idle") {
			if i+1 >= len(c.Args) {
				c.SyntaxErr()
				return
			}
			n, ok := c.Int(i + 1)
			if !ok {
				return
			}
			minIdle = n
			i += 2
		}
		if len(c.Args)-i < 3 || len(c.Args)-i > 4 {
			c.SyntaxErr()
			return
		}
		var ok bool
		if start, ok = c.parseRangeID(c.Args[i], true); !ok {
			return
		}
		if end, ok = c.parseRangeID(c.Args[i+1], false); !ok {
			return
		}
		if count, ok = c.Int(i + 2); !ok {
			return
		}
		if count < 0 {
			count = 0
		}
		if len(c.Args)-i == 4 {
			consumer = c.Arg(i + 3)
		}
	}
	_, g, ok := c.getGroup(key, group, "")
	if !ok {
		return
	}
	now := c.NowMs()
	if !extended {
		ids := g.PendingIDs()
		c.W.WriteArrayLen(4)
		c.W.WriteInt(int64(len(ids)))
		if len(ids) == 0 {
			c.W.WriteNull()
			c.W.WriteNull()
			c.W.WriteNullArray()
			return
		}
		c.W.WriteBulkString(ids[0].String())
		c.W.WriteBulkString(ids[len(ids)-1].String())
		names := g.ConsumerNames()
		var active []string
		for _, n := range names {
			if len(g.Consumers[n].PEL) > 0 {
				active = append(active, n)
			}
		}
		c.W.WriteArrayLen(len(active))
		for _, n := range active {
			c.W.WriteArrayLen(2)
			c.W.WriteBulkString(n)
			c.W.WriteBulkString(strconv.Itoa(len(g.Consumers[n].PEL)))
		}
		return
	}
	var out []*ds.PendingEntry
	g.PendingRange(start, end, func(pe *ds.PendingEntry) bool {
		if int64(len(out)) >= count {
			return false
		}
		if consumer != "" && pe.Consumer.Name != consumer {
			return true
		}
		if minIdle > 0 && now-pe.DeliveryTime < minIdle {
			return true
		}
		out = append(out, pe)
		return true
	})
	c.W.WriteArrayLen(len(out))
	for _, pe := range out {
		c.W.WriteArrayLen(4)
		c.W.WriteBulkString(pe.ID.String())
		c.W.WriteBulkString(pe.Consumer.Name)
		c.W.WriteInt(now - pe.DeliveryTime)
		c.W.WriteInt(pe.DeliveryCount)
	}
}

// propagateClaim marks the command dirty and propagates one pending entry's
// new state as a forced, absolute XCLAIM. XCLAIM and XAUTOCLAIM decide what
// to claim from the local clock (min-idle-time), so replaying the original
// command on a replica or from the AOF could claim different entries. The
// replayed form has min-idle-time 0 and carries the delivery time and count.
// For an entry already deleted from the stream the replay removes it from
// the pending list, exactly as it did here.
func (c *Ctx) propagateClaim(key, group, consumer string, pe *ds.PendingEntry, lastID ds.StreamID) {
	c.Dirty(1)
	c.RewriteStrings("XCLAIM", key, group, consumer, "0", pe.ID.String(),
		"TIME", strconv.FormatInt(pe.DeliveryTime, 10),
		"RETRYCOUNT", strconv.FormatInt(pe.DeliveryCount, 10),
		"FORCE", "JUSTID", "LASTID", lastID.String())
}

func cmdXClaim(c *Ctx) {
	key, group, consumer := c.Arg(1), c.Arg(2), c.Arg(3)
	minIdle, ok := c.Int(4)
	if !ok {
		return
	}
	if minIdle < 0 {
		minIdle = 0
	}
	var ids []ds.StreamID
	i := 5
	for ; i < len(c.Args); i++ {
		id, _, auto, ok := ds.ParseStreamID(c.Arg(i), 0)
		if !ok || auto {
			break
		}
		ids = append(ids, id)
	}
	now := c.NowMs()
	deliveryTime := int64(-1)
	retry := int64(-1)
	force, justID := false, false
	var lastID ds.StreamID
	lastSet := false
	for ; i < len(c.Args); i++ {
		left := len(c.Args) - i - 1
		switch {
		case c.Is(i, "force"):
			force = true
		case c.Is(i, "justid"):
			justID = true
		case c.Is(i, "idle") && left >= 1:
			n, ok := c.Int(i + 1)
			if !ok {
				return
			}
			deliveryTime = now - n
			i++
		case c.Is(i, "time") && left >= 1:
			n, ok := c.Int(i + 1)
			if !ok {
				return
			}
			deliveryTime = n
			i++
		case c.Is(i, "retrycount") && left >= 1:
			n, ok := c.Int(i + 1)
			if !ok {
				return
			}
			retry = n
			i++
		case c.Is(i, "lastid") && left >= 1:
			id, ok := c.parseID(c.Args[i+1], 0)
			if !ok {
				return
			}
			lastID, lastSet = id, true
			i++
		default:
			c.Err("ERR Unrecognized XCLAIM option '" + c.Arg(i) + "'")
			return
		}
	}
	if deliveryTime != -1 {
		if deliveryTime > now {
			deliveryTime = now
		} else if deliveryTime < 0 {
			deliveryTime = 0
		}
	}
	s, g, ok := c.getGroup(key, group, "")
	if !ok {
		return
	}
	lastIDMoved := lastSet && lastID.Cmp(g.LastID) > 0
	if lastIDMoved {
		g.LastID = lastID
	}
	cons, created := g.Consumer(consumer, now, true)
	cons.SeenTime = now
	if created {
		c.Dirty(1)
		c.RewriteStrings("XGROUP", "CREATECONSUMER", key, group, consumer)
	}
	var claimed []ds.StreamEntry
	var claimedIDs []ds.StreamID
	for _, id := range ids {
		pe := g.PEL[id]
		entry, exists := s.Get(id)
		if pe == nil && force && exists {
			pe = &ds.PendingEntry{ID: id, Consumer: cons, DeliveryTime: now}
			g.AddPending(pe)
		}
		if pe == nil {
			continue
		}
		if !exists {
			// The entry was deleted from the stream: drop it from the PEL and
			// let the replica do the same by replaying a forced claim.
			c.propagateClaim(key, group, consumer, pe, g.LastID)
			g.RemovePending(id)
			lastIDMoved = false
			continue
		}
		if minIdle > 0 && now-pe.DeliveryTime < minIdle {
			continue
		}
		if pe.Consumer != cons {
			delete(pe.Consumer.PEL, id)
			pe.Consumer = cons
			cons.PEL[id] = pe
		}
		if deliveryTime != -1 {
			g.SetDelivery(pe, deliveryTime)
		} else {
			g.SetDelivery(pe, now)
		}
		if retry != -1 {
			pe.DeliveryCount = retry
		} else if !justID {
			pe.DeliveryCount++
		}
		cons.ActiveTime = now
		c.propagateClaim(key, group, consumer, pe, g.LastID)
		lastIDMoved = false
		claimedIDs = append(claimedIDs, id)
		claimed = append(claimed, entry)
	}
	if lastIDMoved {
		c.Dirty(1)
		c.RewriteStrings("XGROUP", "SETID", key, group, g.LastID.String(), "ENTRIESREAD", strconv.FormatInt(g.EntriesRead, 10))
	}
	c.NoPropagate() // only the effects above are propagated, never the command itself
	c.W.WriteArrayLen(len(claimedIDs))
	for k, id := range claimedIDs {
		if justID {
			c.W.WriteBulkString(id.String())
		} else {
			writeEntry(c.W, &claimed[k])
		}
	}
}

func cmdXAutoClaim(c *Ctx) {
	key, group, consumer := c.Arg(1), c.Arg(2), c.Arg(3)
	minIdle, ok := c.Int(4)
	if !ok {
		return
	}
	if minIdle < 0 {
		minIdle = 0
	}
	start, ok := c.parseRangeID(c.Args[5], true)
	if !ok {
		return
	}
	count := int64(100)
	justID := false
	for i := 6; i < len(c.Args); i++ {
		switch {
		case c.Is(i, "count") && i+1 < len(c.Args):
			n, ok := c.Int(i + 1)
			if !ok {
				return
			}
			if n < 1 || n > math.MaxInt64/10 {
				c.Err("ERR COUNT must be > 0")
				return
			}
			count = n
			i++
		case c.Is(i, "justid"):
			justID = true
		default:
			c.SyntaxErr()
			return
		}
	}
	s, g, ok := c.getGroup(key, group, "")
	if !ok {
		return
	}
	now := c.NowMs()
	cons, created := g.Consumer(consumer, now, true)
	cons.SeenTime = now
	if created {
		c.Dirty(1)
		c.RewriteStrings("XGROUP", "CREATECONSUMER", key, group, consumer)
	}
	var claimed []ds.StreamEntry
	var claimedIDs []ds.StreamID
	var deleted []ds.StreamID
	// Like Redis, the scan visits at most count*10 pending entries, and COUNT
	// bounds the reply: claimed and deleted entries both count towards it.
	// One extra candidate is collected so the next cursor is known.
	attempts := count * 10
	var candidates []ds.StreamID
	g.PendingRange(start, ds.MaxStreamID, func(pe *ds.PendingEntry) bool {
		candidates = append(candidates, pe.ID)
		return int64(len(candidates)) <= attempts
	})
	visited := 0
	for remaining := count; visited < len(candidates) && attempts > 0 && remaining > 0; visited++ {
		attempts--
		id := candidates[visited]
		pe := g.PEL[id]
		entry, exists := s.Get(id)
		if !exists {
			// The entry was deleted from the stream: drop it from the PEL and
			// let the replica do the same by replaying a forced claim.
			c.propagateClaim(key, group, consumer, pe, g.LastID)
			g.RemovePending(id)
			deleted = append(deleted, id)
			remaining--
			continue
		}
		if minIdle > 0 && now-pe.DeliveryTime < minIdle {
			continue
		}
		if pe.Consumer != cons {
			delete(pe.Consumer.PEL, id)
			pe.Consumer = cons
			cons.PEL[id] = pe
		}
		g.SetDelivery(pe, now)
		if !justID {
			pe.DeliveryCount++
		}
		cons.ActiveTime = now
		c.propagateClaim(key, group, consumer, pe, g.LastID)
		claimedIDs = append(claimedIDs, id)
		claimed = append(claimed, entry)
		remaining--
	}
	next := ds.StreamID{}
	if visited < len(candidates) {
		next = candidates[visited]
	}
	c.NoPropagate() // only the effects above are propagated, never the command itself
	c.W.WriteArrayLen(3)
	c.W.WriteBulkString(next.String())
	c.W.WriteArrayLen(len(claimedIDs))
	for k, id := range claimedIDs {
		if justID {
			c.W.WriteBulkString(id.String())
		} else {
			writeEntry(c.W, &claimed[k])
		}
	}
	c.W.WriteArrayLen(len(deleted))
	for _, id := range deleted {
		c.W.WriteBulkString(id.String())
	}
}

func cmdXInfo(c *Ctx) {
	sub := strings.ToLower(c.Arg(1))
	if sub == "help" {
		c.writeHelp("XINFO", []string{
			"CONSUMERS <key> <groupname>", "    Show consumers of <groupname>.",
			"GROUPS <key>", "    Show the stream consumer groups.",
			"STREAM <key> [FULL [COUNT <count>]", "    Show information about the stream.",
		})
		return
	}
	if len(c.Args) < 3 {
		c.WrongSubArgs()
		return
	}
	key := c.Arg(2)
	s, ok := c.getStream(key)
	if !ok {
		return
	}
	if s == nil {
		c.Err(errNoSuchKey)
		return
	}
	now := c.NowMs()
	switch sub {
	case "stream":
		full := len(c.Args) >= 4 && c.Is(3, "full")
		if len(c.Args) >= 4 && !full {
			c.SyntaxErr()
			return
		}
		if !full {
			c.W.WriteMapLen(10)
			c.W.WriteBulkString("length")
			c.W.WriteInt(int64(s.Len()))
			c.W.WriteBulkString("radix-tree-keys")
			c.W.WriteInt(int64((s.Len() + streamNodeEntries - 1) / streamNodeEntries))
			c.W.WriteBulkString("radix-tree-nodes")
			c.W.WriteInt(int64((s.Len()+streamNodeEntries-1)/streamNodeEntries + 1))
			c.W.WriteBulkString("last-generated-id")
			c.W.WriteBulkString(s.LastID.String())
			c.W.WriteBulkString("max-deleted-entry-id")
			c.W.WriteBulkString(s.MaxDeletedID.String())
			c.W.WriteBulkString("entries-added")
			c.W.WriteInt(int64(s.EntriesAdded))
			c.W.WriteBulkString("recorded-first-entry-id")
			c.W.WriteBulkString(s.FirstID().String())
			c.W.WriteBulkString("groups")
			c.W.WriteInt(int64(len(s.Groups)))
			c.W.WriteBulkString("first-entry")
			if e, ok := s.FirstEntry(); ok {
				writeEntry(c.W, &e)
			} else {
				c.W.WriteNull()
			}
			c.W.WriteBulkString("last-entry")
			if e, ok := s.LastEntry(); ok {
				writeEntry(c.W, &e)
			} else {
				c.W.WriteNull()
			}
			return
		}
		count := int64(10)
		if len(c.Args) == 6 && c.Is(4, "count") {
			n, ok := c.Int(5)
			if !ok {
				return
			}
			count = n
		}
		c.W.WriteMapLen(9)
		c.W.WriteBulkString("length")
		c.W.WriteInt(int64(s.Len()))
		c.W.WriteBulkString("radix-tree-keys")
		c.W.WriteInt(int64((s.Len() + streamNodeEntries - 1) / streamNodeEntries))
		c.W.WriteBulkString("radix-tree-nodes")
		c.W.WriteInt(int64((s.Len()+streamNodeEntries-1)/streamNodeEntries + 1))
		c.W.WriteBulkString("last-generated-id")
		c.W.WriteBulkString(s.LastID.String())
		c.W.WriteBulkString("max-deleted-entry-id")
		c.W.WriteBulkString(s.MaxDeletedID.String())
		c.W.WriteBulkString("entries-added")
		c.W.WriteInt(int64(s.EntriesAdded))
		c.W.WriteBulkString("recorded-first-entry-id")
		c.W.WriteBulkString(s.FirstID().String())
		c.W.WriteBulkString("entries")
		ents := streamRange(s, ds.StreamID{}, ds.MaxStreamID, nonZero(count), false)
		c.W.WriteArrayLen(len(ents))
		for i := range ents {
			writeEntry(c.W, &ents[i])
		}
		c.W.WriteBulkString("groups")
		names := s.GroupNames()
		c.W.WriteArrayLen(len(names))
		for _, n := range names {
			g := s.Groups[n]
			c.W.WriteMapLen(7)
			c.W.WriteBulkString("name")
			c.W.WriteBulkString(n)
			c.W.WriteBulkString("last-delivered-id")
			c.W.WriteBulkString(g.LastID.String())
			c.W.WriteBulkString("entries-read")
			writeEntriesRead(c.W, g.EntriesRead)
			c.W.WriteBulkString("lag")
			if lag, ok := s.Lag(g); ok {
				c.W.WriteInt(lag)
			} else {
				c.W.WriteNull()
			}
			c.W.WriteBulkString("pel-count")
			c.W.WriteInt(int64(len(g.PEL)))
			c.W.WriteBulkString("pending")
			var pes []*ds.PendingEntry
			g.PendingRange(ds.StreamID{}, ds.MaxStreamID, func(pe *ds.PendingEntry) bool {
				if count > 0 && int64(len(pes)) >= count {
					return false
				}
				pes = append(pes, pe)
				return true
			})
			c.W.WriteArrayLen(len(pes))
			for _, pe := range pes {
				c.W.WriteArrayLen(4)
				c.W.WriteBulkString(pe.ID.String())
				c.W.WriteBulkString(pe.Consumer.Name)
				c.W.WriteInt(pe.DeliveryTime)
				c.W.WriteInt(pe.DeliveryCount)
			}
			c.W.WriteBulkString("consumers")
			cn := g.ConsumerNames()
			c.W.WriteArrayLen(len(cn))
			for _, name := range cn {
				cons := g.Consumers[name]
				c.W.WriteMapLen(5)
				c.W.WriteBulkString("name")
				c.W.WriteBulkString(name)
				c.W.WriteBulkString("seen-time")
				c.W.WriteInt(cons.SeenTime)
				c.W.WriteBulkString("active-time")
				c.W.WriteInt(cons.ActiveTime)
				c.W.WriteBulkString("pel-count")
				c.W.WriteInt(int64(len(cons.PEL)))
				c.W.WriteBulkString("pending")
				var cp []*ds.PendingEntry
				g.PendingRange(ds.StreamID{}, ds.MaxStreamID, func(pe *ds.PendingEntry) bool {
					if pe.Consumer == cons {
						cp = append(cp, pe)
					}
					return count <= 0 || int64(len(cp)) < count
				})
				c.W.WriteArrayLen(len(cp))
				for _, pe := range cp {
					c.W.WriteArrayLen(3)
					c.W.WriteBulkString(pe.ID.String())
					c.W.WriteInt(pe.DeliveryTime)
					c.W.WriteInt(pe.DeliveryCount)
				}
			}
		}
	case "groups":
		if len(c.Args) != 3 {
			c.WrongSubArgs()
			return
		}
		names := s.GroupNames()
		c.W.WriteArrayLen(len(names))
		for _, n := range names {
			g := s.Groups[n]
			c.W.WriteMapLen(6)
			c.W.WriteBulkString("name")
			c.W.WriteBulkString(n)
			c.W.WriteBulkString("consumers")
			c.W.WriteInt(int64(len(g.Consumers)))
			c.W.WriteBulkString("pending")
			c.W.WriteInt(int64(len(g.PEL)))
			c.W.WriteBulkString("last-delivered-id")
			c.W.WriteBulkString(g.LastID.String())
			c.W.WriteBulkString("entries-read")
			writeEntriesRead(c.W, g.EntriesRead)
			c.W.WriteBulkString("lag")
			if lag, ok := s.Lag(g); ok {
				c.W.WriteInt(lag)
			} else {
				c.W.WriteNull()
			}
		}
	case "consumers":
		if len(c.Args) != 4 {
			c.WrongSubArgs()
			return
		}
		g := s.Groups[c.Arg(3)]
		if g == nil {
			c.Err("NOGROUP No such consumer group '" + c.Arg(3) + "' for key name '" + key + "'")
			return
		}
		cn := g.ConsumerNames()
		c.W.WriteArrayLen(len(cn))
		for _, name := range cn {
			cons := g.Consumers[name]
			c.W.WriteMapLen(4)
			c.W.WriteBulkString("name")
			c.W.WriteBulkString(name)
			c.W.WriteBulkString("pending")
			c.W.WriteInt(int64(len(cons.PEL)))
			c.W.WriteBulkString("idle")
			c.W.WriteInt(now - cons.SeenTime)
			c.W.WriteBulkString("inactive")
			if cons.ActiveTime >= 0 {
				c.W.WriteInt(now - cons.ActiveTime)
			} else {
				c.W.WriteInt(-1)
			}
		}
	default:
		c.UnknownSub()
	}
}

func writeEntriesRead(w *resp.Writer, n int64) {
	if n == ds.InvalidEntriesRead {
		w.WriteNull()
	} else {
		w.WriteInt(n)
	}
}
