// Routing VSIM to the distcache-gpu helper. prepareVSim runs before VSIM
// takes its shard lock (the Prepare hook, so never inside MULTI or a
// script): when a helper is connected and the search qualifies (TRUTH, or
// with vset-gpu auto a busy CPU; no FILTER, COUNT at most
// vset-gpu-max-count, a current mirror), it reads the
// set's version and the quantized query under the read lock, releases it,
// and waits for the helper's slots and distances outside every lock. The
// handler (cmdVSim) then takes the read lock as usual and builds the reply
// from that answer if the key still holds the same set at the same version;
// otherwise, and whenever the helper is slow, gone or refuses, it searches on
// the CPU. Each such fallback is counted by reason; the client never sees it.
//
// The CPU is busy when vsimInFlight, the VSIM searches running on the CPU
// now, is at least vset-gpu-busy (GOMAXPROCS when 0, cached in gpuProcs).
// cmdVSim keeps that count only while a helper is connected with vset-gpu
// auto (gpuCountsBusy), and a client on an event loop is never routed for
// it: the loop must not wait on the helper. Nor is a search while no set is
// mirrored at all (gpuMirrorCount), so that case neither parses nor locks
// twice.
//
// Without a helper, or with vset-gpu off, prepareVSim costs one atomic load,
// and cmdVSim one nil check and two atomic loads (gpuMirrorWarm, which starts
// mirrors under the handler's lock as searches come, and gpuCountsBusy).

package server

import (
	"cmp"
	"context"
	"errors"
	"runtime/debug"
	"slices"

	"github.com/rabbicse/distcache/src/gpuproto"
	"github.com/rabbicse/distcache/src/internal/ds/vectorset"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// gpuPrepared is the helper's answer to a VSIM, made before its lock.
type gpuPrepared struct {
	// set and version are the set searched and its version then; the
	// answer is used only if the key still holds that set at that version.
	set     *vectorset.Set
	version uint64
	// slots and dists are the nearest slots, nearest first, and their
	// distances, as the helper answered.
	slots []uint32
	dists []float32
}

// gpuQuery is what prepareVSim reads under the lock to send a search.
type gpuQuery struct {
	mirror  uint64 // the mirror's id
	set     *vectorset.Set
	version uint64
	data    []byte  // the query in the stored byte form
	qrange  float32 // its Q8 range
}

// gpuMayRouteTruth reports whether a TRUTH search could go to the helper
// now: one is connected and vset-gpu is not off.
func (s *Server) gpuMayRouteTruth() bool {
	return s.gpu != nil && s.gpu.connected() && vsetGPU.Get(s.cfg) != gpuModeOff
}

// vsimHasTruth reports whether a VSIM request has a TRUTH argument, in any
// case, from its arguments alone. An element or attribute named "truth"
// counts too; callers then parse the request.
func vsimHasTruth(args [][]byte) bool {
	for _, a := range args[min(len(args), 2):] {
		if isLowerASCII(a, "truth") {
			return true
		}
	}
	return false
}

// prepareVSim is VSIM's Prepare hook: it asks the helper for the answer of
// a search that qualifies and leaves it in ctx.gpuPrepared, or leaves that
// nil for the handler to search on the CPU. A TRUTH search is looked at
// with vset-gpu auto or truth-only; any other only when gpuBusyRoute says
// so, which is evaluated at most once per search. The rest return
// before parsing or locking (the handler starts mirrors, under its own
// lock: gpuMirrorWarm). A TRUTH search from a client on an event loop is
// sent too: the loop hands it off, unless the helper connected after the
// loop looked, and then it waits on the loop once.
func prepareVSim(ctx *Ctx) {
	s := ctx.server
	if s.gpu == nil || !s.gpu.connected() {
		return
	}
	mode := vsetGPU.Get(s.cfg)
	if mode == gpuModeOff || len(ctx.keys) != 1 {
		return
	}
	// busy is whether gpuBusyRoute held, evaluated before parsing for a
	// search that names no TRUTH.
	busy := false
	if !vsimHasTruth(ctx.Args) {
		if !s.gpuBusyRoute(ctx, mode) {
			return
		}
		busy = true
	}
	// This runs outside the handler's panic recovery. Nothing here changes
	// data, so on a panic VSIM carries on and searches on the CPU.
	defer func() {
		if r := recover(); r != nil {
			ctx.gpuPrepared = nil
			s.log.Error("handler panic", "cmd", ctx.Cmd.Name, "err", r, "stack", string(debug.Stack()))
			s.stats.unexpectedErrors.Add(1)
		}
	}()
	a, errText := vsParseSim(ctx.Args)
	if errText != "" {
		return // the handler replies the error
	}
	// vsimHasTruth also matches an element or attribute named truth: such a
	// search without TRUTH did not check the busy reason yet, so it does
	// here.
	truth := a.o.Truth
	if !truth && !busy && !s.gpuBusyRoute(ctx, mode) {
		return
	}
	if a.o.Filter != nil || a.count > vsetGPUMaxCount.Get(s.cfg) {
		return
	}
	q, ok := s.gpuVSimLocked(ctx, &a)
	if !ok {
		return
	}
	s.gpu.noteRouted(truth)
	wait, cancel := context.WithTimeout(context.Background(), gpuTimeout(s.cfg))
	slots, dists, err := s.gpu.search(wait, q.mirror, int(a.count), q.data, q.qrange)
	cancel()
	if err != nil {
		s.gpu.noteFallback(gpuFallbackReason(err))
		return
	}
	ctx.gpuPrepared = &gpuPrepared{set: q.set, version: q.version, slots: slots, dists: dists}
}

// gpuBusyRoute reports whether a VSIM without TRUTH is sent to the helper
// for a busy CPU: vset-gpu is auto (mode), the client is not on an event
// loop, some set is mirrored, and the CPU is busy (gpuCPUBusy). All of it is
// atomic loads.
func (s *Server) gpuBusyRoute(ctx *Ctx, mode string) bool {
	return mode == gpuModeAuto && !ctx.client.onLoop && s.gpuMirrorCount.Load() > 0 && s.gpuCPUBusy()
}

// gpuCPUBusy reports whether the CPU counts as saturated by vector searches:
// vsimInFlight is at least gpuBusyLimit. Both are atomic loads; GOMAXPROCS,
// which takes the scheduler lock, is never called here.
func (s *Server) gpuCPUBusy() bool {
	n := s.vsimInFlight.Load()
	return n > 0 && n >= s.gpuBusyLimit()
}

// gpuCountsBusy reports whether cmdVSim counts its CPU search in
// vsimInFlight: only while a helper is connected with vset-gpu auto, the
// one case prepareVSim reads the count, so a server without a helper does
// not contend on it.
func (s *Server) gpuCountsBusy() bool {
	return s.gpu != nil && s.gpu.connected() && vsetGPU.Get(s.cfg) == gpuModeAuto
}

// gpuVSimLocked does prepareVSim's part under the key's shard read lock: it
// finds the set, takes its mirror (gpuMirrorFor starts one for a set that
// qualifies) and, when the mirror is current, returns the query to send and
// true. A mirror that is not current counts a stale fallback. The lock is
// released on return, also on a panic.
func (s *Server) gpuVSimLocked(ctx *Ctx, a *vsSim) (q gpuQuery, ok bool) {
	ks := s.keyspace
	var db storage.DB
	s.initDB(&db, ctx.client, false, ctx.db.Now)
	db.NoTouch = true
	var shardBuf [1]int
	idx := ks.ShardSet(ctx.keys, shardBuf[:0])
	ks.Lock(idx, false)
	defer ks.Unlock(idx, false)
	e := db.Lookup(ctx.keys[0])
	if e == nil {
		return q, false
	}
	set, isSet := e.Value.(*vectorset.Set)
	if !isSet {
		return q, false
	}
	m, current := s.gpuMirrorFor(set, db.Idx, ctx.keys[0])
	if m == nil {
		return q, false
	}
	if !current {
		s.gpu.noteFallback(gpuFallbackStale)
		return q, false
	}
	vec, errText := vsSimVector(set, a)
	if errText != "" {
		return q, false // the handler replies the error
	}
	q.data, q.qrange = set.QueryVector(vec)
	q.mirror, q.set, q.version = m.id, set, set.Version()
	return q, true
}

// gpuFallbackReason returns the fallback reason of a failed helper search:
// timeout, nomirror for the helper's no-such-mirror error, else error.
func gpuFallbackReason(err error) int {
	if errors.Is(err, context.DeadlineExceeded) {
		return gpuFallbackTimeout
	}
	var remote *gpuRemoteError
	if errors.As(err, &remote) && remote.Code == gpuproto.ErrNoMirror {
		return gpuFallbackNoMirror
	}
	return gpuFallbackError
}

// gpuResults returns the VSIM results from the helper's answer p, and true,
// when the key's set (set, found under the handler's lock) is the one p was
// searched on and unchanged since. Otherwise it counts the fallback (version
// for a changed or replaced set, error for an answer that does not fit the
// set) and returns false, for the handler to search on the CPU.
func (s *Server) gpuResults(p *gpuPrepared, set *vectorset.Set, o vectorset.SearchOptions) ([]vectorset.Result, bool) {
	if p.set != set || set.Version() != p.version {
		s.gpu.noteFallback(gpuFallbackVersion)
		return nil, false
	}
	gpuSortAnswer(p.slots, p.dists)
	res, ok := set.ResultsFromSlots(p.slots, p.dists, o)
	if !ok {
		s.gpu.noteFallback(gpuFallbackError)
	}
	return res, ok
}

// gpuSortAnswer puts a helper answer in the CPU's result order, nearest
// first and equal distances by ascending slot, which is the order of
// Search(Truth): its linear scan keeps, of equal distances, the one scanned
// first. The helper is meant to answer in that order already, and to keep
// the lowest slots when the k-th distance is tied, so this is one pass in
// the normal case; it only repairs the order within the answer, not which
// slots were cut at k.
func gpuSortAnswer(slots []uint32, dists []float32) {
	if len(slots) != len(dists) {
		return // ResultsFromSlots refuses it
	}
	sorted := true
	for i := 1; i < len(slots); i++ {
		if dists[i] < dists[i-1] || (dists[i] == dists[i-1] && slots[i] < slots[i-1]) {
			sorted = false
			break
		}
	}
	if sorted {
		return
	}
	type hit struct {
		slot uint32
		dist float32
	}
	hits := make([]hit, len(slots))
	for i := range hits {
		hits[i] = hit{slots[i], dists[i]}
	}
	slices.SortFunc(hits, func(a, b hit) int {
		if c := cmp.Compare(a.dist, b.dist); c != 0 {
			return c
		}
		return cmp.Compare(a.slot, b.slot)
	})
	for i, h := range hits {
		slots[i], dists[i] = h.slot, h.dist
	}
}

// gpuMirrorWarm starts the mirror of set, at (db, key), when it qualifies
// and has none: for every search with vset-gpu auto, so mirrors are ready
// when searches are routed, and only for TRUTH searches with truth-only.
// cmdVSim calls it under its read lock when the helper did not answer; with
// no helper connected it costs one atomic load. key is the raw argument, so
// that path does not allocate its string.
func (s *Server) gpuMirrorWarm(set *vectorset.Set, db int, key []byte, truth bool) {
	if s.gpu == nil || !s.gpu.connected() {
		return
	}
	if mode := vsetGPU.Get(s.cfg); mode == gpuModeOff || (!truth && mode != gpuModeAuto) {
		return
	}
	s.gpuMirrorFor(set, db, string(key))
}
