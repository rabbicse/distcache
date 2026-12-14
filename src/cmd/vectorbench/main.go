// Command vectorbench measures vector set loading, search throughput, search
// latency and recall on a running server that has the V* commands (DistCache
// or Redis 8).
//
// It loads -n vectors of -dim dimensions, drawn around random cluster centres
// as real embeddings are, then runs VSIM for -duration at each client count in
// -clients. Recall is the share of the true nearest neighbours (VSIM TRUTH)
// that the ordinary search returns. The same -seed gives the same data, so two
// servers can be compared.
package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand/v2"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const key = "vectorbench"

// conn is a minimal RESP2 client connection.
type conn struct {
	c net.Conn
	r *bufio.Reader
	w *bufio.Writer
}

func dial(addr string) *conn {
	c, err := net.Dial("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	return &conn{c: c, r: bufio.NewReaderSize(c, 1<<16), w: bufio.NewWriterSize(c, 1<<16)}
}

// send buffers one command. Write errors stick in the bufio.Writer and
// surface from the Flush in do.
func (c *conn) send(args ...[]byte) {
	_, _ = fmt.Fprintf(c.w, "*%d\r\n", len(args))
	for _, a := range args {
		_, _ = fmt.Fprintf(c.w, "$%d\r\n", len(a))
		_, _ = c.w.Write(a)
		_, _ = c.w.WriteString("\r\n")
	}
}

// reply reads one reply and returns its strings, flattening arrays.
func (c *conn) reply() ([]string, error) {
	line, err := c.r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimSuffix(line, "\r\n")
	if line == "" {
		return nil, errors.New("empty reply line")
	}
	switch line[0] {
	case '+', ':':
		return []string{line[1:]}, nil
	case '-':
		return nil, errors.New(line[1:])
	case '$':
		n, err := strconv.Atoi(line[1:])
		if err != nil || n < 0 {
			return nil, err
		}
		b := make([]byte, n+2)
		if _, err := io.ReadFull(c.r, b); err != nil {
			return nil, err
		}
		return []string{string(b[:n])}, nil
	case '*':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, err
		}
		var out []string
		for range n {
			s, err := c.reply()
			if err != nil {
				return nil, err
			}
			out = append(out, s...)
		}
		return out, nil
	}
	return nil, fmt.Errorf("unexpected reply %q", line)
}

func (c *conn) do(args ...[]byte) []string {
	c.send(args...)
	if err := c.w.Flush(); err != nil {
		log.Fatal(err)
	}
	r, err := c.reply()
	if err != nil {
		log.Fatal(err)
	}
	return r
}

func words(s ...string) [][]byte {
	out := make([][]byte, len(s))
	for i, w := range s {
		out[i] = []byte(w)
	}
	return out
}

// vectors returns n FP32 blobs, each a random centre plus noise.
func vectors(r *rand.Rand, centres [][]float64, n int) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		c := centres[r.IntN(len(centres))]
		b := make([]byte, 4*len(c))
		for j, x := range c {
			binary.LittleEndian.PutUint32(b[4*j:], math.Float32bits(float32(x+0.6*r.NormFloat64())))
		}
		out[i] = b
	}
	return out
}

// load adds the vectors over the given number of connections.
func load(addr string, data [][]byte, clients int) time.Duration {
	start := time.Now()
	var wg sync.WaitGroup
	for w := range clients {
		wg.Go(func() {
			c := dial(addr)
			defer func() { _ = c.c.Close() }()
			for i := w; i < len(data); i += clients {
				c.do([]byte("VADD"), []byte(key), []byte("FP32"), data[i], []byte("e"+strconv.Itoa(i)), []byte("CAS"))
			}
		})
	}
	wg.Wait()
	return time.Since(start)
}

func search(q []byte, count int, extra ...string) [][]byte {
	args := [][]byte{[]byte("VSIM"), []byte(key), []byte("FP32"), q, []byte("COUNT"), []byte(strconv.Itoa(count))}
	return append(args, words(extra...)...)
}

// recall is the mean share of the exact top count that VSIM finds.
func recall(addr string, queries [][]byte, count int) float64 {
	c := dial(addr)
	defer func() { _ = c.c.Close() }()
	var found, total int
	for _, q := range queries {
		exact := c.do(search(q, count, "TRUTH")...)
		got := c.do(search(q, count)...)
		for _, e := range exact {
			if slices.Contains(got, e) {
				found++
			}
		}
		total += len(exact)
	}
	return float64(found) / float64(total)
}

// run searches from the given number of clients and returns the rate and the
// median and 99th percentile latencies.
func run(addr string, queries [][]byte, count, clients int, d time.Duration) (float64, time.Duration, time.Duration) {
	var mu sync.Mutex
	var all []time.Duration
	var wg sync.WaitGroup
	start := time.Now()
	for w := range clients {
		wg.Go(func() {
			c := dial(addr)
			defer func() { _ = c.c.Close() }()
			var lat []time.Duration
			for i := w; time.Since(start) < d; i++ {
				t := time.Now()
				c.do(search(queries[i%len(queries)], count)...)
				lat = append(lat, time.Since(t))
			}
			mu.Lock()
			all = append(all, lat...)
			mu.Unlock()
		})
	}
	wg.Wait()
	elapsed := time.Since(start)
	slices.Sort(all)
	return float64(len(all)) / elapsed.Seconds(), all[len(all)/2], all[len(all)*99/100]
}

func main() {
	addr := flag.String("addr", "127.0.0.1:7390", "server address")
	n := flag.Int("n", 100000, "vectors to load")
	dim := flag.Int("dim", 384, "dimensions")
	count := flag.Int("count", 10, "neighbours per search")
	clientList := flag.String("clients", "1,8,50", "client counts to search with")
	loaders := flag.Int("loaders", 8, "connections used to load")
	d := flag.Duration("duration", 10*time.Second, "length of each search run")
	seed := flag.Uint64("seed", 1, "random seed")
	flag.Parse()

	r := rand.New(rand.NewPCG(*seed, *seed))
	centres := make([][]float64, 200)
	for i := range centres {
		centres[i] = make([]float64, *dim)
		for j := range centres[i] {
			centres[i][j] = r.NormFloat64()
		}
	}
	data := vectors(r, centres, *n)
	queries := vectors(r, centres, 1000)

	c := dial(*addr)
	c.do(words("DEL", key)...)
	took := load(*addr, data, *loaders)
	fmt.Printf("load     %d vectors x %d dims in %.1fs (%.0f/s)\n", *n, *dim, took.Seconds(), float64(*n)/took.Seconds())
	if card := c.do(words("VCARD", key)...); card[0] != strconv.Itoa(*n) {
		log.Fatalf("VCARD %s, want %d", card[0], *n)
	}
	fmt.Printf("recall   %.3f at top %d\n", recall(*addr, queries[:200], *count), *count)
	for _, s := range strings.Split(*clientList, ",") {
		clients, err := strconv.Atoi(s)
		if err != nil || clients < 1 {
			log.Fatalf("bad client count %q", s)
		}
		qps, p50, p99 := run(*addr, queries, *count, clients, *d)
		fmt.Printf("search   clients=%-3d %8.0f/s  p50 %6.2fms  p99 %6.2fms\n",
			clients, qps, p50.Seconds()*1000, p99.Seconds()*1000)
	}
}
