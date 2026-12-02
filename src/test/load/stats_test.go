//go:build load

package load

import (
	"encoding/json"
	"math/bits"
	"os"
	"sync"
	"time"
)

// Histogram geometry: every power of two of nanoseconds is split into
// subBuckets linear sub-buckets, giving roughly 12% worst-case resolution.
const (
	subBits    = 3
	subBuckets = 1 << subBits
	numBuckets = (64 - subBits + 1) * subBuckets
)

// histogram is a fixed-bucket log histogram of durations. It is not safe for
// concurrent use: each worker owns one and they are merged after the run.
type histogram struct {
	counts [numBuckets]uint64
	n      uint64
	max    time.Duration
}

// bucketOf maps a nanosecond value to its bucket index.
func bucketOf(ns uint64) int {
	if ns < subBuckets {
		return int(ns)
	}
	e := bits.Len64(ns) - 1 // position of the top bit, >= subBits
	sub := (ns >> (e - subBits)) & (subBuckets - 1)
	return (e-subBits+1)*subBuckets + int(sub)
}

// bucketUpper returns the largest nanosecond value that maps to bucket i.
func bucketUpper(i int) uint64 {
	if i < subBuckets {
		return uint64(i)
	}
	e := i/subBuckets + subBits - 1
	sub := uint64(i % subBuckets)
	lo := (subBuckets + sub) << (e - subBits)
	return lo + (1 << (e - subBits)) - 1
}

// add records one observation.
func (h *histogram) add(d time.Duration) {
	if d < 0 {
		d = 0
	}
	h.counts[bucketOf(uint64(d))]++
	h.n++
	if d > h.max {
		h.max = d
	}
}

// merge adds o's observations to h.
func (h *histogram) merge(o *histogram) {
	for i, c := range o.counts {
		h.counts[i] += c
	}
	h.n += o.n
	if o.max > h.max {
		h.max = o.max
	}
}

// quantile returns the q-th quantile (0..1), as the upper bound of the bucket
// holding it, clamped to the observed maximum.
func (h *histogram) quantile(q float64) time.Duration {
	if h.n == 0 {
		return 0
	}
	rank := uint64(q*float64(h.n) + 0.999999)
	if rank < 1 {
		rank = 1
	}
	var cum uint64
	for i, c := range h.counts {
		cum += c
		if cum >= rank {
			d := time.Duration(bucketUpper(i))
			if d > h.max {
				d = h.max
			}
			return d
		}
	}
	return h.max
}

// result is one scenario's summary, as written to LOAD_REPORT.
type result struct {
	Name      string  `json:"name"`
	Clients   int     `json:"clients"`
	Duration  float64 `json:"duration_sec"`
	Ops       int64   `json:"ops"`
	OpsPerSec float64 `json:"ops_per_sec"`
	Errors    int64   `json:"errors"`
	P50us     int64   `json:"p50_us"`
	P95us     int64   `json:"p95_us"`
	P99us     int64   `json:"p99_us"`
	Maxus     int64   `json:"max_us"`
}

var (
	resultsMu sync.Mutex
	results   = []result{}
)

// addResult records r for the final report.
func addResult(r result) {
	resultsMu.Lock()
	results = append(results, r)
	resultsMu.Unlock()
}

// writeReport writes all results as JSON to path.
func writeReport(path string) error {
	resultsMu.Lock()
	defer resultsMu.Unlock()
	b, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
