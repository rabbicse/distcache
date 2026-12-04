//go:build load

package load

import (
	crand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// watchdogSlack is added to LOAD_DURATION to form each scenario's overall
// timeout, after which all its connections are closed.
const watchdogSlack = 60 * time.Second

// settings holds the environment-driven knobs.
type settings struct {
	addr     string
	password string
	duration time.Duration
	clients  int
	pipeline int
	p99Max   time.Duration
	report   string
}

// cfg holds the load settings TestMain read from the environment.
var cfg settings

// TestMain reads the environment, runs the scenarios and writes LOAD_REPORT.
func TestMain(m *testing.M) {
	if err := loadSettings(); err != nil {
		fmt.Fprintln(os.Stderr, "load:", err)
		os.Exit(2)
	}
	code := m.Run()
	if cfg.report != "" {
		if err := writeReport(cfg.report); err != nil {
			fmt.Fprintln(os.Stderr, "load: writing report:", err)
			if code == 0 {
				code = 1
			}
		}
	}
	os.Exit(code)
}

// loadSettings parses the LOAD_* environment variables.
func loadSettings() error {
	cfg = settings{
		addr:     os.Getenv("LOAD_ADDR"),
		password: os.Getenv("LOAD_PASSWORD"),
		report:   os.Getenv("LOAD_REPORT"),
		duration: 5 * time.Second,
		clients:  50,
		pipeline: 16,
	}
	if s := os.Getenv("LOAD_DURATION"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return fmt.Errorf("LOAD_DURATION=%q: want a positive duration", s)
		}
		cfg.duration = d
	}
	if s := os.Getenv("LOAD_P99_MAX"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return fmt.Errorf("LOAD_P99_MAX=%q: want a positive duration", s)
		}
		cfg.p99Max = d
	}
	for _, e := range []struct {
		name string
		dst  *int
	}{{"LOAD_CLIENTS", &cfg.clients}, {"LOAD_PIPELINE", &cfg.pipeline}} {
		if s := os.Getenv(e.name); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 {
				return fmt.Errorf("%s=%q: want a positive integer", e.name, s)
			}
			*e.dst = n
		}
	}
	return nil
}

// target is the server under test.
type target struct {
	addr     string
	password string
	external bool // LOAD_ADDR: a shared server we must not disturb

	// srv and conf are set only for the in-process server, for scenarios that
	// put the web console in front of it.
	srv  *server.Server
	conf *config.Config
}

// startTarget returns the external server from LOAD_ADDR, or boots a fresh
// in-process DistCache that is shut down when the test ends.
func startTarget(t *testing.T) *target {
	t.Helper()
	if cfg.addr != "" {
		return &target{addr: cfg.addr, password: cfg.password, external: true}
	}
	tg := &target{password: cfg.password}
	tg.srv, tg.addr = testutil.StartServer(t, func(c *config.Config) { tg.conf = c })
	return tg
}

// errStop, returned by a worker body, ends that worker without an error.
var errStop = errors.New("stop")

// worker is one load-generating goroutine with its own connection and stats.
type worker struct {
	id       int
	c        *conn
	rng      *rand.Rand
	hist     histogram
	ops      int64
	deadline time.Time
	noLat    bool // body may set it to keep its calls out of the histogram

	// Scratch space owned by the scenario body.
	buf []byte
	seq uint64
}

// scenario carries the state shared by one test's workers.
type scenario struct {
	t      *testing.T
	tg     *target
	name   string
	prefix string
	ctl    *conn // control connection for setup and verification

	mu    sync.Mutex
	conns map[*conn]struct{}

	errs    atomic.Int64
	ops     atomic.Int64
	hist    histogram
	elapsed time.Duration
	clients int
}

// newScenario starts (or attaches to) the server, dials the control
// connection, and arms the watchdog and key cleanup. Call finish via defer.
func newScenario(t *testing.T, name string) *scenario {
	t.Helper()
	s := &scenario{t: t, name: name, conns: map[*conn]struct{}{}}
	s.tg = startTarget(t)
	var rnd [4]byte
	_, _ = crand.Read(rnd[:])
	s.prefix = "load:" + hex.EncodeToString(rnd[:]) + ":"

	var err error
	if s.ctl, err = s.dial(); err != nil {
		t.Fatalf("connect to %s: %v", s.tg.addr, err)
	}
	if v, err := s.ctl.do("PING"); err != nil || string(v.Str) != "PONG" {
		t.Fatalf("PING %s: %v %q", s.tg.addr, err, v.Str)
	}

	// The watchdog turns a hang into failures: closing the connections makes
	// every blocked read return an error.
	wd := time.AfterFunc(cfg.duration+watchdogSlack, func() {
		s.errorf("watchdog: scenario exceeded %v, closing connections", cfg.duration+watchdogSlack)
		s.mu.Lock()
		for c := range s.conns {
			_ = c.nc.Close()
		}
		s.mu.Unlock()
	})
	t.Cleanup(func() {
		wd.Stop()
		if !s.tg.external {
			return // the in-process server goes away with the test
		}
		c, err := dialConn(s.tg.addr, s.tg.password)
		if err != nil {
			t.Errorf("cleanup dial: %v", err)
			return
		}
		defer c.close()
		if err := c.scanDelete(s.prefix); err != nil {
			t.Errorf("cleanup of %s*: %v", s.prefix, err)
		}
	})
	return s
}

// key returns a key under the scenario's private prefix.
func (s *scenario) key(parts ...string) string {
	k := s.prefix
	for i, p := range parts {
		if i > 0 {
			k += ":"
		}
		k += p
	}
	return k
}

// dial opens a tracked, authenticated connection.
func (s *scenario) dial() (*conn, error) {
	c, err := dialConn(s.tg.addr, s.tg.password)
	if err != nil {
		return nil, err
	}
	c.owner = s
	s.mu.Lock()
	s.conns[c] = struct{}{}
	s.mu.Unlock()
	return c, nil
}

// untrack forgets a closed connection.
func (s *scenario) untrack(c *conn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
}

// errorf counts an error and logs the first few.
func (s *scenario) errorf(format string, args ...any) {
	if n := s.errs.Add(1); n <= 10 {
		s.t.Errorf(format, args...)
	}
}

// runOpts configures run.
type runOpts struct {
	clients  int           // number of workers
	noDial   bool          // workers manage their own connections
	selfStop bool          // loop until the body returns errStop, not until the deadline
	pace     time.Duration // pause after each body call (not timed)
}

// run starts o.clients workers, each calling body in a loop until the
// deadline (or errStop), and merges their statistics into the scenario. A body
// returns the number of operations it performed; zero means "nothing to count"
// and keeps the call out of the latency histogram. A body error is recorded
// and stops that worker.
func (s *scenario) run(o runOpts, body func(w *worker) (int, error)) {
	s.t.Helper()
	s.clients += o.clients
	workers := make([]*worker, o.clients)
	for i := range workers {
		w := &worker{id: i, rng: rand.New(rand.NewPCG(uint64(i)+1, uint64(time.Now().UnixNano())))}
		if !o.noDial {
			c, err := s.dial()
			if err != nil {
				s.t.Fatalf("worker %d dial: %v", i, err)
			}
			w.c = c
		}
		workers[i] = w
	}
	start := time.Now()
	deadline := start.Add(cfg.duration)
	var wg sync.WaitGroup
	for _, w := range workers {
		w.deadline = deadline
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if !o.selfStop && !time.Now().Before(deadline) {
					return
				}
				t0 := time.Now()
				n, err := body(w)
				if err == errStop {
					return
				}
				if err != nil {
					s.errorf("%s: worker %d: %v", s.name, w.id, err)
					return
				}
				if n > 0 {
					if !w.noLat {
						w.hist.add(time.Since(t0))
					}
					w.ops += int64(n)
				}
				if o.pace > 0 {
					time.Sleep(o.pace)
				}
			}
		}()
	}
	wg.Wait()
	s.elapsed += time.Since(start)
	for _, w := range workers {
		s.hist.merge(&w.hist)
		s.ops.Add(w.ops)
		if w.c != nil {
			w.c.close()
		}
	}
}

// finish logs the scenario summary, records it for LOAD_REPORT and enforces
// LOAD_P99_MAX. Use it with defer right after newScenario.
func (s *scenario) finish() {
	secs := s.elapsed.Seconds()
	ops := s.ops.Load()
	var rate float64
	if secs > 0 {
		rate = float64(ops) / secs
	}
	p50, p95, p99, mx := s.hist.quantile(0.50), s.hist.quantile(0.95), s.hist.quantile(0.99), s.hist.max
	s.t.Logf("%-10s clients=%d ops=%d %.0f ops/s errors=%d p50=%v p95=%v p99=%v max=%v",
		s.name, s.clients, ops, rate, s.errs.Load(), p50, p95, p99, mx)
	addResult(result{
		Name: s.name, Clients: s.clients, Duration: secs, Ops: ops, OpsPerSec: rate,
		Errors: s.errs.Load(), P50us: p50.Microseconds(), P95us: p95.Microseconds(),
		P99us: p99.Microseconds(), Maxus: mx.Microseconds(),
	})
	if cfg.p99Max > 0 && p99 > cfg.p99Max {
		s.t.Errorf("%s: p99 %v exceeds LOAD_P99_MAX %v", s.name, p99, cfg.p99Max)
	}
}
