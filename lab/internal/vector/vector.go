// Package vector is the lab's vector load engine: it loads a dataset into a
// vector set with VADD, measures recall against exact cosine ground truth,
// and runs timed VSIM searches at several client counts, reporting
// per-second samples and a result for each as loadproto messages.
//
// The VADD and VSIM arguments and the load and search loops are copied from
// src/cmd/vectorbench/main.go (load, search, recall, run), with context
// cancellation, returned errors and per-second windows added; recall uses the
// lab's exact truth instead of VSIM TRUTH.
package vector

import (
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/lab/internal/datasets"
	"github.com/rabbicse/distcache/lab/internal/loadproto"
	"github.com/rabbicse/distcache/lab/internal/repl"
	"github.com/rabbicse/distcache/lab/internal/respc"
)

// Options describe one vector workload.
type Options struct {
	// Addr is the server's host:port.
	Addr string
	// Key is the vector set's key.
	Key string
	// Quant is the VADD quantisation: Q8, BIN or NOQUANT.
	Quant string
	// Base are the vectors to load; element i is named e<i>.
	Base [][]float32
	// Queries are the search vectors.
	Queries [][]float32
	// Truth holds, per query, the indexes of the exact nearest base vectors,
	// nearest first; only its first K columns are used.
	Truth [][]int32
	// K is the COUNT of every VSIM.
	K int
	// M, EFBuild and EFSearch are VADD's M and EF and VSIM's EF; 0 means
	// the argument is not sent and the server's default applies.
	M, EFBuild, EFSearch int
	// Loaders is the number of connections used to load.
	Loaders int
	// RecallQueries is how many queries, the first ones, measure recall;
	// 0 means every query that has a truth row.
	RecallQueries int
	// Clients are the client counts to search with, in order.
	Clients []int
	// Duration is the length of each search run.
	Duration time.Duration
	// Replicas are the host:port of the primary's replicas; with any,
	// Ingest measures how long they take to catch up after the VADDs.
	Replicas []string
}

// IngestResult is what Ingest measured.
type IngestResult struct {
	// Took covers the VADDs only.
	Took time.Duration
	// CatchUp is the time from the last VADD's reply until every replica
	// reached the primary's replication offset; 0 without replicas.
	CatchUp time.Duration
}

// dialTimeout bounds every connection attempt.
const dialTimeout = 5 * time.Second

// sampleTick is how often the search collector checks for finished windows
// when no search completes.
const sampleTick = 100 * time.Millisecond

// check validates the fields every phase needs.
func (o Options) check() error {
	switch {
	case o.Addr == "":
		return errors.New("vector: no server address")
	case o.Key == "":
		return errors.New("vector: no key")
	case o.K < 1:
		return fmt.Errorf("vector: k must be at least 1, got %d", o.K)
	case o.M < 0 || o.EFBuild < 0 || o.EFSearch < 0:
		return errors.New("vector: m, ef-build and ef-search must not be negative")
	}
	return nil
}

// dial connects to the server and closes the connection when ctx is done, so
// a blocked read returns. The returned stop function must be called before
// the connection is closed normally.
func dial(ctx context.Context, addr string) (*respc.Conn, func() bool, error) {
	c, err := respc.Dial(addr, dialTimeout)
	if err != nil {
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	return c, stop, nil
}

// putFP32 encodes v as little-endian float32 values into buf, growing it as
// needed, and returns the encoded bytes.
func putFP32(buf []byte, v []float32) []byte {
	buf = buf[:0]
	for _, x := range v {
		buf = binary.LittleEndian.AppendUint32(buf, math.Float32bits(x))
	}
	return buf
}

// firstError keeps the first error reported by any goroutine and cancels
// their shared context.
type firstError struct {
	once   sync.Once
	err    error
	cancel context.CancelFunc
}

// set records err if it is the first and cancels the run.
func (f *firstError) set(err error) {
	f.once.Do(func() {
		f.err = err
		f.cancel()
	})
}

// Ingest deletes the key and loads every base vector with
// VADD <key> FP32 <blob> e<i> CAS <Quant> [EF <EFBuild>] [M <M>] over Loaders
// connections, connection w adding vectors w, w+Loaders, ... as vectorbench
// does. With Replicas it then waits for them to catch up (see package repl;
// the connections are opened before the VADDs, and the time counts from the
// end of the VADDs). It then checks that VCARD equals len(Base). progress,
// if not nil, is called about once a second with the number of vectors
// added, and once at the end.
//
// Copied from load in src/cmd/vectorbench/main.go.
func Ingest(ctx context.Context, o Options, progress func(done int)) (IngestResult, error) {
	if err := o.check(); err != nil {
		return IngestResult{}, err
	}
	switch o.Quant {
	case "Q8", "BIN", "NOQUANT":
	default:
		return IngestResult{}, fmt.Errorf("vector: quant must be Q8, BIN or NOQUANT, got %q", o.Quant)
	}
	if o.Loaders < 1 {
		return IngestResult{}, fmt.Errorf("vector: loaders must be at least 1, got %d", o.Loaders)
	}
	if len(o.Base) == 0 {
		return IngestResult{}, errors.New("vector: no base vectors to load")
	}

	ctrl, stopCtrl, err := dial(ctx, o.Addr)
	if err != nil {
		return IngestResult{}, err
	}
	defer func() {
		stopCtrl()
		_ = ctrl.Close()
	}()
	if _, err := ctrl.Do(respc.Words("DEL", o.Key)...); err != nil {
		return IngestResult{}, ctxErr(ctx, fmt.Errorf("vector: DEL %s: %w", o.Key, err))
	}
	var watch *repl.Watcher
	if len(o.Replicas) > 0 {
		watch, err = repl.Dial(o.Addr, o.Replicas)
		if err != nil {
			return IngestResult{}, err
		}
		defer watch.Close()
	}

	// Trailing arguments after the element name, the same for every VADD.
	tail := respc.Words("CAS", o.Quant)
	if o.EFBuild > 0 {
		tail = append(tail, respc.Words("EF", strconv.Itoa(o.EFBuild))...)
	}
	if o.M > 0 {
		tail = append(tail, respc.Words("M", strconv.Itoa(o.M))...)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	fail := &firstError{cancel: cancel}
	var done atomic.Int64

	tickerDone := make(chan struct{})
	var tickers sync.WaitGroup
	if progress != nil {
		tickers.Go(func() {
			t := time.NewTicker(time.Second)
			defer t.Stop()
			for {
				select {
				case <-t.C:
					progress(int(done.Load()))
				case <-tickerDone:
					return
				}
			}
		})
	}

	start := time.Now()
	var wg sync.WaitGroup
	for w := range o.Loaders {
		wg.Go(func() {
			c, stop, err := dial(runCtx, o.Addr)
			if err != nil {
				fail.set(err)
				return
			}
			defer func() {
				stop()
				_ = c.Close()
			}()
			args := append([][]byte{[]byte("VADD"), []byte(o.Key), []byte("FP32"), nil, nil}, tail...)
			var blob []byte
			for i := w; i < len(o.Base); i += o.Loaders {
				if runCtx.Err() != nil {
					return
				}
				blob = putFP32(blob, o.Base[i])
				args[3] = blob
				args[4] = []byte("e" + strconv.Itoa(i))
				if _, err := c.Do(args...); err != nil {
					if runCtx.Err() == nil {
						fail.set(fmt.Errorf("vector: VADD e%d: %w", i, err))
					}
					return
				}
				done.Add(1)
			}
		})
	}
	wg.Wait()
	wrote := time.Now()
	res := IngestResult{Took: wrote.Sub(start)}
	close(tickerDone)
	tickers.Wait()

	if err := ctx.Err(); err != nil {
		return IngestResult{}, err
	}
	if fail.err != nil {
		return IngestResult{}, fail.err
	}
	if watch != nil {
		res.CatchUp, err = watch.Wait(ctx, wrote, repl.DefaultPoll, repl.DefaultTimeout)
		if err != nil {
			return IngestResult{}, err
		}
	}
	if progress != nil {
		progress(int(done.Load()))
	}
	card, err := ctrl.Do(respc.Words("VCARD", o.Key)...)
	if err != nil {
		return IngestResult{}, ctxErr(ctx, fmt.Errorf("vector: VCARD %s: %w", o.Key, err))
	}
	if len(card) != 1 || card[0] != strconv.Itoa(len(o.Base)) {
		return IngestResult{}, fmt.Errorf("vector: VCARD %s is %v, want %d", o.Key, card, len(o.Base))
	}
	return res, nil
}

// ctxErr returns ctx's error if it is done, which explains err better (a
// connection closed by cancellation), else err.
func ctxErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// searchArgs returns VSIM <key> FP32 <q> COUNT <k> [EF <ef>]; index 3 is the
// query blob, which callers replace.
//
// Copied from search in src/cmd/vectorbench/main.go.
func searchArgs(o Options) [][]byte {
	args := [][]byte{[]byte("VSIM"), []byte(o.Key), []byte("FP32"), nil, []byte("COUNT"), []byte(strconv.Itoa(o.K))}
	if o.EFSearch > 0 {
		args = append(args, respc.Words("EF", strconv.Itoa(o.EFSearch))...)
	}
	return args
}

// Recall runs one VSIM per query, for the first RecallQueries queries that
// have a truth row, with the same COUNT and EF as the timed searches, and
// returns the share of each query's first K truth indexes that the replies
// contain, over all those queries. It never sends VSIM TRUTH.
//
// Adapted from recall in src/cmd/vectorbench/main.go.
func Recall(ctx context.Context, o Options) (float64, error) {
	if err := o.check(); err != nil {
		return 0, err
	}
	n := min(len(o.Queries), len(o.Truth))
	if o.RecallQueries > 0 {
		n = min(n, o.RecallQueries)
	}
	if n == 0 {
		return 0, errors.New("vector: no queries with ground truth to measure recall")
	}
	c, stop, err := dial(ctx, o.Addr)
	if err != nil {
		return 0, err
	}
	defer func() {
		stop()
		_ = c.Close()
	}()
	args := searchArgs(o)
	var blob []byte
	var found, total int
	got := map[int32]bool{}
	for q := range n {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		blob = putFP32(blob, o.Queries[q])
		args[3] = blob
		reply, err := c.Do(args...)
		if err != nil {
			return 0, ctxErr(ctx, fmt.Errorf("vector: VSIM query %d: %w", q, err))
		}
		clear(got)
		for _, name := range reply {
			if i, ok := elementIndex(name); ok {
				got[i] = true
			}
		}
		row := o.Truth[q]
		if len(row) > o.K {
			row = row[:o.K]
		}
		for _, i := range row {
			if got[i] {
				found++
			}
		}
		total += len(row)
	}
	if total == 0 {
		return 0, errors.New("vector: the ground truth rows are empty")
	}
	return float64(found) / float64(total), nil
}

// elementIndex parses an element name e<i>.
func elementIndex(name string) (int32, bool) {
	s, ok := strings.CutPrefix(name, "e")
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(s, 10, 32)
	return int32(i), err == nil
}

// Search runs VSIM from clients connections for Duration, client w cycling
// through the queries from query w as vectorbench does. It emits one sample
// per whole second of the run (Second 1, 2, ...) and returns the result over
// the whole run. An error reply counts in Errors and the client goes on; a
// connection failure ends the run with an error.
//
// Copied from run in src/cmd/vectorbench/main.go.
func Search(ctx context.Context, o Options, clients int, emit func(loadproto.Message)) (loadproto.Message, error) {
	if err := o.check(); err != nil {
		return loadproto.Message{}, err
	}
	if clients < 1 {
		return loadproto.Message{}, fmt.Errorf("vector: clients must be at least 1, got %d", clients)
	}
	if len(o.Queries) == 0 {
		return loadproto.Message{}, errors.New("vector: no queries to search with")
	}
	if o.Duration <= 0 {
		return loadproto.Message{}, fmt.Errorf("vector: duration must be positive, got %s", o.Duration)
	}
	if emit == nil {
		emit = func(loadproto.Message) {}
	}
	blobs := make([][]byte, len(o.Queries))
	for i, q := range o.Queries {
		blobs[i] = putFP32(nil, q)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	fail := &firstError{cancel: cancel}

	// Connect every client before the clock starts.
	conns := make([]*respc.Conn, 0, clients)
	stops := make([]func() bool, 0, clients)
	defer func() {
		for i, c := range conns {
			stops[i]()
			_ = c.Close()
		}
	}()
	for range clients {
		c, stop, err := dial(runCtx, o.Addr)
		if err != nil {
			return loadproto.Message{}, ctxErr(ctx, err)
		}
		conns = append(conns, c)
		stops = append(stops, stop)
	}

	events := make(chan event, 4096)
	start := time.Now()
	var wg sync.WaitGroup
	for w, c := range conns {
		wg.Go(func() {
			args := searchArgs(o)
			for i := w; ; i++ {
				if runCtx.Err() != nil {
					return
				}
				t := time.Now()
				if t.Sub(start) >= o.Duration {
					return
				}
				args[3] = blobs[i%len(blobs)]
				_, err := c.Do(args...)
				end := time.Now()
				var reply respc.Error
				if err != nil && !errors.As(err, &reply) {
					if runCtx.Err() == nil {
						fail.set(fmt.Errorf("vector: VSIM with %d clients: %w", clients, err))
					}
					return
				}
				events <- event{at: end.Sub(start), lat: end.Sub(t), err: err != nil}
			}
		})
	}
	go func() {
		wg.Wait()
		close(events)
	}()

	col := newWindows(o.Duration, clients, emit)
	tick := time.NewTicker(sampleTick)
	defer tick.Stop()
collect:
	for {
		select {
		case e, ok := <-events:
			if !ok {
				break collect
			}
			col.add(e)
			col.flush(time.Since(start))
		case <-tick.C:
			col.flush(time.Since(start))
		}
	}
	elapsed := time.Since(start)

	if err := ctx.Err(); err != nil {
		return loadproto.Message{}, err
	}
	if fail.err != nil {
		return loadproto.Message{}, fail.err
	}
	col.flush(elapsed)
	return col.result(elapsed), nil
}

// Run is the whole workload: ingest (progress messages, then a result with
// IngestSeconds and, with Replicas, a catch-up result with CatchUpMs), recall (a result with Recall), then a search for each
// client count (samples, then a result). On any error it emits an error
// message and returns the error.
func Run(ctx context.Context, o Options, emit func(loadproto.Message)) error {
	err := run(ctx, o, emit)
	if err != nil {
		emit(loadproto.Message{Type: loadproto.TypeError, Err: err.Error()})
	}
	return err
}

// run is Run without the error message.
func run(ctx context.Context, o Options, emit func(loadproto.Message)) error {
	if len(o.Clients) == 0 {
		return errors.New("vector: no client counts to search with")
	}
	for _, c := range o.Clients {
		if c < 1 {
			return fmt.Errorf("vector: client count must be at least 1, got %d", c)
		}
	}
	total := int64(len(o.Base))
	ing, err := Ingest(ctx, o, func(done int) {
		emit(loadproto.Message{Type: loadproto.TypeProgress, Phase: loadproto.PhaseIngest, Done: int64(done), Total: total})
	})
	if err != nil {
		return err
	}
	emit(loadproto.Message{Type: loadproto.TypeResult, Phase: loadproto.PhaseIngest, IngestSeconds: ing.Took.Seconds(), Total: total})
	if len(o.Replicas) > 0 {
		emit(loadproto.Message{Type: loadproto.TypeResult, Phase: loadproto.PhaseCatchUp, CatchUpMs: Millis(ing.CatchUp)})
	}

	r, err := Recall(ctx, o)
	if err != nil {
		return err
	}
	emit(loadproto.Message{Type: loadproto.TypeResult, Phase: loadproto.PhaseRecall, Recall: r})

	for _, clients := range o.Clients {
		res, err := Search(ctx, o, clients, emit)
		if err != nil {
			return err
		}
		emit(res)
	}
	return nil
}

// Truth depth and query count of the lab's datasets.
const (
	truthDepth       = 100
	syntheticQueries = 1000
)

// Command is the "load vector" subcommand: it parses args, loads the dataset
// (a prepared directory or "synthetic"), runs the workload against --addr and
// writes the messages to stdout, one JSON line each. It returns the exit
// code: 2 for bad arguments, 1 after an error message, 0 otherwise.
func Command(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("load vector", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "", "server host:port")
	key := fs.String("key", "lab-vectors", "vector set key")
	dataset := fs.String("dataset", "synthetic", `dataset directory, or "synthetic"`)
	n := fs.Int("n", 100000, "base vectors to load, the first ones (0 = all of a dataset directory)")
	dims := fs.Int("dims", 128, "dimensions of the synthetic dataset")
	seed := fs.Uint64("seed", 1, "seed of the synthetic dataset")
	k := fs.Int("k", 10, "neighbours per search (VSIM COUNT)")
	quant := fs.String("quant", "Q8", "VADD quantisation: Q8, BIN or NOQUANT")
	m := fs.Int("m", 0, "VADD M (0 = server default)")
	efBuild := fs.Int("ef-build", 0, "VADD EF (0 = server default)")
	efSearch := fs.Int("ef-search", 0, "VSIM EF (0 = server default)")
	loaders := fs.Int("loaders", 8, "connections used to load")
	clientList := fs.String("clients", "1,8,50", "client counts to search with")
	duration := fs.Duration("duration", 10*time.Second, "length of each search run")
	recallQueries := fs.Int("recall-queries", 1000, "queries used to measure recall, the first ones")
	replicas := fs.String("replicas", "", "comma-separated host:port of the replicas whose catch-up after the ingest is measured")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *addr == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "distcache-lab load vector: --addr is required and takes no arguments")
		return 2
	}
	clients, err := parseClients(*clientList)
	if err != nil {
		fmt.Fprintln(stderr, "distcache-lab load vector:", err)
		return 2
	}

	var mu sync.Mutex
	emit := func(msg loadproto.Message) {
		mu.Lock()
		defer mu.Unlock()
		_ = loadproto.Encode(stdout, msg)
	}
	o := Options{
		Addr: *addr, Key: *key, Quant: *quant, K: *k,
		M: *m, EFBuild: *efBuild, EFSearch: *efSearch,
		Loaders: *loaders, RecallQueries: *recallQueries,
		Clients: clients, Duration: *duration,
		Replicas: SplitAddrs(*replicas),
	}
	if *dataset == "synthetic" {
		err = loadSynthetic(&o, *seed, *n, *dims)
	} else {
		err = loadDir(&o, *dataset, *n)
	}
	if err != nil {
		emit(loadproto.Message{Type: loadproto.TypeError, Err: err.Error()})
		return 1
	}
	if err := Run(context.Background(), o, emit); err != nil {
		return 1
	}
	return 0
}

// SplitAddrs splits a comma-separated list of host:port addresses, dropping
// empty entries; "" gives nil.
func SplitAddrs(s string) []string {
	var out []string
	for a := range strings.SplitSeq(s, ",") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// Millis converts d to milliseconds.
func Millis(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

// parseClients parses a comma-separated list of client counts.
func parseClients(s string) ([]int, error) {
	var out []int
	for f := range strings.SplitSeq(s, ",") {
		c, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil || c < 1 {
			return nil, fmt.Errorf("bad client count %q", f)
		}
		out = append(out, c)
	}
	return out, nil
}

// loadSynthetic fills o with the synthetic dataset and its exact truth, which
// is computed in-process for the recall queries only.
func loadSynthetic(o *Options, seed uint64, n, dims int) error {
	if n < 1 || dims < 1 {
		return fmt.Errorf("vector: synthetic needs n >= 1 and dims >= 1 (got n=%d dims=%d)", n, dims)
	}
	o.Base, o.Queries = datasets.Synthetic(seed, n, dims, syntheticQueries)
	q := len(o.Queries)
	if o.RecallQueries > 0 {
		q = min(q, o.RecallQueries)
	}
	o.Truth = datasets.Truth(o.Base, o.Queries[:q], truthDepth, runtime.NumCPU())
	return nil
}

// loadDir fills o from a prepared dataset directory: the first n base vectors
// (all of them for n 0), every query, and the truth file for n at depth 100.
func loadDir(o *Options, dir string, n int) error {
	if n < 0 {
		return fmt.Errorf("vector: n must not be negative, got %d", n)
	}
	base, err := readFile(filepath.Join(dir, datasets.BaseFile), n, datasets.ReadFvecs)
	if err != nil {
		return err
	}
	if n == 0 {
		n = len(base)
	} else if len(base) < n {
		return fmt.Errorf("vector: %s has %d vectors, fewer than n=%d", datasets.BaseFile, len(base), n)
	}
	queries, err := readFile(filepath.Join(dir, datasets.QueryFile), 0, datasets.ReadFvecs)
	if err != nil {
		return err
	}
	truth, err := readFile(filepath.Join(dir, datasets.TruthName(n, truthDepth)), 0, datasets.ReadIvecs)
	if err != nil {
		return err
	}
	o.Base, o.Queries, o.Truth = base, queries, truth
	return nil
}

// readFile reads up to limit records from the file at path with read.
func readFile[T any](path string, limit int, read func(io.Reader, int) ([]T, error)) ([]T, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	v, err := read(f, limit)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return v, nil
}
