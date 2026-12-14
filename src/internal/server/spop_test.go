// Tests for SPOP's choice of members and for what it replicates.
package server_test

import (
	"errors"
	"io"
	"math"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// spopSession starts a server and returns a function that runs a command on
// it and returns the reply's elements (the reply itself when it is not an
// array).
func spopSession(t *testing.T) func(args ...string) []string {
	t.Helper()
	s, _ := testutil.StartServer(t, nil)
	ss := s.NewSession()
	t.Cleanup(ss.Close)
	return func(args ...string) []string { return execElems(t, ss, args...) }
}

func execElems(t *testing.T, ss *server.Session, args ...string) []string {
	t.Helper()
	v, err := ss.Exec(args...)
	if err != nil || v.Type == '-' {
		t.Fatalf("%v: %v %s", args, err, v.Str)
	}
	if v.Type != '*' && v.Type != '~' {
		if v.Type == ':' {
			return []string{strconv.FormatInt(v.Int, 10)}
		}
		return []string{string(v.Str)}
	}
	out := make([]string, len(v.Elems))
	for i, e := range v.Elems {
		out[i] = string(e.Str)
	}
	return out
}

// TestSPop_Uniform pops one member and puts it back many times over: each
// member of the set must be chosen about equally often.
func TestSPop_Uniform(t *testing.T) {
	do := spopSession(t)
	const n, draws = 200, 40000
	for i := range n {
		do("SADD", "s", strconv.Itoa(i))
	}
	counts := map[string]int{}
	for range draws {
		m := do("SPOP", "s")[0]
		counts[m]++
		do("SADD", "s", m)
	}
	expected := float64(draws) / n
	chi := 0.0
	for i := range n {
		d := float64(counts[strconv.Itoa(i)]) - expected
		chi += d * d / expected
	}
	// Six standard deviations above the mean of a fair draw.
	if limit := (n - 1) + 6*math.Sqrt(2*(n-1)); chi > limit {
		t.Errorf("chi-square %.0f over %d members, want at most %.0f", chi, n, limit)
	}
}

// TestSPop_Pipelined pops a set empty with one pipeline, which batches the
// pops: each member must come back once, then nils, and replaying the
// append-only file must leave the set as popping left it.
func TestSPop_Pipelined(t *testing.T) {
	var batched atomic.Int64
	server.SetBatchHook(func(n int) { batched.Add(int64(n)) })
	t.Cleanup(func() { server.SetBatchHook(nil) })
	dir := t.TempDir()
	opts := testutil.Options{Mutate: func(cfg *config.Config) {
		cfg.Dir = dir
		cfg.AppendOnly.Store(true)
	}}
	s, addr := testutil.StartServerOpts(t, opts)
	c := testutil.MustDial(t, addr)
	add := []string{"SADD", "k"}
	want := map[string]bool{}
	for i := range 100 {
		add = append(add, strconv.Itoa(i))
		want[strconv.Quote(strconv.Itoa(i))] = true
	}
	c.DoS(add...)
	pops := func(n int) []string {
		cmds := make([][]string, n)
		for i := range cmds {
			cmds[i] = []string{"SPOP", "k"}
		}
		return batchPipeline(t, c, cmds)
	}
	check := func(replies []string) {
		t.Helper()
		for _, r := range replies {
			if !want[r] {
				t.Fatalf("SPOP replied %s, which is not a member left to pop", r)
			}
			delete(want, r)
		}
	}
	check(pops(60))
	if batched.Load() < 30 {
		t.Errorf("only %d of 60 pipelined SPOPs were batched", batched.Load())
	}
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, addr = testutil.StartServerOpts(t, opts)
	c = testutil.MustDial(t, addr)
	if got := c.DoS("SCARD", "k"); got != ":40" {
		t.Fatalf("SCARD after replay = %s, want :40", got)
	}
	// Exactly the members not popped yet, or check fails.
	check(pops(40))
	for _, r := range pops(5) {
		if r != "(nil)" {
			t.Errorf("SPOP of the emptied set replied %s", r)
		}
	}
}

// TestSPop_StopsAtOutputLimit is TestPipelineBatch_StopsAtOutputLimit for
// SPOP: once the client is over its output limit, no further member may be
// taken out for it.
func TestSPop_StopsAtOutputLimit(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	for i := range 6 {
		c.DoS("SADD", "k", strconv.Itoa(i)+strings.Repeat("x", 100<<10))
	}
	c.DoS("CONFIG", "SET", "client-output-buffer-limit", "normal 64kb 0 0")
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, strings.Repeat("*2\r\n$4\r\nSPOP\r\n$1\r\nk\r\n", 6)); err != nil {
		t.Fatal(err)
	}
	// Reading ends when the server closes the connection.
	if _, err := io.Copy(io.Discard, conn); errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("the server did not close the connection")
	}
	if got := c.DoS("SCARD", "k"); got != ":5" {
		t.Errorf("SCARD = %s, want :5", got)
	}
}

// TestSPop_MemoryUsage checks that what popping makes a set allocate reaches
// the key's accounted memory, which maxmemory goes by.
func TestSPop_MemoryUsage(t *testing.T) {
	do := spopSession(t)
	add := []string{"SADD", "s"}
	for i := range 1000 {
		add = append(add, strconv.Itoa(i))
	}
	do(add...)
	usage := func() int {
		n, err := strconv.Atoi(do("MEMORY", "USAGE", "s")[0])
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := usage()
	do("SADD", "s", do("SPOP", "s")[0])
	// A string header, 16 bytes, for each of the 1000 members.
	if grew := usage() - before; grew < 16000 {
		t.Errorf("MEMORY USAGE grew by %d after a pop, want at least 16000", grew)
	}
}

// TestSPop_Count checks SPOP with a count against sets changed in between.
func TestSPop_Count(t *testing.T) {
	do := spopSession(t)
	var all []string
	for i := range 500 {
		all = append(all, strconv.Itoa(i))
	}
	do(append([]string{"SADD", "s"}, all...)...)
	var got []string
	got = append(got, do("SPOP", "s", "100")...)
	got = append(got, do("SPOP", "s")...)
	// Remove and restore some of what is left.
	left := do("SMEMBERS", "s")
	do("SREM", "s", left[0], left[1], left[2])
	do("SADD", "s", left[1])
	got = append(got, left[0], left[2])
	got = append(got, do("SPOP", "s", "397")...)
	if card := do("EXISTS", "s")[0]; card != "0" {
		t.Errorf("EXISTS after popping everything got %s, want 0", card)
	}
	slices.Sort(got)
	slices.Sort(all)
	if !slices.Equal(got, all) {
		t.Errorf("popped and removed members: got %d, want each of the %d once", len(got), len(all))
	}
}
