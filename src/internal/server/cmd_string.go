// String commands: GET, SET and variants, counters, ranges.
//
// Values are read through getStr or storage.StringBytes, which decompress a
// compressed value, and stored through stringValue (whole-value writes) or
// storeModified (commands that rewrite a string); see compression.go.

package server

import (
	"bytes"
	"math"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/storage"
	"github.com/rabbicse/distcache/src/internal/xxh3"
)

const maxStringSize = 512 * 1024 * 1024

// getStr looks up a string key. ok=false means a WRONGTYPE reply was sent.
// A compressed value comes back decompressed, in a new slice.
func (c *Ctx) getStr(key string) (val []byte, e *storage.Entry, ok bool) {
	e = c.Lookup(key)
	if e == nil {
		return nil, nil, true
	}
	b, isStr := storage.StringBytes(e.Value)
	if !isStr {
		c.WrongType()
		return nil, nil, false
	}
	return b, e, true
}

// expireOpts holds parsed EX/PX/EXAT/PXAT/KEEPTTL/PERSIST options.
type expireOpts struct {
	at      int64 // absolute ms, 0 = none
	keepTTL bool
	persist bool
	set     bool
}

// parseExpireArg parses the value for EX/PX/EXAT/PXAT. cmdName is used for
// the "invalid expire time in '<cmd>' command" error.
func (c *Ctx) parseExpireArg(unit string, raw []byte, cmdName string) (int64, bool) {
	n, ok := parseInt(raw)
	if !ok {
		c.Err(errNotInt)
		return 0, false
	}
	bad := func() (int64, bool) {
		c.Err("ERR invalid expire time in '" + cmdName + "' command")
		return 0, false
	}
	if n <= 0 {
		return bad()
	}
	ms := n
	if unit == "ex" || unit == "exat" {
		if n > math.MaxInt64/1000 {
			return bad()
		}
		ms = n * 1000
	}
	if unit == "ex" || unit == "px" {
		now := c.NowMs()
		if ms > math.MaxInt64-now {
			return bad()
		}
		ms += now
	}
	return ms, true
}

func cmdGet(c *Ctx) {
	v, e, ok := c.getStr(c.Arg(1))
	if !ok {
		return
	}
	if e == nil {
		c.W.WriteNull()
		return
	}
	c.W.WriteBulk(v)
}

// valueCond is a Redis 8.4 value condition (SET and DELEX: IFEQ, IFNE, IFDEQ,
// IFDNE). The zero value means no condition.
type valueCond uint8

const (
	condNone valueCond = iota
	condIfEq
	condIfNe
	condIfDeq
	condIfDne
)

// digestHexLen is the length of a DIGEST reply and of an IFDEQ/IFDNE argument.
const digestHexLen = 16

// errDigestLen is the reply for an IFDEQ/IFDNE digest of the wrong length.
var errDigestLen = "ERR must be exactly " + strconv.Itoa(digestHexLen) + " hexadecimal characters"

// parseValueCond maps an upper or lower case option name to its condition.
func parseValueCond(opt string) valueCond {
	switch opt {
	case "ifeq":
		return condIfEq
	case "ifne":
		return condIfNe
	case "ifdeq":
		return condIfDeq
	case "ifdne":
		return condIfDne
	}
	return condNone
}

// wantsMatch reports whether the condition holds when the compared values are
// equal (IFEQ, IFDEQ) rather than different (IFNE, IFDNE).
func (k valueCond) wantsMatch() bool { return k == condIfEq || k == condIfDeq }

// isDigest reports whether the condition compares digests.
func (k valueCond) isDigest() bool { return k == condIfDeq || k == condIfDne }

// digestHex returns the DIGEST of a string value: the XXH3 64-bit hash as 16
// lowercase, zero-padded hexadecimal characters.
func digestHex(v []byte) [digestHexLen]byte {
	var out [digestHexLen]byte
	h := xxh3.Sum64(v)
	const hexdigits = "0123456789abcdef"
	for i := digestHexLen - 1; i >= 0; i-- {
		out[i] = hexdigits[h&0xf]
		h >>= 4
	}
	return out
}

// condHolds evaluates cond against the stored string cur and the operand arg.
// ok=false means a digest operand of the wrong length (an error was written).
// Digest operands compare case-insensitively, as in Redis.
func (c *Ctx) condHolds(k valueCond, cur, arg []byte) (holds, ok bool) {
	var equal bool
	if k.isDigest() {
		if len(arg) != digestHexLen {
			c.Err(errDigestLen)
			return false, false
		}
		d := digestHex(cur)
		equal = bytes.EqualFold(d[:], arg)
	} else {
		equal = bytes.Equal(cur, arg)
	}
	return equal == k.wantsMatch(), true
}

// cmdSet is SET key value with its conditions, GET and expiry options.
func cmdSet(c *Ctx) {
	key := c.Arg(1)
	val := c.Args[2]
	var nx, xx, get bool
	var cond valueCond
	var condArg []byte
	var exp expireOpts
	var expUnit string
	var expRaw []byte
	var choice compressChoice
	for i := 3; i < len(c.Args); i++ {
		opt := strings.ToLower(c.Arg(i))
		switch {
		case opt == "nx" && !xx:
			nx = true
		case opt == "xx" && !nx:
			xx = true
		case opt == "get":
			get = true
		case opt == "compress" && choice != choiceNoCompress:
			// DistCache's per-write compression options exclude each
			// other; repeating one is fine.
			choice = choiceCompress
		case opt == "nocompress" && choice != choiceCompress:
			choice = choiceNoCompress
		case opt == "keepttl" && !exp.set:
			exp.keepTTL = true
		case isExpireOpt(opt) && !exp.keepTTL && (expUnit == "" || expUnit == opt) && i+1 < len(c.Args):
			// Like Redis, a repeated option of the same unit is accepted (the
			// last value wins); a different unit or KEEPTTL is a syntax error.
			// The value is validated after every option is parsed.
			exp.set = true
			expUnit = opt
			expRaw = c.Args[i+1]
			i++
		case i+1 < len(c.Args) && !nx && !xx && parseValueCond(opt) != condNone && (cond == condNone || cond == parseValueCond(opt)):
			// IFEQ, IFNE, IFDEQ and IFDNE exclude NX, XX and each other (a
			// repeat of the same one is fine and the last operand wins). As in
			// Redis, NX/XX given before them are rejected here, but NX/XX given
			// after them are accepted (and then never succeed).
			cond = parseValueCond(opt)
			condArg = c.Args[i+1]
			i++
		default:
			c.SyntaxErr()
			return
		}
	}
	if exp.set {
		at, ok := c.parseExpireArg(expUnit, expRaw, "set")
		if !ok {
			return
		}
		exp.at = at
	}
	// Only GET and the value conditions care what the key holds; a plain SET
	// replaces any type.
	var old []byte
	// Redis touches the key in SET's write lookup and Overwrite keeps what
	// that touch left (dbSetValue carries old->lru over). Under a policy
	// other than LFU only the LRU clock is observable (OBJECT IDLETIME;
	// OBJECT FREQ is an error), so a plain SET, which always overwrites,
	// skips the full touch (an LFU decay and a random draw) and stores just
	// the clock. NoTouch clients keep the old clock in both cases.
	var e *storage.Entry
	if !nx && !xx && !get && cond == condNone && !c.server.lfuPolicy() {
		e = c.lookupNoTouch(key)
		if e != nil {
			c.DB.TouchLRU(e)
		}
	} else {
		e = c.Lookup(key)
	}
	if get && e != nil {
		b, isStr := storage.StringBytes(e.Value)
		if !isStr {
			c.WrongType()
			return
		}
		old = b
		// Redis's GET reads the key with its own lookup, a second touch.
		c.DB.Touch(e)
	}
	abort := (nx && e != nil) || ((xx || cond == condIfEq || cond == condIfDeq) && e == nil)
	if !abort && cond != condNone && e != nil {
		// Redis reads the current value for a condition with another
		// lookup, which touches the key again.
		c.DB.Touch(e)
		cur, isStr := storage.StringBytes(e.Value)
		if !isStr {
			c.WrongType()
			return
		}
		holds, ok := c.condHolds(cond, cur, condArg)
		if !ok {
			return
		}
		abort = !holds
	}
	if abort {
		if get {
			if e == nil {
				c.W.WriteNull()
			} else {
				c.W.WriteBulk(old)
			}
		} else {
			c.W.WriteNull()
		}
		return
	}
	if exp.set && exp.at <= c.DB.Now && !c.isMaster {
		// Already expired: delete (if present) and propagate a DEL.
		if c.DB.Delete(key) {
			c.Dirty(1)
			c.RewriteStrings("DEL", key)
		} else {
			c.Dirty(1)
			c.NoPropagate()
		}
		if get {
			if e == nil {
				c.W.WriteNull()
			} else {
				c.W.WriteBulk(old)
			}
		} else {
			c.W.WriteOK()
		}
		return
	}
	var stored any
	if choice != choiceNone {
		stored = c.compressValue(key, val, choice)
	} else {
		stored = c.stringValue(key, val)
	}
	if e != nil {
		// old still holds the previous bytes for GET. The entry keeps the
		// access data the lookup left, as in Redis.
		c.DB.Overwrite(key, e, stored, exp.keepTTL)
		if exp.set {
			c.DB.SetExpire(key, e, exp.at)
		}
	} else {
		// A new key: one map write, TTL included (exp.at is 0 without an
		// expiry option, and KEEPTTL has no TTL to keep).
		c.DB.Insert(key, stored, exp.at)
	}
	c.Dirty(1)
	// Overwrite and Insert accounted the memory; SetExpire changes none.
	c.memExact = true
	// Propagate without NX, XX, GET and conditions, and with the
	// compression decision when the write made one (compression.go). A
	// plain SET is already in its propagated form.
	if tok := c.compressionToken(choice, stored); exp.set || exp.keepTTL || len(c.Args) > 3 || tok != nil {
		out := make([][]byte, 3, 6)
		out[0], out[1], out[2] = []byte("SET"), c.Args[1], val
		if exp.set {
			out = append(out, []byte("PXAT"), formatInt(exp.at))
		} else if exp.keepTTL {
			out = append(out, []byte("KEEPTTL"))
		}
		if tok != nil {
			out = append(out, tok)
		}
		c.Rewrite(out...)
	}
	if get {
		if e == nil {
			c.W.WriteNull()
		} else {
			c.W.WriteBulk(old)
		}
		return
	}
	c.W.WriteOK()
}

// cmdSetNX is SETNX key value.
func cmdSetNX(c *Ctx) {
	key := c.Arg(1)
	if c.DB.Lookup(key) != nil {
		c.W.WriteInt(0)
		return
	}
	c.DB.Insert(key, c.stringValue(key, c.Args[2]), 0)
	c.Dirty(1)
	c.memExact = true // Insert accounted the memory
	c.W.WriteInt(1)
}

// setexGeneric implements SETEX and PSETEX; unit is "ex" or "px".
func setexGeneric(c *Ctx, unit string) {
	at, ok := c.parseExpireArg(unit, c.Args[2], strings.ToLower(c.Cmd.Name))
	if !ok {
		return
	}
	key := c.Arg(1)
	stored := c.stringValue(key, c.Args[3])
	// Put, like Redis's setKey: an existing key keeps its touched access data.
	e := c.DB.Put(key, stored, false)
	c.DB.SetExpire(key, e, at)
	c.Dirty(1)
	c.memExact = true // Put accounted the memory

	if tok := c.compressionToken(choiceNone, stored); tok != nil {
		c.Rewrite([]byte("SET"), c.Args[1], c.Args[3], []byte("PXAT"), formatInt(at), tok)
	} else {
		c.Rewrite([]byte("SET"), c.Args[1], c.Args[3], []byte("PXAT"), formatInt(at))
	}
	c.W.WriteOK()
}

func cmdSetEX(c *Ctx)  { setexGeneric(c, "ex") }
func cmdPSetEX(c *Ctx) { setexGeneric(c, "px") }

func cmdGetSet(c *Ctx) {
	old, e, ok := c.getStr(c.Arg(1))
	if !ok {
		return
	}
	stored := c.stringValue(c.Arg(1), c.Args[2])
	if e != nil {
		// Redis reads with GET's lookup and then writes with setKey's,
		// so the key is touched twice and keeps its access data.
		c.DB.Touch(e)
		c.DB.Overwrite(c.Arg(1), e, stored, false)
	} else {
		c.DB.Insert(c.Arg(1), stored, 0) // getStr found no key
	}
	c.Dirty(1)
	if tok := c.compressionToken(choiceNone, stored); tok != nil {
		c.Rewrite([]byte("SET"), c.Args[1], c.Args[2], tok)
	} else {
		c.Rewrite([]byte("SET"), c.Args[1], c.Args[2])
	}
	if e == nil {
		c.W.WriteNull()
	} else {
		c.W.WriteBulk(old)
	}
}

func cmdGetDel(c *Ctx) {
	v, e, ok := c.getStr(c.Arg(1))
	if !ok {
		return
	}
	if e == nil {
		c.W.WriteNull()
		return
	}
	c.DB.Delete(c.Arg(1))
	c.Dirty(1)
	c.RewriteStrings("DEL", c.Arg(1))
	c.W.WriteBulk(v)
}

func cmdGetEx(c *Ctx) {
	key := c.Arg(1)
	var exp expireOpts
	for i := 2; i < len(c.Args); i++ {
		opt := strings.ToLower(c.Arg(i))
		switch {
		case opt == "persist" && !exp.set && !exp.persist:
			exp.persist = true
		case (opt == "ex" || opt == "px" || opt == "exat" || opt == "pxat") && !exp.set && !exp.persist && i+1 < len(c.Args):
			at, ok := c.parseExpireArg(opt, c.Args[i+1], "getex")
			if !ok {
				return
			}
			exp.set = true
			exp.at = at
			i++
		default:
			c.SyntaxErr()
			return
		}
	}
	v, e, ok := c.getStr(key)
	if !ok {
		return
	}
	if e == nil {
		c.W.WriteNull()
		return
	}
	c.W.WriteBulk(v)
	if exp.set {
		if exp.at <= c.DB.Now && !c.isMaster {
			c.DB.Delete(key)
			c.Dirty(1)
			c.RewriteStrings("DEL", key)
			return
		}
		c.DB.SetExpire(key, e, exp.at)
		c.Dirty(1)
		c.Rewrite([]byte("PEXPIREAT"), c.Args[1], formatInt(exp.at))
	} else if exp.persist && e.ExpireAt != 0 {
		c.DB.SetExpire(key, e, 0)
		c.Dirty(1)
		c.Rewrite([]byte("PERSIST"), c.Args[1])
	}
}

// cmdMGet is MGET key [key ...]. The key names come from c.Arg, which hands
// back the strings the dispatcher built for locking instead of converting
// each argument again, and the keyspace hit and miss counters, shared by
// every connection, are added to once per command instead of once per key.
func cmdMGet(c *Ctx) {
	c.W.WriteArrayLen(len(c.Args) - 1)
	var hits, misses int64
	for i := 1; i < len(c.Args); i++ {
		e := c.DB.Lookup(c.Arg(i))
		if e == nil {
			misses++
			c.W.WriteNull()
			continue
		}
		hits++
		if b, ok := storage.StringBytes(e.Value); ok {
			c.W.WriteBulk(b)
		} else {
			c.W.WriteNull()
		}
	}
	c.countLookups(hits, misses)
}

// cmdMSet is MSET key value [key value ...]. Each value goes in through
// DB.Put, which overwrites an existing key's entry in place and keeps its
// memory accounting current, so runHandler need not look every key up again.
func cmdMSet(c *Ctx) {
	if len(c.Args)%2 != 1 {
		c.WrongArgs()
		return
	}
	// Put, like Redis's setKey: an existing key keeps its touched access data.
	for i := 1; i < len(c.Args); i += 2 {
		key := c.Arg(i)
		c.DB.Put(key, c.stringValue(key, c.Args[i+1]), false)
	}
	c.Dirty(int64(len(c.Args) / 2))
	c.memExact = true // Put accounted the memory
	c.W.WriteOK()
}

// cmdMSetNX is MSETNX key value [key value ...]: like MSET, but only when no
// key exists.
func cmdMSetNX(c *Ctx) {
	if len(c.Args)%2 != 1 {
		c.WrongArgs()
		return
	}
	for i := 1; i < len(c.Args); i += 2 {
		if c.DB.Lookup(c.Arg(i)) != nil {
			c.W.WriteInt(0)
			return
		}
	}
	for i := 1; i < len(c.Args); i += 2 {
		key := c.Arg(i)
		c.DB.Put(key, c.stringValue(key, c.Args[i+1]), false)
	}
	c.Dirty(int64(len(c.Args) / 2))
	c.memExact = true // Put accounted the memory
	c.W.WriteInt(1)
}

// cmdStrlen is STRLEN key. A compressed value knows its original length, so
// it is not decompressed.
func cmdStrlen(c *Ctx) {
	e := c.Lookup(c.Arg(1))
	if e == nil {
		c.W.WriteInt(0)
		return
	}
	n, ok := storage.StringLen(e.Value)
	if !ok {
		c.WrongType()
		return
	}
	c.W.WriteInt(int64(n))
}

// cmdAppend is APPEND key value.
func cmdAppend(c *Ctx) {
	key := c.Arg(1)
	v, e, ok := c.getStr(key)
	if !ok {
		return
	}
	if e == nil {
		c.DB.Add(key, c.modifiedString(key, c.Args[2]))
		c.Dirty(1)
		c.memExact = true // Add accounted the memory
		c.W.WriteInt(int64(len(c.Args[2])))
		return
	}
	if int64(len(v))+int64(len(c.Args[2])) > maxStringSize {
		c.Err("ERR string exceeds maximum allowed size (proto-max-bulk-len)")
		return
	}
	nv := make([]byte, 0, growCap(len(v)+len(c.Args[2])))
	nv = append(append(nv, v...), c.Args[2]...)
	c.storeModified(key, e, nv)
	c.Dirty(1)
	c.memExact = true // storeModified accounted the memory
	c.W.WriteInt(int64(len(nv)))
}

func growCap(n int) int {
	if n < 64 {
		return n
	}
	return n + n/4
}

func cmdGetRange(c *Ctx) {
	start, ok := c.Int(2)
	if !ok {
		return
	}
	end, ok := c.Int(3)
	if !ok {
		return
	}
	v, e, ok := c.getStr(c.Arg(1))
	if !ok {
		return
	}
	if e == nil {
		c.W.WriteBulkString("")
		return
	}
	n := int64(len(v))
	if start < 0 && end < 0 && start > end {
		c.W.WriteBulkString("")
		return
	}
	if start < 0 {
		start = n + start
	}
	if end < 0 {
		end = n + end
	}
	if start < 0 {
		start = 0
	}
	if end < 0 {
		end = 0
	}
	if end >= n {
		end = n - 1
	}
	if start > end || n == 0 {
		c.W.WriteBulkString("")
		return
	}
	c.W.WriteBulk(v[start : end+1])
}

// cmdSetRange is SETRANGE key offset value.
func cmdSetRange(c *Ctx) {
	key := c.Arg(1)
	off, ok := c.Int(2)
	if !ok {
		return
	}
	if off < 0 {
		c.Err("ERR offset is out of range")
		return
	}
	val := c.Args[3]
	v, e, ok := c.getStr(key)
	if !ok {
		return
	}
	if e == nil {
		if len(val) == 0 {
			c.W.WriteInt(0)
			return
		}
	} else if len(val) == 0 {
		c.W.WriteInt(int64(len(v)))
		return
	}
	if off > maxStringSize-int64(len(val)) { // written this way so a huge offset cannot overflow
		c.Err("ERR string exceeds maximum allowed size (proto-max-bulk-len)")
		return
	}
	need := int(off) + len(val)
	nv := v
	if need > len(v) {
		nv = make([]byte, need)
		copy(nv, v)
	} else {
		nv = append([]byte(nil), v...)
	}
	copy(nv[off:], val)
	c.storeModified(key, e, nv)
	c.Dirty(1)
	c.memExact = true // storeModified accounted the memory
	c.W.WriteInt(int64(len(nv)))
}

// incrGeneric implements INCR, DECR, INCRBY and DECRBY: it adds delta to
// the integer at key, failing on overflow.
func incrGeneric(c *Ctx, delta int64) {
	key := c.Arg(1)
	v, e, ok := c.getStr(key)
	if !ok {
		return
	}
	var cur int64
	if e != nil {
		n, isInt := parseInt(v)
		if !isInt {
			c.Err(errNotInt)
			return
		}
		cur = n
	}
	if (delta < 0 && cur < 0 && delta < math.MinInt64-cur) || (delta > 0 && cur > 0 && delta > math.MaxInt64-cur) {
		c.Err(errOverflow)
		return
	}
	cur += delta
	nb := formatInt(cur)
	c.storeModified(key, e, nb)
	c.Dirty(1)
	c.memExact = true // storeModified accounted the memory
	c.W.WriteInt(cur)
}

func cmdIncr(c *Ctx) { incrGeneric(c, 1) }
func cmdDecr(c *Ctx) { incrGeneric(c, -1) }
func cmdIncrBy(c *Ctx) {
	d, ok := c.Int(2)
	if ok {
		incrGeneric(c, d)
	}
}
func cmdDecrBy(c *Ctx) {
	d, ok := c.Int(2)
	if !ok {
		return
	}
	if d == math.MinInt64 {
		c.Err("ERR decrement would overflow")
		return
	}
	incrGeneric(c, -d)
}

// formatLongDouble renders numbers like Redis' ld2string(LD_STR_HUMAN):
// fixed notation without trailing zeros.
func formatLongDouble(f float64) string {
	if math.IsInf(f, 0) {
		if f > 0 {
			return "inf"
		}
		return "-inf"
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if s == "-0" {
		s = "0"
	}
	return s
}

// cmdIncrByFloat is INCRBYFLOAT key increment; it propagates as SET KEEPTTL.
func cmdIncrByFloat(c *Ctx) {
	key := c.Arg(1)
	// Like Redis's string2ld, an infinite increment parses; the sum check
	// below then rejects it.
	incr, ok := parseFloat(c.Args[2])
	if !ok {
		c.Err(errNotFloat)
		return
	}
	v, e, ok := c.getStr(key)
	if !ok {
		return
	}
	var cur float64
	if e != nil {
		f, isF := parseFloat(v)
		if !isF || math.IsInf(f, 0) {
			c.Err(errNotFloat)
			return
		}
		cur = f
	}
	cur += incr
	if math.IsNaN(cur) || math.IsInf(cur, 0) {
		c.Err("ERR increment would produce NaN or Infinity")
		return
	}
	nb := []byte(formatLongDouble(cur))
	c.storeModified(key, e, nb)
	c.Dirty(1)
	c.memExact = true // storeModified accounted the memory
	c.Rewrite([]byte("SET"), c.Args[1], nb, []byte("KEEPTTL"))
	c.W.WriteBulk(nb)
}

func cmdLCS(c *Ctx) {
	// Redis checks both key types before parsing options and reports a
	// non-string with its own error rather than WRONGTYPE.
	var vals [2][]byte
	for i := range vals {
		e := c.Lookup(c.Arg(i + 1))
		if e == nil {
			continue
		}
		b, isStr := storage.StringBytes(e.Value)
		if !isStr {
			c.Err("ERR The specified keys must contain string values")
			return
		}
		vals[i] = b
	}
	a, b := vals[0], vals[1]
	var getLen, getIdx, withMatchLen bool
	var minMatch int64
	for i := 3; i < len(c.Args); i++ {
		opt := strings.ToLower(c.Arg(i))
		switch {
		case opt == "idx":
			getIdx = true
		case opt == "len":
			getLen = true
		case opt == "withmatchlen":
			withMatchLen = true
		case opt == "minmatchlen" && i+1 < len(c.Args):
			n, ok := c.Int(i + 1)
			if !ok {
				return
			}
			if n < 0 {
				n = 0
			}
			minMatch = n
			i++
		default:
			c.SyntaxErr()
			return
		}
	}
	if getIdx && getLen {
		c.Err("ERR If you want both the length and indexes, please just use IDX.")
		return
	}
	alen, blen := len(a), len(b)
	if uint64(alen+1)*uint64(blen+1)*4 > uint64(c.server.cfg.ProtoMaxBulkLen.Load()) {
		c.Err("ERR Insufficient memory, transient memory for LCS exceeds proto-max-bulk-len")
		return
	}
	tbl := make([]uint32, (alen+1)*(blen+1))
	at := func(i, j int) *uint32 { return &tbl[j+i*(blen+1)] }
	for i := 0; i <= alen; i++ {
		for j := 0; j <= blen; j++ {
			if i == 0 || j == 0 {
				*at(i, j) = 0
			} else if a[i-1] == b[j-1] {
				*at(i, j) = *at(i-1, j-1) + 1
			} else {
				l1, l2 := *at(i-1, j), *at(i, j-1)
				if l1 > l2 {
					*at(i, j) = l1
				} else {
					*at(i, j) = l2
				}
			}
		}
	}
	idx := int(*at(alen, blen))
	result := make([]byte, idx)
	type match struct{ as, ae, bs, be, l int }
	var matches []match
	arange0, arange1, brange0, brange1 := -1, -1, -1, -1
	i, j := alen, blen
	for i > 0 && j > 0 {
		emitRange := false
		if a[i-1] == b[j-1] {
			result[idx-1] = a[i-1]
			if arange0 == -1 {
				arange0, arange1 = i-1, i-1
				brange0, brange1 = j-1, j-1
			} else if arange0 == i && brange0 == j {
				arange0--
				brange0--
			} else {
				emitRange = true
			}
			if arange0 == 0 || brange0 == 0 {
				emitRange = true
			}
			idx--
			i--
			j--
		} else {
			l1, l2 := *at(i-1, j), *at(i, j-1)
			if l1 > l2 {
				i--
			} else {
				j--
			}
			if arange0 != -1 {
				emitRange = true
			}
		}
		if emitRange {
			ml := arange1 - arange0 + 1
			if minMatch == 0 || int64(ml) >= minMatch {
				matches = append(matches, match{arange0, arange1, brange0, brange1, ml})
			}
			arange0 = -1
		}
	}
	total := int64(*at(alen, blen))
	if getIdx {
		c.W.WriteMapLen(2)
		c.W.WriteBulkString("matches")
		c.W.WriteArrayLen(len(matches))
		for _, m := range matches {
			if withMatchLen {
				c.W.WriteArrayLen(3)
			} else {
				c.W.WriteArrayLen(2)
			}
			c.W.WriteArrayLen(2)
			c.W.WriteInt(int64(m.as))
			c.W.WriteInt(int64(m.ae))
			c.W.WriteArrayLen(2)
			c.W.WriteInt(int64(m.bs))
			c.W.WriteInt(int64(m.be))
			if withMatchLen {
				c.W.WriteInt(int64(m.l))
			}
		}
		c.W.WriteBulkString("len")
		c.W.WriteInt(total)
		return
	}
	if getLen {
		c.W.WriteInt(total)
		return
	}
	c.W.WriteBulk(result)
}

// isExpireOpt reports whether the lower-case option names an expiry unit.
func isExpireOpt(opt string) bool {
	return opt == "ex" || opt == "px" || opt == "exat" || opt == "pxat"
}

// cmdDigest implements DIGEST key: the XXH3 64-bit hash of a string value as
// 16 lowercase hex characters, or nil when the key does not exist.
func cmdDigest(c *Ctx) {
	v, e, ok := c.getStr(c.Arg(1))
	if !ok {
		return
	}
	if e == nil {
		c.W.WriteNull()
		return
	}
	d := digestHex(v)
	c.W.WriteBulk(d[:])
}

// cmdDelEx implements DELEX key [IFEQ v | IFNE v | IFDEQ d | IFDNE d]. Without
// a condition it deletes any type; with one the key must hold a string
// ("Key should be of string type if conditions are specified" otherwise).
// Replies 1 when deleted, 0 when the key is missing or the condition fails.
// Checks run in Redis's order: argument count, missing key, key type, then the
// condition name. It propagates as DEL and notifies "del".
func cmdDelEx(c *Ctx) {
	key := c.Arg(1)
	if len(c.Args) != 2 && len(c.Args) != 4 {
		c.WrongArgs()
		return
	}
	e := c.Lookup(key)
	if len(c.Args) == 2 && e != nil {
		c.DB.Delete(key)
		c.Dirty(1)
		c.RewriteStrings("DEL", key)
		c.W.WriteInt(1)
		return
	}
	if e == nil {
		c.W.WriteInt(0)
		return
	}
	cur, isStr := storage.StringBytes(e.Value)
	if !isStr {
		c.Err("ERR Key should be of string type if conditions are specified")
		return
	}
	cond := parseValueCond(strings.ToLower(c.Arg(2)))
	if cond == condNone {
		c.Err("ERR Invalid condition. Use IFEQ, IFNE, IFDEQ, or IFDNE")
		return
	}
	holds, ok := c.condHolds(cond, cur, c.Args[3])
	if !ok {
		return
	}
	if !holds {
		c.W.WriteInt(0)
		return
	}
	c.DB.Delete(key)
	c.Dirty(1)
	c.RewriteStrings("DEL", key)
	c.W.WriteInt(1)
}

// msetexKeys is the KeysFunc of MSETEX numkeys key value ...: the keys sit at
// every second position from 2. An invalid numkeys locks nothing; the handler
// rejects it before touching data.
func msetexKeys(args [][]byte) ([]int, bool) {
	if len(args) < 2 {
		return nil, false
	}
	n, ok := parseInt(args[1])
	if !ok || n < 1 || n > math.MaxInt32 {
		return nil, false
	}
	var pos []int
	for j := 0; j < int(n) && 2+2*j < len(args); j++ {
		pos = append(pos, 2+2*j)
	}
	return pos, false
}

// msetexCountFits reports whether the numkeys of an MSETEX is valid and that
// many key value pairs follow it.
func msetexCountFits(args [][]byte) bool {
	if len(args) < 2 {
		return false
	}
	n, ok := parseInt(args[1])
	return ok && n >= 1 && n <= int64(len(args)-2)/2
}

// cmdMSetEX implements MSETEX numkeys key value [key value ...] [NX | XX]
// [EX s | PX ms | EXAT ts | PXAT ts | KEEPTTL]. NX/XX are all-or-nothing over
// every key; the reply is 1 when the keys were set and 0 otherwise. Relative
// expiries propagate as PXAT. For each key in turn it notifies "expire" (when
// an expiry is applied) and then "set", the order Redis uses; the command
// table's automatic notification is off for MSETEX.
func cmdMSetEX(c *Ctx) {
	n, ok := parseInt(c.Args[1])
	if !ok || n < 1 || n > math.MaxInt32 {
		c.Err("ERR invalid numkeys value")
		return
	}
	if n*2+2 > int64(len(c.Args)) {
		c.Err("ERR wrong number of key-value pairs")
		return
	}
	var nx, xx bool
	var exp expireOpts
	var expUnit string
	var expRaw []byte
	expPos := -1
	for i := int(n)*2 + 2; i < len(c.Args); i++ {
		opt := strings.ToLower(c.Arg(i))
		switch {
		case opt == "nx" && !xx:
			nx = true
		case opt == "xx" && !nx:
			xx = true
		case opt == "keepttl" && !exp.set:
			exp.keepTTL = true
		case isExpireOpt(opt) && !exp.keepTTL && (expUnit == "" || expUnit == opt) && i+1 < len(c.Args):
			// A repeat of the same unit is accepted, the last value wins.
			exp.set = true
			expUnit = opt
			expRaw = c.Args[i+1]
			expPos = -1
			if opt == "ex" || opt == "px" {
				expPos = i
			}
			i++
		default:
			c.SyntaxErr()
			return
		}
	}
	// As in Redis the expiry is validated only after every option parsed.
	if exp.set {
		at, ok := c.parseExpireArg(expUnit, expRaw, "msetex")
		if !ok {
			return
		}
		exp.at = at
	}
	if nx || xx {
		for i := 2; i < int(n)*2+2; i += 2 {
			exists := c.Lookup(c.Arg(i)) != nil
			if (nx && exists) || (xx && !exists) {
				c.W.WriteInt(0)
				return
			}
		}
	}
	// An expiry in the past is stored like any other (Redis does the same);
	// the keys are expired by the next lookup or the active expiry cycle.
	for i := 2; i < int(n)*2+2; i += 2 {
		key := c.Arg(i)
		// Put, like Redis's setKey: an existing key is touched once more
		// (after the NX/XX check's lookup) and keeps its access data.
		ne := c.DB.Put(key, c.stringValue(key, c.Args[i+1]), exp.keepTTL)
		if exp.set {
			c.DB.SetExpire(key, ne, exp.at)
			c.server.notify(config.NotifyGeneric, "expire", key, c.DB.Idx)
		}
		c.server.notify(config.NotifyString, "set", key, c.DB.Idx)
	}
	c.Dirty(n)
	if expPos >= 0 {
		out := make([][]byte, len(c.Args))
		copy(out, c.Args)
		out[expPos] = []byte("PXAT")
		out[expPos+1] = formatInt(exp.at)
		c.Rewrite(out...)
	}
	c.W.WriteInt(1)
}
