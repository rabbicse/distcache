// Package main implements distcache-bench, a redis-benchmark-style load tool.
//
// It speaks RESP directly over TCP using internal/resp (no third-party
// client) so the same flags and CSV output can drive DistCache and Redis.
// With --protobuf it drives DistCache's protobuf port instead.
package main

import (
	"bufio"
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

	"github.com/rabbicse/distcache/src/internal/pbwire"
	"github.com/rabbicse/distcache/src/internal/resp"
)

// latencyReservoir bounds the number of latency samples kept per test.
const latencyReservoir = 100_000

// fixedKey is the key every command uses when no key space is given.
const fixedKey = "key:000000000000"

// DefaultTests is the benchmark set run when no -t flag is given.
var DefaultTests = []string{"set", "get", "incr", "lpush", "rpush", "lpop", "rpop", "sadd", "hset", "zadd"}

// Config describes one benchmark run.
type Config struct {
	Addr     string        // host:port of the server under test
	Clients  int           // parallel connections
	Requests int           // total commands per test (unused when Duration > 0)
	Pipeline int           // commands per write
	DataSize int           // value size in bytes
	Payload  string        // what values look like: x (default), json or random; see payload.go
	Tests    []string      // test names: DefaultTests, ping, flushall and those in workloads.go
	KeySpace int           // random keys key:<n> with n < KeySpace; 0 uses one fixed key
	Spread   bool          // collection tests use one collection per random key
	Duration time.Duration // run each test for this long instead of Requests
	Protobuf bool          // speak protobuf to the server's protobuf-port; see protobuf.go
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
		s, err := newShared(cfg, name)
		if err != nil {
			return nil, err
		}
		res, err := runTest(s)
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
		if c.Protobuf {
			c.Tests = protobufTests
		}
	}
	return c
}

// cmdGen appends one command to dst; key is already formatted. spread makes
// the list, set, hash, sorted-set and stream tests use one collection per key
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

// generators holds the single-key tests; workloads.go adds more.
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
	// set-compress is SET with DistCache's COMPRESS option, to measure value
	// compression without changing the server's settings.
	"set-compress": func(dst []byte, k, v string, _ *rand.Rand, _ bool) []byte {
		return resp.AppendCommandStrings(dst, "SET", k, v, "COMPRESS")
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

	sequential bool         // request i uses key:<i> instead of a random key
	next       atomic.Int64 // keys handed out so far when sequential
}

// newShared prepares the state of one test; it does not contact the server.
func newShared(cfg Config, name string) (*shared, error) {
	gen, ok := generator(name, cfg)
	if !ok {
		return nil, fmt.Errorf("unknown test %q", name)
	}
	if cfg.Protobuf {
		if gen, ok = protobufGenerators[name]; !ok {
			return nil, fmt.Errorf("test %q is not available with --protobuf (only %s)", name, strings.Join(protobufTests, ", "))
		}
	}
	if consumingTests[name] && cfg.Duration > 0 {
		return nil, fmt.Errorf("test %s uses up its data, so it needs a request count (-n), not -duration", name)
	}
	val, err := payload(cfg.Payload, cfg.DataSize)
	if err != nil {
		return nil, err
	}
	s := &shared{cfg: cfg, name: name, gen: gen, val: val, sequential: sequentialTests[name]}
	s.remaining.Store(int64(cfg.Requests))
	return s, nil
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

// runTest prefills the data of one test, then times its clients.
func runTest(s *shared) (Result, error) {
	cfg := s.cfg
	if err := s.prefill(); err != nil {
		return Result{}, err
	}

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
		Test: s.name, Requests: n, Seconds: secs, OpsPerSec: float64(n) / secs,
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

	// Both formats are decoded into a resp.Value, so the client does the same
	// work with a reply either way.
	read := resp.NewReader(conn, 64*1024).ReadValue
	if s.cfg.Protobuf {
		br := bufio.NewReaderSize(conn, 64*1024)
		read = func() (resp.Value, error) { return pbwire.ReadReply(br) }
	}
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
			v, err := read()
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

// key returns the key of the next request: the next number for a sequential
// test, else a random one from the key space.
func (s *shared) key(rnd *rand.Rand) string {
	if s.sequential {
		return numberedKey(int(s.next.Add(1) - 1))
	}
	return randomKey(rnd, s.cfg.KeySpace)
}

// numberedKey is the i-th key of the key space.
func numberedKey(i int) string { return "key:" + strconv.Itoa(i) }

// randomKey draws a key below keySpace; without a key space it is fixedKey.
func randomKey(rnd *rand.Rand, keySpace int) string {
	if keySpace <= 0 {
		return fixedKey
	}
	return numberedKey(rnd.IntN(keySpace))
}

// percentile returns the q-quantile of sorted (nearest rank).
func percentile(sorted []time.Duration, q float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := min(max(int(math.Ceil(q*float64(len(sorted))))-1, 0), len(sorted)-1)
	return sorted[i]
}
