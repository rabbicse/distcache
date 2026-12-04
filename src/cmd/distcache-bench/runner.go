// Package main implements distcache-bench, a redis-benchmark-style load tool.
//
// It speaks RESP directly over TCP using internal/resp (no third-party
// client) so the same flags and CSV output can drive DistCache and Redis.
package main

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// latencyReservoir bounds the number of latency samples kept per test.
const latencyReservoir = 100_000

// DefaultTests is the benchmark set run when no -t flag is given.
var DefaultTests = []string{"set", "get", "incr", "lpush", "rpush", "lpop", "rpop", "sadd", "hset", "zadd"}

// Config describes one benchmark run.
type Config struct {
	Addr     string        // host:port of the server under test
	Clients  int           // parallel connections
	Requests int           // total commands per test (unused when Duration > 0)
	Pipeline int           // commands per write
	DataSize int           // value size in bytes
	Tests    []string      // test names, see DefaultTests
	KeySpace int           // random keys key:<n> with n < KeySpace; 0 uses one fixed key
	Spread   bool          // collection tests use one collection per random key
	Duration time.Duration // run each test for this long instead of Requests
}

// Result is the outcome of one test. Latencies are per pipeline batch.
type Result struct {
	Test          string
	Requests      int
	Seconds       float64
	OpsPerSec     float64
	P50, P95, P99 time.Duration
}

// Run executes every test in cfg.Tests sequentially and returns one Result each.
func Run(cfg Config) ([]Result, error) {
	cfg = cfg.withDefaults()
	var out []Result
	for _, name := range cfg.Tests {
		gen, ok := generators[name]
		if !ok {
			return nil, fmt.Errorf("unknown test %q", name)
		}
		res, err := runTest(cfg, name, gen)
		if err != nil {
			return nil, fmt.Errorf("test %s: %w", name, err)
		}
		out = append(out, res)
	}
	return out, nil
}

func (c Config) withDefaults() Config {
	c.Clients = max(c.Clients, 1)
	c.Pipeline = max(c.Pipeline, 1)
	if len(c.Tests) == 0 {
		c.Tests = DefaultTests
	}
	return c
}

// cmdGen appends one command to dst; key is already formatted. spread makes
// the list, set, hash and sorted-set tests use one collection per key
// instead of a single shared one.
type cmdGen func(dst []byte, key string, val string, rnd *rand.Rand, spread bool) []byte

// collection names the key of a collection test: the fixed name (every
// client writes the same key, as redis-benchmark does) or, when spread, a
// name derived from the random key.
func collection(name, key string, spread bool) string {
	if spread {
		return name + ":" + key
	}
	return name
}

var generators = map[string]cmdGen{
	"flushall": func(dst []byte, _, _ string, _ *rand.Rand, _ bool) []byte {
		return resp.AppendCommandStrings(dst, "FLUSHALL")
	},
	"ping": func(dst []byte, _, _ string, _ *rand.Rand, _ bool) []byte {
		return resp.AppendCommandStrings(dst, "PING")
	},
	"set": func(dst []byte, k, v string, _ *rand.Rand, _ bool) []byte {
		return resp.AppendCommandStrings(dst, "SET", k, v)
	},
	"get": func(dst []byte, k, _ string, _ *rand.Rand, _ bool) []byte {
		return resp.AppendCommandStrings(dst, "GET", k)
	},
	"incr": func(dst []byte, k, _ string, _ *rand.Rand, _ bool) []byte {
		return resp.AppendCommandStrings(dst, "INCR", "counter:"+k)
	},
	"lpush": func(dst []byte, k, v string, _ *rand.Rand, spread bool) []byte {
		return resp.AppendCommandStrings(dst, "LPUSH", collection("mylist", k, spread), v)
	},
	"rpush": func(dst []byte, k, v string, _ *rand.Rand, spread bool) []byte {
		return resp.AppendCommandStrings(dst, "RPUSH", collection("mylist", k, spread), v)
	},
	"lpop": func(dst []byte, k, _ string, _ *rand.Rand, spread bool) []byte {
		return resp.AppendCommandStrings(dst, "LPOP", collection("mylist", k, spread))
	},
	"rpop": func(dst []byte, k, _ string, _ *rand.Rand, spread bool) []byte {
		return resp.AppendCommandStrings(dst, "RPOP", collection("mylist", k, spread))
	},
	"sadd": func(dst []byte, k, _ string, rnd *rand.Rand, spread bool) []byte {
		return resp.AppendCommandStrings(dst, "SADD", collection("myset", k, spread), "element:"+strconv.Itoa(rnd.IntN(1_000_000)))
	},
	"hset": func(dst []byte, k, v string, _ *rand.Rand, spread bool) []byte {
		return resp.AppendCommandStrings(dst, "HSET", collection("myhash", k, spread), "element:"+k, v)
	},
	"zadd": func(dst []byte, k, _ string, rnd *rand.Rand, spread bool) []byte {
		return resp.AppendCommandStrings(dst, "ZADD", collection("myzset", k, spread), strconv.Itoa(rnd.IntN(1_000_000)), "element:"+strconv.Itoa(rnd.IntN(1_000_000)))
	},
}

// shared holds state common to all clients of one test.
type shared struct {
	cfg       Config
	name      string // test name, for error messages
	gen       cmdGen
	val       string
	remaining atomic.Int64 // commands not yet claimed (count mode)
	deadline  time.Time    // zero in count mode
	done      atomic.Int64 // commands completed
}

// start arms the duration deadline; it runs after all clients have dialed.
func (s *shared) start(cfg Config) {
	if cfg.Duration > 0 {
		s.deadline = time.Now().Add(cfg.Duration)
	}
}

// claim reserves up to n commands and returns how many were granted.
func (s *shared) claim(n int) int {
	if !s.deadline.IsZero() {
		if time.Now().After(s.deadline) {
			return 0
		}
		return n
	}
	left := s.remaining.Add(-int64(n))
	if left >= 0 {
		return n
	}
	return max(0, n+int(left))
}

func runTest(cfg Config, name string, gen cmdGen) (Result, error) {
	s := &shared{cfg: cfg, gen: gen, val: strings.Repeat("x", max(cfg.DataSize, 0))}
	s.remaining.Store(int64(cfg.Requests))
	s.name = name

	samples := make([][]time.Duration, cfg.Clients)
	errs := make([]error, cfg.Clients)
	var wg, dialed sync.WaitGroup
	// begin releases every client at once after all connections are open, so
	// dial time is excluded from the measured interval.
	begin := make(chan struct{})
	for i := range cfg.Clients {
		wg.Add(1)
		dialed.Add(1)
		go func() {
			defer wg.Done()
			samples[i], errs[i] = s.client(latencyReservoir/cfg.Clients+1, &dialed, begin)
		}()
	}
	dialed.Wait()
	s.start(cfg)
	start := time.Now()
	close(begin)
	wg.Wait()
	secs := time.Since(start).Seconds()
	if err := errors.Join(errs...); err != nil {
		return Result{}, err
	}

	all := slices.Concat(samples...)
	slices.Sort(all)
	n := int(s.done.Load())
	return Result{
		Test: name, Requests: n, Seconds: secs, OpsPerSec: float64(n) / secs,
		P50: percentile(all, 0.50), P95: percentile(all, 0.95), P99: percentile(all, 0.99),
	}, nil
}

// client drives one connection until the shared budget is exhausted. It keeps
// at most capN latency samples by reservoir sampling.
func (s *shared) client(capN int, dialed *sync.WaitGroup, begin <-chan struct{}) ([]time.Duration, error) {
	conn, err := net.DialTimeout("tcp", s.cfg.Addr, 5*time.Second)
	dialed.Done()
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", s.cfg.Addr, err)
	}
	defer func() { _ = conn.Close() }() // benchmark connection; close error is irrelevant
	<-begin

	rd := resp.NewReader(conn, 64*1024)
	rnd := rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
	var (
		buf     []byte
		samples = make([]time.Duration, 0, min(capN, 4096))
		seen    int
	)
	for {
		n := s.claim(s.cfg.Pipeline)
		if n == 0 {
			return samples, nil
		}
		buf = buf[:0]
		for range n {
			buf = s.gen(buf, s.key(rnd), s.val, rnd, s.cfg.Spread)
		}
		t0 := time.Now()
		if _, err := conn.Write(buf); err != nil {
			return nil, fmt.Errorf("write: %w", err)
		}
		for range n {
			v, err := rd.ReadValue()
			if err != nil {
				return nil, fmt.Errorf("read: %w", err)
			}
			if v.Type == '-' {
				return nil, fmt.Errorf("server error reply to %s (pipeline of %d): %s", strings.ToUpper(s.name), n, v.Str)
			}
		}
		d := time.Since(t0)
		s.done.Add(int64(n))

		seen++
		switch {
		case len(samples) < capN:
			samples = append(samples, d)
		default:
			if j := rnd.IntN(seen); j < capN {
				samples[j] = d
			}
		}
	}
}

func (s *shared) key(rnd *rand.Rand) string {
	if s.cfg.KeySpace <= 0 {
		return "key:000000000000"
	}
	return "key:" + strconv.Itoa(rnd.IntN(s.cfg.KeySpace))
}

// percentile returns the q-quantile of sorted (nearest rank).
func percentile(sorted []time.Duration, q float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := min(max(int(math.Ceil(q*float64(len(sorted))))-1, 0), len(sorted)-1)
	return sorted[i]
}
