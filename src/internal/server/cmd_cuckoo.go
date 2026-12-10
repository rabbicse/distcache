// Cuckoo filter commands (CF.*), as RedisBloom 8.4 (src/rebloom.c)
// implements them: argument parsing, error texts and reply shapes follow that
// source. The data structure is in src/internal/ds/cuckoo.

package server

import (
	"errors"
	"fmt"
	"math"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/ds/cuckoo"
)

// RedisBloom's cuckoo filter configuration: the parameters new filters get
// (cf-bucket-size, cf-initial-size, cf-max-iterations, cf-expansion-factor)
// and the number of sub-filters past which inserts are refused
// (cf-max-expansions). They are registered in init, not here, because the
// ranges of the two sizes refer to each other.
var (
	cfBucketSize, cfInitialSize, cfMaxIterations config.ModuleInt
	cfExpansion, cfMaxExpansions                 config.ModuleInt
)

// cfMaxCapacity is the upper bound of cf-initial-size and of a capacity.
const cfMaxCapacity = 1 << 30

// cfBucketSizeMax is the largest bucket size allowed now: a bucket may hold
// at most half of cf-initial-size.
func cfBucketSizeMax(cfg *config.Config) int64 {
	return min(cfInitialSize.Get(cfg)/2, cuckoo.MaxBucketSize)
}

// cfCapacityMin is the smallest cf-initial-size and CF.INSERT CAPACITY
// allowed now: two buckets of cf-bucket-size.
func cfCapacityMin(cfg *config.Config) int64 { return cfBucketSize.Get(cfg) * 2 }

// cfRangedParam registers an integer parameter whose range bounds returns;
// RedisBloom's ranges for the two sizes depend on each other's value.
func cfRangedParam(name string, def int64, bounds func(*config.Config) (lo, hi int64)) config.ModuleInt {
	return config.RegisterModuleInt(config.ModuleIntParam{
		Name: name, Default: def, Min: math.MinInt64, Max: math.MaxInt64,
		Check: func(cfg *config.Config, v int64) error {
			if lo, hi := bounds(cfg); v < lo || v > hi {
				return fmt.Errorf("Value for `%s` must be in the range [%d, %d]", name, lo, hi)
			}
			return nil
		},
	})
}

// Reply texts of the cuckoo filter commands.
const (
	errCFExpansions = "Maximum expansions reached"
	errCFFull       = "Filter is full"
	errCFNoMemory   = "ERR Insufficient memory"
	errCFCreateOOM  = "ERR Insufficient memory to create filter"
	errCFCreate     = "ERR Could not create filter"
	errCFPosition   = "Invalid position"
	errCFReadOnly   = "ERR CF.COMPACT is not allowed from read-only scripts"
)

// registerCuckooConfig registers the cf-* parameters.
func registerCuckooConfig() {
	cfBucketSize = cfRangedParam("cf-bucket-size", 2,
		func(cfg *config.Config) (int64, int64) { return 1, cfBucketSizeMax(cfg) })
	cfInitialSize = cfRangedParam("cf-initial-size", 1024,
		func(cfg *config.Config) (int64, int64) { return cfCapacityMin(cfg), cfMaxCapacity })
	cfMaxIterations = config.RegisterModuleInt(config.ModuleIntParam{
		Name: "cf-max-iterations", Default: 20, Min: 1, Max: math.MaxUint16,
	})
	cfExpansion = config.RegisterModuleInt(config.ModuleIntParam{
		Name: "cf-expansion-factor", Default: 1, Min: 0, Max: cuckoo.MaxExpansion,
	})
	cfMaxExpansions = config.RegisterModuleInt(config.ModuleIntParam{
		Name: "cf-max-expansions", Default: 32, Min: 1, Max: 1 << 16,
	})
}

func init() {
	registerCuckooConfig()
	const (
		oneInsert  = "O(k + i), where k is the number of sub-filters and i is maxIterations"
		manyInsert = "O(n * (k + i)), where n is the number of items, k is the number of sub-filters and i is maxIterations"
		oneLookup  = "O(k), where k is the number of sub-filters"
	)
	keyItem := []moduleArg{argKey("key"), argString("item")}
	items := []moduleArg{argToken("items", "ITEMS"), argString("item").multi()}
	registerModuleCommands("bf",
		moduleCommand{Name: "cf.reserve", Arity: -3, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{argKey("key"), argInt("capacity"),
				argBlock("bucketsize", argInt("bucketsize")).tok("BUCKETSIZE").opt(),
				argBlock("maxiterations", argInt("maxiterations")).tok("MAXITERATIONS").opt(),
				argBlock("expansion", argInt("expansion")).tok("EXPANSION").opt()},
			Handler: cmdCFReserve, ACL: "write fast cuckoo", Since: "1.0.0", Complexity: "O(1)",
			Summary: "Creates a new Cuckoo Filter"},
		moduleCommand{Name: "cf.add", Arity: 3, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args: keyItem, Handler: cmdCFAdd, ACL: "write cuckoo", Since: "1.0.0", Complexity: oneInsert,
			Summary: "Adds an item to a Cuckoo Filter"},
		moduleCommand{Name: "cf.addnx", Arity: 3, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args: keyItem, Handler: cmdCFAddNX, ACL: "write cuckoo", Since: "1.0.0", Complexity: oneInsert,
			Summary: "Adds an item to a Cuckoo Filter if the item did not exist previously."},
		moduleCommand{Name: "cf.insert", Arity: -4, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args: append([]moduleArg{argKey("key"),
				argBlock("capacity", argToken("capacity", "CAPACITY"), argInt("capacity")).opt(),
				argToken("nocreate", "NOCREATE").opt()}, items...),
			Handler: cmdCFInsert, ACL: "write cuckoo", Since: "1.0.0", Complexity: manyInsert,
			Summary: "Adds one or more items to a Cuckoo Filter. A filter will be created if it does not exist"},
		// RedisBloom's argument table for CF.INSERTNX differs from
		// CF.INSERT's: the CAPACITY token sits on nocreate.
		moduleCommand{Name: "cf.insertnx", Arity: -4, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args: append([]moduleArg{argKey("key"),
				argBlock("capacity", argInt("capacity")).opt(),
				argToken("nocreate", "CAPACITY").opt()}, items...),
			Handler: cmdCFInsertNX, ACL: "write cuckoo", Since: "1.0.0", Complexity: manyInsert,
			Summary: "Adds one or more items to a Cuckoo Filter if the items did not exist previously. A filter will be created if it does not exist"},
		moduleCommand{Name: "cf.exists", Arity: 3, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args: keyItem, Handler: cmdCFExists, ACL: "read cuckoo", Since: "1.0.0", Complexity: oneLookup,
			Summary: "Checks whether one or more items exist in a Cuckoo Filter"},
		moduleCommand{Name: "cf.mexists", Arity: -3, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argString("item").multi()},
			Handler: cmdCFMExists, ACL: "read cuckoo", Since: "1.0.0",
			Complexity: "O(k * n), where k is the number of sub-filters and n is the number of items",
			Summary:    "Checks whether one or more items exist in a Cuckoo Filter"},
		moduleCommand{Name: "cf.count", Arity: 3, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args: keyItem, Handler: cmdCFCount, ACL: "read cuckoo", Since: "1.0.0", Complexity: oneLookup,
			Summary: "Return the number of times an item might be in a Cuckoo Filter"},
		moduleCommand{Name: "cf.del", Arity: 3, Flags: "write fast", First: 1, Last: 1, Step: 1,
			Args: keyItem, Handler: cmdCFDel, ACL: "write cuckoo", Since: "1.0.0", Complexity: oneLookup,
			Summary: "Deletes an item from a Cuckoo Filter"},
		// RedisBloom registers CF.COMPACT as read-only although it moves
		// fingerprints; "exclusive" gives it the write lock that needs.
		// Like CF.DEBUG it has no command info: arity -1, no docs.
		moduleCommand{Name: "cf.compact", Arity: -1, Flags: "readonly fast exclusive", First: 1, Last: 1, Step: 1,
			Handler: cmdCFCompact, ACL: "read cuckoo"},
		moduleCommand{Name: "cf.scandump", Arity: 3, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argInt("iterator")},
			Handler: cmdCFScanDump, ACL: "read cuckoo", Since: "1.0.0", Complexity: "O(n), where n is the capacity",
			Summary: "Begins an incremental save of the bloom filter"},
		moduleCommand{Name: "cf.loadchunk", Arity: 4, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argInt("iterator"), argString("data")},
			Handler: cmdCFLoadChunk, ACL: "write cuckoo", Since: "1.0.0", Complexity: "O(n), where n is the capacity",
			Summary: "Restores a filter previously saved using SCANDUMP"},
		moduleCommand{Name: "cf.info", Arity: 2, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key")},
			Handler: cmdCFInfo, ACL: "read fast cuckoo", Since: "1.0.0", Complexity: "O(1)",
			Summary: "Returns information about a Cuckoo Filter"},
		moduleCommand{Name: "cf.debug", Arity: -1, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Handler: cmdCFDebug, ACL: "read cuckoo"},
	)
}

// cfCreate creates a filter at key, replying with the error and returning nil
// when it cannot, for instance because guard refuses the allocation.
func (c *Ctx) cfCreate(key string, capacity, bucketSize, maxIterations, expansion int64, guard cuckoo.Guard) *cuckoo.Filter {
	f, err := cuckoo.New(uint64(capacity), uint16(bucketSize), uint16(maxIterations), uint16(expansion), guard)
	if err != nil {
		if errors.Is(err, cuckoo.ErrNoMemory) {
			c.Err(errCFCreateOOM)
		} else {
			c.Err(errCFCreate)
		}
		return nil
	}
	c.DB.Add(key, f)
	return f
}

// cfReserveOption reads the value following the keyword name, wherever in the
// argument list it is, into v, which must lie in [lo, hi]. It replies with
// the error and returns false for a bad value.
func (c *Ctx) cfReserveOption(name string, v *int64, lo, hi int64) bool {
	i := argIndex(c.Args, name)
	if i < 0 {
		return true
	}
	ok := false
	if i+1 < len(c.Args) {
		*v, ok = parseInt(c.Args[i+1])
	}
	if !ok {
		c.Err("Couldn't parse " + name)
		return false
	}
	if *v < lo || *v > hi {
		c.Err(fmt.Sprintf("%s: value must be in the range [%d, %d]", name, lo, hi))
		return false
	}
	return true
}

// cmdCFReserve implements CF.RESERVE key capacity [BUCKETSIZE n]
// [MAXITERATIONS n] [EXPANSION n].
func cmdCFReserve(c *Ctx) {
	if len(c.Args)%2 == 0 {
		c.WrongArgs()
		return
	}
	capacity, ok := parseInt(c.Args[2])
	if !ok {
		c.Err("Bad capacity")
		return
	}
	cfg := c.server.cfg
	iterations, bucketSize, expansion := cfMaxIterations.Get(cfg), cfBucketSize.Get(cfg), cfExpansion.Get(cfg)
	if !c.cfReserveOption("MAXITERATIONS", &iterations, 1, math.MaxUint16) ||
		!c.cfReserveOption("BUCKETSIZE", &bucketSize, 1, cfBucketSizeMax(cfg)) ||
		!c.cfReserveOption("EXPANSION", &expansion, 0, cuckoo.MaxExpansion) {
		return
	}
	if bucketSize*2 > capacity || capacity > cfMaxCapacity {
		c.Err(fmt.Sprintf("Capacity must be in the range [2 * BUCKETSIZE, %d]", cfMaxCapacity))
		return
	}
	key := c.Arg(1)
	if _, st := lookupModule[*cuckoo.Filter](c, key); st != moduleKeyEmpty {
		if st == moduleKeyOK {
			c.Err(errBFExists)
		} else {
			c.WrongType()
		}
		return
	}
	if c.cfCreate(key, capacity, bucketSize, iterations, expansion, c.allocGuard()) == nil {
		return
	}
	c.Dirty(1)
	c.W.WriteOK()
}

// cfInsertOptions are the parameters of cfInsert (RedisBloom's
// CFInsertOptions).
type cfInsertOptions struct {
	capacity   int64
	autocreate bool
	multi      bool // reply with an array, one element per item
	unique     bool // the NX forms
}

// cfInsert is cfInsertCommon: it adds items to the filter at key, creating it
// when allowed. The command propagates verbatim unless a single-item form
// fails or an item is refused memory (see propagateApplied). items are the
// last arguments.
func (c *Ctx) cfInsert(key string, items [][]byte, o cfInsertOptions) {
	cfg := c.server.cfg
	guard := c.allocGuard()
	f, st := lookupModule[*cuckoo.Filter](c, key)
	created := st == moduleKeyEmpty && o.autocreate
	switch {
	case created:
		if f = c.cfCreate(key, o.capacity, cfBucketSize.Get(cfg), cfMaxIterations.Get(cfg), cfExpansion.Get(cfg), guard); f == nil {
			return
		}
	case st != moduleKeyOK:
		c.bfStatusError(st)
		return
	}
	// fail replies with an error that adds nothing. A filter created just
	// now stays, so the command is still propagated to create it there too.
	fail := func(msg string) {
		if created {
			c.Dirty(1)
		}
		c.Err(msg)
	}
	if int64(f.NumFilters()) >= cfMaxExpansions.Get(cfg) {
		fail(errCFExpansions)
		return
	}
	if o.multi {
		c.W.WriteArrayLen(len(items))
	}
	// CF.INSERTNX replies with integers in RESP3 too, because it has three
	// outcomes.
	integers := o.unique && o.multi
	var applied appliedItems
	for i, item := range items {
		var r cuckoo.Result
		if o.unique {
			r = f.InsertUnique(item, guard)
		} else {
			r = f.Insert(item, guard)
		}
		if r == cuckoo.NoMemory {
			applied.refuse(items, i)
		} else {
			applied.keep(item)
		}
		switch {
		case r >= 0 && integers:
			c.W.WriteInt(int64(r))
		case r >= 0:
			c.W.WriteBool(r == cuckoo.Inserted)
		case !o.multi && r == cuckoo.Full:
			fail(errCFFull)
			return
		case !o.multi:
			fail(errCFNoMemory)
			return
		case !o.unique && c.W.Proto >= 3:
			c.W.WriteBool(false)
		default:
			c.W.WriteInt(-1)
		}
	}
	c.propagateApplied(items, applied)
}

// cfAdd implements CF.ADD and CF.ADDNX key item.
func (c *Ctx) cfAdd(unique bool) {
	c.cfInsert(c.Arg(1), c.Args[2:],
		cfInsertOptions{capacity: cfInitialSize.Get(c.server.cfg), autocreate: true, unique: unique})
}

// cmdCFAdd implements CF.ADD key item.
func cmdCFAdd(c *Ctx) { c.cfAdd(false) }

// cmdCFAddNX implements CF.ADDNX key item.
func cmdCFAddNX(c *Ctx) { c.cfAdd(true) }

// cfInsertCmd implements CF.INSERT and CF.INSERTNX key [CAPACITY n]
// [NOCREATE] ITEMS item [item ...]. Like RedisBloom it dispatches on the
// first letter of each option.
func (c *Ctx) cfInsertCmd(unique bool) {
	cfg := c.server.cfg
	o := cfInsertOptions{capacity: cfInitialSize.Get(cfg), autocreate: true, multi: true, unique: unique}
	itemsAt := -1
	n := len(c.Args)
	for i := 2; i < n && itemsAt < 0; i++ {
		var first byte
		if len(c.Args[i]) > 0 {
			first = c.Args[i][0] | 0x20
		}
		switch first {
		case 'c':
			if i++; i == n {
				c.WrongArgs()
				return
			}
			capacity, ok := parseInt(c.Args[i])
			if !ok {
				c.Err("Bad capacity")
				return
			}
			if capacity < cfCapacityMin(cfg) || capacity > cfMaxCapacity {
				c.Err(fmt.Sprintf("Capacity must be in the range [cf-bucket-size * 2, %d]", cfMaxCapacity))
				return
			}
			o.capacity = capacity
		case 'i':
			itemsAt = i + 1
		case 'n':
			o.autocreate = false
		default:
			c.Err("Unknown argument received")
			return
		}
	}
	if itemsAt < 0 || itemsAt == n {
		c.WrongArgs()
		return
	}
	c.cfInsert(c.Arg(1), c.Args[itemsAt:], o)
}

// cmdCFInsert implements CF.INSERT.
func cmdCFInsert(c *Ctx) { c.cfInsertCmd(false) }

// cmdCFInsertNX implements CF.INSERTNX.
func cmdCFInsertNX(c *Ctx) { c.cfInsertCmd(true) }

// cmdCFExists implements CF.EXISTS key item. A missing key, and also a key of
// another type, answers false.
func cmdCFExists(c *Ctx) {
	f, st := lookupModule[*cuckoo.Filter](c, c.Arg(1))
	c.W.WriteBool(st == moduleKeyOK && f.Exists(c.Args[2]))
}

// cmdCFMExists implements CF.MEXISTS key item [item ...].
func cmdCFMExists(c *Ctx) {
	f, st := lookupModule[*cuckoo.Filter](c, c.Arg(1))
	c.W.WriteArrayLen(len(c.Args) - 2)
	for _, item := range c.Args[2:] {
		c.W.WriteBool(st == moduleKeyOK && f.Exists(item))
	}
}

// cmdCFCount implements CF.COUNT key item: 0 for a missing key or another
// type.
func cmdCFCount(c *Ctx) {
	f, st := lookupModule[*cuckoo.Filter](c, c.Arg(1))
	var n uint64
	if st == moduleKeyOK {
		n = f.Count(c.Args[2])
	}
	c.W.WriteInt(int64(n))
}

// cmdCFDel implements CF.DEL key item. It propagates even when the item was
// not there.
func cmdCFDel(c *Ctx) {
	f, st := lookupModule[*cuckoo.Filter](c, c.Arg(1))
	if st != moduleKeyOK {
		c.Err("Not found")
		return
	}
	c.Dirty(1)
	c.W.WriteBool(f.Delete(c.Args[2]))
}

// cmdCFCompact implements CF.COMPACT key. The command is read-only to the
// dispatcher (see its registration), so the handler does what runHandler does
// for writes: preserve the value for a running snapshot and recount its
// memory. As with PFCOUNT's cache, a replica compacts its own copy for a
// client without feeding the command into the replication stream.
func cmdCFCompact(c *Ctx) {
	if len(c.Args) != 2 {
		c.WrongArgs()
		return
	}
	key := c.Arg(1)
	f, st := lookupModule[*cuckoo.Filter](c, key)
	if st != moduleKeyOK {
		c.Err("Cuckoo filter was not found")
		return
	}
	if !c.writeLocked && !(c.inScript && c.unit.scriptWriteLocked) {
		c.Err(errCFReadOnly)
		return
	}
	c.DB.Preserve(key)
	f.Compact()
	c.DB.Updated(key)
	if !c.server.replication.isReplica() || c.isMaster {
		c.Dirty(1)
	}
	c.W.WriteOK()
}

// cmdCFScanDump implements CF.SCANDUMP key iterator: iterator 0 returns
// [1, header]; later iterators return the next chunk and its iterator, and
// [0, nil] once done or when the filter is empty.
func cmdCFScanDump(c *Ctx) {
	pos, ok := parseInt(c.Args[2])
	if !ok || pos < 0 {
		c.Err(errCFPosition)
		return
	}
	f, st := lookupModule[*cuckoo.Filter](c, c.Arg(1))
	if st != moduleKeyOK {
		c.bfStatusError(st)
		return
	}
	c.W.WriteArrayLen(2)
	var next int64
	var data []byte
	switch {
	case f.NumItems() == 0:
	case pos == 0:
		next, data = 1, f.AppendHeader(nil)
	default:
		next, data = f.Chunk(pos)
	}
	c.W.WriteInt(next)
	if data == nil {
		c.W.WriteNull()
		return
	}
	c.W.WriteBulk(data)
}

// cmdCFLoadChunk implements CF.LOADCHUNK key iterator data: iterator 1
// creates the filter from a SCANDUMP header; later iterators copy chunks into
// it.
func cmdCFLoadChunk(c *Ctx) {
	key := c.Arg(1)
	f, st := lookupModule[*cuckoo.Filter](c, key)
	pos, ok := parseInt(c.Args[2])
	if !ok || pos == 0 {
		c.Err(errCFPosition)
		return
	}
	data := c.Args[3]
	if pos == 1 {
		switch {
		case st == moduleKeyOK:
			c.Err(errBFExists)
		case st == moduleKeyMismatch:
			c.WrongType()
		case len(data) != cuckoo.HeaderSize:
			c.Err("Invalid header")
		default:
			nf, err := cuckoo.FromHeader(data, cfBucketSizeMax(c.server.cfg), c.allocGuard())
			if err != nil {
				c.Err("Couldn't create filter!")
				return
			}
			c.DB.Add(key, nf)
			c.Dirty(1)
			c.W.WriteOK()
		}
		return
	}
	if st != moduleKeyOK {
		c.bfStatusError(st)
		return
	}
	if f.LoadChunk(pos, data) != nil {
		c.Err("Couldn't load chunk!")
		return
	}
	c.Dirty(1)
	c.W.WriteOK()
}

// cmdCFInfo implements CF.INFO key: a map in RESP3, a flat array in RESP2.
func cmdCFInfo(c *Ctx) {
	f, st := lookupModule[*cuckoo.Filter](c, c.Arg(1))
	if st != moduleKeyOK {
		c.bfStatusError(st)
		return
	}
	fields := []struct {
		label string
		value int64
	}{
		{"Size", f.MemUsage()},
		{"Number of buckets", int64(f.NumBuckets())},
		{"Number of filters", int64(f.NumFilters())},
		{"Number of items inserted", int64(f.NumItems())},
		{"Number of items deleted", int64(f.NumDeletes())},
		{"Bucket size", int64(f.BucketSize())},
		{"Expansion rate", int64(f.Expansion())},
		{"Max iterations", int64(f.MaxIterations())},
	}
	c.W.WriteMapLen(len(fields))
	for _, fld := range fields {
		c.W.WriteSimple(fld.label)
		c.W.WriteInt(fld.value)
	}
}

// cmdCFDebug implements CF.DEBUG key.
func cmdCFDebug(c *Ctx) {
	if len(c.Args) != 2 {
		c.WrongArgs()
		return
	}
	f, st := lookupModule[*cuckoo.Filter](c, c.Arg(1))
	if st != moduleKeyOK {
		c.bfStatusError(st)
		return
	}
	c.W.WriteBulkString(f.Debug())
}
