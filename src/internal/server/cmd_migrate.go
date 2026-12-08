// MIGRATE: move keys to another DistCache server over a cached connection.

package server

import (
	"bufio"
	"errors"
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

// migrateConn is one connection to a MIGRATE target. It is owned by at most
// one command at a time: migrateCache.get takes it out of the cache and put
// returns it, so concurrent MIGRATEs to the same target never share a socket.
type migrateConn struct {
	name    string // host:port as given, the cache key
	conn    net.Conn
	r       *bufio.Reader
	lastDB  int64 // database last selected on the target, -1 if unknown
	lastUse time.Time
}

// migrateCache keeps idle connections to MIGRATE targets for reuse, like
// Redis's migrate_cached_sockets: at most migrateCacheItems, each closed by
// the cron once unused for migrateCacheTTL.
type migrateCache struct {
	mu     sync.Mutex
	conns  map[string]*migrateConn
	closed bool
	// n mirrors len(conns) so the cron skips the mutex when nothing is cached.
	n atomic.Int32
}

// get returns a connection to name, a cached one if there is one, else a new
// one dialed to host:port within timeout.
func (mc *migrateCache) get(name, host, port string, timeout time.Duration) (*migrateConn, error) {
	mc.mu.Lock()
	if c := mc.conns[name]; c != nil {
		delete(mc.conns, name)
		mc.n.Store(int32(len(mc.conns)))
		mc.mu.Unlock()
		c.lastUse = time.Now()
		return c, nil
	}
	mc.mu.Unlock()
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), timeout)
	if err != nil {
		return nil, err
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true) // best-effort; Go's default already
	}
	return &migrateConn{name: name, conn: conn, r: bufio.NewReader(conn), lastDB: -1, lastUse: time.Now()}, nil
}

// put returns c to the cache. It is closed instead when the server is
// shutting down or another connection to the same target is already cached;
// when the cache is full one cached connection is dropped to make room.
func (mc *migrateCache) put(c *migrateConn) {
	mc.mu.Lock()
	defer mc.mu.Unlock()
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

// closeAll closes every cached connection and stops caching new ones; it
// runs at shutdown.
func (mc *migrateCache) closeAll() {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	mc.closed = true
	for name, c := range mc.conns {
		_ = c.conn.Close() // best-effort: teardown
		delete(mc.conns, name)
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

// migratePort converts the port argument the way Redis's atoi does: leading
// digits only, anything else is 0 (and the connection then fails).
func migratePort(s string) string {
	n := 0
	for i := 0; i < len(s) && s[i] >= '0' && s[i] <= '9' && n <= 65535; i++ {
		n = n*10 + int(s[i]-'0')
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

// migrateKey is one key MIGRATE sends: its argument, live entry and the
// relative TTL in milliseconds (0 for none).
type migrateKey struct {
	arg []byte
	e   *storage.Entry
	ttl int64
}

// cmdMigrate implements MIGRATE host port key|"" destination-db timeout
// [COPY] [REPLACE] [AUTH password | AUTH2 username password]
// [KEYS key [key ...]], following Redis's migrateCommand: the keys are sent
// as RESTORE commands (preceded by AUTH and, when the cached connection has
// another database selected, SELECT) in one pipeline, and each key the target
// acknowledges is deleted here unless COPY is given. The deletions propagate
// as one DEL of those keys and fire "del" keyspace events.
//
// The shard locks of the migrated keys stay held for the whole exchange, so
// nothing can change a key between being serialized and being deleted. Every
// network step (connect, each 64 KiB write, each reply line) is bounded by
// the timeout argument, so the locks are never held across an unbounded wait.
// Only those shards are held, unlike Redis, which blocks the whole server.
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
	// well have expired meanwhile, so this is not an error).
	keys := make([]migrateKey, 0, numKeys)
	for j := firstKey; j < firstKey+numKeys; j++ {
		if e := c.DB.Lookup(string(c.Args[j])); e != nil {
			keys = append(keys, migrateKey{arg: c.Args[j], e: e})
		}
	}
	if len(keys) == 0 {
		c.W.WriteSimple("NOKEY")
		return
	}
	// The RESTORE pipeline does not depend on the connection, so it is
	// built once for both attempts.
	now := c.NowMs()
	var restores []byte
	nargs := 4
	if replace {
		nargs = 5
	}
	n := 0
	for _, k := range keys {
		if k.e.ExpireAt != 0 {
			if k.e.ExpireAt < now {
				continue // expired since the lookup
			}
			k.ttl = max(k.e.ExpireAt-now, 1)
		}
		keys[n] = k
		n++
		restores = appendBulkCount(restores, nargs)
		restores = appendBulk(restores, []byte("RESTORE"))
		restores = appendBulk(restores, k.arg)
		restores = appendBulk(restores, strconv.AppendInt(nil, k.ttl, 10))
		restores = appendBulk(restores, storage.EncodeValue(k.e.Value))
		if replace {
			restores = appendBulk(restores, []byte("REPLACE"))
		}
	}
	keys = keys[:n]

	host, port := c.Arg(1), c.Arg(2)
	name := host + ":" + port
	cache := &c.server.migrate
	var deleted [][]byte
	for mayRetry := true; ; {
		conn, err := cache.get(name, host, migratePort(port), timeout)
		if err != nil {
			c.Err("IOERR error or timeout connecting to the client")
			return
		}
		var buf []byte
		if password != nil {
			if username != nil {
				buf = appendBulkCount(buf, 3)
				buf = appendBulk(buf, []byte("AUTH"))
				buf = appendBulk(buf, username)
			} else {
				buf = appendBulkCount(buf, 2)
				buf = appendBulk(buf, []byte("AUTH"))
			}
			buf = appendBulk(buf, password)
		}
		sel := conn.lastDB != dbid
		if sel {
			buf = appendBulkCount(buf, 2)
			buf = appendBulk(buf, []byte("SELECT"))
			buf = appendBulk(buf, strconv.AppendInt(nil, dbid, 10))
		}
		buf = append(buf, restores...)

		writeErr := false
		var authReply, selReply string
		err = conn.write(buf, timeout)
		if err != nil {
			writeErr = true
		}
		if err == nil && password != nil {
			authReply, err = conn.readLine(timeout)
		}
		if err == nil && sel {
			selReply, err = conn.readLine(timeout)
		}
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
					key := string(keys[j].arg)
					c.DB.Delete(key)
					c.Dirty(1)
					deleted = append(deleted, keys[j].arg)
				}
			}
			// Retry on a fresh connection only when nothing was processed:
			// a cached connection the target closed fails on its first reply.
			if !targetErr && socketErr && j == 0 && mayRetry && !isTimeout(err) {
				_ = conn.conn.Close() // best-effort: broken
				mayRetry = false
				continue
			}
			c.migrated(deleted)
			if socketErr {
				_ = conn.conn.Close() // best-effort: broken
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
			return
		}
		// A write error, or no AUTH/SELECT reply.
		_ = conn.conn.Close() // best-effort: broken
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
