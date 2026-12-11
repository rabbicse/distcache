// Bloom filter commands (BF.*), as RedisBloom 8.4 (src/rebloom.c) implements
// them: argument parsing, error texts and reply shapes follow that source.
// The data structure is in src/internal/ds/bloom.

package server

import (
	"errors"
	"strings"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/ds/bloom"
)

// RedisBloom's Bloom filter configuration (bf-error-rate, bf-initial-size,
// bf-expansion-factor): the defaults BF.ADD, BF.MADD and BF.INSERT create
// filters with, and the ranges BF.RESERVE and BF.INSERT accept.
var (
	bfErrorRate = config.RegisterModuleFloat(config.ModuleFloatParam{
		Name: "bf-error-rate", Default: 0.01, Min: 0, Max: 1,
		Adjust: func(v float64) float64 { return min(v, bfErrorRateCap) },
	})
	bfInitialSize = config.RegisterModuleInt(config.ModuleIntParam{
		Name: "bf-initial-size", Default: 100, Min: 1, Max: 1 << 30,
	})
	bfExpansion = config.RegisterModuleInt(config.ModuleIntParam{
		Name: "bf-expansion-factor", Default: 2, Min: 0, Max: 32768,
	})
)

// bfErrorRateCap is RedisBloom's BF_ERROR_RATE_CAP: larger error rates are
// silently lowered to it.
const bfErrorRateCap = 0.25

// Reply texts of the Bloom filter commands.
const (
	errBFNotFound   = "ERR not found"
	errBFExists     = "ERR item exists"
	errBFBadData    = "ERR received bad data"
	errBFNoMemory   = "ERR Insufficient memory to create filter"
	errBFNotCreated = "ERR could not create filter"
	errBFFull       = "ERR non scaling filter is full"
	errBFInsert     = "ERR problem inserting into filter"
)

func init() {
	registerModuleCommands("bf",
		moduleCommand{Name: "bf.reserve", Arity: -4, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{argKey("key"), argDouble("error_rate"), argInt("capacity"),
				argBlock("expansion", argInt("expansion")).tok("EXPANSION").opt(),
				argToken("nonscaling", "NONSCALING").opt()},
			Handler: cmdBFReserve, ACL: "write fast bloom", Since: "1.0.0", Complexity: "O(1)",
			Summary: "Creates a new Bloom Filter"},
		moduleCommand{Name: "bf.add", Arity: 3, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argString("item")},
			Handler: cmdBFAdd, ACL: "write bloom", Since: "1.0.0",
			Complexity: "O(k), where k is the number of hash functions used by the last sub-filter",
			Summary:    "Adds an item to a Bloom Filter"},
		moduleCommand{Name: "bf.madd", Arity: -3, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argString("item").multi()},
			Handler: cmdBFAdd, ACL: "write bloom", Since: "1.0.0",
			Complexity: "O(k * n), where k is the number of hash functions and n is the number of items",
			Summary:    "Adds one or more items to a Bloom Filter. A filter will be created if it does not exist"},
		moduleCommand{Name: "bf.insert", Arity: -4, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{argKey("key"),
				argBlock("capacity", argInt("capacity")).tok("CAPACITY").opt(),
				argBlock("error", argDouble("error")).tok("ERROR").opt(),
				argBlock("expansion", argInt("expansion")).tok("EXPANSION").opt(),
				argToken("nocreate", "NOCREATE").opt(), argToken("nonscaling", "NONSCALING").opt(),
				argToken("items", "ITEMS"), argString("item").multi()},
			Handler: cmdBFInsert, ACL: "write bloom", Since: "1.0.0",
			Complexity: "O(k * n), where k is the number of hash functions and n is the number of items",
			Summary:    "Adds one or more items to a Bloom Filter. A filter will be created if it does not exist"},
		moduleCommand{Name: "bf.exists", Arity: 3, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argString("item")},
			Handler: cmdBFExists, ACL: "read bloom", Since: "1.0.0",
			Complexity: "O(k), where k is the number of hash functions used by the last sub-filter",
			Summary:    "Checks whether an item exists in a Bloom Filter"},
		moduleCommand{Name: "bf.mexists", Arity: -3, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argString("item").multi()},
			Handler: cmdBFExists, ACL: "read bloom", Since: "1.0.0",
			Complexity: "O(k * n), where k is the number of hash functions and n is the number of items",
			Summary:    "Checks whether one or more items exist in a Bloom Filter"},
		moduleCommand{Name: "bf.info", Arity: -2, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{argKey("key"),
				argOneOf("single_value",
					argToken("capcaity", "CAPACITY"), argToken("SIZE", "SIZE"), argToken("FILTERS", "FILTERS"),
					argToken("ITEMS", "ITEMS"), argToken("EXPANSION", "EXPANSION")).opt()},
			Handler: cmdBFInfo, ACL: "read fast bloom", Since: "1.0.0", Complexity: "O(1)",
			Summary: "Returns information about a Bloom Filter"},
		moduleCommand{Name: "bf.card", Arity: 2, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key")},
			Handler: cmdBFCard, ACL: "read fast bloom", Since: "2.4.4", Complexity: "O(1)",
			Summary: "Returns the cardinality of a Bloom filter"},
		// BF.DEBUG has no command info in RedisBloom: arity -1, no docs.
		moduleCommand{Name: "bf.debug", Arity: -1, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Handler: cmdBFDebug, ACL: "read bloom"},
		moduleCommand{Name: "bf.scandump", Arity: 3, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argInt("iterator")},
			Handler: cmdBFScanDump, ACL: "read bloom", Since: "1.0.0", Complexity: "O(n), where n is the capacity",
			Summary: "Begins an incremental save of the bloom filter"},
		moduleCommand{Name: "bf.loadchunk", Arity: 4, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argInt("iterator"), argString("data")},
			Handler: cmdBFLoadChunk, ACL: "write bloom", Since: "1.0.0", Complexity: "O(n), where n is the capacity",
			Summary: "Restores a filter previously saved using SCANDUMP"},
	)
}

// bfStatusError is RedisBloom's statusStrerror for a key that is not a
// Bloom filter.
func (c *Ctx) bfStatusError(st moduleKeyStatus) {
	if st == moduleKeyMismatch {
		c.WrongType()
		return
	}
	c.Err(errBFNotFound)
}

// bfCreate creates a filter at key as bfCreateChain does, replying with the
// error and returning nil when the parameters or the allocation, which guard
// is asked about, are refused.
func (c *Ctx) bfCreate(key string, errRate float64, capacity, expansion int64, nonScaling bool, guard bloom.Guard) *bloom.Filter {
	opts := bloom.OptNoRound | bloom.OptForce64
	if nonScaling {
		opts |= bloom.OptNoScaling
	}
	f, err := bloom.New(uint64(capacity), errRate, opts, uint32(expansion), guard)
	if err != nil {
		if errors.Is(err, bloom.ErrNoMemory) {
			c.Err(errBFNoMemory)
		} else {
			c.Err(errBFNotCreated)
		}
		return nil
	}
	c.DB.Add(key, f)
	return f
}

// argIndex is RMUtil_ArgIndex: the first argument, command name and key
// included, equal to s ignoring case, or -1.
func argIndex(args [][]byte, s string) int {
	for i, a := range args {
		if strings.EqualFold(string(a), s) {
			return i
		}
	}
	return -1
}

// cmdBFReserve implements BF.RESERVE key error_rate capacity [EXPANSION n]
// [NONSCALING]. Like RedisBloom it finds the keywords anywhere in the
// argument list and ignores other extra arguments.
func cmdBFReserve(c *Ctx) {
	if len(c.Args) > 7 {
		c.WrongArgs()
		return
	}
	errRate, ok := parseFloat(c.Args[2])
	if !ok {
		c.Err("ERR bad error rate")
		return
	}
	if !(errRate > 0 && errRate < 1) {
		c.Err("ERR error rate must be in the range (0.000000, 1.000000)")
		return
	}
	errRate = min(errRate, bfErrorRateCap)
	capacity, ok := parseInt(c.Args[3])
	if !ok {
		c.Err("ERR bad capacity")
		return
	}
	if capacity < 1 || capacity > 1<<30 {
		c.Err("ERR capacity must be in the range [1, 1073741824]")
		return
	}
	expansion := bfExpansion.Get(c.server.cfg)
	nonScaling := expansion == 0 || argIndex(c.Args, "NONSCALING") != -1
	ex := argIndex(c.Args, "EXPANSION")
	if ex+1 == len(c.Args) {
		c.Err("ERR no expansion")
		return
	}
	if ex != -1 {
		if expansion, ok = parseInt(c.Args[ex+1]); !ok {
			c.Err("ERR bad expansion")
			return
		}
		if expansion == 0 {
			nonScaling = true
		} else if nonScaling {
			c.Err("Nonscaling filters cannot expand")
			return
		}
		if expansion < 0 || expansion > 32768 {
			c.Err("ERR expansion must be in the range [0, 32768]")
			return
		}
	}
	key := c.Arg(1)
	if _, st := lookupModule[*bloom.Filter](c, key); st != moduleKeyEmpty {
		if st == moduleKeyOK {
			c.Err(errBFExists)
		} else {
			c.WrongType()
		}
		return
	}
	if c.bfCreate(key, errRate, capacity, expansion, nonScaling, c.allocGuard()) == nil {
		return
	}
	c.Dirty(1)
	c.W.WriteOK()
}

// bfInsertOptions are the parameters of bfInsert (RedisBloom's
// BFInsertOptions).
type bfInsertOptions struct {
	capacity, expansion int64
	errRate             float64
	autocreate, multi   bool
	nonScaling          bool
}

// bfDefaults returns the insert options the configuration sets.
func (c *Ctx) bfDefaults() bfInsertOptions {
	cfg := c.server.cfg
	exp := bfExpansion.Get(cfg)
	return bfInsertOptions{capacity: bfInitialSize.Get(cfg), expansion: exp, errRate: bfErrorRate.Get(cfg),
		autocreate: true, nonScaling: exp == 0}
}

// bfInsert is bfInsertCommon: it adds items to the filter at key, creating
// it when allowed, and replies with one boolean per item (an array unless
// o.multi is false). A full non-scaling filter ends the reply with an error
// element. The command propagates verbatim once the key was opened, even
// when nothing was new, as RedisModule_ReplicateVerbatim does, unless an item
// could not be added (see propagateApplied). items are the last arguments.
func (c *Ctx) bfInsert(key string, items [][]byte, o bfInsertOptions) {
	guard := c.allocGuard()
	f, st := lookupModule[*bloom.Filter](c, key)
	switch {
	case st == moduleKeyEmpty && o.autocreate:
		if f = c.bfCreate(key, o.errRate, o.capacity, o.expansion, o.nonScaling, guard); f == nil {
			return
		}
	case st != moduleKeyOK:
		c.bfStatusError(st)
		return
	}
	type result struct {
		added bool
		err   string
	}
	results := make([]result, 0, len(items))
	var applied appliedItems
	for i, it := range items {
		added, err := f.Add(it, guard)
		if err != nil && !errors.Is(err, bloom.ErrFull) {
			applied.refuse(items, i)
		} else {
			applied.keep(it)
		}
		switch {
		case errors.Is(err, bloom.ErrFull):
			results = append(results, result{err: errBFFull})
		case err != nil:
			results = append(results, result{err: errBFInsert})
		default:
			results = append(results, result{added: added})
		}
		if errors.Is(err, bloom.ErrFull) {
			break
		}
	}
	if o.multi {
		c.W.WriteArrayLen(len(results))
	}
	for _, r := range results {
		if r.err != "" {
			c.Err(r.err)
		} else {
			c.W.WriteBool(r.added)
		}
	}
	c.propagateApplied(items, applied)
}

// isMultiCmd is RedisBloom's isMulti: BF.MADD and BF.MEXISTS have an 'm'
// after "bf.".
func isMultiCmd(name []byte) bool { return len(name) > 3 && (name[3] == 'm' || name[3] == 'M') }

// cmdBFAdd implements BF.ADD key item and BF.MADD key item [item ...].
func cmdBFAdd(c *Ctx) {
	o := c.bfDefaults()
	o.multi = isMultiCmd(c.Args[0])
	c.bfInsert(c.Arg(1), c.Args[2:], o)
}

// cmdBFInsert implements BF.INSERT key [CAPACITY n] [ERROR rate]
// [EXPANSION n] [NOCREATE] [NONSCALING] ITEMS item [item ...]. Like
// RedisBloom it dispatches on the first letter of each option (any word
// starting with 'i' is ITEMS) and replies to a missing value with the arity
// error.
func cmdBFInsert(c *Ctx) {
	o := c.bfDefaults()
	o.multi = true
	itemsAt := -1
	n := len(c.Args)
	for i := 2; i < n && itemsAt < 0; {
		arg := c.Args[i]
		var first byte
		if len(arg) > 0 {
			first = arg[0] | 0x20
		}
		switch first {
		case 'i':
			i++
			itemsAt = i
		case 'e':
			if i++; i == n {
				c.WrongArgs()
				return
			}
			if len(arg) > 1 && arg[1]|0x20 == 'r' {
				rate, ok := parseFloat(c.Args[i])
				if !ok || !(rate > 0 && rate < 1) {
					c.Err("Bad error rate")
					return
				}
				o.errRate = min(rate, bfErrorRateCap)
			} else {
				exp, ok := parseInt(c.Args[i])
				if !ok || exp < 0 || exp > 32768 {
					c.Err("Bad expansion")
					return
				}
				o.expansion = exp
			}
			i++
		case 'c':
			if i++; i == n {
				c.WrongArgs()
				return
			}
			capacity, ok := parseInt(c.Args[i])
			if !ok || capacity < 1 || capacity > 1<<30 {
				c.Err("Bad capacity")
				return
			}
			o.capacity = capacity
			i++
		case 'n':
			if len(arg) > 2 && arg[2]|0x20 == 'c' {
				o.autocreate = false
			} else {
				o.nonScaling = true
			}
			i++
		default:
			c.Err("Unknown argument received")
			return
		}
	}
	if o.expansion == 0 {
		o.nonScaling = true
	}
	if itemsAt < 0 || itemsAt == n {
		c.WrongArgs()
		return
	}
	c.bfInsert(c.Arg(1), c.Args[itemsAt:], o)
}

// cmdBFExists implements BF.EXISTS key item and BF.MEXISTS key item
// [item ...]. A missing key, and also a key of another type, answers false.
func cmdBFExists(c *Ctx) {
	f, st := lookupModule[*bloom.Filter](c, c.Arg(1))
	if isMultiCmd(c.Args[0]) {
		c.W.WriteArrayLen(len(c.Args) - 2)
	}
	for _, it := range c.Args[2:] {
		c.W.WriteBool(st == moduleKeyOK && f.Exists(it))
	}
}

// bfInfoFields are BF.INFO's fields: the reply label and the argument that
// selects it alone.
var bfInfoFields = []struct{ label, arg string }{
	{"Capacity", "capacity"}, {"Size", "size"}, {"Number of filters", "filters"},
	{"Number of items inserted", "items"}, {"Expansion rate", "expansion"},
}

// writeBFInfoValue writes field i of BF.INFO for f.
func (c *Ctx) writeBFInfoValue(f *bloom.Filter, i int) {
	switch i {
	case 0:
		c.W.WriteInt(int64(f.Capacity()))
	case 1:
		c.W.WriteInt(f.MemUsage())
	case 2:
		c.W.WriteInt(int64(f.NumFilters()))
	case 3:
		c.W.WriteInt(int64(f.Count()))
	default:
		if f.NonScaling() {
			c.W.WriteNull()
		} else {
			c.W.WriteInt(int64(f.Growth()))
		}
	}
}

// cmdBFInfo implements BF.INFO key [CAPACITY | SIZE | FILTERS | ITEMS |
// EXPANSION]. RESP3 replies with a map; RESP2 with a flat array, which for
// one field holds only the value.
func cmdBFInfo(c *Ctx) {
	if len(c.Args) > 3 {
		c.WrongArgs()
		return
	}
	f, st := lookupModule[*bloom.Filter](c, c.Arg(1))
	if st != moduleKeyOK {
		c.bfStatusError(st)
		return
	}
	if len(c.Args) == 3 {
		for i, fld := range bfInfoFields {
			if strings.EqualFold(c.Arg(2), fld.arg) {
				if c.W.Proto >= 3 {
					c.W.WriteMapLen(1)
					c.W.WriteSimple(fld.label)
				} else {
					c.W.WriteArrayLen(1)
				}
				c.writeBFInfoValue(f, i)
				return
			}
		}
		c.Err("Invalid information value")
		return
	}
	c.W.WriteMapLen(len(bfInfoFields))
	for i, fld := range bfInfoFields {
		c.W.WriteSimple(fld.label)
		c.writeBFInfoValue(f, i)
	}
}

// cmdBFCard implements BF.CARD key: the items added, 0 for a missing key.
func cmdBFCard(c *Ctx) {
	f, st := lookupModule[*bloom.Filter](c, c.Arg(1))
	switch st {
	case moduleKeyEmpty:
		c.W.WriteInt(0)
	case moduleKeyMismatch:
		c.WrongType()
	default:
		c.W.WriteInt(int64(f.Count()))
	}
}

// cmdBFDebug implements BF.DEBUG key: "size:<items>" then one line per link.
func cmdBFDebug(c *Ctx) {
	if len(c.Args) != 2 {
		c.WrongArgs()
		return
	}
	f, st := lookupModule[*bloom.Filter](c, c.Arg(1))
	if st != moduleKeyOK {
		c.bfStatusError(st)
		return
	}
	lines := f.DebugLines()
	c.W.WriteArrayLen(len(lines))
	for _, l := range lines {
		c.W.WriteBulkString(l)
	}
}

// cmdBFScanDump implements BF.SCANDUMP key iterator: iterator 0 returns
// [1, header]; later iterators return the next chunk of bit array and its
// iterator, and [0, ""] once done.
func cmdBFScanDump(c *Ctx) {
	f, st := lookupModule[*bloom.Filter](c, c.Arg(1))
	if st != moduleKeyOK {
		c.bfStatusError(st)
		return
	}
	iter, ok := parseInt(c.Args[2])
	if !ok {
		c.Err("Second argument must be numeric")
		return
	}
	c.W.WriteArrayLen(2)
	if iter == 0 {
		c.W.WriteInt(1)
		c.W.WriteBulk(f.AppendHeader(nil))
		return
	}
	next, data := f.Chunk(iter, bloom.MaxChunk)
	c.W.WriteInt(next)
	c.W.WriteBulk(data)
}

// cmdBFLoadChunk implements BF.LOADCHUNK key iterator data: iterator 1 on a
// missing key creates the filter from a SCANDUMP header; later iterators
// copy chunks into an existing filter.
func cmdBFLoadChunk(c *Ctx) {
	iter, ok := parseInt(c.Args[2])
	if !ok {
		c.Err("ERR Second argument must be numeric")
		return
	}
	key := c.Arg(1)
	f, st := lookupModule[*bloom.Filter](c, key)
	if st == moduleKeyEmpty && iter == 1 {
		nf, err := bloom.FromHeader(c.Args[3], c.allocGuard())
		if err != nil {
			c.Err(errBFBadData)
			return
		}
		c.DB.Add(key, nf)
		c.Dirty(1)
		c.W.WriteOK()
		return
	}
	if st != moduleKeyOK {
		c.bfStatusError(st)
		return
	}
	switch err := f.LoadChunk(iter, c.Args[3]); {
	case errors.Is(err, bloom.ErrNoLink):
		c.Err("ERR invalid offset - no link found")
	case errors.Is(err, bloom.ErrTooBig):
		c.Err("ERR invalid chunk - Too big for current filter")
	case err != nil:
		c.Err(errBFBadData)
	default:
		c.Dirty(1)
		c.W.WriteOK()
	}
}
