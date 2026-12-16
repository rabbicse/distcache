// Command gateway-bench measures request latency and throughput of a
// running distcache-gateway over one HTTP version (h1, h2 or h3), for the
// network-emulation benchmark in scripts/gateway-netem.sh.
//
//	gateway-bench -url https://gateway:8443 -token $TOKEN -proto h2 -c 16 -d 20s -op mixed -insecure
//	gateway-bench ... -op batch -batch 20     # POST /v1/batch of 20 ops each; rps counts batches
//
// It prints one line of text, or of JSON with -json: requests, errors,
// requests per second and latency percentiles in milliseconds.
//
//	gateway-bench -url ... -wait 30s          # wait until /healthz answers 200
//	gateway-bench -summarize results.jsonl    # Markdown table of -json lines ("-" for stdin)
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/transport"
)

// result is one run's summary.
type result struct {
	Label    string  `json:"label,omitempty"`
	Proto    string  `json:"proto"`
	Op       string  `json:"op"`
	Clients  int     `json:"clients"`
	Seconds  float64 `json:"seconds"`
	Requests int64   `json:"requests"`
	Errors   int64   `json:"errors"`
	RPS      float64 `json:"rps"`
	P50      float64 `json:"p50_ms"`
	P90      float64 `json:"p90_ms"`
	P99      float64 `json:"p99_ms"`
	Max      float64 `json:"max_ms"`
	// OpsPerRequest is the batch size with -op batch; Requests and RPS
	// count batches.
	OpsPerRequest int `json:"ops_per_request,omitempty"`
	// SeenProto is the protocol of the last response, to confirm the
	// client really used the one asked for.
	SeenProto string `json:"seen_proto"`
}

func main() {
	url := flag.String("url", "https://127.0.0.1:8443", "gateway base URL")
	token := flag.String("token", os.Getenv("GATEWAY_TOKEN"), "bearer token (default $GATEWAY_TOKEN)")
	proto := flag.String("proto", "h2", "h1, h2 or h3")
	clients := flag.Int("c", 16, "concurrent clients")
	dur := flag.Duration("d", 20*time.Second, "duration")
	op := flag.String("op", "get", "get, put, mixed (80% get) or batch (POST /v1/batch of -batch ops, 80% get)")
	batchOps := flag.Int("batch", 10, "operations per request with -op batch; each takes one token of the rate limit")
	keys := flag.Int("keys", 1000, "distinct keys")
	size := flag.Int("value-size", 100, "value size in bytes")
	insecure := flag.Bool("insecure", false, "skip certificate verification (dev certificate)")
	caFile := flag.String("cacert", "", "PEM file of a certificate to trust")
	label := flag.String("label", "", "label copied into the output, e.g. the network condition")
	asJSON := flag.Bool("json", false, "print JSON")
	wait := flag.Duration("wait", 0, "only wait up to this long for /healthz to answer 200, then exit")
	summarize := flag.String("summarize", "", "print a Markdown table of the -json lines in this file (- for stdin) and exit")
	flag.Parse()
	if *summarize != "" {
		if err := summarizeFile(*summarize, os.Stdout); err != nil {
			fatal(err.Error())
		}
		return
	}
	tlsConf := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: *insecure} //nolint:gosec // opt-in, for dev certificates
	if *caFile != "" {
		pem, err := os.ReadFile(*caFile)
		if err != nil {
			fatal(err.Error())
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			fatal("no certificate in " + *caFile)
		}
		tlsConf.RootCAs = pool
	}
	client, err := transport.NewClient(*proto, tlsConf, 10*time.Second)
	if err != nil {
		fatal(err.Error())
	}
	if t, ok := client.Transport.(*http.Transport); ok && *proto == "h1" {
		t.MaxConnsPerHost = *clients
	}
	if *wait > 0 {
		if err := waitHealthy(client, *url, *wait); err != nil {
			fatal(err.Error())
		}
		return
	}
	if *token == "" {
		fatal("a token is required (-token or GATEWAY_TOKEN)")
	}
	value := bytes.Repeat([]byte("x"), *size)

	if *op == "batch" && *batchOps < 1 {
		fatal("-batch must be at least 1")
	}
	b := &bench{client: client, url: *url, token: *token, value: value, keys: *keys, batch: *batchOps}
	if *op != "put" {
		if err := b.prefill(); err != nil {
			fatal("prefill: " + err.Error())
		}
	}
	res := b.run(*op, *clients, *dur)
	res.Label, res.Proto = *label, *proto
	if *op == "batch" {
		res.OpsPerRequest = *batchOps
	}
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(res) // stdout write errors: nothing to do
		return
	}
	fmt.Printf("%-6s %-5s %-6s c=%-3d req=%-8d err=%-5d rps=%-9.1f p50=%-8.2f p90=%-8.2f p99=%-8.2f max=%-8.2f (%s)\n",
		res.Label, res.Proto, res.Op, res.Clients, res.Requests, res.Errors, res.RPS, res.P50, res.P90, res.P99, res.Max, res.SeenProto)
}

func fatal(msg string) {
	fmt.Fprintln(os.Stderr, "gateway-bench:", msg)
	os.Exit(2)
}

type bench struct {
	client *http.Client
	url    string
	token  string
	value  []byte
	keys   int
	batch  int
	seen   atomic.Value
}

// request sends one request and drains the body; ok means 2xx or 404.
func (b *bench) request(ctx context.Context, method, path string, body []byte) bool {
	return b.requestAs(ctx, method, path, "", body)
}

// requestAs is request with a Content-Type for the body.
func (b *bench) requestAs(ctx context.Context, method, path, ctype string, body []byte) bool {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, b.url+path, rd)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+b.token)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	res, err := b.client.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, res.Body) // drain for connection reuse
	_ = res.Body.Close()
	b.seen.Store(res.Proto)
	return res.StatusCode/100 == 2 || res.StatusCode == http.StatusNotFound
}

// prefill writes every key once so reads hit.
func (b *bench) prefill() error {
	ctx := context.Background()
	var wg sync.WaitGroup
	var failed atomic.Int64
	sem := make(chan struct{}, 16)
	for i := range b.keys {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			if !b.request(ctx, http.MethodPut, "/v1/kv/bench:"+strconv.Itoa(i), b.value) {
				failed.Add(1)
			}
		})
	}
	wg.Wait()
	if n := failed.Load(); n > 0 {
		return fmt.Errorf("%d of %d writes failed (token without write access, or gateway down?)", n, b.keys)
	}
	return nil
}

// run drives the load and summarizes it.
func (b *bench) run(op string, clients int, dur time.Duration) result {
	ctx, cancel := context.WithTimeout(context.Background(), dur)
	defer cancel()
	lat := make([][]time.Duration, clients)
	var errs atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	for c := range clients {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(c), uint64(time.Now().UnixNano())))
			for ctx.Err() == nil {
				key := "/v1/kv/bench:" + strconv.Itoa(rng.IntN(b.keys))
				write := op == "put" || (op == "mixed" && rng.IntN(10) < 2)
				var body []byte
				if op == "batch" {
					body = b.batchBody(rng)
				}
				t0 := time.Now()
				var ok bool
				if op == "batch" {
					ok = b.requestAs(ctx, http.MethodPost, "/v1/batch", "application/json", body)
				} else if write {
					ok = b.request(ctx, http.MethodPut, key, b.value)
				} else {
					ok = b.request(ctx, http.MethodGet, key, nil)
				}
				if ctx.Err() != nil {
					break // cut off by the end of the run: not counted
				}
				if !ok {
					errs.Add(1)
					continue
				}
				lat[c] = append(lat[c], time.Since(t0))
			}
		})
	}
	wg.Wait()
	elapsed := time.Since(start).Seconds()
	var all []time.Duration
	for _, l := range lat {
		all = append(all, l...)
	}
	slices.Sort(all)
	pct := func(p float64) float64 {
		if len(all) == 0 {
			return 0
		}
		i := min(len(all)-1, int(p*float64(len(all))))
		return float64(all[i].Microseconds()) / 1000
	}
	seen, _ := b.seen.Load().(string)
	return result{
		Op: op, Clients: clients, Seconds: elapsed,
		Requests: int64(len(all)), Errors: errs.Load(), RPS: float64(len(all)) / elapsed,
		P50: pct(0.50), P90: pct(0.90), P99: pct(0.99), Max: pct(1),
		SeenProto: seen,
	}
}

// batchBody builds a JSON batch of b.batch ops on random keys: 80% get,
// 20% put. Built before the clock starts, so it is not measured.
func (b *bench) batchBody(rng *rand.Rand) []byte {
	buf := append(make([]byte, 0, 64+b.batch*(48+len(b.value))), `{"ops":[`...)
	for i := range b.batch {
		if i > 0 {
			buf = append(buf, ',')
		}
		key := strconv.Itoa(rng.IntN(b.keys))
		if rng.IntN(10) < 2 {
			buf = append(buf, `{"op":"put","key":"bench:`+key+`","value":"`...)
			buf = append(buf, b.value...) // "x" repeated: no escaping needed
			buf = append(buf, `"}`...)
		} else {
			buf = append(buf, `{"op":"get","key":"bench:`+key+`"}`...)
		}
	}
	return append(buf, "]}"...)
}

// waitHealthy polls /healthz until it answers 200 or timeout passes.
func waitHealthy(c *http.Client, url string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		res, err := c.Get(url + "/healthz")
		if err == nil {
			_, _ = io.Copy(io.Discard, res.Body) // drain
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return nil
			}
			err = fmt.Errorf("/healthz answered %d", res.StatusCode)
		}
		last = err
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("gateway not healthy after %v: %v", timeout, last)
}

// summarizeFile prints a Markdown table of results read as JSON lines:
// one row per label and protocol, with the median of each column over the
// repetitions, in the order rows first appear.
func summarizeFile(path string, w io.Writer) error {
	var r io.Reader = os.Stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		r = f
	}
	type key struct{ label, proto string }
	groups := map[key][]result{}
	var order []key
	dec := json.NewDecoder(r)
	for dec.More() {
		var res result
		if err := dec.Decode(&res); err != nil {
			return err
		}
		k := key{res.Label, res.Proto}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], res)
	}
	median := func(rs []result, f func(result) float64) float64 {
		v := make([]float64, len(rs))
		for i, r := range rs {
			v[i] = f(r)
		}
		slices.Sort(v)
		return v[len(v)/2]
	}
	fmt.Fprintln(w, "| Network (RTT / loss) | Protocol | Runs | Requests/s | p50 ms | p90 ms | p99 ms | Errors |")
	fmt.Fprintln(w, "|---|---|---:|---:|---:|---:|---:|---:|")
	for _, k := range order {
		rs := groups[k]
		fmt.Fprintf(w, "| %s | %s | %d | %.0f | %.2f | %.2f | %.2f | %.0f |\n", k.label, k.proto, len(rs),
			median(rs, func(r result) float64 { return r.RPS }),
			median(rs, func(r result) float64 { return r.P50 }),
			median(rs, func(r result) float64 { return r.P90 }),
			median(rs, func(r result) float64 { return r.P99 }),
			median(rs, func(r result) float64 { return float64(r.Errors) }))
	}
	return nil
}
