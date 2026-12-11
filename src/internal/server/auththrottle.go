// AUTH pacing (spec call 13): per-source tracking of failed AUTH and HELLO
// AUTH attempts, the token bucket that paces a source after repeated
// failures, the client-loop hook that waits outside every lock, and the
// sampled log line about failures.

package server

import (
	"container/list"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"
)

const (
	// authFreeFailures is how many failed attempts a source may make within
	// authWindow before its AUTH attempts are paced.
	authFreeFailures = 10
	// authWindow is how far back failures count towards authFreeFailures.
	authWindow = 60 * time.Second
	// authRate is how many AUTH attempts per second a paced source may make.
	authRate = 10
	// authMaxSources caps the sources tracked; past it the source whose last
	// failure is oldest is dropped.
	authMaxSources = 65536
	// authLogEvery is the shortest gap between two failure log lines.
	authLogEvery = 10 * time.Second
	// authMaxDebt is the most tokens a paced source may owe, so no single
	// wait exceeds authWindow however many attempts are queued.
	authMaxDebt = float64(authWindow/time.Second) * authRate
)

// unixSource is the source every Unix socket client shares. TCP sources are
// /32 or /64 prefixes, so this /0 prefix never equals one of them.
var unixSource = netip.PrefixFrom(netip.IPv4Unspecified(), 0)

// sourceKey returns the throttle source of a peer address: the IPv4 address
// as a /32, the IPv6 /64 it belongs to, or unixSource for a Unix socket. An
// address it cannot place (nil, an unknown type) gives the zero prefix,
// which the throttle does not track.
func sourceKey(a net.Addr) netip.Prefix {
	var ip netip.Addr
	switch a := a.(type) {
	case *net.UnixAddr:
		return unixSource
	case *net.TCPAddr:
		var ok bool
		if ip, ok = netip.AddrFromSlice(a.IP); !ok {
			return netip.Prefix{}
		}
	case nil:
		return netip.Prefix{}
	default:
		ap, err := netip.ParseAddrPort(a.String())
		if err != nil {
			return netip.Prefix{}
		}
		ip = ap.Addr()
	}
	ip = ip.Unmap().WithZone("")
	bits := 64
	if ip.Is4() {
		bits = 32
	}
	p, err := ip.Prefix(bits)
	if err != nil {
		return netip.Prefix{}
	}
	return p
}

// authSource is what the throttle knows about one source.
type authSource struct {
	key netip.Prefix
	// fails holds the times (unix nanoseconds) of the source's most recent
	// failures as a ring; next is where the next one goes, which in a full
	// ring is the oldest.
	fails [authFreeFailures]int64
	n     int // failures in the ring, at most authFreeFailures
	next  int
	// last is the time of the newest failure.
	last int64
	// bucket is set while the source is paced. tokens (at most 1, negative
	// while attempts are queued) was measured at tokensAt.
	bucket   bool
	tokens   float64
	tokensAt int64
	// gen counts the buckets started for this source, so a token given back
	// after a cancelled wait goes only to the bucket it came from.
	gen  uint64
	elem *list.Element // in authThrottle.order
}

// paced reports whether the source has authFreeFailures failures within
// authWindow of now.
func (e *authSource) paced(now int64) bool {
	return e.n == authFreeFailures && now-e.fails[e.next] < int64(authWindow)
}

// authThrottle paces AUTH attempts from sources with repeated failures and
// samples a log line about failures. It is safe for concurrent use.
type authThrottle struct {
	// now is the clock; tests replace it.
	now func() time.Time
	// sleep waits d or until ctx ends, returning ctx.Err() then; tests
	// replace it.
	sleep func(ctx context.Context, d time.Duration) error
	// log receives the sampled failure line; nil discards it.
	log *slog.Logger

	mu      sync.Mutex
	sources map[netip.Prefix]*authSource
	order   *list.List // *authSource, oldest last failure first

	// Failures since the last log line.
	logN       int
	logSources map[netip.Prefix]struct{}
	lastLog    int64
	logged     bool
}

// newAuthThrottle returns an empty throttle reading time from now.
func newAuthThrottle(now func() time.Time) *authThrottle {
	return &authThrottle{
		now:        now,
		sleep:      sleepContext,
		sources:    make(map[netip.Prefix]*authSource),
		order:      list.New(),
		logSources: make(map[netip.Prefix]struct{}),
	}
}

// sleepContext waits d, or until ctx ends and then returns ctx.Err().
func sleepContext(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// wait paces one AUTH attempt from src. It returns at once when the source
// has fewer than authFreeFailures failures within authWindow; otherwise it
// takes a token from the source's bucket (authRate per second, burst 1),
// waiting for one when the bucket is empty. It returns ctx.Err() if ctx ends
// first.
func (t *authThrottle) wait(ctx context.Context, src netip.Prefix) error {
	d, gen := t.reserveGen(src)
	if d <= 0 {
		return nil
	}
	return t.sleepFor(ctx, src, d, gen)
}

// sleepFor waits d for a token reserved from bucket gen of src. When ctx
// ends first, the token is given back, so attempts that are abandoned (a
// client that disconnects mid-wait) do not lengthen later waits.
func (t *authThrottle) sleepFor(ctx context.Context, src netip.Prefix, d time.Duration, gen uint64) error {
	err := t.sleep(ctx, d)
	if err != nil {
		t.release(src, gen)
	}
	return err
}

// reserve takes src's next token and returns how long the caller must wait
// before using it; 0 means at once. See reserveGen.
func (t *authThrottle) reserve(src netip.Prefix) time.Duration {
	d, _ := t.reserveGen(src)
	return d
}

// reserveGen takes src's next token and returns the wait before using it (0
// means at once) and the bucket generation it came from. Attempts that
// arrive together queue up: each reservation pushes the next one 1/authRate
// later, up to authMaxDebt, so a single wait never exceeds authWindow.
func (t *authThrottle) reserveGen(src netip.Prefix) (time.Duration, uint64) {
	now := t.now().UnixNano()
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.sources[src]
	if e == nil {
		return 0, 0
	}
	if !e.paced(now) {
		e.bucket = false
		return 0, 0
	}
	if !e.bucket {
		e.startBucket(now)
	}
	e.tokens += float64(now-e.tokensAt) * authRate / float64(time.Second)
	if e.tokens > 1 {
		e.tokens = 1
	}
	e.tokensAt = now
	e.tokens--
	if e.tokens < -authMaxDebt {
		e.tokens = -authMaxDebt
	}
	if e.tokens >= 0 {
		return 0, e.gen
	}
	return time.Duration(-e.tokens / authRate * float64(time.Second)), e.gen
}

// pacedNow reports whether an AUTH from src would be paced now, without
// taking a token. The event loop uses it to hand a paced client to a
// goroutine, where the pause does not hold up other clients.
func (t *authThrottle) pacedNow(src netip.Prefix) bool {
	now := t.now().UnixNano()
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.sources[src]
	return e != nil && e.paced(now)
}

// release gives back a token reserved from bucket gen of src whose wait was
// cancelled. It does nothing when that bucket has since ended.
func (t *authThrottle) release(src netip.Prefix, gen uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.sources[src]
	if e == nil || !e.bucket || e.gen != gen {
		return
	}
	e.tokens++
	if e.tokens > 1 {
		e.tokens = 1
	}
}

// startBucket starts pacing the source with an empty bucket, so the first
// paced attempt already waits 1/authRate.
func (e *authSource) startBucket(now int64) {
	e.bucket = true
	e.tokens = 0
	e.tokensAt = now
	e.gen++
}

// fail records a failed AUTH from src by user, connected from addr, and logs
// a sampled line. A zero src (an internal session) is logged but not
// tracked.
func (t *authThrottle) fail(src netip.Prefix, user, addr string) {
	now := t.now().UnixNano()
	t.mu.Lock()
	if src.IsValid() {
		t.record(src, now)
	}
	t.logN++
	if len(t.logSources) < authMaxSources {
		t.logSources[src] = struct{}{}
	}
	var msg string
	if !t.logged || now-t.lastLog >= int64(authLogEvery) {
		msg = fmt.Sprintf("%d failed AUTH attempts from %d sources in the last %v; most recent from %s for user %s",
			t.logN, len(t.logSources), authLogEvery, addr, user)
		t.logged, t.lastLog, t.logN = true, now, 0
		clear(t.logSources)
	}
	t.mu.Unlock()
	if msg != "" && t.log != nil {
		t.log.Warn(msg)
	}
}

// record adds a failure at now to src's ring, creating the source (and
// dropping stale or, past authMaxSources, the oldest ones) as needed. The
// caller holds t.mu.
func (t *authThrottle) record(src netip.Prefix, now int64) {
	e := t.sources[src]
	if e == nil {
		t.prune(now)
		e = &authSource{key: src}
		e.elem = t.order.PushBack(e)
		t.sources[src] = e
	} else {
		t.order.MoveToBack(e.elem)
	}
	e.fails[e.next] = now
	e.next = (e.next + 1) % authFreeFailures
	if e.n < authFreeFailures {
		e.n++
	}
	e.last = now
	if e.paced(now) && !e.bucket {
		e.startBucket(now)
	}
}

// prune drops sources whose newest failure is older than authWindow (they
// are no longer paced and would start afresh), then the oldest ones until
// there is room for one more. The caller holds t.mu.
func (t *authThrottle) prune(now int64) {
	for f := t.order.Front(); f != nil; f = t.order.Front() {
		e := f.Value.(*authSource)
		if now-e.last < int64(authWindow) && t.order.Len() < authMaxSources {
			return
		}
		t.order.Remove(f)
		delete(t.sources, e.key)
	}
}

// len returns how many sources are tracked.
func (t *authThrottle) len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.sources)
}

// tracked reports whether src is tracked.
func (t *authThrottle) tracked(src netip.Prefix) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.sources[src]
	return ok
}

// isAuthAttempt reports whether a command line authenticates: AUTH, or
// HELLO with an AUTH option. args must not be empty.
func isAuthAttempt(args [][]byte) bool {
	switch {
	case isLowerASCII(args[0], "auth"):
		return true
	case isLowerASCII(args[0], "hello"):
		for i := 2; i < len(args); i++ {
			switch {
			case isLowerASCII(args[i], "auth"):
				return true
			case isLowerASCII(args[i], "setname"):
				i++
			}
		}
	}
	return false
}

// isLowerASCII reports whether b equals word ignoring ASCII case. word must
// be lowercase letters only, so setting bit 0x20 (b|0x20) folds b's letters
// to lowercase and no other byte can then match one of word's letters. It is
// cheaper than bytes.EqualFold, which handles Unicode.
func isLowerASCII(b []byte, word string) bool {
	if len(b) != len(word) {
		return false
	}
	for i := 0; i < len(b); i++ {
		if b[i]|0x20 != word[i] {
			return false
		}
	}
	return true
}

// paceAuth runs from the client loop before an AUTH or HELLO AUTH is
// admitted, so the wait holds no lock and not execGate. It waits for the
// client's source when it is paced and reports whether the command may run;
// false means the client disconnected or the server is shutting down, and
// the loop should end. Replies already queued are sent before waiting.
func (s *Server) paceAuth(c *Client) bool {
	d, gen := s.authThrottle.reserveGen(c.authSrc)
	if d <= 0 {
		return true
	}
	_ = c.flush()
	closed, stopWatch := s.watchDisconnect(c)
	defer stopWatch()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopping := s.stopSignal()
	go func() {
		select {
		case <-closed:
		case <-stopping:
		case <-s.done:
		case <-ctx.Done():
			return
		}
		cancel()
	}()
	return s.authThrottle.sleepFor(ctx, c.authSrc, d, gen) == nil
}

// authFailed counts a failed AUTH or HELLO AUTH by c for user in INFO
// (acl_access_denied_auth) and in the throttle.
func (s *Server) authFailed(c *Client, user string) {
	s.aclDeniedAuth.Add(1)
	addr := c.addr
	if addr == "" {
		addr = "(internal)"
	}
	s.authThrottle.fail(c.authSrc, user, addr)
}
