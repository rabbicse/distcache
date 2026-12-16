// This file drives the server: the pipelined load, the recall pass, and
// the timed search runs (by duration or a fixed number of searches, with
// optional concurrent VADDs).

package main

import (
	"math/rand/v2"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// bench holds one benchmark's settings and data.
type bench struct {
	cfg    config
	ds     *dataset
	filter filterExpr // parsed -filter, or nil
	next   atomic.Int64
}

// key returns the vector-set key of tenant t.
func (b *bench) key(t int) string { return b.cfg.prefix + strconv.Itoa(t) }

// vaddArgs returns a VADD of vector v as element id into its tenant's key,
// with the options from the flags; blob is scratch space for the FP32 blob.
func (b *bench) vaddArgs(id int, v []float32, blob []byte) [][]byte {
	c := b.cfg
	args := [][]byte{[]byte("VADD"), []byte(b.key(tenantOf(id, c.keys))), []byte("FP32"),
		appendFP32(blob[:0], v), []byte(strconv.Itoa(id))}
	if c.cas {
		args = append(args, []byte("CAS"))
	}
	args = append(args, []byte(quantToken(c.quant)))
	if c.efConstruction > 0 {
		args = append(args, []byte("EF"), []byte(strconv.Itoa(c.efConstruction)))
	}
	if c.filterAttrs {
		args = append(args, []byte("SETATTR"), []byte(attrsJSON(id)))
	}
	if c.m > 0 {
		args = append(args, []byte("M"), []byte(strconv.Itoa(c.m)))
	}
	return args
}

// vsimArgs returns a VSIM for query q on tenant t's key.
func (b *bench) vsimArgs(t int, q []float32, blob []byte) [][]byte {
	c := b.cfg
	args := [][]byte{[]byte("VSIM"), []byte(b.key(t)), []byte("FP32"), appendFP32(blob[:0], q),
		[]byte("COUNT"), []byte(strconv.Itoa(c.count))}
	if c.ef > 0 {
		args = append(args, []byte("EF"), []byte(strconv.Itoa(c.ef)))
	}
	if c.filter != "" {
		args = append(args, []byte("FILTER"), []byte(c.filter))
		if c.filterEF > 0 {
			args = append(args, []byte("FILTER-EF"), []byte(strconv.Itoa(c.filterEF)))
		}
	}
	if c.truth {
		args = append(args, []byte("TRUTH"))
	}
	return args
}

// quantToken returns the VADD token for a -quant value.
func quantToken(q string) string {
	switch q {
	case "noquant":
		return "NOQUANT"
	case "bin":
		return "BIN"
	}
	return "Q8"
}

// load adds vectors 0..n-1 over -loaders connections, each keeping up to
// -pipeline VADDs in flight, and returns the wall time.
func (b *bench) load() time.Duration {
	c := b.cfg
	start := time.Now()
	var wg sync.WaitGroup
	for w := range c.loaders {
		wg.Go(func() {
			cn := dial(c.addr, c.user, c.password)
			defer cn.close()
			blob := make([]byte, 0, 4*b.ds.dim)
			pending := 0
			for i := w; i < b.ds.n; i += c.loaders {
				cn.send(b.vaddArgs(i, b.ds.vec(i), blob)...)
				if pending++; pending == c.pipeline {
					cn.flush()
					for ; pending > 0; pending-- {
						cn.mustReply([]byte("VADD"))
					}
				}
			}
			cn.flush()
			for ; pending > 0; pending-- {
				cn.mustReply([]byte("VADD"))
			}
		})
	}
	wg.Wait()
	return time.Since(start)
}

// measureRecall runs every query once, untimed, and scores the replies
// against truth. Query q searches tenant q % keys.
func (b *bench) measureRecall(truth [][]int) float64 {
	c := b.cfg
	nq := b.ds.numQueries()
	var mu sync.Mutex
	var total recallTally
	var wg sync.WaitGroup
	workers := min(8, nq)
	for w := range workers {
		wg.Go(func() {
			cn := dial(c.addr, c.user, c.password)
			defer cn.close()
			blob := make([]byte, 0, 4*b.ds.dim)
			var t recallTally
			for q := w; q < nq; q += workers {
				got := cn.do(b.vsimArgs(tenantOf(q, c.keys), b.ds.query(q), blob)...)
				t.add(got, truth[q], c.count)
			}
			mu.Lock()
			total.sum += t.sum
			total.queries += t.queries
			mu.Unlock()
		})
	}
	wg.Wait()
	return total.mean()
}

// runStats is what one timed run measured.
type runStats struct {
	wall      time.Duration
	searchLat []time.Duration // sorted
	writeLat  []time.Duration // sorted
}

// run searches from clients connections, either for -duration or until
// -searches operations are done in total. With -mixed-writes, that share
// of the operations are VADDs of new vectors instead. Each operation picks
// a random query and a random tenant.
func (b *bench) run(clients int) runStats {
	c := b.cfg
	var mu sync.Mutex
	var st runStats
	var claimed atomic.Int64
	var wg sync.WaitGroup
	ready := make(chan struct{})
	conns := make([]*conn, clients)
	for w := range conns {
		conns[w] = dial(c.addr, c.user, c.password)
	}
	// Workers read start only after ready is closed, which orders the write.
	var start time.Time
	for w := range clients {
		wg.Go(func() {
			cn := conns[w]
			defer cn.close()
			r := rand.New(rand.NewPCG(c.seed, uint64(w)+1))
			blob := make([]byte, 0, 4*b.ds.dim)
			vec := make([]float32, b.ds.dim)
			var sl, wl []time.Duration
			<-ready
			for {
				if c.searches > 0 {
					if claimed.Add(1) > int64(c.searches) {
						break
					}
				} else if time.Since(start) >= c.duration {
					break
				}
				if c.mixedWrites > 0 && r.IntN(100) < c.mixedWrites {
					id := int(b.next.Add(1) - 1)
					b.ds.extraVector(id, r, vec)
					t := time.Now()
					cn.do(b.vaddArgs(id, vec, blob)...)
					wl = append(wl, time.Since(t))
					continue
				}
				q := r.IntN(b.ds.numQueries())
				t := time.Now()
				cn.do(b.vsimArgs(r.IntN(c.keys), b.ds.query(q), blob)...)
				sl = append(sl, time.Since(t))
			}
			mu.Lock()
			st.searchLat = append(st.searchLat, sl...)
			st.writeLat = append(st.writeLat, wl...)
			mu.Unlock()
		})
	}
	start = time.Now()
	close(ready)
	wg.Wait()
	st.wall = time.Since(start)
	st.searchLat = sortedCopy(st.searchLat)
	st.writeLat = sortedCopy(st.writeLat)
	return st
}
