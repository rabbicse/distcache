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
// Cost when nobody tracks. Per command, the client loop reads one plain
// field of its client (Client.trackUsed) once and reuses it for every
// tracking hook of the command and for the batch flush. A read-only command
// then tests its command flag and one plain client field (Client.trackOn,
// in the cache line of noTouch, which every command reads). A write that
// changed data loads one atomic (tracker.active), zero while no key is
// tracked and no BCAST prefix registered; only with BCAST prefixes does it
// take the prefix table's read lock (tracker.nprefixes is checked first).
// An expired or evicted key costs one atomic load on that path.
//
// Order of an invalidation and the replies around it. Redis appends pushes
// to the reply buffer between commands, so an invalidation always follows
// the reply that carried the old value and never lands inside a reply.
// Here replies are buffered per client and pushes have their own goroutine,
// so a client that has used tracking is "busy" from the start of each
// command to the flush that ends its batch (clientTracking.busy). Every
// push for a busy client (invalidations, BCAST messages, flush nulls,
// tracking-redir-broken, and Pub/Sub messages too) is parked in its pending
// list and written after its replies: after each command's reply (so an
// own write's invalidation follows that reply, or the whole EXEC or script
// reply, like tracking_pending_keys) and at the end of the batch. An idle
// client's parked messages are written by its push goroutine. Parked bytes
// count as queued output (omem, client-output-buffer-limit) until written.
// The push goroutine also never writes while the client's last socket write
// was a 64 KiB auto-flush that may have split a reply (resp.Writer
// MidReply), which also keeps pushes to non-tracking clients (a RESP3
// REDIRECT target, a subscriber) out of large replies.
//
// Known differences from Redis 8.4, all on the safe side for caches: a
// BCAST message covers the keys of one command, not of one event loop pass,
// and merges a client's prefixes into one message (Redis sends one per
// prefix); a multi-key write other than the store commands may invalidate a
// listed key it did not change (DEL of a missing key, the keys LMPOP did not
// pop); a blocking read-only command remembers its keys when it completes,
// not on its first, blocked run; when two new prefixes other than the
// first overlap, CLIENT TRACKING replies with the error only (Redis 8.4 also
// sends +OK and enables tracking); and a REDIRECT target that does not track
// itself may get the invalidation of its own write before or after that
// write's reply (Redis writes it before).

package server

import (
	"bytes"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/rabbicse/distcache/src/internal/config"
)

// Tracking mode bits, as Redis's CLIENT_TRACKING_* flags. A client keeps
// them twice: clientTracking.mode for its own goroutine and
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

// clientTracking is a client's tracking state: created when the client
// turns tracking on or first receives an invalidation, then kept for the
// client's life.
type clientTracking struct {
	// owner is the client. A script's internal client shares its caller's
	// state, so owner names the caller there.
	owner *Client
	// flags are the trackOn... bits and redirect the REDIRECT client ID
	// (0 for none), for other goroutines.
	flags    atomic.Uint32
	redirect atomic.Int64

	// mode and prefixes belong to the owner's goroutine: the trackOn...
	// bits and the BCAST prefixes in the order registered.
	mode     uint32
	prefixes []string

	// busy is set by the owner from the start of each command until the
	// flush that ends its batch; pushes arriving meanwhile are parked. It
	// is set without mu and cleared under mu once pending is empty.
	busy atomic.Bool
	mu   sync.Mutex // guards pending
	// pending holds encoded pushes to write after the owner's replies;
	// their bytes are counted in the owner's queued output.
	pending [][]byte
	// wake asks the push goroutine to write pending (capacity 1).
	wake chan struct{}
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
	// nprefixes is len(prefixes), read before taking mu (Redis checks
	// raxSize(PrefixTable) the same way).
	nprefixes atomic.Int64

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
func (t *tracker) prefixCount() int64 { return t.nprefixes.Load() }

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

// trackState returns c's tracking state, creating it on first use. A push
// goroutine that is already running is nudged so it starts watching the
// new state's wake channel. Safe from any goroutine.
func (c *Client) trackState() *clientTracking {
	if t := c.trk.Load(); t != nil {
		return t
	}
	t := &clientTracking{owner: c, wake: make(chan struct{}, 1)}
	if !c.trk.CompareAndSwap(nil, t) {
		return c.trk.Load()
	}
	c.pushMu.Lock()
	if c.pushCh != nil && !c.dead {
		select {
		case c.pushCh <- nil:
		default: // a full queue keeps the goroutine looping anyway
		}
	}
	c.pushMu.Unlock()
	return t
}

// trackMode returns c's tracking mode bits. Owner goroutine only.
func (c *Client) trackMode() uint32 {
	if t := c.trk.Load(); t != nil {
		return t.mode
	}
	return 0
}

// trackOwner returns the client a command's tracking applies to: the
// calling client for a script's internal client, c otherwise.
func trackOwner(c *Client) *Client {
	if c != nil {
		if t := c.trk.Load(); t != nil {
			return t.owner
		}
	}
	return c
}

// ---- reads ----

// trackRead remembers the keys of a read-only command for its client's
// cache, as Redis's trackingRememberKeys. The caller checked
// ctx.client.trackOn and still holds the command's shard locks.
func (s *Server) trackRead(ctx *Ctx) {
	c := trackOwner(ctx.client)
	mode := c.trackMode()
	if mode&trackBcast != 0 || ctx.Cmd.noTrack || len(ctx.keys) == 0 {
		return
	}
	if (mode&trackOptin != 0 && !c.trackCaching) || (mode&trackOptout != 0 && c.trackCaching) {
		return
	}
	t := s.tracking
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
		s.trackCheckLimit()
	}
}

// trackCheckLimit runs trackLimit when the table holds more keys than
// tracking-table-max-keys. Reads that add keys, the cron and CONFIG SET call
// it (Redis checks before every command and in its cron).
func (s *Server) trackCheckLimit() {
	if max := s.cfg.TrackingTableMaxKeys.Load(); max > 0 && s.tracking.keys.Load() > max {
		s.trackLimit()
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
	if bcast && len(keys) > 0 && t.nprefixes.Load() > 0 {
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
		f := target.trk.Load().flags.Load()
		// A client that switched to BCAST since it read the key gets no
		// key-mode messages, as in Redis.
		if f&trackOn == 0 || f&trackBcast != 0 || (f&trackNoloop != 0 && target == writer) {
			continue
		}
		if body == nil {
			body = keysBody([]string{key})
		}
		s.trackSend(target, body)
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
// the keys of a whole event loop iteration, one message per prefix; here a
// message covers one command (or one expired or evicted key) and all of the
// client's prefixes.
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
				if c == writer && c.trk.Load().flags.Load()&trackNoloop != 0 {
					continue
				}
				hits = addBcastHit(hits, c, k)
			}
		}
	}
	t.mu.RUnlock()
	for _, h := range hits {
		s.trackSend(h.c, keysBody(h.keys))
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

// trackFlush handles FLUSHALL, FLUSHDB, DEBUG RELOAD and a replica's full
// resync, as Redis's trackingInvalidateKeysOnFlush: every tracking client
// gets a null invalidation ("every key"), whatever its mode, and the table
// is emptied.
func (s *Server) trackFlush() {
	if s.quiet.Load() {
		return // a flush a debugging session will roll back
	}
	t := s.tracking
	if t.clients.Load() > 0 {
		t.byID.Range(func(_, v any) bool {
			c := v.(*Client)
			if c.trk.Load().flags.Load()&trackOn == 0 {
				return true
			}
			body := nullResp2
			if c.respVer.Load() >= 3 {
				body = nullResp3
			}
			s.trackSend(c, body)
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
func (s *Server) trackSend(target *Client, body []byte) {
	tt := target.trk.Load()
	dest := target
	redir := tt.redirect.Load()
	if redir != 0 {
		dest = s.clientByID(redir)
		if dest == nil {
			// Only while tracking is on with this redirect: disabling
			// clears the flag, as in Redis, and must not be undone by a
			// late writer. The CAS compares values only, so any re-enable
			// that lands between the redirect check and the CAS and leaves
			// the same mode bits (OFF then ON, or ON REDIRECT with another
			// client) can still get the flag (ABA); the effect is the R
			// flag and one tracking-redir-broken push until the next
			// change.
			for {
				f := tt.flags.Load()
				if f&trackOn == 0 || tt.redirect.Load() != redir ||
					tt.flags.CompareAndSwap(f, f|trackBrokenRedir) {
					break
				}
			}
			if target.respVer.Load() >= 3 {
				msg := append([]byte(nil), pushRedirBroken...)
				msg = strconv.AppendInt(msg, redir, 10)
				msg = append(msg, '\r', '\n')
				s.trackDeliver(target, msg)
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
	s.trackDeliver(dest, msg)
}

// trackDeliver parks msg for dest, counted as dest's queued output against
// its class's client-output-buffer-limit like any reply (a client over it
// is closed, as Redis does), and wakes dest's push goroutine unless dest is
// busy, in which case dest writes it after its replies. Writers never
// block on a slow client.
func (s *Server) trackDeliver(dest *Client, msg []byte) {
	dest.startPush()
	t := dest.trackState()
	lims := s.cfg.OutputLimits()
	if !dest.parkPush(t, msg, &lims, s.unixTime.Load()) {
		return
	}
	if !t.busy.Load() {
		select {
		case t.wake <- struct{}{}:
		default:
		}
	}
}

// parkPush counts msg as c's queued output and appends it to t.pending; it
// reports false when c is closed or went over its output limit (then it is
// closed).
func (c *Client) parkPush(t *clientTracking, msg []byte, lims *config.OutputLimits, now int64) bool {
	c.pushMu.Lock()
	defer c.pushMu.Unlock()
	if c.dead {
		return false
	}
	n := int64(len(msg))
	if c.pushAdd(n, lims[c.outputClass()], now) {
		c.pushDone(n)
		c.closePushLocked()
		c.s.closeForOutputLimit(c)
		return false
	}
	t.mu.Lock()
	t.pending = append(t.pending, msg)
	t.mu.Unlock()
	return true
}

// park appends msg, already counted as queued output, to pending if the
// owner is busy, and reports whether it did. The push goroutine calls it
// holding writeMu.
func (t *clientTracking) park(msg []byte) bool {
	if !t.busy.Load() {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.busy.Load() {
		return false
	}
	t.pending = append(t.pending, msg)
	return true
}

// takeIdle returns and clears pending unless the owner is busy.
func (t *clientTracking) takeIdle() [][]byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.busy.Load() {
		return nil
	}
	p := t.pending
	t.pending = nil
	return p
}

// clientByID returns the connected client with the given ID, or nil.
func (s *Server) clientByID(id int64) *Client {
	s.clientsMu.RLock()
	defer s.clientsMu.RUnlock()
	return s.clients[id]
}

// trackBusy marks the start of a command of a client that has used
// tracking: pushes are parked until the batch is flushed.
func (c *Client) trackBusy() { c.trk.Load().busy.Store(true) }

// drainPending appends the parked pushes to the reply buffer, after the
// replies already there. Owner goroutine only, at a reply boundary.
func (c *Client) drainPending(t *clientTracking) {
	t.mu.Lock()
	p := t.pending
	t.pending = nil
	t.mu.Unlock()
	for _, m := range p {
		c.writer.WriteRaw(m)
		c.pushDone(int64(len(m)))
	}
}

// flushTracked is flush for a client that has used tracking: it writes the
// buffered replies and the parked pushes after them, then ends the busy
// period once nothing is parked, so the push goroutine writes again.
func (c *Client) flushTracked() error {
	t := c.trk.Load()
	c.drainPending(t)
	err := c.writer.Flush()
	for {
		t.mu.Lock()
		if len(t.pending) == 0 {
			t.busy.Store(false)
			t.mu.Unlock()
			return err
		}
		t.mu.Unlock()
		c.drainPending(t)
		err = c.writer.Flush()
	}
}

// trackAfterCommand runs after each command of a client that has used
// tracking, as Redis's resetClient and afterCommand: CLIENT CACHING lasts
// for one command (or one MULTI/EXEC), and the pushes parked during the
// command follow its reply.
func (s *Server) trackAfterCommand(c *Client, name []byte) {
	if c.trackCaching && c.multi == nil && !bytes.EqualFold(name, bClient) {
		c.trackCaching = false
	}
	c.drainPending(c.trk.Load())
}

// ---- CLIENT TRACKING state ----

// trackEnable turns tracking on for c with the given REDIRECT ID (0 for
// none), mode bits (trackBcast, trackOptin, trackOptout, trackNoloop) and
// BCAST prefixes, as Redis's enableTracking. Owner goroutine only, inside a
// command.
func (s *Server) trackEnable(c *Client, redirect int64, mode uint32, prefixes []string) {
	tr := s.tracking
	t := c.trackState()
	if t.mode&trackOn == 0 {
		tr.clients.Add(1)
	}
	m := trackOn | mode&(trackOptin|trackOptout|trackNoloop)
	t.redirect.Store(redirect)
	if mode&trackBcast != 0 {
		m |= trackBcast
		if len(prefixes) == 0 {
			prefixes = []string{""}
		}
		tr.mu.Lock()
		for _, p := range prefixes {
			set := tr.prefixes[p]
			if set == nil {
				set = map[*Client]struct{}{}
				tr.prefixes[p] = set
				tr.nprefixes.Add(1)
				tr.active.Add(1)
			}
			if _, ok := set[c]; !ok {
				set[c] = struct{}{}
				t.prefixes = append(t.prefixes, p)
			}
		}
		tr.mu.Unlock()
	}
	t.mode = m
	c.trackOn = true
	// From the next command on, the client loop marks the client busy.
	c.trackUsed = true
	t.flags.Store(m)
	tr.byID.Store(c.id, c)
}

// trackDisable turns tracking off for c, as Redis's disableTracking: its
// BCAST prefixes are dropped, while its key table entries stay until the
// keys change or are evicted (they are skipped then). It is called by CLIENT
// TRACKING OFF, RESET and when the client goes away.
func (s *Server) trackDisable(c *Client) {
	t := c.trk.Load()
	if t == nil || t.owner != c {
		return
	}
	tr := s.tracking
	if len(t.prefixes) > 0 {
		tr.mu.Lock()
		for _, p := range t.prefixes {
			if set := tr.prefixes[p]; set != nil {
				delete(set, c)
				if len(set) == 0 {
					delete(tr.prefixes, p)
					tr.nprefixes.Add(-1)
					tr.active.Add(-1)
				}
			}
		}
		tr.mu.Unlock()
		t.prefixes = nil
	}
	if t.mode&trackOn != 0 {
		tr.clients.Add(-1)
		tr.byID.Delete(c.id)
		t.mode = 0
		c.trackOn = false
		c.trackCaching = false
		t.flags.Store(0)
	}
}

// trackRedirectShown is the redirect CLIENT LIST, CLIENT GETREDIR and
// CLIENT TRACKINGINFO show: the REDIRECT ID (0 for none) while tracking is
// on, -1 otherwise. Safe from any goroutine.
func (c *Client) trackRedirectShown() int64 {
	t := c.trk.Load()
	if t == nil || t.flags.Load()&trackOn == 0 {
		return -1
	}
	return t.redirect.Load()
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
		cur := cl.trackMode()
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
				var existing []string
				if t := cl.trk.Load(); t != nil {
					existing = t.prefixes
				}
				if msg := prefixCollision(existing, prefixes); msg != "" {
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
	mode := cl.trackMode()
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
	t := cl.trk.Load()
	var m uint32
	var prefixes []string
	if t != nil {
		m = t.mode
		prefixes = append(prefixes, t.prefixes...)
	}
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
	if t != nil && t.flags.Load()&trackBrokenRedir != 0 {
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
	sort.Strings(prefixes)
	c.W.WriteStrings(prefixes)
}

// trackFlagString is the tracking part of CLIENT LIST's flags: t (tracking
// on), R (broken redirect) and B (BCAST). Safe from any goroutine.
func (c *Client) trackFlagString(b *strings.Builder) {
	t := c.trk.Load()
	if t == nil {
		return
	}
	f := t.flags.Load()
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
