// Client output buffer limits (Redis's client-output-buffer-limit): byte
// accounting of output queued for a client, the hard and soft limit check per
// client class, closing a client over its limit, and the server-wide totals
// that INFO memory and eviction read.
//
// Where output waits differs by class. Pub/sub messages and MONITOR lines
// queue on a client's push channel. Replication output waits in the shared
// replication stream: a replica's pending output is the stream between its
// cursor and the end, checked against the replica limit on the server cron
// (checkReplicaLimits) every max(1, hz/10) ticks: at most 100 ms apart with
// hz 10 or more (the default is 10), every 1/hz seconds below that. A stalled
// replica can overshoot its limit by at most the stream rate times that
// interval. Normal replies are written
// synchronously by the client's resp.Writer, which flushes every 64 KiB, so
// for a normal client the limit bounds one buffered reply (plus any queued
// pushes) rather than a backlog of replies. mem_clients_normal counts queued
// push bytes plus reply buffers of 64 KiB or more while they are being
// written. The web console's in-process sessions have no reply meter,
// because the console reads each reply synchronously; only their pushes are
// metered.
//
// Per message, only the receiving connection's own atomics change. The
// server-wide totals are sums over the connections, taken when INFO or
// MEMORY STATS asks and by the cron for the maxmemory check, so no cache line
// is shared by every core on the publish and propagation paths. The soft
// limit timer uses the cron's clock in whole seconds, as Redis uses
// server.unixtime.

package server

import (
	"fmt"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
)

// outputMeter counts the output queued for one connection and runs the
// hard/soft limit state machine over it. It is safe for concurrent use.
type outputMeter struct {
	// bytes and msgs are the output queued and not yet written.
	bytes, msgs atomic.Int64
	// softSince is when the total first went over the soft limit, in Unix
	// seconds, or 0 while it is at or below it.
	softSince atomic.Int64
}

// add counts n more queued bytes in one message and reports whether the new
// total is over lim, as Redis's checkClientOutputBufferLimits decides: above
// a non-zero hard limit at once; above a non-zero soft limit once it has
// stayed above for more than SoftSeconds. now is the time in Unix seconds;
// only the soft check reads it. A total at or below the soft limit resets the
// soft timer.
func (m *outputMeter) add(n int64, lim config.OutputLimit, now int64) (overLimit bool) {
	m.msgs.Add(1)
	return m.check(m.bytes.Add(n), lim, now)
}

// check runs the limit state machine for a total of queued bytes without
// changing the count; see add.
func (m *outputMeter) check(total int64, lim config.OutputLimit, now int64) bool {
	if lim.Hard > 0 && total > lim.Hard {
		return true
	}
	if lim.Soft > 0 && total > lim.Soft {
		since := m.softSince.Load()
		if since == 0 {
			m.softSince.CompareAndSwap(0, now)
			return false
		}
		return now-since > lim.SoftSeconds
	}
	if m.softSince.Load() != 0 {
		m.softSince.Store(0)
	}
	return false
}

// done records that one message of n bytes was written or dropped.
func (m *outputMeter) done(n int64) { m.doneN(n, 1) }

// doneN records that msgs messages totalling n bytes were written or dropped.
func (m *outputMeter) doneN(n, msgs int64) {
	m.bytes.Add(-n)
	m.msgs.Add(-msgs)
}

// clientOutput sums the output queued for every connection. normal covers
// normal and pub/sub clients and the in-process sessions that receive pushes
// (Redis's mem_clients_normal). replica is the shared replication stream's
// bytes counted once, and only those kept for replicas that are behind the
// backlog window (mem_clients_slaves). It walks the client table under
// clientsMu's read lock and takes the propagator's lock, so it runs on admin
// paths and in the cron, never per command.
func (s *Server) clientOutput() (normal, replica int64) {
	normal = s.clientOutputNormal()
	_, replica = s.propagator.replBuffers()
	return normal, replica
}

// clientOutputNormal is clientOutput's normal sum alone
// (mem_clients_normal). It walks the client table under clientsMu's read
// lock and does not take the propagator's lock.
func (s *Server) clientOutputNormal() (normal int64) {
	s.clientsMu.RLock()
	defer s.clientsMu.RUnlock()
	for _, c := range s.clients {
		normal += c.out.bytes.Load() + c.replyBytes.Load()
	}
	for c := range s.pushSessions {
		normal += c.out.bytes.Load()
	}
	return normal
}

// refreshClientOutput stores the current mem_clients_normal sum where
// evictionMemory reads it. The cron calls it every 100 ms while maxmemory is
// set.
func (s *Server) refreshClientOutput() {
	s.normalOutput.Store(s.clientOutputNormal())
}

// usedMemory is the memory INFO reports as used_memory: the keyspace plus all
// queued client output, summed now.
func (s *Server) usedMemory() int64 {
	normal, replica := s.clientOutput()
	return s.keyspace.UsedMemory() + normal + replica
}

// evictionMemory is the memory maxmemory is checked against: like Redis, it
// leaves out replica output so a slow replica cannot make the server evict
// the keys it is still receiving. Client output comes from the cron's last
// sum, at most 100 ms old, so the write path does not walk the clients.
func (s *Server) evictionMemory() int64 {
	return s.keyspace.UsedMemory() + s.normalOutput.Load()
}

// outputClass returns the client's output buffer limit class: replica
// connections use the replica class, subscribed and MONITOR clients the
// pubsub class, and every other client the normal class. It is safe to call
// from any goroutine.
func (c *Client) outputClass() config.OutputClass {
	if f := c.fixedClass.Load(); f != 0 {
		return config.OutputClass(f - 1)
	}
	if c.inPubSub() {
		return config.ClassPubSub
	}
	return config.ClassNormal
}

// setFixedClass makes class the client's output class regardless of its
// subscriptions (MONITOR, replica); ClassNormal clears it.
func (c *Client) setFixedClass(class config.OutputClass) {
	if class == config.ClassNormal {
		c.fixedClass.Store(0)
		return
	}
	c.fixedClass.Store(int32(class) + 1)
}

// pushAdd counts one queued push message of n bytes against lim, the limit
// of the client's class, at now (Unix seconds, the cron's clock), and reports
// whether the client is now over it. Only the client's own atomics change.
func (c *Client) pushAdd(n int64, lim config.OutputLimit, now int64) bool {
	return c.out.add(n, lim, now)
}

// pushDone records that a queued push message of n bytes was written or
// dropped.
func (c *Client) pushDone(n int64) { c.out.done(n) }

// Over implements resp.OutputMeter for the client's reply writer: the reply
// bytes pending plus the queued pushes are checked against the client's
// class limit. A class with no limit (normal, by default) returns after one
// config load. It runs on the client's own goroutine.
func (c *Client) Over(pending int) bool {
	lim := c.s.cfg.OutputLimit(c.outputClass())
	if !lim.Limited() {
		return false
	}
	return c.out.check(c.out.bytes.Load()+int64(pending), lim, c.s.unixTime.Load())
}

// Writing implements resp.OutputMeter: n reply bytes are being written to
// the socket (or, when negative, were written), and count as the client's
// output (omem, mem_clients_normal) while the write blocks. The Writer
// reports only writes of resp.MeteredWrite (64 KiB) or more, so a pipeline
// of small replies touches no atomic here. The limit check does not depend
// on this count: Over sees the whole unwritten buffer before every write,
// and the Writer flushes once its buffer reaches 64 KiB, so a client that
// accumulates many small replies is still checked, on a write of at least
// resp.MeteredWrite.
func (c *Client) Writing(n int) { c.replyBytes.Add(int64(n)) }

// outputMemory returns the client's queued output in bytes and messages, for
// CLIENT LIST's omem and oll.
func (c *Client) outputMemory() (omem, oll int64) {
	omem = c.out.bytes.Load() + c.replyBytes.Load()
	oll = c.out.msgs.Load()
	if rc := c.replicaLink.Load(); rc != nil {
		pending := rc.pending()
		omem += pending
		oll += (pending + streamBlockSize - 1) / streamBlockSize
	}
	return omem, oll
}

// checkReplicaLimits closes every replica whose pending stream bytes are
// over the replica class's output buffer limit at now (Unix seconds). A
// replica still waiting for or receiving its snapshot has its cursor pinned
// at the sync start, so it is checked the same way. The cron calls it every
// max(1, hz/10) ticks while replicas are attached: 100 ms at the default
// hz 10, 1/hz seconds below hz 10.
func (s *Server) checkReplicaLimits(now int64) {
	p := s.propagator
	p.mu.Lock()
	reps := s.replicaScratch[:0]
	for rc := range p.replicas {
		reps = append(reps, rc)
	}
	p.mu.Unlock()
	lim := s.cfg.OutputLimit(config.ClassReplica)
	for _, rc := range reps {
		if rc.limit.check(rc.pending(), lim, now) {
			s.closeForOutputLimit(rc.c)
			s.replication.removeReplica(rc)
			rc.close()
		}
	}
	clear(reps)
	s.replicaScratch = reps[:0]
}

// closeForOutputLimit records that c went over its output buffer limit and
// disconnects it: it logs Redis's warning, counts the close in
// client_output_buffer_limit_disconnections and closes the socket (or marks
// an in-process session overflowed). It acts once per client; later calls do
// nothing. evicted_clients is not changed here.
func (s *Server) closeForOutputLimit(c *Client) {
	if !c.obufClosed.CompareAndSwap(false, true) {
		return
	}
	s.obufDisconnections.Add(1)
	s.log.Warn("Client " + c.limitInfo() + " scheduled to be closed ASAP for overcoming of output buffer limits.")
	c.dropOutput()
}

// limitInfo renders the client for the output-limit log line. It reads only
// fields that are atomic or fixed at creation, because the close can happen
// on a publisher's or the propagator's goroutine while the client's own
// goroutine runs; CLIENT LIST's info reads fields only that goroutine owns.
func (c *Client) limitInfo() string {
	flags := "N"
	switch {
	case c.fixedClass.Load() == int32(config.ClassReplica)+1:
		flags = "S"
	case c.fixedClass.Load() == int32(config.ClassPubSub)+1:
		flags = "O"
	case c.inPubSub():
		flags = "P"
	}
	name, _ := c.name.Load().(string)
	omem, oll := c.outputMemory()
	return fmt.Sprintf("id=%d addr=%s laddr=%s name=%s age=%d flags=%s db=%d sub=%d psub=%d ssub=%d oll=%d omem=%d cmd=%s",
		c.id, c.addr, c.laddr, name, int64(time.Since(c.created).Seconds()), flags, c.dbAtomic.Load(),
		c.nsubs.Load(), c.npsubs.Load(), c.nssubs.Load(), oll, omem, c.lastCommand())
}
