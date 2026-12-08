// Client-side caching, as Redis's tracking.c: CLIENT TRACKING state, the
// table of keys each tracking client may have cached, the BCAST prefix
// table, and the invalidation messages sent when a tracked key changes.
//
// Concurrency. Commands run in parallel, so the tracking table is split like
// the keyspace: the entry for a key lives in the tracking shard with the
// keyspace shard's index, under its own mutex. A read remembers its keys
// while it still holds its keyspace shard locks and a write invalidates its
// keys while it holds its write locks, so for any key "the read saw the old
// value" and "the write found the reader in the table" are ordered by that
// key's shard lock, as Redis's single thread orders them.
//
// Cost when nobody tracks. A read checks one field of its own client
// (Client.trackOn, owned by the client's goroutine); a write that changed
// data loads one atomic (tracker.active), which stays zero while no key is
// tracked and no BCAST prefix is registered. Nothing else on the command
// path touches tracking state.
//
// Order of an invalidation and the reply it is about. An invalidation sent
// to a client's own connection (RESP3, no REDIRECT) must not overtake a
// reply that carried the old value and still sits in the client's reply
// buffer, or the client would cache that value after dropping it. Each
// remembering read therefore bumps the client's gen counter before it adds
// itself to the table, and each flush of the client's replies records the
// gen it covered (flushed). A writer that finds gen ahead of flushed parks
// the message in the client's pending list instead of queueing it for the
// push goroutine; the client writes its pending messages after its buffered
// replies at its next command boundary or flush. Messages for the writer's
// own connection are always parked, so they follow the writer's reply (and,
// in MULTI/EXEC or a script, the whole EXEC or script reply), as Redis's
// tracking_pending_keys does. A redirected message goes to another
// connection, where no such order exists, and is queued at once.

package server

import (
	"bytes"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// Tracking mode bits, as Redis's CLIENT_TRACKING_* flags. A client keeps
// them twice: Client.trackMode for its own goroutine and
// clientTracking.flags for the writers on other goroutines.
const (
	trackOn          uint32 = 1 << iota // CLIENT TRACKING ON
	trackBcast                          // BCAST: prefixes instead of the key table
	trackOptin                          // OPTIN: remember keys only after CLIENT CACHING YES
	trackOptout                         // OPTOUT: remember keys unless CLIENT CACHING NO
	trackNoloop                         // NOLOOP: no invalidations for the client's own writes
	trackBrokenRedir                    // the REDIRECT client is gone
)

// invalidateChannel is the Pub/Sub channel RESP2 redirect clients receive
// invalidations on.
const invalidateChannel = "__redis__:invalidate"

var (
	// pushInvalidate starts a RESP3 invalidation push; the keys array or
	// a null follows.
	pushInvalidate = []byte(">2\r\n$10\r\ninvalidate\r\n")
	// pushRedirBroken starts the RESP3 push telling a tracking client its
	// REDIRECT client is gone; the redirect ID follows as an integer.
	pushRedirBroken = []byte(">2\r\n$21\r\ntracking-redir-broken\r\n:")
	// messageInvalidate starts the RESP2 Pub/Sub message a redirect client
	// subscribed to anything receives; the keys array or a null follows.
	messageInvalidate = []byte("*3\r\n$7\r\nmessage\r\n$20\r\n" + invalidateChannel + "\r\n")
	// nullResp2 and nullResp3 are the "every key" payloads FLUSHALL and
	// FLUSHDB send, in the tracking client's protocol as Redis does.
	nullResp2 = []byte("$-1\r\n")
	nullResp3 = []byte("_\r\n")
	// bClient is the CLIENT command name, which keeps CLIENT CACHING's
	// effect for the command after it.
	bClient = []byte("client")
)

// clientTracking is the part of a client's tracking state that writers on
// other goroutines read or change. The zero value is ready to use.
type clientTracking struct {
	// flags are the trackOn... bits; redirect is the REDIRECT client ID
	// (0 for none).
	flags    atomic.Uint32
	redirect atomic.Int64
	// gen counts remembering reads; it is bumped before the reader enters
	// the table, so a writer that finds the reader there sees the bump.
	gen atomic.Uint64

	mu sync.Mutex // guards flushed and pending
	// flushed is the gen value every reply written so far covers.
	flushed uint64
	// pending holds encoded messages to write after the client's buffered
	// replies; hasPending is len(pending) > 0, read without mu.
	pending    [][]byte
	hasPending atomic.Bool
}

// trackShard is one shard of the tracking table: key name -> IDs of the
// clients that may have cached it. Keys are not per database, as in Redis.
type trackShard struct {
	mu   sync.Mutex
	keys map[string]map[int64]struct{}
	_    [40]byte // keep neighbouring shards' mutexes off one cache line
}

// tracker is the server's client-side caching state.
type tracker struct {
	// active is the number of tracked keys plus registered BCAST prefixes.
	// A write that changed data reads only this while it is zero.
	active atomic.Int64
	// clients, keys and items are INFO's tracking_clients,
	// tracking_total_keys and tracking_total_items.
	clients atomic.Int64
	keys    atomic.Int64
	items   atomic.Int64

	shards []trackShard
	// byID maps the ID of every client with tracking on to the client.
	byID sync.Map

	mu sync.RWMutex // guards prefixes
	// prefixes maps a BCAST prefix to the clients registered for it.
	prefixes map[string]map[*Client]struct{}

	limitMu sync.Mutex // one tracking-table-max-keys eviction at a time
	// limitRuns counts consecutive evictions that ended still over the
	// limit; each one tries harder (Redis's timeout_counter).
	limitRuns int
}

// newTracker returns an empty tracking table with n shards, n being the
// keyspace's shard count.
func newTracker(n int) *tracker {
	t := &tracker{shards: make([]trackShard, n), prefixes: map[string]map[*Client]struct{}{}}
	for i := range t.shards {
		t.shards[i].keys = map[string]map[int64]struct{}{}
	}
	return t
}

// client returns the tracking client with the given ID, or nil.
func (t *tracker) client(id int64) *Client {
	if v, ok := t.byID.Load(id); ok {
		return v.(*Client)
	}
	return nil
}

// prefixCount returns INFO's tracking_total_prefixes.
func (t *tracker) prefixCount() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.prefixes)
}

// take removes key from shard i of the table and returns the IDs that
// tracked it, or nil.
func (t *tracker) take(i int, key string) map[int64]struct{} {
	sh := &t.shards[i]
	sh.mu.Lock()
	ids := sh.keys[key]
	if ids != nil {
		delete(sh.keys, key)
		t.dropped(1, len(ids))
	}
	sh.mu.Unlock()
	return ids
}

// dropped updates the counters for keys keys and items items leaving the
// table.
func (t *tracker) dropped(keys, items int) {
	t.keys.Add(-int64(keys))
	t.active.Add(-int64(keys))
	t.items.Add(-int64(items))
}

// trackingEnabled reports whether client-side caching is on for c (CLIENT
// TRACKING ON). Owner goroutine only.
func (c *Client) trackingEnabled() bool { return c.trackMode&trackOn != 0 }

// trackOwner returns the client a command's tracking applies to: the
// calling client for a script's internal client, c otherwise.
func trackOwner(c *Client) *Client {
	if c != nil && c.scriptOwner != nil {
		return c.scriptOwner
	}
	return c
}

// ---- reads ----

// trackRead remembers the keys of a read-only command for its client's
// cache, as Redis's trackingRememberKeys. The caller checked
// ctx.client.trackOn and still holds the command's shard locks.
func (s *Server) trackRead(ctx *Ctx) {
	c := trackOwner(ctx.client)
	mode := c.trackMode
	if mode&trackBcast != 0 || ctx.Cmd.noTrack || len(ctx.keys) == 0 {
		return
	}
	if (mode&trackOptin != 0 && !c.trackCaching) || (mode&trackOptout != 0 && c.trackCaching) {
		return
	}
	t := s.tracking
	// Before the table entries: see clientTracking.gen.
	c.trk.gen.Add(1)
	added := false
	for _, k := range ctx.keys {
		sh := &t.shards[s.keyspace.ShardOf(k)]
		sh.mu.Lock()
		ids := sh.keys[k]
		if ids == nil {
			ids = make(map[int64]struct{}, 1)
			sh.keys[k] = ids
			t.keys.Add(1)
			t.active.Add(1)
			added = true
		}
		if _, ok := ids[c.id]; !ok {
			ids[c.id] = struct{}{}
			t.items.Add(1)
		}
		sh.mu.Unlock()
	}
	if added {
		if max := s.cfg.TrackingTableMaxKeys.Load(); max > 0 && t.keys.Load() > max {
			s.trackLimit()
		}
	}
}

// ---- writes ----

// trackWrite invalidates the keys a write command changed. The caller saw
// tracker.active non-zero and holds the command's write locks.
func (s *Server) trackWrite(ctx *Ctx) {
	keys := ctx.keys
	switch ctx.Cmd.trackWrites {
	case trackWritesFirst:
		keys = keys[:1]
	case trackWritesLast:
		keys = keys[len(keys)-1:]
	}
	s.trackInvalidate(trackOwner(ctx.client), keys, true)
}

// trackInvalidateKey invalidates one key changed outside a command, by
// expiry or eviction (Redis's signalModifiedKey with no client).
func (s *Server) trackInvalidateKey(key string) {
	if s.tracking.active.Load() == 0 {
		return
	}
	s.trackInvalidate(nil, []string{key}, true)
}

// trackInvalidate tells the clients tracking keys that they changed, as
// Redis's trackingInvalidateKey: every client in a key's table entry (the
// entry is then dropped) and, when bcast is set, every BCAST client with a
// matching prefix. writer is the client whose command changed them, nil for
// expiry and eviction; NOLOOP clients get nothing about their own writes.
func (s *Server) trackInvalidate(writer *Client, keys []string, bcast bool) {
	t := s.tracking
	if bcast && len(keys) > 0 {
		s.trackBroadcast(writer, keys)
	}
	if t.keys.Load() == 0 {
		return
	}
	for _, k := range keys {
		ids := t.take(s.keyspace.ShardOf(k), k)
		if ids != nil {
			s.trackNotify(writer, k, ids)
		}
	}
}

// trackNotify sends the invalidation of key to the clients in ids that
// still track it in key mode.
func (s *Server) trackNotify(writer *Client, key string, ids map[int64]struct{}) {
	var body []byte
	for id := range ids {
		target := s.tracking.client(id)
		if target == nil {
			continue
		}
		f := target.trk.flags.Load()
		// A client that switched to BCAST since it read the key gets no
		// key-mode messages, as in Redis.
		if f&trackOn == 0 || f&trackBcast != 0 || (f&trackNoloop != 0 && target == writer) {
			continue
		}
		if body == nil {
			body = keysBody([]string{key})
		}
		s.trackSend(target, writer, body)
	}
}

// bcastHit is one BCAST client and the changed keys that match its
// prefixes.
type bcastHit struct {
	c    *Client
	keys []string
}

// trackBroadcast sends changed keys to the BCAST clients whose prefixes
// match them, one message per client with all of its keys. Redis gathers
// the keys of a whole event loop iteration; here a message covers one
// command (or one expired or evicted key).
func (s *Server) trackBroadcast(writer *Client, keys []string) {
	t := s.tracking
	var hits []bcastHit
	t.mu.RLock()
	for p, set := range t.prefixes {
		for _, k := range keys {
			if !strings.HasPrefix(k, p) {
				continue
			}
			for c := range set {
				if c == writer && c.trk.flags.Load()&trackNoloop != 0 {
					continue
				}
				hits = addBcastHit(hits, c, k)
			}
		}
	}
	t.mu.RUnlock()
	for _, h := range hits {
		s.trackSend(h.c, writer, keysBody(h.keys))
	}
}

// addBcastHit adds key to c's entry in hits once.
func addBcastHit(hits []bcastHit, c *Client, key string) []bcastHit {
	for i := range hits {
		if hits[i].c == c {
			for _, k := range hits[i].keys {
				if k == key {
					return hits
				}
			}
			hits[i].keys = append(hits[i].keys, key)
			return hits
		}
	}
	return append(hits, bcastHit{c: c, keys: []string{key}})
}

// keysBody encodes the keys array of an invalidation message.
func keysBody(keys []string) []byte {
	n := 16
	for _, k := range keys {
		n += len(k) + 16
	}
	b := make([]byte, 0, n)
	b = append(b, '*')
	b = strconv.AppendInt(b, int64(len(keys)), 10)
	b = append(b, '\r', '\n')
	for _, k := range keys {
		b = append(b, '$')
		b = strconv.AppendInt(b, int64(len(k)), 10)
		b = append(b, '\r', '\n')
		b = append(b, k...)
		b = append(b, '\r', '\n')
	}
	return b
}

// trackFlush handles FLUSHALL, FLUSHDB and a replica's full resync, as
// Redis's trackingInvalidateKeysOnFlush: every tracking client gets a null
// invalidation ("every key"), whatever its mode, and the table is emptied.
// writer is the flushing client, nil when the flush has none.
func (s *Server) trackFlush(writer *Client) {
	t := s.tracking
	if t.clients.Load() > 0 {
		t.byID.Range(func(_, v any) bool {
			c := v.(*Client)
			if c.trk.flags.Load()&trackOn == 0 {
				return true
			}
			body := nullResp2
			if c.respVer.Load() >= 3 {
				body = nullResp3
			}
			s.trackSend(c, writer, body)
			return true
		})
	}
	if t.keys.Load() == 0 {
		return
	}
	for i := range t.shards {
		sh := &t.shards[i]
		sh.mu.Lock()
		if n := len(sh.keys); n > 0 {
			items := 0
			for _, ids := range sh.keys {
				items += len(ids)
			}
			sh.keys = map[string]map[int64]struct{}{}
			t.dropped(n, items)
		}
		sh.mu.Unlock()
	}
}

// trackLimit evicts keys from the table while it holds more than
// tracking-table-max-keys, sending their invalidations as if they had
// changed (but not to BCAST clients), as Redis's trackingLimitUsedSlots: up
// to 100 keys a run, 100 more for every earlier run that ended still over
// the limit. Only one eviction runs at a time; a caller that finds one
// running leaves the work to it.
func (s *Server) trackLimit() {
	t := s.tracking
	if !t.limitMu.TryLock() {
		return
	}
	defer t.limitMu.Unlock()
	max := s.cfg.TrackingTableMaxKeys.Load()
	if max <= 0 || t.keys.Load() <= max {
		t.limitRuns = 0
		return
	}
	n := len(t.shards)
	i := rand.IntN(n)
	for effort := 100 * (t.limitRuns + 1); effort > 0; effort-- {
		key, ids := t.takeAny(&i)
		if ids == nil {
			break
		}
		s.trackNotify(nil, key, ids)
		if t.keys.Load() <= max {
			t.limitRuns = 0
			return
		}
	}
	t.limitRuns++
}

// takeAny removes one key from the first non-empty shard at or after *i
// (wrapping around), leaves *i at that shard, and returns the key and the
// IDs that tracked it; ids is nil when the table is empty. Go's map
// iteration order makes the key within the shard a random one.
func (t *tracker) takeAny(i *int) (string, map[int64]struct{}) {
	n := len(t.shards)
	for j := 0; j < n; j++ {
		idx := (*i + j) % n
		sh := &t.shards[idx]
		sh.mu.Lock()
		for k, ids := range sh.keys {
			delete(sh.keys, k)
			t.dropped(1, len(ids))
			sh.mu.Unlock()
			*i = idx
			return k, ids
		}
		sh.mu.Unlock()
	}
	return "", nil
}

// ---- delivery ----

// trackSend sends one invalidation (body is the keys array or a null) for
// the tracking client target, as Redis's sendTrackingMessage: to target
// itself over RESP3, or to its REDIRECT client, which gets a RESP3 push or,
// over RESP2 while it is subscribed to anything, a message on
// __redis__:invalidate. A RESP2 client without a redirect gets nothing. If
// the redirect client is gone, target is flagged and, over RESP3, told so
// with a tracking-redir-broken push.
func (s *Server) trackSend(target, writer *Client, body []byte) {
	dest := target
	redir := target.trk.redirect.Load()
	if redir != 0 {
		dest = s.clientByID(redir)
		if dest == nil {
			target.trk.flags.Or(trackBrokenRedir)
			if target.respVer.Load() >= 3 {
				msg := append([]byte(nil), pushRedirBroken...)
				msg = strconv.AppendInt(msg, redir, 10)
				msg = append(msg, '\r', '\n')
				s.trackDeliver(target, writer, msg)
			}
			return
		}
	}
	var head []byte
	switch {
	case dest.respVer.Load() >= 3:
		head = pushInvalidate
	case redir != 0 && dest.inPubSub():
		head = messageInvalidate
	default:
		return
	}
	msg := make([]byte, 0, len(head)+len(body))
	msg = append(append(msg, head...), body...)
	s.trackDeliver(dest, writer, msg)
}

// trackDeliver queues msg for dest, after dest's buffered replies when the
// order matters (see the file comment): when dest is the writer and has used
// tracking, or when dest tracks and has replies of remembering reads not yet
// flushed. Otherwise dest's push goroutine sends it.
func (s *Server) trackDeliver(dest, writer *Client, msg []byte) {
	// dest == writer means this goroutine runs dest's command, so reading
	// dest's own trackUsed is safe; only a client that has used tracking
	// drains parked messages.
	own := dest == writer && dest.trackUsed
	if own || dest.trk.flags.Load()&trackOn != 0 {
		o := &dest.trk
		o.mu.Lock()
		if own || o.gen.Load() != o.flushed {
			o.pending = append(o.pending, msg)
			o.hasPending.Store(true)
			o.mu.Unlock()
			return
		}
		o.mu.Unlock()
	}
	dest.startPush()
	lims := s.cfg.OutputLimits()
	dest.push(msg, &lims, s.unixTime.Load())
}

// clientByID returns the connected client with the given ID, or nil.
func (s *Server) clientByID(id int64) *Client {
	s.clientsMu.RLock()
	defer s.clientsMu.RUnlock()
	return s.clients[id]
}

// takePending returns and clears the client's parked invalidations, and
// records gen as flushed when flushed is true.
func (c *Client) takePending(gen uint64, flushed bool) [][]byte {
	o := &c.trk
	o.mu.Lock()
	if flushed {
		o.flushed = gen
	}
	p := o.pending
	o.pending = nil
	o.hasPending.Store(false)
	o.mu.Unlock()
	return p
}

// drainInvalidations appends the client's parked invalidations to its reply
// buffer, after the replies already there. Owner goroutine only, at a reply
// boundary.
func (c *Client) drainInvalidations() {
	if !c.trk.hasPending.Load() {
		return
	}
	for _, m := range c.takePending(0, false) {
		c.writer.WriteRaw(m)
	}
}

// flushTracked is flush for a client that has used tracking: it writes the
// buffered replies with the parked invalidations after them, then records
// that every remembering read so far is flushed, so writers may push to the
// client directly again. Invalidations parked meanwhile are written last.
func (c *Client) flushTracked() error {
	c.drainInvalidations()
	gen := c.trk.gen.Load()
	err := c.writer.Flush()
	if p := c.takePending(gen, true); len(p) > 0 {
		for _, m := range p {
			c.writer.WriteRaw(m)
		}
		err = c.writer.Flush()
	}
	return err
}

// trackAfterCommand runs after each command of a client that has used
// tracking, as Redis's resetClient and afterCommand: CLIENT CACHING lasts
// for one command (or one MULTI/EXEC), and the invalidations the command
// caused for this connection follow its reply.
func (s *Server) trackAfterCommand(c *Client, name []byte) {
	if c.trackCaching && c.multi == nil && !bytes.EqualFold(name, bClient) {
		c.trackCaching = false
	}
	c.drainInvalidations()
}

// ---- CLIENT TRACKING state ----

// trackEnable turns tracking on for c with the given REDIRECT ID (0 for
// none), mode bits (trackBcast, trackOptin, trackOptout, trackNoloop) and
// BCAST prefixes, as Redis's enableTracking. Owner goroutine only.
func (s *Server) trackEnable(c *Client, redirect int64, mode uint32, prefixes []string) {
	t := s.tracking
	if !c.trackingEnabled() {
		t.clients.Add(1)
	}
	m := trackOn | mode&(trackOptin|trackOptout|trackNoloop)
	c.trk.redirect.Store(redirect)
	if mode&trackBcast != 0 {
		m |= trackBcast
		if len(prefixes) == 0 {
			prefixes = []string{""}
		}
		t.mu.Lock()
		for _, p := range prefixes {
			set := t.prefixes[p]
			if set == nil {
				set = map[*Client]struct{}{}
				t.prefixes[p] = set
				t.active.Add(1)
			}
			if _, ok := set[c]; !ok {
				set[c] = struct{}{}
				c.trackPrefixes = append(c.trackPrefixes, p)
			}
		}
		t.mu.Unlock()
	}
	c.trackMode = m
	c.trackOn = true
	c.trackUsed = true
	c.trk.flags.Store(m)
	t.byID.Store(c.id, c)
}

// trackDisable turns tracking off for c, as Redis's disableTracking: its
// BCAST prefixes are dropped, while its key table entries stay until the
// keys change or are evicted (they are skipped then). It is called by CLIENT
// TRACKING OFF, RESET and when the client goes away.
func (s *Server) trackDisable(c *Client) {
	t := s.tracking
	if len(c.trackPrefixes) > 0 {
		t.mu.Lock()
		for _, p := range c.trackPrefixes {
			if set := t.prefixes[p]; set != nil {
				delete(set, c)
				if len(set) == 0 {
					delete(t.prefixes, p)
					t.active.Add(-1)
				}
			}
		}
		t.mu.Unlock()
		c.trackPrefixes = nil
	}
	if c.trackingEnabled() {
		t.clients.Add(-1)
		t.byID.Delete(c.id)
		c.trackMode = 0
		c.trackOn = false
		c.trackCaching = false
		c.trk.flags.Store(0)
	}
}

// trackRedirectShown is the redirect CLIENT LIST, CLIENT GETREDIR and
// CLIENT TRACKINGINFO show: the REDIRECT ID (0 for none) while tracking is
// on, -1 otherwise. Safe from any goroutine.
func (c *Client) trackRedirectShown() int64 {
	if c.trk.flags.Load()&trackOn == 0 {
		return -1
	}
	return c.trk.redirect.Load()
}

// ---- commands ----

// cmdClientTracking is CLIENT TRACKING ON|OFF [REDIRECT id] [PREFIX p ...]
// [BCAST] [OPTIN] [OPTOUT] [NOLOOP], parsed and checked in Redis's order.
func cmdClientTracking(c *Ctx) {
	s, cl := c.server, c.client
	var redir int64
	var mode uint32
	var prefixes []string
	for j := 3; j < len(c.Args); j++ {
		more := j < len(c.Args)-1
		switch {
		case c.Is(j, "redirect") && more:
			j++
			if redir != 0 {
				c.Err("ERR A client can only redirect to a single other client")
				return
			}
			id, ok := parseInt(c.Args[j])
			if !ok {
				c.Err(errNotInt)
				return
			}
			if s.clientByID(id) == nil {
				c.Err("ERR The client ID you want redirect to does not exist")
				return
			}
			redir = id
		case c.Is(j, "bcast"):
			mode |= trackBcast
		case c.Is(j, "optin"):
			mode |= trackOptin
		case c.Is(j, "optout"):
			mode |= trackOptout
		case c.Is(j, "noloop"):
			mode |= trackNoloop
		case c.Is(j, "prefix") && more:
			j++
			prefixes = append(prefixes, c.Arg(j))
		default:
			c.SyntaxErr()
			return
		}
	}
	switch {
	case c.Is(2, "on"):
		cur := cl.trackMode
		switch {
		case mode&trackBcast == 0 && len(prefixes) > 0:
			c.Err("ERR PREFIX option requires BCAST mode to be enabled")
		case cur&trackOn != 0 && (cur&trackBcast != 0) != (mode&trackBcast != 0):
			c.Err("ERR You can't switch BCAST mode on/off before disabling tracking for this client, and then re-enabling it with a different mode.")
		case mode&trackBcast != 0 && mode&(trackOptin|trackOptout) != 0:
			c.Err("ERR OPTIN and OPTOUT are not compatible with BCAST")
		case mode&trackOptin != 0 && mode&trackOptout != 0:
			c.Err("ERR You can't specify both OPTIN mode and OPTOUT mode")
		case (mode&trackOptin != 0 && cur&trackOptout != 0) || (mode&trackOptout != 0 && cur&trackOptin != 0):
			c.Err("ERR You can't switch OPTIN/OPTOUT mode before disabling tracking for this client, and then re-enabling it with a different mode.")
		default:
			if mode&trackBcast != 0 {
				if msg := prefixCollision(cl.trackPrefixes, prefixes); msg != "" {
					c.Err(msg)
					return
				}
			}
			s.trackEnable(cl, redir, mode, prefixes)
			c.W.WriteOK()
		}
	case c.Is(2, "off"):
		s.trackDisable(cl)
		c.W.WriteOK()
	default:
		c.SyntaxErr()
	}
}

// prefixCollision returns the error for BCAST prefixes that would both
// match some key, as Redis's checkPrefixCollisionsOrReply: a new prefix
// against the client's existing ones (in sorted order), then against the
// new prefixes after it; "" when there is none. Redis 8.4 sends an error
// and then +OK (enabling tracking anyway) when the clash is between two new
// prefixes other than the first; DistCache sends only the error.
func prefixCollision(existing, prefixes []string) string {
	old := append([]string(nil), existing...)
	sort.Strings(old)
	for i, p := range prefixes {
		for _, e := range old {
			if prefixesOverlap(e, p) {
				return "ERR Prefix '" + p + "' overlaps with an existing prefix '" + e + "'. Prefixes for a single client must not overlap."
			}
		}
		for _, q := range prefixes[i+1:] {
			if prefixesOverlap(p, q) {
				return "ERR Prefix '" + p + "' overlaps with another provided prefix '" + q + "'. Prefixes for a single client must not overlap."
			}
		}
	}
	return ""
}

// prefixesOverlap reports whether one of a and b is a prefix of the other.
func prefixesOverlap(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	return strings.HasPrefix(b, a)
}

// cmdClientCaching is CLIENT CACHING YES|NO.
func cmdClientCaching(c *Ctx) {
	cl := c.client
	mode := cl.trackMode
	if mode&trackOn == 0 {
		c.Err("ERR CLIENT CACHING can be called only when the client is in tracking mode with OPTIN or OPTOUT mode enabled")
		return
	}
	switch {
	case c.Is(2, "yes"):
		if mode&trackOptin == 0 {
			c.Err("ERR CLIENT CACHING YES is only valid when tracking is enabled in OPTIN mode.")
			return
		}
	case c.Is(2, "no"):
		if mode&trackOptout == 0 {
			c.Err("ERR CLIENT CACHING NO is only valid when tracking is enabled in OPTOUT mode.")
			return
		}
	default:
		c.SyntaxErr()
		return
	}
	cl.trackCaching = true
	c.W.WriteOK()
}

// cmdClientTrackingInfo is CLIENT TRACKINGINFO: the flags (a set), the
// redirect ID and the BCAST prefixes.
func cmdClientTrackingInfo(c *Ctx) {
	cl := c.client
	m := cl.trackMode
	flags := []string{"off"}
	if m&trackOn != 0 {
		flags[0] = "on"
	}
	if m&trackBcast != 0 {
		flags = append(flags, "bcast")
	}
	if m&trackOptin != 0 {
		flags = append(flags, "optin")
		if cl.trackCaching {
			flags = append(flags, "caching-yes")
		}
	}
	if m&trackOptout != 0 {
		flags = append(flags, "optout")
		if cl.trackCaching {
			flags = append(flags, "caching-no")
		}
	}
	if m&trackNoloop != 0 {
		flags = append(flags, "noloop")
	}
	if cl.trk.flags.Load()&trackBrokenRedir != 0 {
		flags = append(flags, "broken_redirect")
	}
	c.W.WriteMapLen(3)
	c.W.WriteBulkString("flags")
	c.W.WriteSetLen(len(flags))
	for _, f := range flags {
		c.W.WriteBulkString(f)
	}
	c.W.WriteBulkString("redirect")
	c.W.WriteInt(cl.trackRedirectShown())
	c.W.WriteBulkString("prefixes")
	prefixes := append([]string(nil), cl.trackPrefixes...)
	sort.Strings(prefixes)
	c.W.WriteStrings(prefixes)
}

// trackFlagString is the tracking part of CLIENT LIST's flags: t (tracking
// on), R (broken redirect) and B (BCAST). Safe from any goroutine.
func (c *Client) trackFlagString(b *strings.Builder) {
	f := c.trk.flags.Load()
	if f&trackOn != 0 {
		b.WriteByte('t')
	}
	if f&trackBrokenRedir != 0 {
		b.WriteByte('R')
	}
	if f&trackBcast != 0 {
		b.WriteByte('B')
	}
}
