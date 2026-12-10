// Count-min sketch commands (CMS.*), as RedisBloom 8.4 (src/rm_cms.c)
// implements them: argument parsing, check order, error texts and reply
// shapes follow that source. The data structure is in src/internal/ds/cms.

package server

import (
	"math"

	"github.com/rabbicse/distcache/src/internal/ds/cms"
)

// Reply texts of the Count-min sketch commands.
const (
	errCMSNoKey    = "CMS: key does not exist"
	errCMSExists   = "CMS: key already exists"
	errCMSNoMemory = "CMS: Insufficient memory to create the key"
	errCMSInitArgs = "CMS: invalid init arguments"
)

func init() {
	item := argString("item")
	registerModuleCommands("bf",
		moduleCommand{Name: "cms.initbydim", Arity: 4, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argInt("width"), argInt("depth")},
			Handler: cmdCMSInitByDim, ACL: "write fast cms", Since: "2.0.0", Complexity: "O(1)",
			Summary: "Initializes a Count-Min Sketch to dimensions specified by user"},
		moduleCommand{Name: "cms.initbyprob", Arity: 4, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argDouble("error"), argDouble("probability")},
			Handler: cmdCMSInitByProb, ACL: "write fast cms", Since: "2.0.0", Complexity: "O(1)",
			Summary: "Initializes a Count-Min Sketch to accommodate requested tolerances."},
		moduleCommand{Name: "cms.incrby", Arity: -4, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argBlock("items", item, argInt("increment")).multi()},
			Handler: cmdCMSIncrBy, ACL: "write cms", Since: "2.0.0",
			Complexity: "O(n) where n is the number of items",
			Summary:    "Increases the count of one or more items by increment"},
		moduleCommand{Name: "cms.query", Arity: -3, Flags: "readonly", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), item.multi()},
			Handler: cmdCMSQuery, ACL: "read cms", Since: "2.0.0",
			Complexity: "O(n) where n is the number of items",
			Summary:    "Returns the count for one or more items in a sketch"},
		// RedisBloom declares only the destination as a key. DistCache
		// locks by key positions, so the sources are keys too.
		moduleCommand{Name: "cms.merge", Arity: -4, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Keys: cmsMergeKeys,
			Args: []moduleArg{argKey("key"), argInt("numKeys"), argKey("source").multi(),
				argBlock("weights", argToken("weights", "WEIGHTS"), argDouble("weight").multi()).opt()},
			Handler: cmdCMSMerge, ACL: "write cms", Since: "2.0.0",
			Complexity: "O(n) where n is the number of sketches",
			Summary:    "Merges several sketches into one sketch"},
		moduleCommand{Name: "cms.info", Arity: 2, Flags: "readonly", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key")},
			Handler: cmdCMSInfo, ACL: "read fast cms", Since: "2.0.0", Complexity: "O(1)",
			Summary: "Returns information about a sketch"},
	)
}

// cmsMergeKeys is the KeysFunc of CMS.MERGE destination numKeys source...:
// the destination, and the sources when numKeys fits the arguments. When it
// does not, the handler replies with an error before reading any source.
func cmsMergeKeys(args [][]byte) ([]int, bool) {
	if len(args) < 2 {
		return nil, false
	}
	pos := []int{1}
	if len(args) > 3 {
		if n, ok := parseInt(args[2]); ok && n > 0 && n <= int64(len(args)-3) {
			for i := range int(n) {
				pos = append(pos, 3+i)
			}
		}
	}
	return pos, false
}

// cmsGet returns the sketch at key, replying with the error and returning
// nil when there is none.
func (c *Ctx) cmsGet(key string) *cms.Sketch {
	s, st := lookupModule[*cms.Sketch](c, key)
	switch st {
	case moduleKeyEmpty:
		c.Err(errCMSNoKey)
	case moduleKeyMismatch:
		c.WrongType()
	}
	return s
}

// cmsCreate creates a sketch at key, which must be free, and replies.
func (c *Ctx) cmsCreate(key string, width, depth int64) {
	if width < 1 || depth < 1 || width > math.MaxInt64/depth {
		c.Err(errCMSInitArgs)
		return
	}
	if size, ok := cms.SizeFor(uint64(width), uint64(depth)); !ok || !c.fitsMaxmemory(size) {
		c.Err(errCMSNoMemory)
		return
	}
	s, err := cms.New(uint64(width), uint64(depth))
	if err != nil {
		c.Err(errCMSNoMemory)
		return
	}
	c.DB.Add(key, s)
	c.Dirty(1)
	c.W.WriteOK()
}

// cmdCMSInitByDim implements CMS.INITBYDIM key width depth.
func cmdCMSInitByDim(c *Ctx) {
	key := c.Arg(1)
	if c.Lookup(key) != nil {
		c.Err(errCMSExists)
		return
	}
	width, ok := parseInt(c.Args[2])
	if !ok || width < 1 {
		c.Err("CMS: invalid width")
		return
	}
	depth, ok := parseInt(c.Args[3])
	if !ok || depth < 1 {
		c.Err("CMS: invalid depth")
		return
	}
	c.cmsCreate(key, width, depth)
}

// cmdCMSInitByProb implements CMS.INITBYPROB key error probability.
func cmdCMSInitByProb(c *Ctx) {
	key := c.Arg(1)
	if c.Lookup(key) != nil {
		c.Err(errCMSExists)
		return
	}
	errorRate, ok := parseFloat(c.Args[2])
	if !ok || errorRate <= 0 || errorRate >= 1 {
		c.Err("CMS: invalid overestimation value")
		return
	}
	prob, ok := parseFloat(c.Args[3])
	if !ok || prob <= 0 || prob >= 1 {
		c.Err("CMS: invalid prob value")
		return
	}
	width, depth := cms.DimFromProb(errorRate, prob)
	c.cmsCreate(key, width, depth)
}

// cmdCMSIncrBy implements CMS.INCRBY key item increment [item increment ...].
// Every increment is parsed before any is applied. A counter that reaches
// the limit is reported as an error in its place in the reply.
func cmdCMSIncrBy(c *Ctx) {
	if len(c.Args)%2 != 0 {
		c.WrongArgs()
		return
	}
	s := c.cmsGet(c.Arg(1))
	if s == nil {
		return
	}
	pairs := c.Args[2:]
	increments := make([]uint64, len(pairs)/2)
	for i := range increments {
		v, ok := parseInt(pairs[2*i+1])
		if !ok {
			c.Err("CMS: Cannot parse number")
			return
		}
		if v < 0 {
			c.Err("CMS: Number cannot be negative")
			return
		}
		increments[i] = uint64(v)
	}
	c.W.WriteArrayLen(len(increments))
	for i, by := range increments {
		if n := s.IncrBy(pairs[2*i], by); n != math.MaxUint32 {
			c.W.WriteInt(int64(n))
		} else {
			c.Err("CMS: INCRBY overflow")
		}
	}
	c.Dirty(1)
}

// cmdCMSQuery implements CMS.QUERY key item [item ...].
func cmdCMSQuery(c *Ctx) {
	s := c.cmsGet(c.Arg(1))
	if s == nil {
		return
	}
	c.W.WriteArrayLen(len(c.Args) - 2)
	for _, item := range c.Args[2:] {
		c.W.WriteInt(int64(s.Query(item)))
	}
}

// cmdCMSMerge implements CMS.MERGE destination numKeys source [source ...]
// [WEIGHTS weight [weight ...]]. The destination's old counts are replaced.
func cmdCMSMerge(c *Ctx) {
	key := c.Arg(1)
	dest := c.cmsGet(key)
	if dest == nil {
		return
	}
	numKeys, ok := parseInt(c.Args[2])
	if !ok {
		c.Err("CMS: invalid numkeys")
		return
	}
	if numKeys <= 0 {
		c.Err("CMS: Number of keys must be positive")
		return
	}
	rest := c.Args[3:]
	weightsAt := argIndex(rest, "WEIGHTS")
	if weightsAt < 0 {
		if numKeys != int64(len(rest)) {
			c.Err("CMS: wrong number of keys")
			return
		}
	} else if int64(weightsAt) != numKeys || len(rest) != 1+2*weightsAt {
		c.Err("CMS: wrong number of keys/weights")
		return
	}
	n := int(numKeys)
	srcs := make([]*cms.Sketch, n)
	weights := make([]int64, n)
	for i := range n {
		weights[i] = 1
		if weightsAt >= 0 {
			if weights[i], ok = parseInt(rest[n+1+i]); !ok {
				c.Err("CMS: invalid weight value")
				return
			}
		}
		if srcs[i] = c.cmsGet(string(rest[i])); srcs[i] == nil {
			return
		}
		if srcs[i].Width() != dest.Width() || srcs[i].Depth() != dest.Depth() {
			c.Err("CMS: width/depth is not equal")
			return
		}
	}
	if dest.Merge(srcs, weights) != nil {
		c.Err("CMS: MERGE overflow")
		return
	}
	// Only the destination was written: sources are not signalled to WATCH
	// and client-side caching.
	c.setKeys(key)
	c.Dirty(1)
	c.W.WriteOK()
}

// cmdCMSInfo implements CMS.INFO key.
func cmdCMSInfo(c *Ctx) {
	s := c.cmsGet(c.Arg(1))
	if s == nil {
		return
	}
	c.W.WriteMapLen(3)
	c.W.WriteSimple("width")
	c.W.WriteInt(int64(s.Width()))
	c.W.WriteSimple("depth")
	c.W.WriteInt(int64(s.Depth()))
	c.W.WriteSimple("count")
	c.W.WriteInt(int64(s.Count()))
}
