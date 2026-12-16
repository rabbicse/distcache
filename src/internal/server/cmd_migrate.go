// MIGRATE: move keys to another DistCache server over a cached connection.

package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// Limits of the MIGRATE connection cache, as in Redis's cluster.c.
const (
	// migrateCacheItems is how many idle target connections are kept.
	migrateCacheItems = 64
	// migrateCacheTTL is how long an unused cached connection stays open.
	migrateCacheTTL = 10 * time.Second
	// migrateChunk is the largest write MIGRATE does under one deadline.
	migrateChunk = 64 * 1024
	// migrateLineMax bounds a reply line kept from the target; Redis reads
	// replies into a 1024-byte buffer.
	migrateLineMax = 1023
)

// errMigrateStopped is returned by migrateCache.get while the server is
// shutting down.
var errMigrateStopped = errors.New("server is shutting down")

// migrateConn is one connection to a MIGRATE target. It is owned by at most
// one command at a time: migrateCache.get takes it out of the cache and put
// or drop hands it back, so concurrent MIGRATEs to the same target never
// share a socket.
type migrateConn struct {
	name    string // host:port as given, the cache key
	conn    net.Conn
	r       *bufio.Reader
	lastDB  int64 // database last selected on the target, -1 if unknown
	lastUse time.Time
}

// migrateCache keeps idle connections to MIGRATE targets for reuse, like
// Redis's migrate_cached_sockets: at most migrateCacheItems, each closed by
// the cron once unused for migrateCacheTTL. It also tracks the connections
// commands are using, so shutdown can interrupt them.
type migrateCache struct {
	mu     sync.Mutex
	conns  map[string]*migrateConn   // idle, by name
	inUse  map[*migrateConn]struct{} // checked out by a running MIGRATE
	closed bool
	// stopping is set while shutdown waits for running commands: get hands
	// out no connection, so a MIGRATE that gets its shard lock only after
	// interrupt does not dial. An aborted shutdown clears it (resume).
	stopping bool
	// n mirrors len(conns) so the cron skips the mutex when nothing is cached.
	n atomic.Int32
	// dial replaces the TCP dialer in tests; nil dials with net.Dialer.
	// mu guards it.
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// get returns a connection to name, a cached one if there is one, else a new
// one dialed to host:port within timeout. With tc not nil (tls-cluster) a new
// connection runs a TLS handshake with it within the same timeout. Closing
// stop (the server's stop signal) cancels the dial and the handshake, so
// shutdown never waits for a connect to an unresponsive address. The caller
// must hand the connection back with put or drop.
func (mc *migrateCache) get(stop <-chan struct{}, name, host, port string, timeout time.Duration, tc *tls.Config) (*migrateConn, error) {
	mc.mu.Lock()
	if mc.closed || mc.stopping {
		mc.mu.Unlock()
		return nil, errMigrateStopped
	}
	if c := mc.conns[name]; c != nil {
		delete(mc.conns, name)
		mc.n.Store(int32(len(mc.conns)))
		mc.checkOut(c)
		mc.mu.Unlock()
		c.lastUse = time.Now()
		return c, nil
	}
	dial := mc.dial
	mc.mu.Unlock()
	if dial == nil {
		dial = (&net.Dialer{Timeout: timeout}).DialContext
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	conn, err := dial(ctx, "tcp", net.JoinHostPort(host, port))
	if err == nil {
		if nc, ok := conn.(*net.TCPConn); ok {
			_ = nc.SetNoDelay(true) // best-effort; Go's default already
		}
		if tc != nil {
			conn, err = handshakeTLS(ctx, conn, tc, timeout)
		}
	}
	cancel()
	if err != nil {
		return nil, err
	}
	c := &migrateConn{name: name, conn: conn, r: bufio.NewReader(conn), lastDB: -1, lastUse: time.Now()}
	mc.mu.Lock()
	defer mc.mu.Unlock()
	if mc.closed || mc.stopping {
		_ = conn.Close() // best-effort: shutting down
		return nil, errMigrateStopped
	}
	mc.checkOut(c)
	return c, nil
}

// checkOut records c as in use. mc.mu must be held.
func (mc *migrateCache) checkOut(c *migrateConn) {
	if mc.inUse == nil {
		mc.inUse = make(map[*migrateConn]struct{})
	}
	mc.inUse[c] = struct{}{}
}

// put returns c to the cache. It is closed instead when the server is
// shutting down or another connection to the same target is already cached;
// when the cache is full one cached connection is dropped to make room.
func (mc *migrateCache) put(c *migrateConn) {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	delete(mc.inUse, c)
	if mc.closed || mc.conns[c.name] != nil {
		_ = c.conn.Close() // best-effort: a spare connection
		return
	}
	if mc.conns == nil {
		mc.conns = make(map[string]*migrateConn)
	}
	if len(mc.conns) >= migrateCacheItems {
		for name, old := range mc.conns { // map order: an arbitrary victim, as Redis picks one at random
			_ = old.conn.Close() // best-effort: evicted
			delete(mc.conns, name)
			break
		}
	}
	c.lastUse = time.Now()
	mc.conns[c.name] = c
	mc.n.Store(int32(len(mc.conns)))
}

// drop closes c, a connection that failed or whose command ended abnormally,
// instead of caching it.
func (mc *migrateCache) drop(c *migrateConn) {
	_ = c.conn.Close() // best-effort: broken
	mc.mu.Lock()
	delete(mc.inUse, c)
	mc.mu.Unlock()
}

// closeIdle closes cached connections unused for longer than migrateCacheTTL.
// The cron calls it once a second; with nothing cached it is one atomic load.
func (mc *migrateCache) closeIdle(now time.Time) {
	if mc.n.Load() == 0 {
		return
	}
	mc.mu.Lock()
	defer mc.mu.Unlock()
	for name, c := range mc.conns {
		if now.Sub(c.lastUse) > migrateCacheTTL {
			_ = c.conn.Close() // best-effort: idle
			delete(mc.conns, name)
		}
	}
	mc.n.Store(int32(len(mc.conns)))
}

// interrupt closes the sockets of every in-flight MIGRATE, so each one fails
// at once with an IOERR instead of waiting out its timeout, and makes get
// refuse new connections until resume. Shutdown calls it while it waits for
// running commands; the commands drop the connections.
func (mc *migrateCache) interrupt() {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	mc.stopping = true
	for c := range mc.inUse {
		_ = c.conn.Close() // best-effort: shutting down
	}
}

// resume lets get hand out connections again after an aborted shutdown.
func (mc *migrateCache) resume() {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	mc.stopping = false
}

// closeAll closes every connection, idle or in use, and refuses new ones;
// it runs at shutdown.
func (mc *migrateCache) closeAll() {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	mc.closed = true
	for name, c := range mc.conns {
		_ = c.conn.Close() // best-effort: teardown
		delete(mc.conns, name)
	}
	for c := range mc.inUse {
		_ = c.conn.Close() // best-effort: teardown
	}
	mc.n.Store(0)
}

// cachedCount returns the number of idle cached connections.
func (mc *migrateCache) cachedCount() int { return int(mc.n.Load()) }

// write sends buf in migrateChunk pieces, each under its own deadline, as
// Redis's connSyncWrite loop does.
func (c *migrateConn) write(buf []byte, timeout time.Duration) error {
	for len(buf) > 0 {
		n := min(len(buf), migrateChunk)
		_ = c.conn.SetWriteDeadline(time.Now().Add(timeout)) // an error surfaces on Write
		if _, err := c.conn.Write(buf[:n]); err != nil {
			return err
		}
		buf = buf[n:]
	}
	return nil
}

// readLine reads one reply line within timeout, without its CRLF, keeping at
// most migrateLineMax bytes of it. An empty line counts as an error, as
// connSyncReadLine returning 0 does in Redis.
func (c *migrateConn) readLine(timeout time.Duration) (string, error) {
	_ = c.conn.SetReadDeadline(time.Now().Add(timeout)) // an error surfaces on Read
	var line []byte
	for {
		part, err := c.r.ReadSlice('\n')
		if len(line) < migrateLineMax {
			line = append(line, part[:min(len(part), migrateLineMax-len(line))]...)
		}
		if err == nil {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return "", err
		}
	}
	s := strings.TrimRight(string(line), "\r\n")
	if s == "" {
		return "", errors.New("empty reply line")
	}
	return s, nil
}

// isTimeout reports whether err is a deadline expiry, Redis's ETIMEDOUT: a
// MIGRATE that timed out is not retried.
func isTimeout(err error) bool {
	var ne net.Error
	return errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
}

// appendBulkCount appends a RESP array header.
func appendBulkCount(b []byte, n int) []byte {
	b = append(b, '*')
	b = strconv.AppendInt(b, int64(n), 10)
	return append(b, '\r', '\n')
}

// appendBulk appends a RESP bulk string.
func appendBulk(b, s []byte) []byte {
	b = append(b, '$')
	b = strconv.AppendInt(b, int64(len(s)), 10)
	b = append(b, '\r', '\n')
	b = append(b, s...)
	return append(b, '\r', '\n')
}

// migratePort converts the port argument as C's atoi does, which Redis's
// migrateGetSocket applies to it: leading white space is skipped, then an
// optional sign and the digits that follow; anything else ends the number
// and no digits give 0. A result that is not a valid port (0, negative or
// above 65535) makes the connection fail, as it does in Redis.
func migratePort(s string) string {
	i := 0
	for i < len(s) && (s[i] == ' ' || (s[i] >= '\t' && s[i] <= '\r')) {
		i++
	}
	neg := false
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		neg = s[i] == '-'
		i++
	}
	n := 0
	for ; i < len(s) && s[i] >= '0' && s[i] <= '9'; i++ {
		if n <= math.MaxInt32 {
			n = n*10 + int(s[i]-'0')
		}
	}
	if neg {
		n = -n
	}
	return strconv.Itoa(n)
}

// migrateKeys is MIGRATE's KeysFunc, Redis's migrateGetKeys: argument 3, or
// with the KEYS option every argument after it. The values of AUTH and AUTH2
// are skipped so a password spelled "keys" is not taken for the option. A
// KEYS option with a non-empty key argument names no key (the command then
// fails before touching data).
func migrateKeys(args [][]byte) ([]int, bool) {
	for i := 6; i < len(args); i++ {
		switch strings.ToLower(string(args[i])) {
		case "keys":
			if len(args[3]) > 0 {
				return nil, false
			}
			pos := make([]int, 0, len(args)-i-1)
			for j := i + 1; j < len(args); j++ {
				pos = append(pos, j)
			}
			return pos, false
		case "auth":
			i++
		case "auth2":
			i += 2
		}
	}
	return []int{3}, false
}

// migrateKey is one key MIGRATE sends: its argument and live entry.
type migrateKey struct {
	arg []byte
	e   *storage.Entry
}

// migratePart is a piece of the RESTORE pipeline: buffered bytes, then, when
// stream is not nil, the DUMP payload of that value, size bytes long, encoded
// while it is sent.
type migratePart struct {
	buf    []byte
	stream any
	size   int64
}

// migrateRestores builds the RESTORE pipeline for keys, dropping from keys
// those that expired since the lookup. A value is encoded by
// storage.DumpValue into a temporary payload and appended to the pipeline
// buffer, except a large module value (streamsDump), which is only measured
// here and encoded by sendRestores. It fails, sending nothing, when a value
// cannot be encoded.
func migrateRestores(keys []migrateKey, now int64, replace, asking bool) ([]migrateKey, []migratePart, error) {
	restore := []byte("RESTORE")
	if asking {
		// In cluster mode the target is importing the slot: RESTORE-ASKING
		// is served there without a preceding ASKING.
		restore = []byte("RESTORE-ASKING")
	}
	nargs := 4
	if replace {
		nargs = 5
	}
	var parts []migratePart
	var b []byte
	n := 0
	for _, k := range keys {
		var ttl int64
		if k.e.ExpireAt != 0 {
			if k.e.ExpireAt < now {
				continue // expired since the lookup
			}
			ttl = max(k.e.ExpireAt-now, 1)
		}
		keys[n] = k
		n++
		b = appendBulkCount(b, nargs)
		b = appendBulk(b, restore)
		b = appendBulk(b, k.arg)
		b = appendBulk(b, strconv.AppendInt(nil, ttl, 10))
		if v := k.e.Value; streamsDump(v) {
			size, err := storage.DumpSize(v)
			if err != nil {
				return nil, nil, err
			}
			b = append(b, '$')
			b = strconv.AppendInt(b, size, 10)
			b = append(b, '\r', '\n')
			parts = append(parts, migratePart{b, v, size})
			b = []byte("\r\n")
		} else {
			p, err := storage.DumpValue(v)
			if err != nil {
				return nil, nil, err
			}
			b = appendBulk(b, p)
		}
		if replace {
			b = appendBulk(b, []byte("REPLACE"))
		}
	}
	return keys[:n], append(parts, migratePart{buf: b}), nil
}

// migrateWriter sends what is written to it, each chunk under its own
// deadline, and counts it. It sends at most size bytes, the length announced
// to the target, which would read anything more as the next command.
type migrateWriter struct {
	conn    *migrateConn
	timeout time.Duration
	size    int64
	n       int64
}

// Write sends p, or nothing when p does not fit in what is left of size.
func (w *migrateWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.size-w.n {
		return 0, fmt.Errorf("value encodes to more than the %d bytes measured", w.size)
	}
	if err := w.conn.write(p, w.timeout); err != nil {
		return 0, err
	}
	w.n += int64(len(p))
	return len(p), nil
}

// sendRestores sends the pipeline. A streamed value that does not come out at
// its measured size is an error: the connection is then unusable.
func (c *migrateConn) sendRestores(parts []migratePart, timeout time.Duration) error {
	for _, p := range parts {
		if err := c.write(p.buf, timeout); err != nil {
			return err
		}
		if p.stream == nil {
			continue
		}
		w := &migrateWriter{conn: c, timeout: timeout, size: p.size}
		bw := bufio.NewWriterSize(w, migrateChunk)
		if err := storage.EncodeValueTo(bw, p.stream); err != nil {
			return err
		}
		if err := bw.Flush(); err != nil {
			return err
		}
		if w.n != p.size {
			return fmt.Errorf("value encoded to %d bytes, measured %d", w.n, p.size)
		}
	}
	return nil
}

// cmdMigrate implements MIGRATE host port key|"" destination-db timeout
// [COPY] [REPLACE] [AUTH password | AUTH2 username password]
// [KEYS key [key ...]], following Redis's migrateCommand: the keys are sent
// as RESTORE commands (preceded by AUTH and, when the cached connection has
// another database selected, SELECT) in one pipeline, and each key the target
// acknowledges is deleted here unless COPY is given. The deletions propagate
// as one DEL of those keys and fire "del" keyspace events. The payloads are
// DistCache DUMP payloads, so the target must be a DistCache server; a Redis
// target refuses them with a checksum error and the keys stay here.
//
// Locking: the write locks of the migrated keys' shards stay held for the
// whole exchange, so nothing can change a key between being serialized and
// being deleted, which is what makes the move atomic. Every network step
// (connect, each 64 KiB write, each reply line) is bounded by the timeout
// argument, but the steps add up: the locks can be held for several times
// the timeout. While they are held, commands on those shards wait, and so
// does any command that needs every shard lock (EVAL, FCALL, FLUSHALL,
// SWAPDB, BGSAVE and the automatic save, an AOF rewrite, a replica's full
// sync): such a command locks the shards in order and stops at the held
// one, so clients on the shards it already took wait as well. Redis blocks
// the whole server for the exchange; this is the same worst case. MIGRATE
// carries FlagNoCombine so the wait never runs on another client's goroutine
// through the shard combiner.
func cmdMigrate(c *Ctx) {
	var copyKeys, replace bool
	var username, password []byte
	firstKey, numKeys := 3, 1
	for j := 6; j < len(c.Args); j++ {
		more := len(c.Args) - 1 - j
		switch {
		case c.Is(j, "copy"):
			copyKeys = true
		case c.Is(j, "replace"):
			replace = true
		case c.Is(j, "auth"):
			if more == 0 {
				c.SyntaxErr()
				return
			}
			j++
			password = c.Args[j]
		case c.Is(j, "auth2"):
			if more < 2 {
				c.SyntaxErr()
				return
			}
			username, password = c.Args[j+1], c.Args[j+2]
			j += 2
		case c.Is(j, "keys"):
			if len(c.Args[3]) != 0 {
				c.Err("ERR When using MIGRATE KEYS option, the key argument must be set to the empty string")
				return
			}
			firstKey, numKeys = j+1, len(c.Args)-j-1
			j = len(c.Args)
		default:
			c.SyntaxErr()
			return
		}
	}
	timeoutMs, ok := c.Int(5)
	if !ok {
		return
	}
	dbid, ok := c.Int(4)
	if !ok {
		return
	}
	if timeoutMs <= 0 {
		timeoutMs = 1000
	}
	timeout := time.Duration(min(timeoutMs, math.MaxInt64/int64(time.Millisecond))) * time.Millisecond

	// Keys that exist now; if none does, there is nothing to do (a key may
	// well have expired meanwhile, so this is not an error). Hits and misses
	// count as for Redis's lookupKeyRead.
	keys := make([]migrateKey, 0, numKeys)
	for j := firstKey; j < firstKey+numKeys; j++ {
		e := c.DB.Lookup(string(c.Args[j]))
		if !c.inScript {
			if e == nil {
				c.server.hot.of(c.client).misses.Add(1)
			} else {
				c.server.hot.of(c.client).hits.Add(1)
			}
		}
		if e != nil {
			keys = append(keys, migrateKey{arg: c.Args[j], e: e})
		}
	}
	if len(keys) == 0 {
		c.W.WriteSimple("NOKEY")
		return
	}

	host, port := c.Arg(1), c.Arg(2)
	name := host + ":" + port
	cache := &c.server.migrate
	// conn is the connection this command holds; the deferred drop closes it
	// if the handler leaves without handing it back (a panic).
	var conn *migrateConn
	defer func() {
		if conn != nil {
			cache.drop(conn)
		}
	}()
	var restores []migratePart // built once, after the first successful connect
	built := false
	var deleted [][]byte
	for mayRetry := true; ; {
		var err error
		// Connect first, as Redis does, so nothing is serialized for a
		// target that cannot be reached.
		conn, err = cache.get(c.server.stopSignal(), name, host, migratePort(port), timeout, c.server.migrateTLS())
		if err != nil {
			// Redis connects without blocking, so a refused or timed out
			// connection shows up as a failed write; only an unresolvable
			// host is reported as a failure to connect.
			var dnsErr *net.DNSError
			if errors.As(err, &dnsErr) {
				c.Err("IOERR error or timeout connecting to the client")
			} else {
				c.Err("IOERR error or timeout writing to target instance")
			}
			return
		}
		if !built {
			var berr error
			keys, restores, berr = migrateRestores(keys, c.NowMs(), replace, c.server.cluster != nil)
			if berr != nil {
				// Nothing was sent, so the connection is still good.
				cache.put(conn)
				conn = nil
				c.Err("ERR MIGRATE failed: " + berr.Error())
				return
			}
			built = true
		}
		var prefix []byte
		if password != nil {
			if username != nil {
				prefix = appendBulkCount(prefix, 3)
				prefix = appendBulk(prefix, []byte("AUTH"))
				prefix = appendBulk(prefix, username)
			} else {
				prefix = appendBulkCount(prefix, 2)
				prefix = appendBulk(prefix, []byte("AUTH"))
			}
			prefix = appendBulk(prefix, password)
		}
		sel := conn.lastDB != dbid
		if sel {
			prefix = appendBulkCount(prefix, 2)
			prefix = appendBulk(prefix, []byte("SELECT"))
			prefix = appendBulk(prefix, strconv.AppendInt(nil, dbid, 10))
		}

		writeErr := false
		var authReply, selReply string
		err = conn.write(prefix, timeout)
		if err == nil {
			err = conn.sendRestores(restores, timeout)
		}
		if err != nil {
			writeErr = true
		}
		if err == nil && password != nil {
			authReply, err = conn.readLine(timeout)
		}
		if err == nil && sel {
			selReply, err = conn.readLine(timeout)
		}
		// A retry is pointless once shutdown has interrupted the command.
		mayRetry = mayRetry && !c.server.execStopped.Load()
		if err == nil {
			targetErr, socketErr := false, false
			j := 0
			for ; j < len(keys); j++ {
				var line string
				line, err = conn.readLine(timeout)
				if err != nil {
					socketErr = true
					break
				}
				var bad string
				switch {
				case password != nil && authReply[0] == '-':
					bad = authReply
				case sel && selReply[0] == '-':
					bad = selReply
				case line[0] == '-':
					bad = line
				}
				if bad != "" {
					if !targetErr {
						// On error the selected database is no longer known.
						conn.lastDB = -1
						targetErr = true
						c.Err("ERR Target instance replied with error: " + bad[1:])
					}
				} else if !copyKeys {
					c.DB.Delete(string(keys[j].arg))
					c.Dirty(1)
					deleted = append(deleted, keys[j].arg)
				}
			}
			// Retry on a fresh connection only when nothing was processed:
			// a cached connection the target closed fails on its first reply.
			if !targetErr && socketErr && j == 0 && mayRetry && !isTimeout(err) {
				cache.drop(conn)
				conn = nil
				mayRetry = false
				continue
			}
			c.migrated(deleted)
			if socketErr {
				cache.drop(conn)
				conn = nil
				if !targetErr {
					c.Err("IOERR error or timeout reading to target instance")
				}
				return
			}
			if !targetErr {
				conn.lastDB = dbid
				c.W.WriteOK()
			}
			cache.put(conn)
			conn = nil
			return
		}
		// A write error, or no AUTH/SELECT reply.
		cache.drop(conn)
		conn = nil
		if mayRetry && !isTimeout(err) {
			mayRetry = false
			continue
		}
		if writeErr {
			c.Err("IOERR error or timeout writing to target instance")
		} else {
			c.Err("IOERR error or timeout reading to target instance")
		}
		return
	}
}

// migrated records the keys MIGRATE deleted: they propagate as one DEL, and
// the command's keys narrow to them so WATCH, blocked clients and the "del"
// keyspace events see only those.
func (c *Ctx) migrated(deleted [][]byte) {
	if len(deleted) == 0 {
		return
	}
	del := make([][]byte, 0, len(deleted)+1)
	del = append(del, []byte("DEL"))
	del = append(del, deleted...)
	c.Rewrite(del...)
	names := make([]string, len(deleted))
	for i, k := range deleted {
		names[i] = string(k)
	}
	c.setKeys(names...)
}

// redactMigrate masks MIGRATE's AUTH password and AUTH2 username and
// password for SLOWLOG and MONITOR. It walks the options as migrateCommand
// does, so it masks exactly the arguments Redis redacts. args is not
// modified.
func redactMigrate(args [][]byte) [][]byte {
	var out [][]byte
	mask := func(i int) {
		if out == nil {
			out = append([][]byte(nil), args...)
		}
		out[i] = redactedArg
	}
	for j := 6; j < len(args); j++ {
		switch strings.ToLower(string(args[j])) {
		case "copy", "replace":
		case "auth":
			if j+1 >= len(args) {
				j = len(args) // syntax error: no password here
				continue
			}
			j++
			mask(j)
		case "auth2":
			if j+2 >= len(args) {
				j = len(args)
				continue
			}
			mask(j + 1)
			mask(j + 2)
			j += 2
		default: // KEYS or a syntax error: no option follows
			j = len(args)
		}
	}
	if out == nil {
		return args
	}
	return out
}
