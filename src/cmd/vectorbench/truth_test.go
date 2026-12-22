// Test for vectorbench's -truth flag: every VSIM carries TRUTH, and the
// exact search it selects scores recall 1.000.

package main

import (
	"bytes"
	"io"
	"net"
	"sync/atomic"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// truthProxy forwards connections to target and counts the client-to-server
// reads that contain the token TRUTH, so a test can see what was sent.
func truthProxy(t *testing.T, target string) (addr string, seen *atomic.Int64) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	seen = new(atomic.Int64)
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", target)
			if err != nil {
				_ = in.Close()
				continue
			}
			go func() {
				defer func() { _ = in.Close(); _ = out.Close() }()
				buf := make([]byte, 64<<10)
				for {
					n, err := in.Read(buf)
					if n > 0 {
						seen.Add(int64(bytes.Count(buf[:n], []byte("TRUTH"))))
						if _, werr := out.Write(buf[:n]); werr != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			}()
			go func() { _, _ = io.Copy(in, out); _ = in.Close() }()
		}
	}()
	return ln.Addr().String(), seen
}

func TestTruthFlagSendsTruth(t *testing.T) {
	_, target := testutil.StartServer(t, nil)
	addr, seen := truthProxy(t, target)
	c := config{
		addr: addr, prefix: "vbt:", n: 2000, dim: 32, queries: 50, seed: 1,
		quant: "noquant", count: 10, keys: 1, loaders: 2, pipeline: 16,
		gtMetric: "cosine", truth: true,
	}
	b := &bench{cfg: c}
	b.ds, _ = loadDataset(c)
	truth := b.groundTruth()
	b.load()
	got := b.measureRecall(truth)
	if got != 1 {
		t.Fatalf("recall@10 with -truth = %v, want 1.000", got)
	}
	if n := seen.Load(); n < int64(c.queries) {
		t.Fatalf("server saw TRUTH %d times for %d searches", n, c.queries)
	}
}

func TestVsimArgsTruth(t *testing.T) {
	b := &bench{cfg: config{prefix: "vb:", keys: 1, count: 5, truth: true}}
	got := strs(b.vsimArgs(0, []float32{1}, nil))
	if got[len(got)-1] != "TRUTH" {
		t.Fatalf("-truth: %q does not end in TRUTH", got)
	}
	b.cfg.truth = false
	for _, a := range strs(b.vsimArgs(0, []float32{1}, nil)) {
		if a == "TRUTH" {
			t.Fatal("TRUTH sent without -truth")
		}
	}
}
