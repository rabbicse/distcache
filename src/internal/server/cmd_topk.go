// Top-K commands (TOPK.*), as RedisBloom 8.4 (src/rm_topk.c) implements
// them: argument parsing, check order, error texts and reply shapes follow
// that source. The data structure is in src/internal/ds/topk.

package server

import (
	"math"
	"strings"

	"github.com/rabbicse/distcache/src/internal/ds/topk"
)

// Reply texts of the Top-K commands.
const (
	errTopKNoKey    = "TopK: key does not exist"
	errTopKNoMemory = "ERR Insufficient memory to create topk data structure"
	// errTopKIncrement keeps the run of spaces that a line continuation
	// leaves in RedisBloom's string.
	errTopKIncrement = "TopK: increment must be an integer greater or equal to 0                            and smaller or equal to 100,000"
)

// topKMaxIncrement is the largest increment TOPK.INCRBY accepts.
const topKMaxIncrement = 100000

func init() {
	item := argString("item")
	registerModuleCommands("bf",
		moduleCommand{Name: "topk.reserve", Arity: -3, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{argKey("key"), argInt("topk"),
				argBlock("params", argInt("width"), argInt("depth"), argDouble("decay")).opt()},
			Handler: cmdTopKReserve, ACL: "write fast topk", Since: "2.0.0", Complexity: "O(1)",
			Summary: "Initializes a Top-K sketch with specified parameters"},
		moduleCommand{Name: "topk.add", Arity: -3, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), item.multi()},
			Handler: cmdTopKAdd, ACL: "write topk", Since: "2.0.0",
			Complexity: "O(n * k) where n is the number of items and k is the depth",
			Summary:    "Adds an item to a Top-k sketch. Multiple items can be added at the same time."},
		moduleCommand{Name: "topk.incrby", Arity: -4, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argBlock("item_increment", item, argInt("increment")).multi()},
			Handler: cmdTopKIncrBy, ACL: "write topk", Since: "2.0.0",
			Complexity: "O(n * k * incr) where n is the number of items, k is the depth and incr is the increment",
			Summary:    "Increases the count of one or more items by increment"},
		moduleCommand{Name: "topk.query", Arity: -3, Flags: "readonly", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), item.multi()},
			Handler: cmdTopKQuery, ACL: "read topk", Since: "2.0.0",
			Complexity: "O(n) where n is the number of items",
			Summary:    "Checks whether one or more items are in a sketch"},
		moduleCommand{Name: "topk.count", Arity: -3, Flags: "readonly", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), item.multi()},
			Handler: cmdTopKCount, ACL: "read topk", Since: "2.0.0",
			Complexity: "O(n) where n is the number of items",
			Summary:    "Return the count for one or more items are in a sketch",
			History: [][2]string{{"2.4.0", "As of Bloom version 2.4, this command is regarded as deprecated. " +
				"The count value is not a representative of the number of appearances of an item"}}},
		moduleCommand{Name: "topk.list", Arity: -2, Flags: "readonly", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argToken("withcount", "WITHCOUNT").opt()},
			Handler: cmdTopKList, ACL: "read topk", Since: "2.0.0",
			Complexity: "O(k*log(k)) where k is the value of top-k",
			Summary:    "Return the full list of items in Top-K sketch."},
		moduleCommand{Name: "topk.info", Arity: 2, Flags: "readonly", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key")},
			Handler: cmdTopKInfo, ACL: "read fast topk", Since: "2.0.0", Complexity: "O(1)",
			Summary: "Returns information about a sketch"},
	)
}

// topKGet returns the sketch at key, replying with the error and returning
// nil when there is none.
func (c *Ctx) topKGet(key string) *topk.TopK {
	s, st := lookupModule[*topk.TopK](c, key)
	switch st {
	case moduleKeyEmpty:
		c.Err(errTopKNoKey)
	case moduleKeyMismatch:
		c.WrongType()
	}
	return s
}

// topKDimension parses a k, width or depth: an integer from 1 to 2^32-1.
func topKDimension(arg []byte) (uint32, bool) {
	v, ok := parseInt(arg)
	if !ok || v < 1 || v > math.MaxUint32 {
		return 0, false
	}
	return uint32(v), true
}

// cmdTopKReserve implements TOPK.RESERVE key topk [width depth decay].
func cmdTopKReserve(c *Ctx) {
	if len(c.Args) != 3 && len(c.Args) != 6 {
		c.WrongArgs()
		return
	}
	key := c.Arg(1)
	if c.Lookup(key) != nil {
		c.Err("TopK: key already exists")
		return
	}
	k, ok := topKDimension(c.Args[2])
	if !ok {
		c.Err("TopK: invalid k")
		return
	}
	width, depth, decay := uint32(topk.DefaultWidth), uint32(topk.DefaultDepth), topk.DefaultDecay
	if len(c.Args) == 6 {
		if width, ok = topKDimension(c.Args[3]); !ok {
			c.Err("TopK: invalid width")
			return
		}
		if depth, ok = topKDimension(c.Args[4]); !ok {
			c.Err("TopK: invalid depth")
			return
		}
		if decay, ok = parseFloat(c.Args[5]); !ok || decay <= 0 || decay > 1 {
			c.Err("TopK: invalid decay value. must be '<= 1' & '> 0'")
			return
		}
	}
	if size, ok := topk.SizeFor(k, width, depth); !ok || !c.fitsMaxmemory(size) {
		c.Err(errTopKNoMemory)
		return
	}
	s, err := topk.New(k, width, depth, decay)
	if err != nil {
		c.Err(errTopKNoMemory)
		return
	}
	c.DB.Add(key, s)
	c.Dirty(1)
	c.W.WriteOK()
}

// writeTopKItem writes an item as RedisBloom does, as a C string: it ends at
// the first NUL byte.
func (c *Ctx) writeTopKItem(item string) {
	if i := strings.IndexByte(item, 0); i >= 0 {
		item = item[:i]
	}
	c.W.WriteBulkString(item)
}

// topKAdd adds item incr times and writes the item it expelled, or null.
func (c *Ctx) topKAdd(s *topk.TopK, item []byte, incr uint32) {
	if expelled, ok := s.Add(item, incr); ok {
		c.writeTopKItem(expelled)
	} else {
		c.W.WriteNull()
	}
}

// cmdTopKAdd implements TOPK.ADD key item [item ...].
func cmdTopKAdd(c *Ctx) {
	s := c.topKGet(c.Arg(1))
	if s == nil {
		return
	}
	c.W.WriteArrayLen(len(c.Args) - 2)
	for _, item := range c.Args[2:] {
		c.topKAdd(s, item, 1)
	}
	c.Dirty(1)
}

// cmdTopKIncrBy implements TOPK.INCRBY key item increment [item increment
// ...]. A bad increment ends the command: the items before it stay applied.
// RedisBloom then sends fewer elements than its array header announced, which
// breaks the protocol; DistCache fills the rest with the same error. The
// command propagates either way.
func cmdTopKIncrBy(c *Ctx) {
	if len(c.Args)%2 != 0 {
		c.WrongArgs()
		return
	}
	s := c.topKGet(c.Arg(1))
	if s == nil {
		return
	}
	pairs := c.Args[2:]
	n := len(pairs) / 2
	c.W.WriteArrayLen(n)
	for i := range n {
		incr, ok := parseInt(pairs[2*i+1])
		if !ok || incr < 0 || incr > topKMaxIncrement {
			for range n - i {
				c.Err(errTopKIncrement)
			}
			break
		}
		c.topKAdd(s, pairs[2*i], uint32(incr))
	}
	c.Dirty(1)
}

// cmdTopKQuery implements TOPK.QUERY key item [item ...]: booleans in RESP3,
// 1 and 0 in RESP2.
func cmdTopKQuery(c *Ctx) {
	s := c.topKGet(c.Arg(1))
	if s == nil {
		return
	}
	c.W.WriteArrayLen(len(c.Args) - 2)
	for _, item := range c.Args[2:] {
		c.W.WriteBool(s.Query(item))
	}
}

// cmdTopKCount implements TOPK.COUNT key item [item ...].
func cmdTopKCount(c *Ctx) {
	s := c.topKGet(c.Arg(1))
	if s == nil {
		return
	}
	c.W.WriteArrayLen(len(c.Args) - 2)
	for _, item := range c.Args[2:] {
		c.W.WriteInt(int64(s.Count(item)))
	}
}

// isWithCount matches TOPK.LIST's keyword as RedisBloom's strncasecmp over
// the argument's length does: any prefix of WITHCOUNT, and anything after a
// NUL that follows the whole word.
func isWithCount(arg string) bool {
	const word = "withcount"
	if len(arg) > len(word) && arg[len(word)] == 0 {
		arg = arg[:len(word)]
	}
	return len(arg) <= len(word) && strings.EqualFold(arg, word[:len(arg)])
}

// cmdTopKList implements TOPK.LIST key [WITHCOUNT].
func cmdTopKList(c *Ctx) {
	if len(c.Args) > 3 {
		c.WrongArgs()
		return
	}
	withCount := len(c.Args) == 3
	if withCount && !isWithCount(string(c.Args[2])) {
		c.Err("WITHCOUNT keyword expected")
		return
	}
	s := c.topKGet(c.Arg(1))
	if s == nil {
		return
	}
	list := s.List()
	if withCount {
		c.W.WriteArrayLen(2 * len(list))
	} else {
		c.W.WriteArrayLen(len(list))
	}
	for _, e := range list {
		c.writeTopKItem(e.Item)
		if withCount {
			c.W.WriteInt(int64(e.Count))
		}
	}
}

// cmdTopKInfo implements TOPK.INFO key.
func cmdTopKInfo(c *Ctx) {
	s := c.topKGet(c.Arg(1))
	if s == nil {
		return
	}
	c.W.WriteMapLen(4)
	c.W.WriteSimple("k")
	c.W.WriteInt(int64(s.K()))
	c.W.WriteSimple("width")
	c.W.WriteInt(int64(s.Width()))
	c.W.WriteSimple("depth")
	c.W.WriteInt(int64(s.Depth()))
	c.W.WriteSimple("decay")
	c.W.WriteDouble(s.Decay())
}
