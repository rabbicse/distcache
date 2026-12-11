// Tests that need data in place before they are timed (the read tests, and
// SPOP and DEL, which use their data up) or that name more than one key, plus
// XADD and EVAL.
//
// Everything here is plain commands, so the same data is built on DistCache
// and on Redis. A prefill runs before the clients connect and is not timed.

package main

import (
	"fmt"
	"math/rand/v2"
	"net"
	"strconv"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

const (
	// collectionSize is the number of elements in the list, set, hash or
	// sorted set a read test uses when all clients share one key. It is large
	// enough that Redis uses its big encodings (hash table, skip list).
	collectionSize = 1000
	// spreadSize is the number of elements in each collection with -spread,
	// and the number of fields HGETALL reads in either mode.
	spreadSize = 10
	// multiKeys is the number of keys in one MGET or MSET.
	multiKeys = 10
	// rangeStop is the last index LRANGE and ZRANGE ask for: the first 100
	// elements, as in redis-benchmark's lrange_100.
	rangeStop = "99"
	// expireSeconds is far longer than a run, so EXPIRE never removes a key.
	expireSeconds = "3600"
	// evalScript is the script the eval test runs: one write to one key.
	evalScript = "return redis.call('INCR',KEYS[1])"
	// prefillBatch is how many elements one prefill command adds.
	prefillBatch = 500
	// prefillFlush is the buffered request size that triggers a prefill write.
	prefillFlush = 64 * 1024
	// prefillTimeout bounds each prefill write and the replies to it.
	prefillTimeout = 30 * time.Second
)

// Keys of the data the tests read. They are separate from the keys the write
// tests fill, so what a read test sees does not depend on what ran before it.
const (
	hashKey   = "bench:hash"   // hget
	recordKey = "bench:record" // hgetall
	listKey   = "bench:list"   // lrange
	setKey    = "bench:set"    // sismember
	zsetKey   = "bench:zset"   // zrange, zrank
	spopKey   = "bench:spop"   // spop
	delPrefix = "del:"         // del, followed by the numbered key
)

// element names the i-th member or field of a prefilled collection.
func element(i int) string { return "element:" + strconv.Itoa(i) }

// size is the number of elements in each collection a read test uses.
func size(spread bool) int {
	if spread {
		return spreadSize
	}
	return collectionSize
}

// init adds the single-key tests of this file to generators.
func init() {
	generators["hget"] = func(dst []byte, k, _ string, rnd *rand.Rand, spread bool) []byte {
		return resp.AppendCommandStrings(dst, "HGET", collection(hashKey, k, spread), element(rnd.IntN(size(spread))))
	}
	generators["hgetall"] = func(dst []byte, k, _ string, _ *rand.Rand, spread bool) []byte {
		return resp.AppendCommandStrings(dst, "HGETALL", collection(recordKey, k, spread))
	}
	generators["lrange"] = func(dst []byte, k, _ string, _ *rand.Rand, spread bool) []byte {
		return resp.AppendCommandStrings(dst, "LRANGE", collection(listKey, k, spread), "0", rangeStop)
	}
	generators["spop"] = func(dst []byte, k, _ string, _ *rand.Rand, spread bool) []byte {
		return resp.AppendCommandStrings(dst, "SPOP", collection(spopKey, k, spread))
	}
	generators["sismember"] = func(dst []byte, k, _ string, rnd *rand.Rand, spread bool) []byte {
		return resp.AppendCommandStrings(dst, "SISMEMBER", collection(setKey, k, spread), element(rnd.IntN(size(spread))))
	}
	generators["zrange"] = func(dst []byte, k, _ string, _ *rand.Rand, spread bool) []byte {
		return resp.AppendCommandStrings(dst, "ZRANGE", collection(zsetKey, k, spread), "0", rangeStop)
	}
	generators["zrank"] = func(dst []byte, k, _ string, rnd *rand.Rand, spread bool) []byte {
		return resp.AppendCommandStrings(dst, "ZRANK", collection(zsetKey, k, spread), element(rnd.IntN(size(spread))))
	}
	generators["del"] = func(dst []byte, k, _ string, _ *rand.Rand, _ bool) []byte {
		return resp.AppendCommandStrings(dst, "DEL", delPrefix+k)
	}
	generators["exists"] = func(dst []byte, k, _ string, _ *rand.Rand, _ bool) []byte {
		return resp.AppendCommandStrings(dst, "EXISTS", k)
	}
	generators["expire"] = func(dst []byte, k, _ string, _ *rand.Rand, _ bool) []byte {
		return resp.AppendCommandStrings(dst, "EXPIRE", k, expireSeconds)
	}
	generators["xadd"] = func(dst []byte, k, v string, _ *rand.Rand, spread bool) []byte {
		return resp.AppendCommandStrings(dst, "XADD", collection("mystream", k, spread), "*", "field", v)
	}
	generators["eval"] = func(dst []byte, k, _ string, _ *rand.Rand, _ bool) []byte {
		return resp.AppendCommandStrings(dst, "EVAL", evalScript, "1", "evalcounter:"+k)
	}
}

// multiKeyGenerators builds the generators of the commands that name several
// keys; they need the key space to draw all but the first.
var multiKeyGenerators = map[string]func(keySpace int) cmdGen{
	"mget": func(keySpace int) cmdGen {
		return func(dst []byte, k, _ string, rnd *rand.Rand, _ bool) []byte {
			args := append(make([]string, 0, 1+multiKeys), "MGET", k)
			for range multiKeys - 1 {
				args = append(args, randomKey(rnd, keySpace))
			}
			return resp.AppendCommandStrings(dst, args...)
		}
	},
	"mset": func(keySpace int) cmdGen {
		return func(dst []byte, k, v string, rnd *rand.Rand, _ bool) []byte {
			args := append(make([]string, 0, 1+2*multiKeys), "MSET", k, v)
			for range multiKeys - 1 {
				args = append(args, randomKey(rnd, keySpace), v)
			}
			return resp.AppendCommandStrings(dst, args...)
		}
	},
}

// generator returns the command generator of the named test.
func generator(name string, cfg Config) (cmdGen, bool) {
	if build, ok := multiKeyGenerators[name]; ok {
		return build(cfg.KeySpace), true
	}
	gen, ok := generators[name]
	return gen, ok
}

// sequentialTests use each key once: request i names key:<i> whatever -r says.
var sequentialTests = map[string]bool{"del": true}

// consumingTests remove what they read, so the amount to prefill follows from
// the request count and a -duration run cannot be prepared.
var consumingTests = map[string]bool{"del": true, "spop": true}

// prefills write the data a test needs; tests without an entry need none.
var prefills = map[string]func(*prefiller){
	"hget": func(p *prefiller) {
		p.collections(hashKey, size(p.cfg.Spread), "HSET", p.field)
	},
	"hgetall": func(p *prefiller) {
		p.collections(recordKey, spreadSize, "HSET", p.field)
	},
	"lrange": func(p *prefiller) {
		p.collections(listKey, size(p.cfg.Spread), "RPUSH", func(int) []string { return []string{p.val} })
	},
	"sismember": func(p *prefiller) {
		p.collections(setKey, size(p.cfg.Spread), "SADD", member)
	},
	"zrange": prefillZset,
	"zrank":  prefillZset,
	"spop": func(p *prefiller) {
		n := p.cfg.Requests
		if p.cfg.Spread && p.cfg.KeySpace > 0 {
			// Keys are drawn at random, so some sets are popped more often
			// than average: give each twice its share and a little more.
			n = 2*((p.cfg.Requests+p.cfg.KeySpace-1)/p.cfg.KeySpace) + spreadSize
		}
		p.collections(spopKey, n, "SADD", member)
	},
	"mget":   prefillStrings,
	"exists": prefillStrings,
	"expire": prefillStrings,
	"del": func(p *prefiller) {
		for i := range p.cfg.Requests {
			p.send("SET", delPrefix+numberedKey(i), p.val)
		}
	},
}

// member returns the SADD arguments of element i.
func member(i int) []string { return []string{element(i)} }

// prefillZset fills the sorted sets, scoring each member by its index.
func prefillZset(p *prefiller) {
	p.collections(zsetKey, size(p.cfg.Spread), "ZADD", func(i int) []string { return []string{strconv.Itoa(i), element(i)} })
}

// prefillStrings sets every key the test can draw.
func prefillStrings(p *prefiller) {
	for i := range max(p.cfg.KeySpace, 1) {
		k := fixedKey
		if p.cfg.KeySpace > 0 {
			k = numberedKey(i)
		}
		p.send("SET", k, p.val)
	}
}

// prefiller pipelines setup commands over one connection. The first failure
// is kept in err and turns later calls into no-ops.
type prefiller struct {
	cfg     Config
	val     string
	conn    net.Conn
	rd      *resp.Reader
	buf     []byte
	pending int // commands buffered and not yet answered
	err     error
}

// field returns the HSET arguments of element i.
func (p *prefiller) field(i int) []string { return []string{element(i), p.val} }

// collections replaces each collection a test reads (name, or with -spread
// name:<key> for every key) with n elements added by cmd; item returns the
// arguments of element i.
func (p *prefiller) collections(name string, n int, cmd string, item func(i int) []string) {
	keys := 1
	if p.cfg.Spread && p.cfg.KeySpace > 0 {
		keys = p.cfg.KeySpace
	}
	for k := range keys {
		key := name
		if p.cfg.Spread {
			suffix := fixedKey
			if p.cfg.KeySpace > 0 {
				suffix = numberedKey(k)
			}
			key = collection(name, suffix, true)
		}
		p.send("DEL", key)
		for from := 0; from < n && p.err == nil; from += prefillBatch {
			args := []string{cmd, key}
			for i := from; i < min(from+prefillBatch, n); i++ {
				args = append(args, item(i)...)
			}
			p.send(args...)
		}
	}
}

// send buffers one command and flushes once enough has accumulated.
func (p *prefiller) send(args ...string) {
	if p.err != nil {
		return
	}
	p.buf = resp.AppendCommandStrings(p.buf, args...)
	p.pending++
	if len(p.buf) >= prefillFlush {
		p.flush()
	}
}

// flush writes the buffered commands and reads their replies, which are all
// short, so writing everything before reading cannot deadlock.
func (p *prefiller) flush() {
	if p.err != nil || p.pending == 0 {
		return
	}
	if p.err = p.conn.SetDeadline(time.Now().Add(prefillTimeout)); p.err != nil {
		return
	}
	if _, p.err = p.conn.Write(p.buf); p.err != nil {
		return
	}
	for range p.pending {
		v, err := p.rd.ReadValue()
		if err != nil {
			p.err = err
			return
		}
		if v.Type == '-' {
			p.err = fmt.Errorf("server error reply: %s", v.Str)
			return
		}
	}
	p.buf, p.pending = p.buf[:0], 0
}

// prefill writes the data the test needs, if any. It runs before the clients
// connect, so it is not part of the measured time.
func (s *shared) prefill() error {
	fill, ok := prefills[s.name]
	if !ok {
		return nil
	}
	conn, err := net.DialTimeout("tcp", s.cfg.Addr, 5*time.Second)
	if err != nil {
		return fmt.Errorf("prefill: dial %s: %w", s.cfg.Addr, err)
	}
	defer func() { _ = conn.Close() }() // setup connection; close error is irrelevant
	p := &prefiller{cfg: s.cfg, val: s.val, conn: conn, rd: resp.NewReader(conn, 4096)}
	fill(p)
	p.flush()
	if p.err != nil {
		return fmt.Errorf("prefill: %w", p.err)
	}
	return nil
}
