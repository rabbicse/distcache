// Routing VSIM to the distcache-gpu helper. prepareVSim runs before VSIM
// takes its shard lock (the Prepare hook, so never inside MULTI or a
// script): when a helper is connected and the search qualifies (TRUTH, no
// FILTER, COUNT at most vset-gpu-max-count, a current mirror), it reads the
// set's version and the quantized query under the read lock, releases it,
// and waits for the helper's slots and distances outside every lock. The
// handler (cmdVSim) then takes the read lock as usual and builds the reply
// from that answer if the key still holds the same set at the same version;
// otherwise, and whenever the helper is slow, gone or refuses, it searches on
// the CPU. Each such fallback is counted by reason; the client never sees it.
//
// Without a helper, or with vset-gpu off, prepareVSim costs one atomic load
// and cmdVSim one nil check.

package server

import (
	"context"
	"errors"
	"runtime/debug"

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
// nil for the handler to search on the CPU. With vset-gpu auto, a search
// that is not sent still starts the mirror of a large set, so it is ready
// when searches are routed; with truth-only only TRUTH searches do. A search
// from a client on an event loop is sent only when it is a TRUTH, which the
// loop hands off unless the helper connected after it looked.
func prepareVSim(ctx *Ctx) {
	s := ctx.server
	if s.gpu == nil || !s.gpu.connected() {
		return
	}
	mode := vsetGPU.Get(s.cfg)
	if mode == gpuModeOff || len(ctx.keys) != 1 {
		return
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
	var a vsSim
	route := false
	if vsimHasTruth(ctx.Args) {
		var errText string
		if a, errText = vsParseSim(ctx.Args); errText != "" {
			return // the handler replies the error
		}
		// Only TRUTH searches are sent until busy routing comes; the
		// onLoop term is what will keep a busy one from an event loop.
		truth := a.o.Truth
		route = truth && a.o.Filter == nil && a.count <= vsetGPUMaxCount.Get(s.cfg) &&
			(truth || !ctx.client.onLoop)
	}
	if !route && mode != gpuModeAuto && !a.o.Truth {
		return
	}
	q, ok := s.gpuVSimLocked(ctx, &a, route)
	if !ok {
		return
	}
	s.gpu.noteRouted(true)
	wait, cancel := context.WithTimeout(context.Background(), gpuTimeout(s.cfg))
	slots, dists, err := s.gpu.search(wait, q.mirror, int(a.count), q.data, q.qrange)
	cancel()
	if err != nil {
		s.gpu.noteFallback(gpuFallbackReason(err))
		return
	}
	ctx.gpuPrepared = &gpuPrepared{set: q.set, version: q.version, slots: slots, dists: dists}
}

// gpuVSimLocked does prepareVSim's part under the key's shard read lock: it
// finds the set, takes its mirror (gpuMirrorFor starts one for a set that
// qualifies) and, when route is set and the mirror is current, returns the
// query to send and true. A mirror that is not current counts a stale
// fallback. The lock is released on return, also on a panic.
func (s *Server) gpuVSimLocked(ctx *Ctx, a *vsSim, route bool) (q gpuQuery, ok bool) {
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
	if !route || m == nil {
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
	res, ok := set.ResultsFromSlots(p.slots, p.dists, o)
	if !ok {
		s.gpu.noteFallback(gpuFallbackError)
	}
	return res, ok
}
