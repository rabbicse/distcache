// --hotkeys and --lru-test: finding the most frequently accessed keys with
// OBJECT FREQ (needs an LFU maxmemory-policy), and simulating a cache
// workload to see how the eviction policy behaves.

package cli

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// hotKeysSample is how many hot keys the summary lists, as in redis-cli.
const hotKeysSample = 16

// hotKeys runs --hotkeys: SCAN the keyspace, read each key's access
// frequency with OBJECT FREQ and keep the highest counters.
func (c *CLI) hotKeys() int {
	var counters [hotKeysSample]int64
	var names [hotKeysSample]string
	total, err := c.conn.Do("DBSIZE")
	if err != nil {
		_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
		return 1
	}
	out := c.env.Stdout
	_, _ = fmt.Fprint(out, "\n# Scanning the entire keyspace to find hot keys as well as\n"+
		"# average sizes per key type.  You can use -i 0.1 to sleep 0.1 sec\n"+
		"# per 100 SCAN commands (not usually needed).\n\n")

	var sampled int64
	cursor := "0"
	for loops := 0; ; loops++ {
		next, keys, err := c.scanPage(cursor)
		if err != nil {
			_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
			return 1
		}
		pct := 0.0
		if total.Int > 0 {
			pct = 100 * float64(sampled) / float64(total.Int)
		}
		freqs, status := c.keyFreqs(keys)
		if status != 0 {
			return status
		}
		for i, k := range keys {
			sampled++
			if sampled%1000000 == 0 {
				_, _ = fmt.Fprintf(out, "[%05.2f%%] Sampled %d keys so far\n", pct, sampled)
			}
			// The counters are kept sorted ascending, like an eviction pool.
			j := 0
			for j < hotKeysSample && freqs[i] > counters[j] {
				j++
			}
			if j == 0 {
				continue
			}
			j--
			if j != 0 && counters[j] != 0 {
				copy(counters[:j], counters[1:j+1])
				copy(names[:j], names[1:j+1])
			}
			counters[j] = freqs[i]
			names[j] = Repr(k.Str)
			_, _ = fmt.Fprintf(out, "[%05.2f%%] Hot key '%s' found so far with counter %d\n", pct, names[j], freqs[i])
		}
		if next == "0" {
			break
		}
		cursor = next
		if c.opts.Interval > 0 && loops%100 == 0 {
			time.Sleep(c.opts.Interval)
		}
	}
	_, _ = fmt.Fprint(out, "\n-------- summary -------\n\n")
	_, _ = fmt.Fprintf(out, "Sampled %d keys in the keyspace!\n", sampled)
	for j := hotKeysSample - 1; j >= 0; j-- {
		if counters[j] > 0 {
			_, _ = fmt.Fprintf(out, "hot key found with counter: %d\tkeyname: %s\n", counters[j], names[j])
		}
	}
	return 0
}

// keyFreqs pipelines OBJECT FREQ for keys. A server error (typically "an
// LFU maxmemory policy is not selected") ends the run with status 1; a key
// that vanished counts as 0.
func (c *CLI) keyFreqs(keys []resp.Value) ([]int64, int) {
	w := keyWalker{c: c}
	replies, err := w.pipeline(len(keys), func(i int) []string {
		return []string{"OBJECT", "FREQ", string(keys[i].Str)}
	})
	if err != nil {
		_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
		return nil, 1
	}
	freqs := make([]int64, len(keys))
	for i, r := range replies {
		if r.Type == '-' {
			_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", strings.TrimPrefix(string(r.Str), "ERR "))
			return nil, 1
		}
		if r.Type == ':' {
			freqs[i] = r.Int
		}
	}
	return freqs, 0
}

// Parameters of --lru-test, as in redis-cli.
const lruCyclePipeline = 250

// lruCycleLimit stops --lru-test after that many one-second cycles; zero
// (always, outside tests) runs until the process is interrupted.
var lruCycleLimit = 0

// lruTestKey draws a key from a power-law distribution: about 80% of the
// requests fall on the first 20% of the key range, so a good eviction
// policy keeps the popular keys.
func lruTestKey(r *rand.Rand, keys int) string {
	idx := int(float64(keys) * math.Pow(r.Float64(), 7.2))
	return "lru:" + strconv.Itoa(idx)
}

// lruTest runs --lru-test: every second it SETs and GETs batches of keys
// and prints the hit and miss rates.
func (c *CLI) lruTest() int {
	if c.opts.LRUTestKeys <= 0 {
		_, _ = fmt.Fprintln(c.env.Stderr, "Invalid value for '--lru-test': the key count must be positive")
		return 1
	}
	rng := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), uint64(time.Now().Unix())))
	w := keyWalker{c: c}
	for cycle := 0; lruCycleLimit == 0 || cycle < lruCycleLimit; cycle++ {
		start := time.Now()
		var hits, misses int64
		for time.Since(start) < time.Second {
			if _, err := w.pipeline(lruCyclePipeline, func(int) []string {
				return []string{"SET", lruTestKey(rng, c.opts.LRUTestKeys), "xxx"}
			}); err != nil {
				_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
				return 1
			}
			replies, err := w.pipeline(lruCyclePipeline, func(int) []string {
				return []string{"GET", lruTestKey(rng, c.opts.LRUTestKeys)}
			})
			if err != nil {
				_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
				return 1
			}
			for _, r := range replies {
				switch {
				case r.Type == '-':
					_, _ = fmt.Fprintf(c.env.Stdout, "%s\n", r.Str)
				case r.Null:
					misses++
				default:
					hits++
				}
			}
		}
		n := float64(hits + misses)
		if n == 0 {
			n = 1
		}
		_, _ = fmt.Fprintf(c.env.Stdout, "%d Gets/sec | Hits: %d (%.2f%%) | Misses: %d (%.2f%%)\n",
			hits+misses, hits, 100*float64(hits)/n, misses, 100*float64(misses)/n)
	}
	return 0
}
