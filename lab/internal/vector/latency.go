package vector

import (
	"math"
	"slices"
	"time"

	"github.com/rabbicse/distcache/lab/internal/loadproto"
)

// Percentile returns the nearest-rank percentile p (in [0,1]) of sorted, which
// must be in ascending order: the smallest value with at least p of the values
// at or below it. p 0 gives the smallest value; an empty slice gives 0.
func Percentile(sorted []time.Duration, p float64) time.Duration {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	// The small epsilon keeps p·n that should be whole (0.99·100) from
	// rounding up to the next rank through floating-point error.
	rank := int(math.Ceil(p*float64(n) - 1e-9))
	rank = max(1, min(rank, n))
	return sorted[rank-1]
}

// event is one finished search: when it finished (since the run started),
// how long it took, and whether the server answered with an error.
type event struct {
	at, lat time.Duration
	err     bool
}

// window holds the events that finished inside one whole second of a run.
type window struct {
	lat  []time.Duration
	errs int64
}

// windows collects events into per-second windows cut at start + k·1s and
// emits a sample for each whole second once it has passed. An event that
// arrives after its window was emitted, or that finished in the partial last
// second, counts only towards the totals of the run.
type windows struct {
	whole   int // whole seconds in the run; only these get a sample
	clients int
	emit    func(loadproto.Message)

	next    int // index of the next window to emit
	pending map[int]*window

	all  []time.Duration // every successful latency, for the result
	errs int64
}

// newWindows returns a collector for a run of d at the given client count.
func newWindows(d time.Duration, clients int, emit func(loadproto.Message)) *windows {
	return &windows{
		whole:   int(d / time.Second),
		clients: clients,
		emit:    emit,
		pending: map[int]*window{},
	}
}

// add records one event.
func (w *windows) add(e event) {
	if e.err {
		w.errs++
	} else {
		w.all = append(w.all, e.lat)
	}
	k := int(e.at / time.Second)
	if k < w.next || k >= w.whole {
		return
	}
	win := w.pending[k]
	if win == nil {
		win = &window{}
		w.pending[k] = win
	}
	if e.err {
		win.errs++
	} else {
		win.lat = append(win.lat, e.lat)
	}
}

// flush emits a sample for every whole-second window that ended at or before
// now (time since the run started), in order, including empty ones.
func (w *windows) flush(now time.Duration) {
	for w.next < w.whole && now >= time.Duration(w.next+1)*time.Second {
		win := w.pending[w.next]
		delete(w.pending, w.next)
		if win == nil {
			win = &window{}
		}
		slices.Sort(win.lat)
		w.emit(loadproto.Message{
			Type:    loadproto.TypeSample,
			Phase:   loadproto.PhaseSearch,
			Clients: w.clients,
			Second:  w.next + 1,
			Ops:     int64(len(win.lat)),
			Errors:  win.errs,
			P50us:   Percentile(win.lat, 0.50).Microseconds(),
			P99us:   Percentile(win.lat, 0.99).Microseconds(),
			P999us:  Percentile(win.lat, 0.999).Microseconds(),
		})
		w.next++
	}
}

// result returns the search result over the whole run, which took elapsed.
func (w *windows) result(elapsed time.Duration) loadproto.Message {
	slices.Sort(w.all)
	m := loadproto.Message{
		Type:    loadproto.TypeResult,
		Phase:   loadproto.PhaseSearch,
		Clients: w.clients,
		Ops:     int64(len(w.all)),
		Errors:  w.errs,
		P50us:   Percentile(w.all, 0.50).Microseconds(),
		P99us:   Percentile(w.all, 0.99).Microseconds(),
		P999us:  Percentile(w.all, 0.999).Microseconds(),
	}
	if elapsed > 0 {
		m.QPS = float64(len(w.all)) / elapsed.Seconds()
	}
	return m
}
