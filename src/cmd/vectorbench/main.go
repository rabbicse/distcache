// Command vectorbench measures vector-set ingest, search throughput, search
// latency and recall@k on a running server that has the V* commands
// (DistCache or Redis 8.4), so the two can be compared honestly: both get
// the same VADD options and the same query-time EF, and recall is printed
// next to every speed figure.
//
// Data comes from fvecs/ivecs files (-train, -test, -gt; ann-benchmarks
// glove-100-angular, sift-128-euclidean) or, without files, from seeded
// random vectors around cluster centres. Element names are the decimal
// vector ids, so VSIM replies map back to the data. Recall is measured
// against exact cosine neighbours: from -gt when it is valid for the run,
// otherwise computed here by brute force on all CPUs.
//
// Searches run for -duration, or exactly -searches operations, at each
// client count in -clients; -keys spreads the data over several vector
// sets (tenants), -filter-attrs/-filter run filtered searches, and
// -mixed-writes turns a share of the operations into VADDs.
package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// config is the parsed command line.
type config struct {
	addr, user, password string

	train, test, gt, gtMetric, name string
	n, dim, queries                 int
	seed                            uint64

	quant                 string
	m, efConstruction, ef int
	count                 int
	cas                   bool
	filterAttrs           bool
	filter                string
	filterEF              int
	truth                 bool // VSIM ... TRUTH: exact search, answered by the GPU helper when one is connected

	keys, mixedWrites int
	loaders, pipeline int
	clients           []int
	duration          time.Duration
	searches          int
	csvPath, jsonPath string
	cleanup           bool
	prefix            string
}

// parseFlags reads the command line into a config and checks it.
func parseFlags() config {
	var c config
	var clients string
	flag.StringVar(&c.addr, "addr", "127.0.0.1:7390", "server address")
	flag.StringVar(&c.user, "user", "", "ACL user for AUTH (with -a)")
	flag.StringVar(&c.password, "a", "", "password for AUTH")
	flag.StringVar(&c.train, "train", "", "train vectors (.fvecs); random vectors when empty")
	flag.StringVar(&c.test, "test", "", "query vectors (.fvecs); needed with -train")
	flag.StringVar(&c.gt, "gt", "", "ground-truth neighbour ids (.ivecs) of -test against the whole -train file")
	flag.StringVar(&c.gtMetric, "gt-metric", "", "metric -gt was computed with: cosine (or angular) or euclidean; empty means euclidean when a file or dataset name contains \"euclidean\", else cosine. Only cosine ground truth is used")
	flag.StringVar(&c.name, "dataset", "", "dataset name for the output (default: the -train file name, or random)")
	flag.IntVar(&c.n, "n", 100000, "vectors to load (with -train, 0 loads the whole file)")
	flag.IntVar(&c.dim, "dim", 384, "dimensions of random vectors")
	flag.IntVar(&c.queries, "queries", 1000, "query vectors used for recall and searches")
	flag.Uint64Var(&c.seed, "seed", 1, "random seed")
	flag.StringVar(&c.quant, "quant", "q8", "VADD quantization: noquant, q8 or bin")
	flag.IntVar(&c.m, "m", 0, "VADD M (links per node); 0 sends none: server default")
	flag.IntVar(&c.efConstruction, "ef-construction", 0, "VADD EF (build exploration factor); 0 sends none: server default")
	flag.IntVar(&c.ef, "ef", 0, "VSIM EF (search exploration factor); 0 sends none: server default")
	flag.IntVar(&c.count, "count", 10, "neighbours per search (VSIM COUNT, the k of recall@k)")
	flag.BoolVar(&c.cas, "cas", true, "load with VADD ... CAS")
	flag.BoolVar(&c.filterAttrs, "filter-attrs", false, `set {"cat":id%10,"year":2000+id%25} on each element with VADD SETATTR`)
	flag.StringVar(&c.filter, "filter", "", "VSIM FILTER expression, e.g. '.cat == 3' (needs -filter-attrs)")
	flag.IntVar(&c.filterEF, "filter-ef", 0, "VSIM FILTER-EF; 0 sends none: server default")
	flag.BoolVar(&c.truth, "truth", false, "append TRUTH to every VSIM: exact brute-force search (GPU helper when connected)")
	flag.IntVar(&c.keys, "keys", 1, "vector-set keys (tenants); id i goes to key i % keys")
	flag.IntVar(&c.mixedWrites, "mixed-writes", 0, "percentage (0-99) of timed operations that VADD a new vector")
	flag.IntVar(&c.loaders, "loaders", 8, "connections used to load")
	flag.IntVar(&c.pipeline, "pipeline", 16, "VADDs in flight per loading connection")
	flag.StringVar(&clients, "clients", "1,8,50", "client counts to search with")
	flag.DurationVar(&c.duration, "duration", 10*time.Second, "length of each search run (ignored with -searches)")
	flag.IntVar(&c.searches, "searches", 0, "run exactly this many operations per client count instead of -duration")
	flag.StringVar(&c.csvPath, "csv", "", "append one line per run to this CSV file")
	flag.StringVar(&c.jsonPath, "json", "", "append one JSON object per run to this file")
	flag.BoolVar(&c.cleanup, "cleanup", true, "DEL the keys at the end")
	flag.StringVar(&c.prefix, "prefix", "vb:", "key prefix; keys are prefix0, prefix1, ...")
	flag.Parse()

	var err error
	if c.clients, err = parseClients(clients); err != nil {
		log.Fatal(err)
	}
	if c.name == "" {
		c.name = "random"
		if c.train != "" {
			c.name = strings.TrimSuffix(filepath.Base(c.train), filepath.Ext(c.train))
		}
	}
	if c.gtMetric == "" {
		c.gtMetric = "cosine"
		if strings.Contains(c.train+" "+c.gt+" "+c.name, "euclidean") {
			c.gtMetric = "euclidean"
		}
	}
	switch {
	case c.quant != "noquant" && c.quant != "q8" && c.quant != "bin":
		log.Fatalf("-quant %q: want noquant, q8 or bin", c.quant)
	case c.gtMetric != "cosine" && c.gtMetric != "angular" && c.gtMetric != "euclidean":
		log.Fatalf("-gt-metric %q: want cosine, angular or euclidean", c.gtMetric)
	case c.train != "" && c.test == "":
		log.Fatal("-train needs -test")
	case c.gt != "" && c.train == "":
		log.Fatal("-gt needs -train and -test")
	case c.filter != "" && !c.filterAttrs:
		log.Fatal("-filter needs -filter-attrs")
	case c.n < 0, c.n == 0 && c.train == "", c.dim < 1, c.queries < 1, c.count < 1:
		log.Fatal("-n, -dim, -queries and -count must be positive")
	case c.keys < 1, c.loaders < 1, c.pipeline < 1:
		log.Fatal("-keys, -loaders and -pipeline must be positive")
	case c.mixedWrites < 0, c.mixedWrites > 99:
		log.Fatal("-mixed-writes must be 0 to 99")
	case c.m < 0, c.efConstruction < 0, c.ef < 0, c.filterEF < 0, c.searches < 0:
		log.Fatal("-m, -ef-construction, -ef, -filter-ef and -searches must not be negative")
	}
	return c
}

// gtChoice decides whether the -gt file can score this run. It is only
// valid for cosine (angular) data, one key, no filter, and the whole train
// file loaded; otherwise the tool computes exact cosine neighbours itself
// and reason says why.
func gtChoice(c config, loaded, total int) (useFile bool, reason string) {
	switch {
	case c.gt == "":
		return false, "no -gt file"
	case c.gtMetric == "euclidean":
		return false, "-gt is euclidean and VSIM ranks by cosine"
	case c.keys > 1:
		return false, "-keys splits the data"
	case c.filter != "":
		return false, "-filter restricts the candidates"
	case loaded != total:
		return false, fmt.Sprintf("-n loads %d of the file's %d vectors", loaded, total)
	}
	return true, ""
}

// computedTruth names ground truth the tool computes itself.
const computedTruth = "exact cosine, computed by vectorbench"

// loadDataset reads or generates the vectors, and the -gt rows when they
// are valid for the run, and returns the ground-truth description.
func loadDataset(c config) (*dataset, string) {
	if c.train == "" {
		r := rand.New(rand.NewPCG(c.seed, c.seed))
		centres := newCentres(r, 200, c.dim)
		return &dataset{
			name: c.name, dim: c.dim, n: c.n, total: c.n,
			base:    randomVectors(r, centres, c.n),
			queries: randomVectors(r, centres, c.queries),
			centres: centres,
		}, computedTruth
	}
	limit := c.n
	if c.mixedWrites > 0 {
		limit = 0 // keep the rest of the file for the new vectors
	}
	tr, err := readFvecs(c.train, limit)
	if err != nil {
		log.Fatal(err)
	}
	stored := len(tr.data) / tr.dim
	n := c.n
	if n == 0 || n > stored {
		if n > stored {
			fmt.Printf("note      -n %d is more than the %d vectors in %s; loading %d\n", n, stored, c.train, stored)
		}
		n = stored
	}
	te, err := readFvecs(c.test, c.queries)
	if err != nil {
		log.Fatal(err)
	}
	if te.dim != tr.dim {
		log.Fatalf("%s has %d dimensions, %s has %d", c.test, te.dim, c.train, tr.dim)
	}
	ds := &dataset{name: c.name, dim: tr.dim, n: n, total: tr.total, base: tr.data, queries: te.data}
	useFile, reason := gtChoice(c, n, tr.total)
	if !useFile {
		if c.gt != "" {
			fmt.Printf("note      -gt not used: %s\n", reason)
		}
		return ds, computedTruth
	}
	gt, err := readIvecs(c.gt, ds.numQueries())
	if err != nil {
		log.Fatal(err)
	}
	if rows := len(gt.data) / gt.dim; rows < ds.numQueries() {
		log.Fatalf("%s has %d rows for %d queries", c.gt, rows, ds.numQueries())
	}
	if gt.dim < c.count {
		log.Fatalf("%s has %d neighbours per query, -count is %d", c.gt, gt.dim, c.count)
	}
	ds.gt = make([][]int32, ds.numQueries())
	for i := range ds.gt {
		ds.gt[i] = gt.data[i*gt.dim : (i+1)*gt.dim]
	}
	return ds, "file " + filepath.Base(c.gt)
}

// infoField returns one field of an INFO section.
func infoField(cn *conn, section, field string) string {
	r := cn.do(words("INFO", section)...)
	if len(r) == 0 {
		return ""
	}
	return parseInfo(r[0])[field]
}

// usedMemory returns the server's used_memory in bytes.
func usedMemory(cn *conn) int64 {
	v, err := strconv.ParseInt(infoField(cn, "memory", "used_memory"), 10, 64)
	if err != nil {
		log.Fatalf("INFO memory: used_memory: %v", err)
	}
	return v
}

// delKeys deletes every key the benchmark uses.
func (b *bench) delKeys(cn *conn) {
	for t := range b.cfg.keys {
		cn.do(words("DEL", b.key(t))...)
	}
}

// groundTruth returns the exact neighbours of every query: the -gt rows, or
// a brute-force cosine top -count over the query's tenant, after the filter.
func (b *bench) groundTruth() [][]int {
	ds, c := b.ds, b.cfg
	if ds.gt != nil {
		return gtToInts(ds.gt)
	}
	var keep func(int) bool
	if b.filter != nil {
		keep = func(i int) bool { return matches(b.filter, attrs(i)) }
	}
	members := make([][]int, c.keys)
	for t := range members {
		members[t] = tenantMembers(ds.n, c.keys, t, keep)
	}
	return exactNeighbours(ds, c.count, func(q int) []int { return members[tenantOf(q, c.keys)] })
}

// printHeader prints the run's settings, so a recording shows which server
// ran with which options.
func printHeader(c config, ds *dataset, server string) {
	fmt.Printf("server    %s at %s\n", server, c.addr)
	fmt.Printf("dataset   %s: %d of %d vectors x %d dims, %d queries, keys=%d\n",
		ds.name, ds.n, ds.total, ds.dim, ds.numQueries(), c.keys)
	cas := ""
	if c.cas {
		cas = " CAS"
	}
	attrs := ""
	if c.filterAttrs {
		attrs = " SETATTR"
	}
	fmt.Printf("vadd      %s M=%s EF=%s%s%s, loaders=%d pipeline=%d\n",
		quantToken(c.quant), optInt(c.m), optInt(c.efConstruction), cas, attrs, c.loaders, c.pipeline)
	vsim := fmt.Sprintf("COUNT %d EF=%s", c.count, optInt(c.ef))
	if c.filter != "" {
		vsim += fmt.Sprintf(" FILTER %q FILTER-EF=%s", c.filter, optInt(c.filterEF))
	}
	if c.truth {
		vsim += " TRUTH"
	}
	fmt.Printf("vsim      %s\n", vsim)
	if c.gtMetric == "euclidean" {
		fmt.Printf("note      %s is a euclidean dataset; VSIM ranks by cosine similarity, so recall is against exact cosine neighbours\n", ds.name)
	}
}

func main() {
	c := parseFlags()
	ds, gtSource := loadDataset(c)
	b := &bench{cfg: c, ds: ds}
	if c.filter != "" {
		var err error
		if b.filter, err = parseFilter(c.filter); err != nil {
			log.Fatalf("-filter %q: %v; vectorbench must evaluate it to compute filtered recall", c.filter, err)
		}
		for _, f := range filterFields(b.filter) {
			if _, ok := attrs(0)[f]; !ok {
				log.Fatalf("-filter %q reads .%s, which -filter-attrs does not set (only .cat and .year)", c.filter, f)
			}
		}
	}

	cn := dial(c.addr, c.user, c.password)
	defer cn.close()
	server := serverVersion(parseInfo(strings.Join(cn.do(words("INFO", "server")...), "")))
	printHeader(c, ds, server)

	// Ground truth first, so the brute force does not compete with the server.
	t0 := time.Now()
	truth := b.groundTruth()
	fmt.Printf("truth     %s (%.1fs)\n", gtSource, time.Since(t0).Seconds())

	b.delKeys(cn)
	memBefore := usedMemory(cn)
	took := b.load()
	memAfter := usedMemory(cn)
	var card int
	for t := range c.keys {
		r := cn.do(words("VCARD", b.key(t))...)
		v, err := strconv.Atoi(strings.Join(r, ""))
		if err != nil {
			log.Fatalf("VCARD %s: %v", b.key(t), err)
		}
		card += v
	}
	if card != ds.n {
		log.Fatalf("VCARD total %d, want %d", card, ds.n)
	}
	bytesPer := float64(memAfter-memBefore) / float64(ds.n)
	fmt.Printf("ingest    %d vectors in %.2fs (%.0f vectors/s)\n", ds.n, took.Seconds(), float64(ds.n)/took.Seconds())
	fmt.Printf("memory    used_memory %.1f MB after load, %.0f bytes per vector\n", float64(memAfter)/(1<<20), bytesPer)

	recall := b.measureRecall(truth)
	fmt.Printf("recall    %s at %d over %d queries\n", fmtFloat(recall, 4), c.count, ds.numQueries())

	if c.searches > 0 {
		fmt.Printf("searches  %d operations per client count\n", c.searches)
	} else {
		fmt.Printf("searches  %s per client count\n", c.duration)
	}
	mixed := c.mixedWrites > 0
	if mixed {
		fmt.Printf("mixed     %d%% of operations are VADDs of new vectors\n", c.mixedWrites)
	}
	b.next.Store(int64(ds.n))
	printRunHeader(os.Stdout, mixed)
	var rows []runResult
	for _, clients := range c.clients {
		st := b.run(clients)
		r := runResult{
			Server: server, Dataset: ds.name, N: ds.n, Dim: ds.dim, Quant: c.quant,
			M: c.m, EFConstruction: c.efConstruction, EF: c.ef, Count: c.count,
			Keys: c.keys, Filter: c.filter, Truth: c.truth, MixedWritesPct: c.mixedWrites,
			Clients: clients, Searches: len(st.searchLat), Writes: len(st.writeLat),
			WallS: st.wall.Seconds(), SearchesPerS: float64(len(st.searchLat)) / st.wall.Seconds(),
			P50Ms: ms(percentile(st.searchLat, 0.50)), P99Ms: ms(percentile(st.searchLat, 0.99)),
			Recall: recall, GroundTruth: gtSource, IngestS: took.Seconds(), BytesPerVector: bytesPer,
		}
		printRun(os.Stdout, r, mixed, percentile(st.writeLat, 0.99))
		rows = append(rows, r)
	}

	if c.csvPath != "" {
		err := appendFile(c.csvPath, func(w io.Writer, empty bool) error { return writeCSV(w, rows, empty) })
		if err != nil {
			log.Fatalf("-csv: %v", err)
		}
	}
	if c.jsonPath != "" {
		err := appendFile(c.jsonPath, func(w io.Writer, _ bool) error { return writeJSONLines(w, rows) })
		if err != nil {
			log.Fatalf("-json: %v", err)
		}
	}
	if c.cleanup {
		b.delKeys(cn)
	}
}
