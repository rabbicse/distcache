// t-digest commands (TDIGEST.*), as RedisBloom 8.4 (src/rm_tdigest.c)
// implements them: check order, argument parsing, error texts and reply shapes
// follow that source. The data structure is in src/internal/ds/tdigest.
//
// Queries may merge the sketch's buffered observations although they are
// read-only commands; the digest guards itself for that.

package server

import (
	"math"

	"github.com/rabbicse/distcache/src/internal/ds/tdigest"
)

// Reply texts of the t-digest commands.
const (
	errTDNoKey       = "ERR T-Digest: key does not exist"
	errTDExists      = "ERR T-Digest: key already exists"
	errTDWrongWord   = "ERR T-Digest: wrong keyword"
	errTDOverflow    = "ERR T-Digest: overflow detected"
	errTDCompParse   = "ERR T-Digest: error parsing compression parameter"
	errTDCompSign    = "ERR T-Digest: compression parameter needs to be a positive integer"
	errTDAlloc       = "ERR T-Digest: allocation failed"
	errTDDestAlloc   = "ERR T-Digest: allocation of destination digest failed"
	errTDValParse    = "ERR T-Digest: error parsing val parameter"
	errTDValFinite   = "ERR T-Digest: val parameter needs to be a finite number"
	errTDNumKeys     = "ERR T-Digest: error parsing numkeys"
	errTDNumKeysSign = "ERR T-Digest: numkeys needs to be a positive integer"
	errTDRankParse   = "ERR T-Digest: error parsing rank"
	errTDRankSign    = "ERR T-Digest: rank needs to be non negative"
	errTDQuantile    = "ERR T-Digest: quantile should be in [0,1]"
	errTDLowParse    = "ERR T-Digest: error parsing low_cut_percentile"
	errTDHighParse   = "ERR T-Digest: error parsing high_cut_percentile"
	errTDCutRange    = "ERR T-Digest: low_cut_percentile and high_cut_percentile should be in [0,1]"
	errTDCutOrder    = "ERR T-Digest: low_cut_percentile should be lower than high_cut_percentile"
)

// tdDefaultCompression is TD_DEFAULT_COMPRESSION.
const tdDefaultCompression = 100

func init() {
	// read describes a query command taking a key and a list of numbers.
	read := func(name, arg string, h Handler, complexity, summary string) moduleCommand {
		return moduleCommand{Name: name, Arity: -3, Flags: "readonly", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argDouble(arg).multi()},
			Handler: h, ACL: "read fast tdigest", Since: "2.4.0", Complexity: complexity, Summary: summary}
	}
	// single describes a command taking only the key.
	single := func(name, flags, acl string, h Handler, summary string) moduleCommand {
		return moduleCommand{Name: name, Arity: 2, Flags: flags, First: 1, Last: 1, Step: 1,
			Args: []moduleArg{argKey("key")}, Handler: h, ACL: acl, Since: "2.4.0", Complexity: "O(1)", Summary: summary}
	}
	compression := argBlock("compression_block",
		argToken("compression_token", "COMPRESSION"), argInt("compression")).opt()

	registerModuleCommands("bf",
		moduleCommand{Name: "tdigest.create", Arity: -2, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), compression},
			Handler: cmdTDCreate, ACL: "write fast tdigest", Since: "2.4.0", Complexity: "O(1)",
			Summary: "Allocates memory and initializes a new t-digest sketch"},
		single("tdigest.reset", "write denyoom", "write fast tdigest", cmdTDReset,
			"Resets a t-digest sketch: empty the sketch and re-initializes it."),
		moduleCommand{Name: "tdigest.add", Arity: -3, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argDouble("value").multi()},
			Handler: cmdTDAdd, ACL: "write tdigest", Since: "2.4.0",
			Complexity: "O(N), where N is the number of samples to add",
			Summary:    "Adds one or more observations to a t-digest sketch"},
		moduleCommand{Name: "tdigest.merge", Arity: -4, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Keys: keysNumKeys(2, 1),
			Args: []moduleArg{argKey("destination-key"), argInt("numkeys"), argKey("source-key").keySpec(1).multi(),
				compression, argToken("override", "OVERRIDE").opt()},
			Handler: cmdTDMerge, ACL: "write tdigest", Since: "2.4.0",
			Complexity: "O(N*K), where N is the number of centroids and K being the number of input sketches",
			Summary:    "Merges multiple t-digest sketches into a single sketch"},
		single("tdigest.min", "readonly", "read fast tdigest", cmdTDMin,
			"Returns the minimum observation value from a t-digest sketch"),
		single("tdigest.max", "readonly", "read fast tdigest", cmdTDMax,
			"Returns the maximum observation value from a t-digest sketch"),
		read("tdigest.quantile", "quantile", cmdTDQuantile, "O(N) where N is the number of quantiles specified.",
			"Returns, for each input fraction, an estimation of the value (floating point) that is smaller than the given fraction of observations"),
		read("tdigest.byrank", "rank", cmdTDByRank, "O(N) where N is the number of ranks specified",
			"Returns, for each input rank, an estimation of the value (floating-point) with that rank"),
		read("tdigest.byrevrank", "reverse_rank", cmdTDByRevRank, "O(N) where N is the number of reverse ranks specified.",
			"Returns, for each input reverse rank, an estimation of the value (floating-point) with that reverse rank"),
		read("tdigest.rank", "value", cmdTDRank, "O(N) where N is the number of values specified.",
			"Returns, for each input value (floating-point), the estimated rank of the value (the number of observations in the sketch that are smaller than the value + half the number of observations that are equal to the value)"),
		read("tdigest.revrank", "value", cmdTDRevRank, "O(N) where N is the number of values specified.",
			"Returns, for each input value (floating-point), the estimated reverse rank of the value (the number of observations in the sketch that are larger than the value + half the number of observations that are equal to the value)"),
		read("tdigest.cdf", "value", cmdTDCDF, "O(N) where N is the number of values specified.",
			"Returns, for each input value, an estimation of the floating-point fraction of (observations smaller than the given value + half the observations equal to the given value). Multiple fractions can be retrieved in a single call."),
		moduleCommand{Name: "tdigest.trimmed_mean", Arity: 4, Flags: "readonly", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{argKey("key"), argDouble("low_cut_quantile"), argDouble("high_cut_quantile")},
			Handler: cmdTDTrimmedMean, ACL: "read tdigest", Since: "2.4.0",
			Complexity: "O(N) where N is the number of centroids",
			Summary:    "Returns an estimation of the mean value from the sketch, excluding observation values outside the low and high cutoff quantiles"},
		single("tdigest.info", "readonly", "read fast tdigest", cmdTDInfo,
			"Returns information and statistics about a t-digest sketch"),
	)
}

// tdLookup returns the sketch at key, replying with the error and returning
// nil when the key is missing or holds another type (_TDigest_KeyCheck).
func (c *Ctx) tdLookup(key string) *tdigest.Digest {
	d, st := lookupModule[*tdigest.Digest](c, key)
	switch st {
	case moduleKeyEmpty:
		c.Err(errTDNoKey)
	case moduleKeyMismatch:
		c.WrongType()
	}
	return d
}

// tdCompression parses a compression argument, replying with the error when it
// is not a positive integer.
func (c *Ctx) tdCompression(arg []byte) (int64, bool) {
	n, ok := parseInt(arg)
	switch {
	case !ok:
		c.Err(errTDCompParse)
	case n <= 0:
		c.Err(errTDCompSign)
	default:
		return n, true
	}
	return 0, false
}

// tdNumbers parses the arguments from index 2 as numbers (NaN is not one),
// replying with errText at the first that is not.
func (c *Ctx) tdNumbers(errText string) ([]float64, bool) {
	vals := make([]float64, len(c.Args)-2)
	for i, a := range c.Args[2:] {
		v, ok := parseFloat(a)
		if !ok {
			c.Err(errText)
			return nil, false
		}
		vals[i] = v
	}
	return vals, true
}

// writeDoubles replies with an array of doubles.
func (c *Ctx) writeDoubles(vals []float64) {
	c.W.WriteArrayLen(len(vals))
	for _, v := range vals {
		c.W.WriteDouble(v)
	}
}

// cmdTDCreate implements TDIGEST.CREATE key [COMPRESSION compression]. Like
// RedisBloom it looks for the keyword in either position and always parses the
// last argument as the value.
func cmdTDCreate(c *Ctx) {
	if len(c.Args) != 2 && len(c.Args) != 4 {
		c.WrongArgs()
		return
	}
	key := c.Arg(1)
	if _, st := lookupModule[*tdigest.Digest](c, key); st != moduleKeyEmpty {
		if st == moduleKeyOK {
			c.Err(errTDExists)
		} else {
			c.WrongType()
		}
		return
	}
	compression := int64(tdDefaultCompression)
	if len(c.Args) == 4 {
		if argIndex(c.Args[2:], "COMPRESSION") < 0 {
			c.Err(errTDWrongWord)
			return
		}
		var ok bool
		if compression, ok = c.tdCompression(c.Args[3]); !ok {
			return
		}
	}
	d, err := tdigest.New(compression)
	if err != nil {
		c.Err(errTDAlloc)
		return
	}
	c.DB.Add(key, d)
	c.Dirty(1)
	c.W.WriteOK()
}

// cmdTDReset implements TDIGEST.RESET key.
func cmdTDReset(c *Ctx) {
	d := c.tdLookup(c.Arg(1))
	if d == nil {
		return
	}
	d.Reset()
	c.Dirty(1)
	c.W.WriteOK()
}

// cmdTDAdd implements TDIGEST.ADD key value [value ...]. Every value is
// checked before the first is added.
func cmdTDAdd(c *Ctx) {
	d := c.tdLookup(c.Arg(1))
	if d == nil {
		return
	}
	vals := make([]float64, len(c.Args)-2)
	for i, a := range c.Args[2:] {
		v, ok := parseFloat(a)
		if !ok {
			c.Err(errTDValParse)
			return
		}
		if math.IsInf(v, 0) {
			c.Err(errTDValFinite)
			return
		}
		vals[i] = v
	}
	for _, v := range vals {
		if d.Add(v) != nil {
			c.Err(errTDOverflow)
			return
		}
	}
	c.Dirty(1)
	c.W.WriteOK()
}

// cmdTDMerge implements TDIGEST.MERGE destination numkeys source [source ...]
// [COMPRESSION compression] [OVERRIDE]. The result keeps the compression of an
// existing destination unless OVERRIDE is given; otherwise it takes the
// largest of the sources. The destination's observations are included unless
// OVERRIDE is given.
//
// keysNumKeys names no key when numkeys is unusable, so no key is touched
// before numkeys has been checked. (RedisBloom looks at the destination's type
// first.)
func cmdTDMerge(c *Ctx) {
	numKeys, ok := parseInt(c.Args[2])
	switch {
	case !ok:
		c.Err(errTDNumKeys)
		return
	case numKeys <= 0:
		c.Err(errTDNumKeysSign)
		return
	case numKeys > int64(len(c.Args)-3):
		c.WrongArgs()
		return
	}
	destKey := c.Arg(1)
	dest, destStatus := lookupModule[*tdigest.Digest](c, destKey)
	if destStatus == moduleKeyMismatch {
		c.WrongType()
		return
	}
	destExists := destStatus == moduleKeyOK

	var compression int64
	if destExists {
		compression = dest.Compression()
	}
	useMax := !destExists
	override := false
	if rest := c.Args[3+numKeys:]; len(rest) > 0 {
		at := argIndex(rest, "COMPRESSION")
		if at >= 0 {
			useMax = false
			if at+1 >= len(rest) {
				c.WrongArgs()
				return
			}
			if compression, ok = c.tdCompression(rest[at+1]); !ok {
				return
			}
		}
		if argIndex(rest, "OVERRIDE") >= 0 {
			override = true
			if at < 0 {
				useMax, compression = true, 0
			}
		} else if at < 0 {
			c.Err(errTDWrongWord)
			return
		}
	}

	sources := make([]*tdigest.Digest, numKeys)
	for i := range sources {
		if sources[i] = c.tdLookup(c.Arg(3 + i)); sources[i] == nil {
			return
		}
		if useMax {
			compression = max(compression, sources[i].Compression())
		}
	}
	merged, err := tdigest.New(compression)
	if err != nil {
		c.Err(errTDDestAlloc)
		return
	}
	if destExists && !override {
		// Cannot overflow: merged is empty.
		_ = merged.Merge(dest)
	}
	for _, src := range sources {
		if merged.Merge(src) != nil {
			c.Err(errTDOverflow)
			return
		}
	}
	// As RedisModule_ModuleTypeSetValue, this drops the key's TTL.
	c.DB.Add(destKey, merged)
	c.Dirty(1)
	c.W.WriteOK()
}

// cmdTDMin implements TDIGEST.MIN key.
func cmdTDMin(c *Ctx) {
	if d := c.tdLookup(c.Arg(1)); d != nil {
		c.W.WriteDouble(d.Min())
	}
}

// cmdTDMax implements TDIGEST.MAX key.
func cmdTDMax(c *Ctx) {
	if d := c.tdLookup(c.Arg(1)); d != nil {
		c.W.WriteDouble(d.Max())
	}
}

// cmdTDQuantile implements TDIGEST.QUANTILE key quantile [quantile ...].
func cmdTDQuantile(c *Ctx) {
	d := c.tdLookup(c.Arg(1))
	if d == nil {
		return
	}
	qs := make([]float64, len(c.Args)-2)
	for i, a := range c.Args[2:] {
		q, ok := parseFloat(a)
		if !ok {
			c.Err("ERR T-Digest: error parsing quantile")
			return
		}
		if q < 0 || q > 1 {
			c.Err(errTDQuantile)
			return
		}
		qs[i] = q
	}
	c.writeDoubles(d.Quantiles(qs))
}

// cmdTDCDF implements TDIGEST.CDF key value [value ...].
func cmdTDCDF(c *Ctx) {
	d := c.tdLookup(c.Arg(1))
	if d == nil {
		return
	}
	if vals, ok := c.tdNumbers("ERR T-Digest: error parsing cdf"); ok {
		c.writeDoubles(d.CDFs(vals))
	}
}

// cmdTDRank implements TDIGEST.RANK key value [value ...].
func cmdTDRank(c *Ctx) { c.tdRank(false) }

// cmdTDRevRank implements TDIGEST.REVRANK key value [value ...].
func cmdTDRevRank(c *Ctx) { c.tdRank(true) }

// tdRank is _TDigest_Rank.
func (c *Ctx) tdRank(reverse bool) {
	d := c.tdLookup(c.Arg(1))
	if d == nil {
		return
	}
	vals, ok := c.tdNumbers("ERR T-Digest: error parsing value")
	if !ok {
		return
	}
	ranks := d.Ranks(vals, reverse)
	c.W.WriteArrayLen(len(ranks))
	for _, r := range ranks {
		c.W.WriteInt(r)
	}
}

// cmdTDByRank implements TDIGEST.BYRANK key rank [rank ...].
func cmdTDByRank(c *Ctx) { c.tdByRank(false) }

// cmdTDByRevRank implements TDIGEST.BYREVRANK key reverse_rank
// [reverse_rank ...].
func cmdTDByRevRank(c *Ctx) { c.tdByRank(true) }

// tdByRank is _TDigest_ByRank.
func (c *Ctx) tdByRank(reverse bool) {
	d := c.tdLookup(c.Arg(1))
	if d == nil {
		return
	}
	ranks := make([]int64, len(c.Args)-2)
	for i, a := range c.Args[2:] {
		r, ok := parseInt(a)
		if !ok {
			c.Err(errTDRankParse)
			return
		}
		if r < 0 {
			c.Err(errTDRankSign)
			return
		}
		ranks[i] = r
	}
	c.writeDoubles(d.ByRanks(ranks, reverse))
}

// cmdTDTrimmedMean implements TDIGEST.TRIMMED_MEAN key low_cut high_cut.
func cmdTDTrimmedMean(c *Ctx) {
	d := c.tdLookup(c.Arg(1))
	if d == nil {
		return
	}
	lo, ok := parseFloat(c.Args[2])
	if !ok {
		c.Err(errTDLowParse)
		return
	}
	hi, ok := parseFloat(c.Args[3])
	switch {
	case !ok:
		c.Err(errTDHighParse)
	case lo < 0 || lo > 1 || hi < 0 || hi > 1:
		c.Err(errTDCutRange)
	case lo >= hi:
		c.Err(errTDCutOrder)
	default:
		c.W.WriteDouble(d.TrimmedMean(lo, hi))
	}
}

// cmdTDInfo implements TDIGEST.INFO key: a map in RESP3, a flat array in
// RESP2.
func cmdTDInfo(c *Ctx) {
	d := c.tdLookup(c.Arg(1))
	if d == nil {
		return
	}
	in := d.Info()
	fields := [...]struct {
		name  string
		value int64
	}{
		{"Compression", in.Compression},
		{"Capacity", in.Capacity},
		{"Merged nodes", in.MergedNodes},
		{"Unmerged nodes", in.UnmergedNodes},
		{"Merged weight", in.MergedWeight},
		{"Unmerged weight", in.UnmergedWeight},
		{"Observations", in.MergedWeight + in.UnmergedWeight},
		{"Total compressions", in.Compressions},
		{"Memory usage", in.MemoryUsage},
	}
	c.W.WriteMapLen(len(fields))
	for _, f := range fields {
		c.W.WriteSimple(f.name)
		c.W.WriteInt(f.value)
	}
}
