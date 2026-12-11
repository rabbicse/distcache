// Pub/Sub channels, patterns, shard channels and keyspace notifications.

package server

import (
	"sort"
	"strconv"
	"sync"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/ds"
	"github.com/rabbicse/distcache/src/internal/resp"
)

type pubsubHub struct {
	mu       sync.RWMutex
	channels map[string]map[*Client]struct{}
	patterns map[string]map[*Client]struct{}
	shard    map[string]map[*Client]struct{}
}

// newPubsubHub returns an empty subscription registry.
func newPubsubHub() *pubsubHub {
	return &pubsubHub{
		channels: map[string]map[*Client]struct{}{},
		patterns: map[string]map[*Client]struct{}{},
		shard:    map[string]map[*Client]struct{}{},
	}
}

// hubAdd adds c to the subscribers of name in m.
func hubAdd(m map[string]map[*Client]struct{}, name string, c *Client) {
	set := m[name]
	if set == nil {
		set = map[*Client]struct{}{}
		m[name] = set
	}
	set[c] = struct{}{}
}

// hubDel removes c from the subscribers of name in m, and name once it has
// none.
func hubDel(m map[string]map[*Client]struct{}, name string, c *Client) {
	if set := m[name]; set != nil {
		delete(set, c)
		if len(set) == 0 {
			delete(m, name)
		}
	}
}

// unsubscribeAll removes every channel, pattern and shard channel
// subscription of c, as when it disconnects.
func (h *pubsubHub) unsubscribeAll(c *Client) {
	if c.subCount.Load() == 0 {
		return
	}
	h.mu.Lock()
	for ch := range c.subs {
		hubDel(h.channels, ch, c)
	}
	for p := range c.psubs {
		hubDel(h.patterns, p, c)
	}
	for ch := range c.ssubs {
		hubDel(h.shard, ch, c)
	}
	h.mu.Unlock()
	c.subs, c.psubs, c.ssubs = nil, nil, nil
	c.subCount.Store(0)
	c.nsubs.Store(0)
	c.npsubs.Store(0)
	c.nssubs.Store(0)
}

// encodePush encodes parts as a push message (an array under RESP2) of
// bulk strings and returns a copy of the bytes.
func encodePush(proto int, parts ...[]byte) []byte {
	w := resp.NewWriter(nil, proto)
	w.WritePushLen(len(parts))
	for _, p := range parts {
		w.WriteBulk(p)
	}
	return append([]byte(nil), w.Bytes()...)
}

var (
	bMessage  = []byte("message")
	bPMessage = []byte("pmessage")
	bSMessage = []byte("smessage")
)

// publish delivers msg and returns the number of receivers. The output
// limits and the clock are read once per call, not once per receiver.
func (s *Server) publish(channel, msg []byte, sharded bool) int64 {
	h := s.pubsub
	h.mu.RLock()
	defer h.mu.RUnlock()
	var n int64
	var enc2, enc3 []byte
	var lims config.OutputLimits
	var now int64
	loaded := false
	deliver := func(c *Client, mk func(proto int) []byte, cache2, cache3 *[]byte) {
		if !loaded {
			lims, now, loaded = s.cfg.OutputLimits(), s.unixTime.Load(), true
		}
		if c.proto >= 3 {
			if *cache3 == nil {
				*cache3 = mk(3)
			}
			c.push(*cache3, &lims, now)
		} else {
			if *cache2 == nil {
				*cache2 = mk(2)
			}
			c.push(*cache2, &lims, now)
		}
		n++
	}
	if sharded {
		for c := range h.shard[string(channel)] {
			deliver(c, func(p int) []byte { return encodePush(p, bSMessage, channel, msg) }, &enc2, &enc3)
		}
		s.stats.pubsubMessages.Add(1)
		return n
	}
	for c := range h.channels[string(channel)] {
		deliver(c, func(p int) []byte { return encodePush(p, bMessage, channel, msg) }, &enc2, &enc3)
	}
	for pat, set := range h.patterns {
		if !ds.Match(pat, string(channel), false) {
			continue
		}
		var p2, p3 []byte
		pb := []byte(pat)
		for c := range set {
			deliver(c, func(p int) []byte { return encodePush(p, bPMessage, pb, channel, msg) }, &p2, &p3)
		}
	}
	s.stats.pubsubMessages.Add(1)
	return n
}

// notify emits keyspace notifications (notify-keyspace-events).
func (s *Server) notify(class int64, event, key string, db int) {
	if s.quiet.Load() {
		return // a write a debugging session will roll back
	}
	s.notifyNow(class, event, key, db)
}

// notifyNow is notify for an event of a change that really happened.
func (s *Server) notifyNow(class int64, event, key string, db int) {
	flags := s.cfg.NotifyFlags.Load()
	if flags&class == 0 || flags&(config.NotifyKeyspace|config.NotifyKeyevent) == 0 {
		return
	}
	dbs := strconv.Itoa(db)
	if flags&config.NotifyKeyspace != 0 {
		s.publish([]byte("__keyspace@"+dbs+"__:"+key), []byte(event), false)
	}
	if flags&config.NotifyKeyevent != 0 {
		s.publish([]byte("__keyevent@"+dbs+"__:"+event), []byte(key), false)
	}
}

// ---- commands ----

type subKind int

const (
	kindChannel subKind = iota
	kindPattern
	kindShard
)

// names returns the subscribe and unsubscribe command names of k, as they
// appear in replies.
func (k subKind) names() (sub, unsub string) {
	switch k {
	case kindPattern:
		return "psubscribe", "punsubscribe"
	case kindShard:
		return "ssubscribe", "sunsubscribe"
	}
	return "subscribe", "unsubscribe"
}

// subMap returns a pointer to c's subscription set of kind k.
func (c *Client) subMap(k subKind) *map[string]struct{} {
	switch k {
	case kindPattern:
		return &c.psubs
	case kindShard:
		return &c.ssubs
	}
	return &c.subs
}

// hubMap returns the hub's subscriber map of kind k.
func (h *pubsubHub) hubMap(k subKind) map[string]map[*Client]struct{} {
	switch k {
	case kindPattern:
		return h.patterns
	case kindShard:
		return h.shard
	}
	return h.channels
}

// updateSubCounts stores c's subscription counts in the atomics that
// CLIENT LIST and the hot path read.
func (c *Client) updateSubCounts() {
	c.nsubs.Store(int32(len(c.subs)))
	c.npsubs.Store(int32(len(c.psubs)))
	c.nssubs.Store(int32(len(c.ssubs)))
	c.subCount.Store(int32(len(c.subs) + len(c.psubs) + len(c.ssubs)))
}

// subscribe is SUBSCRIBE, PSUBSCRIBE and SSUBSCRIBE: it adds each named
// channel or pattern of kind and replies once per name.
func (c *Ctx) subscribe(kind subKind) {
	cl := c.client
	if cl == nil {
		c.Err("ERR This command is not allowed from script")
		return
	}
	cl.startPush()
	subName, _ := kind.names()
	h := c.server.pubsub
	m := cl.subMap(kind)
	if *m == nil {
		*m = map[string]struct{}{}
	}
	direct := c.W == cl.writer
	if direct {
		// Drain earlier pipelined replies without holding wmu, then hold
		// wmu across hub registration and the acks. The push goroutine
		// blocks on wmu meanwhile, so the acks precede every push and any
		// PUBLISH after the ack is delivered (registration is complete
		// before the ack can be read). Auto-flush is suppressed because it
		// would re-lock wmu through W.Mu.
		_ = c.W.Flush()
		cl.writeMu.Lock()
		c.W.SetLockedSection(true)
		defer func() {
			_ = c.W.FlushLocked()
			c.W.SetLockedSection(false)
			cl.writeMu.Unlock()
		}()
	}
	// Queued path (MULTI/script): the ack is buffered in another writer, so
	// it can trail a push. Pre-existing and minor.
	for _, a := range c.Args[1:] {
		name := string(a)
		if _, ok := (*m)[name]; !ok {
			(*m)[name] = struct{}{}
			h.mu.Lock()
			hubAdd(h.hubMap(kind), name, cl)
			h.mu.Unlock()
		}
		cl.updateSubCounts()
		c.W.WritePushLen(3)
		c.W.WriteBulkString(subName)
		c.W.WriteBulk(a)
		if kind == kindShard {
			c.W.WriteInt(int64(len(*m)))
		} else {
			c.W.WriteInt(int64(cl.nsubs.Load() + cl.npsubs.Load()))
		}
	}
}

// unsubscribe is UNSUBSCRIBE, PUNSUBSCRIBE and SUNSUBSCRIBE: it removes
// the named subscriptions of kind, or all of them without names, and
// replies once per name.
func (c *Ctx) unsubscribe(kind subKind) {
	cl := c.client
	if cl == nil {
		c.Err("ERR This command is not allowed from script")
		return
	}
	_, unsubName := kind.names()
	h := c.server.pubsub
	m := cl.subMap(kind)
	var names []string
	if len(c.Args) > 1 {
		for _, a := range c.Args[1:] {
			names = append(names, string(a))
		}
	} else {
		for n := range *m {
			names = append(names, n)
		}
		sort.Strings(names)
	}
	count := func() int64 {
		if kind == kindShard {
			return int64(len(*m))
		}
		return int64(len(cl.subs) + len(cl.psubs))
	}
	if len(names) == 0 {
		c.W.WritePushLen(3)
		c.W.WriteBulkString(unsubName)
		c.W.WriteNull()
		c.W.WriteInt(count())
		return
	}
	for _, n := range names {
		if _, ok := (*m)[n]; ok {
			delete(*m, n)
			h.mu.Lock()
			hubDel(h.hubMap(kind), n, cl)
			h.mu.Unlock()
		}
		cl.updateSubCounts()
		c.W.WritePushLen(3)
		c.W.WriteBulkString(unsubName)
		c.W.WriteBulkString(n)
		c.W.WriteInt(count())
	}
}

// cmdSubscribe is SUBSCRIBE channel ...
func cmdSubscribe(c *Ctx) { c.subscribe(kindChannel) }

// cmdPSubscribe is PSUBSCRIBE pattern ...
func cmdPSubscribe(c *Ctx) { c.subscribe(kindPattern) }

// cmdSSubscribe is SSUBSCRIBE shardchannel ...
func cmdSSubscribe(c *Ctx) { c.subscribe(kindShard) }

// cmdUnsubscribe is UNSUBSCRIBE [channel ...].
func cmdUnsubscribe(c *Ctx) { c.unsubscribe(kindChannel) }

// cmdPUnsubscribe is PUNSUBSCRIBE [pattern ...].
func cmdPUnsubscribe(c *Ctx) { c.unsubscribe(kindPattern) }

// cmdSUnsubscribe is SUNSUBSCRIBE [shardchannel ...].
func cmdSUnsubscribe(c *Ctx) { c.unsubscribe(kindShard) }

// cmdPublish is PUBLISH channel message: it delivers message to the
// channel's and matching patterns' subscribers, replies with how many
// received it, and propagates the command so replicas deliver it too.
func cmdPublish(c *Ctx) {
	c.W.WriteInt(c.server.publish(c.Args[1], c.Args[2], false))
	c.publishOut(false)
}

// publishOut sends a published message on: in cluster mode to the other
// nodes over the bus (which reaches the replicas too), otherwise through
// the replication stream to the replicas.
func (c *Ctx) publishOut(sharded bool) {
	if cl := c.server.cluster; cl != nil {
		cl.Publish(c.Args[1], c.Args[2], sharded)
		return
	}
	c.client.noteAckTarget(c.server.propagator.propagate([]propagatedCommand{{db: c.DB.Idx, args: c.Args}}, false))
}

// cmdSPublish is SPUBLISH shardchannel message: like PUBLISH, for the
// shard channel's subscribers only.
func cmdSPublish(c *Ctx) {
	c.W.WriteInt(c.server.publish(c.Args[1], c.Args[2], true))
	c.publishOut(true)
}

// cmdPubsub is PUBSUB CHANNELS, SHARDCHANNELS, NUMSUB, SHARDNUMSUB and
// NUMPAT.
func cmdPubsub(c *Ctx) {
	sub := string(lowerBytes(c.Args[1]))
	h := c.server.pubsub
	h.mu.RLock()
	defer h.mu.RUnlock()
	switch sub {
	case "channels", "shardchannels":
		if len(c.Args) > 3 {
			c.WrongSubArgs()
			return
		}
		src := h.channels
		if sub == "shardchannels" {
			src = h.shard
		}
		var out []string
		for ch := range src {
			if len(c.Args) == 3 && !ds.Match(c.Arg(2), ch, false) {
				continue
			}
			out = append(out, ch)
		}
		sort.Strings(out)
		c.W.WriteStrings(out)
	case "numsub", "shardnumsub":
		src := h.channels
		if sub == "shardnumsub" {
			src = h.shard
		}
		c.W.WriteMapLen(len(c.Args) - 2)
		for _, a := range c.Args[2:] {
			c.W.WriteBulk(a)
			c.W.WriteInt(int64(len(src[string(a)])))
		}
	case "numpat":
		if len(c.Args) != 2 {
			c.WrongSubArgs()
			return
		}
		c.W.WriteInt(int64(len(h.patterns)))
	case "help":
		c.writeHelp("PUBSUB", []string{
			"CHANNELS [<pattern>]", "    Return the currently active channels matching a <pattern> (default: '*').",
			"NUMPAT", "    Return number of subscriptions to patterns.",
			"NUMSUB [<channel> ...]", "    Return the number of subscribers for the specified channels, excluding",
			"    pattern subscriptions(default: no channels).",
			"SHARDCHANNELS [<pattern>]", "    Return the currently active shard level channels matching a <pattern> (default: '*').",
			"SHARDNUMSUB [<shardchannel> ...]", "    Return the number of subscribers for the specified shard level channel(s)",
		})
	default:
		c.UnknownSub()
	}
}
