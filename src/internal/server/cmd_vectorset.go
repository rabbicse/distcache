// Vector set commands (V*), as Redis 8.4's modules/vector-sets/vset.c
// implements them: argument parsing, error texts and reply shapes follow
// that source. The data structure is in src/internal/ds/vectorset.
//
// Redis runs VSIM, and VADD with CAS, on threads of their own. Here every
// command runs on its connection's goroutine: VSIM under the shard read lock,
// so searches run in parallel, and VADD ... CAS searches for the new
// element's neighbours under the read lock too (prepareVAdd) before it takes
// the write lock to link them. NOTHREAD is accepted and changes nothing.
// VSIM ... TRUTH of a large set, or any VSIM of one while the CPU is busy
// with searches, may be answered by the distcache-gpu helper instead
// (prepareVSim, gpu_route.go).

package server

import (
	"encoding/binary"
	"math"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/ds"
	"github.com/rabbicse/distcache/src/internal/ds/vectorset"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// vsetForceSingleThread is vset-force-single-threaded-execution: when on,
// VADD ... CAS does all its work under the write lock.
var vsetForceSingleThread = config.RegisterModuleBool(config.ModuleBoolParam{
	Name: "vset-force-single-threaded-execution",
})

// Reply texts of the vector set commands.
const (
	errVSVectorSpec  = "ERR invalid vector specification"
	errVSNotFound    = "ERR element not found in set"
	errVSNoKey       = "ERR key does not exist"
	errVSDimMismatch = "ERR Vector dimension mismatch - got %d but set has %d"
	errVSProjInput   = "ERR Input dimension mismatch for projection - got %d but projection expects %d"
	// errVSProjTooLarge is DistCache's own: input dim times REDUCE dim
	// over vectorset.MaxProjection.
	errVSProjTooLarge = "ERR REDUCE projection too large: input dimension times REDUCE dimension must be at most 67108864"
)

func init() {
	key, ele := argKey("key"), argString("element")
	registerModuleCommands("vectorset",
		moduleCommand{Name: "vadd", Arity: -5, Flags: "write denyoom", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{key,
				argBlock("reduce", argInt("dim")).tok("REDUCE").opt(),
				argOneOf("format", argToken("fp32", "FP32"), argToken("values", "VALUES")),
				argString("vector"), ele,
				argToken("cas", "CAS").opt(),
				argOneOf("quant_type", argToken("noquant", "NOQUANT"), argToken("bin", "BIN"), argToken("q8", "Q8")).opt(),
				argInt("build-exploration-factor").tok("EF").opt(),
				argString("attributes").tok("SETATTR").opt(),
				argInt("numlinks").tok("M").opt()},
			Handler: cmdVAdd, Prepare: prepareVAdd, Since: "8.0.0",
			Summary: "Add one or more elements to a vector set, or update its vector if it already exists"},
		moduleCommand{Name: "vrem", Arity: 3, Flags: "write", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{key, ele}, Handler: cmdVRem, Since: "8.0.0",
			Summary: "Remove an element from a vector set"},
		moduleCommand{Name: "vsim", Arity: -4, Flags: "readonly", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{key,
				argOneOf("format", argToken("ele", "ELE"), argToken("fp32", "FP32"), argToken("values", "VALUES")),
				argString("vector_or_element"),
				argToken("withscores", "WITHSCORES").opt(),
				argToken("withattribs", "WITHATTRIBS").opt(),
				argInt("count").tok("COUNT").opt(),
				argDouble("max_distance").tok("EPSILON").opt(),
				argInt("search-exploration-factor").tok("EF").opt(),
				argString("expression").tok("FILTER").opt(),
				argInt("max-filtering-effort").tok("FILTER-EF").opt(),
				argToken("truth", "TRUTH").opt(),
				argToken("nothread", "NOTHREAD").opt()},
			Handler: cmdVSim, Prepare: prepareVSim, Since: "8.0.0",
			Summary: "Return elements by vector similarity"},
		moduleCommand{Name: "vdim", Arity: 2, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{key}, Handler: cmdVDim, Since: "8.0.0",
			Summary: "Return the dimension of vectors in the vector set"},
		moduleCommand{Name: "vcard", Arity: 2, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{key}, Handler: cmdVCard, Since: "8.0.0",
			Summary: "Return the number of elements in a vector set"},
		moduleCommand{Name: "vemb", Arity: -3, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{key, ele, argToken("raw", "RAW").opt()}, Handler: cmdVEmb, Since: "8.0.0",
			Summary: "Return the vector associated with an element"},
		moduleCommand{Name: "vlinks", Arity: -3, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{key, ele, argToken("withscores", "WITHSCORES").opt()},
			Handler: cmdVLinks, Since: "8.0.0",
			Summary: "Return the neighbors of an element at each layer in the HNSW graph"},
		moduleCommand{Name: "vinfo", Arity: 2, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{key}, Handler: cmdVInfo, Since: "8.0.0",
			Summary: "Return information about a vector set"},
		moduleCommand{Name: "vsetattr", Arity: 4, Flags: "write fast", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{key, ele, argString("json")}, Handler: cmdVSetAttr, Since: "8.0.0",
			Summary: "Associate or remove the JSON attributes of elements"},
		moduleCommand{Name: "vgetattr", Arity: 3, Flags: "readonly fast", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{key, ele}, Handler: cmdVGetAttr, Since: "8.0.0",
			Summary: "Retrieve the JSON attributes of elements"},
		moduleCommand{Name: "vrandmember", Arity: -2, Flags: "readonly", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{key, argInt("count").opt()}, Handler: cmdVRandMember, Since: "8.0.0",
			Summary: "Return one or multiple random members from a vector set"},
		moduleCommand{Name: "vismember", Arity: 3, Flags: "readonly", First: 1, Last: 1, Step: 1,
			Args: []moduleArg{key, ele}, Handler: cmdVIsMember, Since: "8.2.0",
			Summary: "Check if an element exists in a vector set"},
		moduleCommand{Name: "vrange", Arity: -4, Flags: "readonly", First: 1, Last: 1, Step: 1,
			Args:    []moduleArg{key, argString("start"), argString("end"), argInt("count").opt()},
			Handler: cmdVRange, Since: "8.4.0",
			Summary: "Return vector set elements in a lex range"},
	)
}

// vsLookup returns the vector set at key, replying WRONGTYPE and returning
// ok false for another type. A missing key gives (nil, true).
func (c *Ctx) vsLookup(key string) (*vectorset.Set, bool) {
	s, st := lookupModule[*vectorset.Set](c, key)
	if st == moduleKeyMismatch {
		c.WrongType()
		return nil, false
	}
	return s, true
}

// vsParseVector is parseVector: an optional REDUCE dim (only when
// allowReduce), then FP32 blob or VALUES n v1 ... vn, starting at args[at].
// It returns the vector, the REDUCE dimension (0 without), the number of
// arguments used and whether the specification was valid.
func vsParseVector(args [][]byte, at int, allowReduce bool) (vec []float32, reduce int, used int, ok bool) {
	argc := len(args)
	if allowReduce && argc > at+2 && strings.EqualFold(string(args[at]), "REDUCE") {
		r, ok := parseInt(args[at+1])
		if !ok || r <= 0 {
			return nil, 0, 0, false
		}
		reduce, at, used = int(min(r, math.MaxInt32)), at+2, 2
	}
	if at >= argc {
		return nil, 0, 0, false
	}
	switch format := string(args[at]); {
	case strings.EqualFold(format, "FP32"):
		if argc < at+2 {
			return nil, 0, 0, false
		}
		blob := args[at+1]
		if len(blob)%4 != 0 || len(blob) < 4 || len(blob)/4 > vectorset.MaxDim {
			return nil, 0, 0, false
		}
		vec = make([]float32, len(blob)/4)
		for i := range vec {
			vec[i] = math.Float32frombits(binary.LittleEndian.Uint32(blob[4*i:]))
		}
		used += 2
	case strings.EqualFold(format, "VALUES"):
		if argc < at+2 {
			return nil, 0, 0, false
		}
		n, ok := parseInt(args[at+1])
		if !ok || n < 1 || n > vectorset.MaxDim || int64(argc) < int64(at)+2+n {
			return nil, 0, 0, false
		}
		vec = make([]float32, n)
		for i := range vec {
			f, ok := parseFloat(args[at+2+i])
			if !ok {
				return nil, 0, 0, false
			}
			vec[i] = float32(f)
		}
		used += 2 + int(n)
	default:
		return nil, 0, 0, false
	}
	if reduce > len(vec) {
		return nil, 0, 0, false
	}
	return vec, reduce, used, true
}

// vsAdd is a parsed VADD.
type vsAdd struct {
	vec    []float32
	reduce int
	name   string
	ef, m  int64
	quant  vectorset.Quant
	attr   *string
	cas    bool
}

// errVSWrongArgs stands for the wrong-number-of-arguments reply, whose text
// depends on the command's name.
const errVSWrongArgs = "wrong args"

// vsParseAdd parses VADD key [REDUCE dim] (FP32 blob | VALUES n v...)
// element [CAS] [NOQUANT | Q8 | BIN] [EF n] [SETATTR json] [M n]. It returns
// the error reply for invalid arguments, "" for valid ones.
func vsParseAdd(args [][]byte) (a vsAdd, errText string) {
	vec, reduce, used, ok := vsParseVector(args, 2, true)
	if !ok {
		return a, errVSVectorSpec
	}
	if len(args)-2-used < 1 {
		return a, errVSWrongArgs
	}
	a = vsAdd{vec: vec, reduce: reduce, name: string(args[2+used]),
		ef: vectorset.DefaultBuildEF, m: vectorset.DefaultM, quant: vectorset.QuantQ8}
	for j := 3 + used; j < len(args); j++ {
		more := j+1 < len(args)
		switch opt := string(args[j]); {
		case strings.EqualFold(opt, "CAS"):
			a.cas = true
		case strings.EqualFold(opt, "EF") && more:
			v, ok := parseInt(args[j+1])
			if !ok || v <= 0 || v > vectorset.MaxEF {
				return a, "ERR invalid EF"
			}
			a.ef, j = v, j+1
		case strings.EqualFold(opt, "M") && more:
			v, ok := parseInt(args[j+1])
			if !ok || v < vectorset.MinM || v > vectorset.MaxM {
				return a, "ERR invalid M"
			}
			a.m, j = v, j+1
		case strings.EqualFold(opt, "SETATTR") && more:
			attr := string(args[j+1])
			a.attr, j = &attr, j+1
		case strings.EqualFold(opt, "NOQUANT"):
			a.quant = vectorset.QuantNone
		case strings.EqualFold(opt, "BIN"):
			a.quant = vectorset.QuantBin
		case strings.EqualFold(opt, "Q8"):
			a.quant = vectorset.QuantQ8
		default:
			return a, "ERR invalid option after element"
		}
	}
	return a, ""
}

// prepareVAdd runs before VADD ... CAS takes its write lock: under the read
// lock, next to searches and other VADDs doing the same, it finds the new
// element's neighbours, which is most of the work of adding it. The handler
// then only has to link them. Anything unusual is left to the handler.
func prepareVAdd(ctx *Ctx) {
	if vsetForceSingleThread.Get(ctx.server.cfg) || len(ctx.keys) != 1 {
		return
	}
	a, errText := vsParseAdd(ctx.Args)
	if errText != "" || !a.cas || a.reduce != 0 {
		return
	}
	ks := ctx.server.keyspace
	var db storage.DB
	ctx.server.initDB(&db, ctx.client, false, ctx.db.Now)
	db.NoTouch = true
	var shardBuf [1]int
	idx := ks.ShardSet(ctx.keys, shardBuf[:0])
	ks.Lock(idx, false)
	defer ks.Unlock(idx, false)
	// This runs outside the handler's panic recovery. The search changes
	// nothing, so on a panic VADD carries on and inserts the usual way.
	defer func() {
		if r := recover(); r != nil {
			ctx.prepared = nil
			ctx.server.log.Error("handler panic", "cmd", ctx.Cmd.Name, "err", r, "stack", string(debug.Stack()))
			ctx.server.stats.unexpectedErrors.Add(1)
		}
	}()
	e := db.Lookup(ctx.keys[0])
	if e == nil {
		return
	}
	s, ok := e.Value.(*vectorset.Set)
	if !ok || s.Quant() != a.quant || s.M() != int(a.m) || s.ProjInput() != 0 || s.Dim() != len(a.vec) {
		return
	}
	ctx.prepared = s.PrepareAdd(a.name, a.vec, int(a.ef))
}

// cmdVAdd implements VADD.
func cmdVAdd(c *Ctx) {
	a, errText := vsParseAdd(c.Args)
	switch errText {
	case "":
	case errVSWrongArgs:
		c.WrongArgs()
		return
	default:
		c.Err(errText)
		return
	}
	vec, reduce, name, ef, m, quant, attr := a.vec, a.reduce, a.name, a.ef, a.m, a.quant, a.attr
	key := c.Arg(1)
	s, ok := c.vsLookup(key)
	if !ok {
		return
	}
	dim := len(vec)
	if s == nil {
		if reduce > 0 {
			// Divergence: Redis accepts any size and allocates the matrix.
			if !vectorset.ProjectionAllowed(dim, reduce) {
				c.Err(errVSProjTooLarge)
				return
			}
			s = vectorset.New(reduce, quant, int(m), dim)
			vec = s.Project(vec)
		} else {
			s = vectorset.New(dim, quant, int(m), 0)
		}
		c.DB.Add(key, s)
	} else {
		if s.Quant() != quant {
			c.Err("ERR asked quantization mismatch with existing vector set")
			return
		}
		if s.M() != int(m) {
			c.Err("ERR asked M value mismatch with existing vector set")
			return
		}
		proj := s.ProjInput() > 0
		if (!proj && s.Dim() != dim) || (proj && s.Dim() != reduce) {
			c.Err(vsFormat(errVSDimMismatch, dim, s.Dim()))
			return
		}
		if reduce > 0 && !proj {
			c.Err("ERR cannot add projection to existing set without projection")
			return
		}
		if reduce > 0 && reduce != s.Dim() {
			c.Err("ERR projection dimension mismatch with existing set")
			return
		}
		if proj {
			if dim != s.ProjInput() {
				c.Err(vsFormat(errVSProjInput, dim, s.ProjInput()))
				return
			}
			vec = s.Project(vec)
		}
	}
	added := s.AddPrepared(c.prepared, name, vec, int(ef), attr)
	c.W.WriteBool(added)
	// Redis replicates only additions; an update changes the vector too,
	// so it is propagated as well to keep replicas and the AOF exact.
	c.Dirty(1)
}

// vsFormat fills the two %d of a dimension error.
func vsFormat(format string, a, b int) string {
	format = strings.Replace(format, "%d", strconv.Itoa(a), 1)
	return strings.Replace(format, "%d", strconv.Itoa(b), 1)
}

// cmdVRem implements VREM key element.
func cmdVRem(c *Ctx) {
	key := c.Arg(1)
	s, ok := c.vsLookup(key)
	if !ok {
		return
	}
	if s == nil || !s.Remove(c.Arg(2)) {
		c.W.WriteBool(false)
		return
	}
	if s.Len() == 0 {
		c.DB.Delete(key)
	}
	c.W.WriteBool(true)
	c.Dirty(1)
}

// vsSim is a parsed VSIM, but for the vector of ELE, which needs the set.
type vsSim struct {
	ele         string    // the element of ELE
	isEle       bool      // the query is ELE element
	vec         []float32 // the vector of FP32 or VALUES, not projected
	withScores  bool
	withAttribs bool
	count       int64 // COUNT, also in o.Count
	o           vectorset.SearchOptions
}

// vsParseSim parses VSIM key (ELE element | FP32 blob | VALUES n v...)
// [WITHSCORES] [WITHATTRIBS] [COUNT n] [EPSILON d] [EF n] [FILTER expr]
// [FILTER-EF n] [TRUTH] [NOTHREAD]. It returns the first error reply in
// argument order, "" for valid arguments. An invalid vector gives
// errVSVectorSpec, which no option error equals: Redis reports it before
// the element and dimension checks (vsSimVector), and those before option
// errors, so the handler replies in that order.
func vsParseSim(args [][]byte) (a vsSim, errText string) {
	var used int
	if strings.EqualFold(string(args[2]), "ELE") {
		a.ele, a.isEle, used = string(args[3]), true, 2
	} else {
		v, _, n, ok := vsParseVector(args, 2, false)
		if !ok {
			return a, errVSVectorSpec
		}
		a.vec, used = v, n
	}
	filterEF := int64(0)
	a.count = vectorset.DefaultCount
	for j := 2 + used; j < len(args); j++ {
		more := j+1 < len(args)
		switch opt := string(args[j]); {
		case strings.EqualFold(opt, "WITHSCORES"):
			a.withScores = true
		case strings.EqualFold(opt, "WITHATTRIBS"):
			a.withAttribs = true
		case strings.EqualFold(opt, "TRUTH"):
			a.o.Truth = true
		case strings.EqualFold(opt, "NOTHREAD"):
		case strings.EqualFold(opt, "COUNT") && more:
			v, ok := parseInt(args[j+1])
			if !ok || v <= 0 {
				return a, "ERR invalid COUNT"
			}
			a.count, j = v, j+1
		case strings.EqualFold(opt, "EPSILON") && more:
			v, ok := parseFloat(args[j+1])
			if !ok || v <= 0 {
				return a, "ERR invalid EPSILON"
			}
			eps := float32(v)
			a.o.Epsilon, j = &eps, j+1
		case strings.EqualFold(opt, "EF") && more:
			v, ok := parseInt(args[j+1])
			if !ok || v <= 0 || v > vectorset.MaxEF {
				return a, "ERR invalid EF"
			}
			a.o.EF, j = int(v), j+1
		case strings.EqualFold(opt, "FILTER-EF") && more:
			v, ok := parseInt(args[j+1])
			if !ok || v <= 0 {
				return a, "ERR invalid FILTER-EF"
			}
			filterEF, j = v, j+1
		case strings.EqualFold(opt, "FILTER") && more:
			expr := string(args[j+1])
			f, err := vectorset.CompileFilter(expr)
			if err != nil {
				return a, "ERR syntax error in FILTER expression near: " + vsNear(expr, err)
			}
			a.o.Filter, j = f, j+1
		default:
			return a, "ERR syntax error in VSIM command"
		}
	}
	if filterEF == 0 {
		filterEF = a.count * 100
	}
	a.o.Count, a.o.FilterEF = int(a.count), int(uint32(filterEF))
	return a, ""
}

// vsSimVector returns the query vector of a against set s, of the set's
// dimension: the stored vector of ELE, or the given one projected for a
// REDUCE set. It returns the error reply for a missing element or a
// dimension that does not fit. The caller holds at least the read lock.
func vsSimVector(s *vectorset.Set, a *vsSim) (vec []float32, errText string) {
	if a.isEle {
		v, found := s.Vector(a.ele)
		if !found {
			return nil, errVSNotFound
		}
		vec = v
	} else {
		vec = a.vec
		if s.ProjInput() > 0 && len(vec) != s.Dim() {
			if len(vec) != s.ProjInput() {
				return nil, vsFormat(errVSProjInput, len(vec), s.ProjInput())
			}
			vec = s.Project(vec)
		}
	}
	if len(vec) != s.Dim() {
		return nil, vsFormat(errVSDimMismatch, len(vec), s.Dim())
	}
	return vec, ""
}

// cmdVSim implements VSIM key (ELE element | FP32 blob | VALUES n v...)
// [WITHSCORES] [WITHATTRIBS] [COUNT n] [EPSILON d] [EF n] [FILTER expr]
// [FILTER-EF n] [TRUTH] [NOTHREAD]. When prepareVSim got the answer from the
// distcache-gpu helper and the set has not changed since, the reply is built
// from it; otherwise the search runs here, on the CPU.
func cmdVSim(c *Ctx) {
	a, errText := vsParseSim(c.Args)
	s, ok := c.vsLookup(c.Arg(1))
	if !ok {
		return
	}
	if s == nil {
		c.W.WriteArrayLen(0)
		return
	}
	if errText == errVSVectorSpec {
		c.Err(errText)
		return
	}
	vec, vecErr := vsSimVector(s, &a)
	if vecErr != "" {
		c.Err(vecErr)
		return
	}
	if errText != "" {
		c.Err(errText)
		return
	}
	withScores, withAttribs, o := a.withScores, a.withAttribs, a.o
	var res []vectorset.Result
	fromGPU := false
	if p := c.gpuPrepared; p != nil {
		res, fromGPU = c.server.gpuResults(p, s, o)
	} else {
		// A large set gets a mirror on the GPU helper from its first search.
		c.server.gpuMirrorWarm(s, c.DB.Idx, c.Args[1], o.Truth)
	}
	if !fromGPU {
		if c.server.gpuCountsBusy() {
			res = c.server.vsimCountedSearch(s, vec, o)
		} else {
			res = s.Search(vec, o)
		}
	}
	if c.W.Proto >= 3 && (withScores || withAttribs) {
		c.W.WriteMapLen(len(res))
	} else {
		per := 1
		if withScores {
			per++
		}
		if withAttribs {
			per++
		}
		c.W.WriteArrayLen(len(res) * per)
	}
	for _, r := range res {
		c.W.WriteBulkString(r.Name)
		if c.W.Proto >= 3 && withScores && withAttribs {
			c.W.WriteArrayLen(2)
		}
		if withScores {
			c.W.WriteDouble(1.0 - float64(r.Dist)/2.0)
		}
		if withAttribs {
			if r.HasAttr {
				c.W.WriteBulkString(r.Attr)
			} else {
				c.W.WriteNull()
			}
		}
	}
}

// vsimCountedSearch runs set.Search(vec, o) counted in vsimInFlight, the
// busy signal of prepareVSim (gpu_route.go). The count is taken down on
// return, also on a panic, so it never drifts.
func (s *Server) vsimCountedSearch(set *vectorset.Set, vec []float32, o vectorset.SearchOptions) []vectorset.Result {
	s.vsimInFlight.Add(1)
	defer s.vsimInFlight.Add(-1)
	return set.Search(vec, o)
}

// vsNear is the text a FILTER syntax error points at: the expression from
// the error position (from the start when the position is past the end),
// up to a NUL byte as the C string Redis prints.
func vsNear(expr string, err error) string {
	pos := 0
	if se, ok := err.(*vectorset.SyntaxError); ok && se.Pos < len(expr) {
		pos = se.Pos
	}
	near := expr[pos:]
	if i := strings.IndexByte(near, 0); i >= 0 {
		near = near[:i]
	}
	return near
}

// cmdVDim implements VDIM key.
func cmdVDim(c *Ctx) {
	s, ok := c.vsLookup(c.Arg(1))
	switch {
	case !ok:
	case s == nil:
		c.Err(errVSNoKey)
	default:
		c.W.WriteInt(int64(s.Dim()))
	}
}

// cmdVCard implements VCARD key.
func cmdVCard(c *Ctx) {
	s, ok := c.vsLookup(c.Arg(1))
	switch {
	case !ok:
	case s == nil:
		c.W.WriteInt(0)
	default:
		c.W.WriteInt(int64(s.Len()))
	}
}

// cmdVEmb implements VEMB key element [RAW].
func cmdVEmb(c *Ctx) {
	raw := false
	for j := 3; j < len(c.Args); j++ {
		if !c.Is(j, "raw") {
			c.Err("ERR invalid option")
			return
		}
		raw = true
	}
	s, ok := c.vsLookup(c.Arg(1))
	if !ok {
		return
	}
	if s == nil || !s.Has(c.Arg(2)) {
		c.W.WriteNull()
		return
	}
	if raw {
		r, _ := s.Raw(c.Arg(2))
		q8 := r.Quant == vectorset.QuantQ8
		n := 3
		if q8 {
			n++
		}
		c.W.WriteArrayLen(n)
		c.W.WriteSimple(r.Quant.String())
		c.W.WriteBulk(r.Data)
		c.W.WriteDouble(float64(r.L2))
		if q8 {
			c.W.WriteDouble(float64(r.QRange))
		}
		return
	}
	v, _ := s.Vector(c.Arg(2))
	c.W.WriteArrayLen(len(v))
	for _, f := range v {
		c.W.WriteDouble(float64(f))
	}
}

// cmdVLinks implements VLINKS key element [WITHSCORES].
func cmdVLinks(c *Ctx) {
	if len(c.Args) > 4 || (len(c.Args) == 4 && !c.Is(3, "WITHSCORES")) {
		c.WrongArgs()
		return
	}
	withScores := len(c.Args) == 4
	s, ok := c.vsLookup(c.Arg(1))
	if !ok {
		return
	}
	var levels [][]vectorset.Link
	if s != nil {
		levels, _ = s.Links(c.Arg(2))
	}
	if levels == nil {
		c.W.WriteNull()
		return
	}
	c.W.WriteArrayLen(len(levels))
	for _, ls := range levels {
		if withScores {
			c.W.WriteMapLen(len(ls))
		} else {
			c.W.WriteArrayLen(len(ls))
		}
		for _, l := range ls {
			c.W.WriteBulkString(l.Name)
			if withScores {
				c.W.WriteDouble(float64(l.Score))
			}
		}
	}
}

// cmdVInfo implements VINFO key.
func cmdVInfo(c *Ctx) {
	s, ok := c.vsLookup(c.Arg(1))
	if !ok {
		return
	}
	if s == nil {
		c.W.WriteNullArray()
		return
	}
	in := s.Info()
	c.W.WriteMapLen(9)
	c.W.WriteSimple("quant-type")
	c.W.WriteSimple(in.Quant.String())
	for _, f := range []struct {
		name string
		v    int64
	}{
		{"hnsw-m", int64(in.M)},
		{"vector-dim", int64(in.Dim)},
		{"projection-input-dim", int64(in.ProjInput)},
		{"size", int64(in.Size)},
		{"max-level", int64(in.MaxLevel)},
		{"attributes-count", int64(in.Attributes)},
		{"vset-uid", int64(in.UID)},
		{"hnsw-max-node-uid", int64(in.MaxNodeUID)},
	} {
		c.W.WriteSimple(f.name)
		c.W.WriteInt(f.v)
	}
}

// cmdVSetAttr implements VSETATTR key element json.
func cmdVSetAttr(c *Ctx) {
	s, ok := c.vsLookup(c.Arg(1))
	if !ok {
		return
	}
	if s == nil || !s.SetAttr(c.Arg(2), c.Arg(3)) {
		c.W.WriteBool(false)
		return
	}
	c.W.WriteBool(true)
	c.Dirty(1)
}

// cmdVGetAttr implements VGETATTR key element.
func cmdVGetAttr(c *Ctx) {
	s, ok := c.vsLookup(c.Arg(1))
	if !ok {
		return
	}
	var a string
	var has bool
	if s != nil {
		a, has = s.Attr(c.Arg(2))
	}
	if !has {
		c.W.WriteNull()
		return
	}
	c.W.WriteBulkString(a)
}

// cmdVRandMember implements VRANDMEMBER key [count].
func cmdVRandMember(c *Ctx) {
	if len(c.Args) > 3 {
		c.WrongArgs()
		return
	}
	withCount := len(c.Args) == 3
	count := int64(1)
	if withCount {
		v, ok := parseInt(c.Args[2])
		if !ok {
			c.Err("ERR COUNT value is not an integer")
			return
		}
		if v == 0 {
			c.W.WriteArrayLen(0)
			return
		}
		count = v
	}
	s, ok := c.vsLookup(c.Arg(1))
	if !ok {
		return
	}
	if s == nil || s.Len() == 0 {
		if withCount {
			c.W.WriteArrayLen(0)
		} else {
			c.W.WriteNull()
		}
		return
	}
	if !withCount {
		c.W.WriteBulkString(s.RandomMember())
		return
	}
	if count > 0 {
		names := s.RandomMembers(int(min(count, int64(s.Len()))))
		c.W.WriteStrings(names)
		return
	}
	n := -count
	if count == math.MinInt64 {
		n = math.MaxInt64
	}
	// Duplicates allowed: as many walks as asked, like Redis. Stop early
	// only when the connection has failed.
	c.W.WriteArrayLen(int(n))
	for i := int64(0); i < n && c.W.Err() == nil; i++ {
		c.W.WriteBulkString(s.RandomMember())
	}
}

// cmdVIsMember implements VISMEMBER key element.
func cmdVIsMember(c *Ctx) {
	s, ok := c.vsLookup(c.Arg(1))
	if !ok {
		return
	}
	c.W.WriteBool(s != nil && s.Has(c.Arg(2)))
}

// vsRangeBound parses a VRANGE bound: "-", "+", "[elem" or "(elem". inf is
// -1 for "-" and 1 for "+".
func vsRangeBound(arg string) (b ds.LexBound, ok bool) {
	switch {
	case arg == "":
		return b, false
	case arg == "-":
		b.Inf = -1
	case arg == "+":
		b.Inf = 1
	case arg[0] == '[':
		b.Val = arg[1:]
	case arg[0] == '(':
		b.Val, b.Ex = arg[1:], true
	default:
		return b, false
	}
	return b, true
}

// cmdVRange implements VRANGE key start end [count].
func cmdVRange(c *Ctx) {
	if len(c.Args) > 5 {
		c.WrongArgs()
		return
	}
	count := int64(-1)
	if len(c.Args) == 5 {
		v, ok := parseInt(c.Args[4])
		if !ok {
			c.Err("ERR invalid COUNT value")
			return
		}
		count = v
	}
	lo, ok := vsRangeBound(c.Arg(2))
	if !ok {
		c.Err("ERR invalid start range format")
		return
	}
	hi, ok := vsRangeBound(c.Arg(3))
	if !ok {
		c.Err("ERR invalid end range format")
		return
	}
	if lo.Inf == 1 || hi.Inf == -1 {
		c.Err("ERR '-' can only be used as first argument, '+' only as second")
		return
	}
	s, ok := c.vsLookup(c.Arg(1))
	if !ok {
		return
	}
	var names []string
	if s != nil && count != 0 {
		s.Range(&ds.LexRange{Min: lo, Max: hi}, func(name string) bool {
			names = append(names, name)
			return count < 0 || int64(len(names)) < count
		})
	}
	c.W.WriteStrings(names)
}
