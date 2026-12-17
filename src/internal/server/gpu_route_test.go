// Tests of routing VSIM to the distcache-gpu helper (gpu_route.go) against
// the in-process fake helper (gpu_fake_test.go): a routed search is answered
// from the helper with the reply the CPU gives, and a helper that is slow,
// silent, gone or overtaken by a write leaves the search to the CPU without
// the client seeing it. FILTER and MULTI never reach the helper; a search
// without TRUTH reaches it only with vset-gpu auto (not the default) while
// the CPU is busy.

package server_test

import (
	"fmt"
	"math/rand"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/gpuproto"
	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// routeKey is the 800 element Q8 set every routing test searches. The sets
// are small (vset-gpu-min-size 500) and built with EF 16, so a test fills
// them in well under a second under -race: TRUTH searches scan every element
// whatever the graph, and the default build EF made each VADD cost about
// 1.5 ms there.
const routeKey = "rk"

// startRouteServer starts a fake helper and a server using it with
// vset-gpu-min-size 500 and the settings in extra (name, value pairs),
// fills routeKey with 800 elements (every third with attributes), makes
// its mirror current and returns the fake, the server and a client.
func startRouteServer(t *testing.T, extra ...string) (*server.FakeGPU, *server.Server, *testutil.Client) {
	t.Helper()
	f := server.StartFakeGPU(t)
	s, addr := testutil.StartServerOpts(t, testutil.Options{
		Mutate: func(c *config.Config) {
			set := append([]string{"vset-gpu-socket", f.Path, "vset-gpu-min-size", "500"}, extra...)
			for i := 0; i+1 < len(set); i += 2 {
				if err := c.Set(set[i], set[i+1], true); err != nil {
					t.Fatalf("%s: %v", set[i], err)
				}
			}
		},
	})
	gpuWaitFor(t, "connect", 3*time.Second, s.GPU().Connected)
	c := testutil.MustDial(t, addr)
	routeFill(t, c, rand.New(rand.NewSource(7)), routeKey, 800, nil)
	routeWarm(t, f, s, c, routeKey)
	return f, s, c
}

// routeFill adds n elements e0..e(n-1) to key, every third with an
// attribute, with pre (REDUCE dim, or a quantization after the element)
// placed as VADD takes it: "REDUCE" words before the vector, others after
// the element. Every VADD has EF 16 (see routeKey).
func routeFill(t *testing.T, c *testutil.Client, rng *rand.Rand, key string, n int, pre []string) {
	t.Helper()
	cmds := make([][]string, 0, n)
	for i := range n {
		cmd := []string{"VADD", key}
		var after []string
		if len(pre) > 0 && pre[0] == "REDUCE" {
			cmd = append(cmd, pre...)
		} else {
			after = pre
		}
		cmd = append(cmd, mirrorVec(rng)...)
		cmd = append(cmd, "e"+strconv.Itoa(i))
		cmd = append(cmd, after...)
		cmd = append(cmd, "EF", "16")
		if i%3 == 0 {
			cmd = append(cmd, "SETATTR", `{"n":`+strconv.Itoa(i)+`}`)
		}
		cmds = append(cmds, cmd)
	}
	mirrorPipeline(t, c, cmds)
}

// routeWarm makes the set at key mirrored and current: the first TRUTH
// search starts the mirror (and runs on the CPU), then it waits for the
// upload to finish.
func routeWarm(t *testing.T, f *server.FakeGPU, s *server.Server, c *testutil.Client, key string) {
	t.Helper()
	routeDo(t, c, routeQuery(key, 1, "COUNT", "3"))
	mirrorWaitEqual(t, f, s, key, 10*time.Second)
}

// routeQuery returns VSIM key VALUES ... TRUTH with the vector of seed and
// the options in opts.
func routeQuery(key string, seed int64, opts ...string) []string {
	cmd := append([]string{"VSIM", key}, mirrorVec(rand.New(rand.NewSource(seed)))...)
	cmd = append(cmd, "TRUTH")
	return append(cmd, opts...)
}

// routeDo runs cmd and returns its reply, failing on an I/O error or an
// error reply.
func routeDo(t *testing.T, c *testutil.Client, cmd []string) resp.Value {
	t.Helper()
	v, err := c.Do(cmd...)
	if err != nil {
		t.Fatalf("%v: %v", cmd[:2], err)
	}
	if v.Type == '-' {
		t.Fatalf("%v: %s", cmd[:2], v.Str)
	}
	return v
}

// routeCPUOff turns vset-gpu off and waits for the helper to be dropped, so
// what follows runs on the CPU.
func routeCPUOff(t *testing.T, s *server.Server, c *testutil.Client) {
	t.Helper()
	if got := c.DoS("CONFIG", "SET", "vset-gpu", "off"); got != "+OK" {
		t.Fatalf("CONFIG SET vset-gpu off: %s", got)
	}
	gpuWaitFor(t, "disconnect", 3*time.Second, func() bool { return !s.GPU().Connected() })
}

// routeSearches returns the Search frames the fake has received.
func routeSearches(f *server.FakeGPU) int { return f.Count(gpuproto.KindSearch) }

// routeSame fails unless the helper's reply got is byte for byte the CPU's
// reply want: the same results in the same order, equal distances included
// (both order ties by slot and keep the lowest slots at the COUNT cut).
func routeSame(t *testing.T, name string, got, want resp.Value) {
	t.Helper()
	if g, w := testutil.Render(got, false), testutil.Render(want, false); g != w {
		t.Fatalf("%s: helper reply differs from the CPU's\n got %s\nwant %s", name, g, w)
	}
}

// TestRouteTruthUsesHelper checks a TRUTH search of a mirrored set is
// answered by the helper: one Search frame, counted as routed, no fallback.
func TestRouteTruthUsesHelper(t *testing.T) {
	f, s, c := startRouteServer(t)
	before := routeSearches(f)
	v := routeDo(t, c, routeQuery(routeKey, 2, "COUNT", "10"))
	if len(v.Elems) != 10 {
		t.Fatalf("%d results, want 10", len(v.Elems))
	}
	if n := routeSearches(f) - before; n != 1 {
		t.Fatalf("%d searches reached the helper, want 1", n)
	}
	st := s.GPU().Stats()
	if st.RoutedTruth != 1 {
		t.Fatalf("routed truth %d, want 1", st.RoutedTruth)
	}
	for reason, n := range st.Fallback {
		if n != 0 {
			t.Fatalf("fallback %s counted %d", reason, n)
		}
	}
}

// TestRouteReplyIdenticalToCPU checks the helper's answers give byte for byte
// the CPU's reply (equal distances, ties as sets) with scores, attributes,
// both, COUNT 1, a COUNT past the set's size, EPSILON, ELE, a REDUCE set, Q8
// and NOQUANT.
func TestRouteReplyIdenticalToCPU(t *testing.T) {
	f, s, c := startRouteServer(t, "vset-gpu-max-count", "10000")
	rng := rand.New(rand.NewSource(11))
	routeFill(t, c, rng, "rkn", 600, []string{"NOQUANT"})
	routeFill(t, c, rng, "rkr", 600, []string{"REDUCE", "4"})
	routeWarm(t, f, s, c, "rkn")
	routeWarm(t, f, s, c, "rkr")
	cases := []struct {
		name string
		cmd  []string
	}{
		{"withscores", routeQuery(routeKey, 3, "COUNT", "10", "WITHSCORES")},
		{"withattribs", routeQuery(routeKey, 4, "COUNT", "10", "WITHATTRIBS")},
		{"both", routeQuery(routeKey, 5, "COUNT", "10", "WITHSCORES", "WITHATTRIBS")},
		{"count1", routeQuery(routeKey, 6, "COUNT", "1")},
		{"count6000", routeQuery(routeKey, 7, "COUNT", "6000", "WITHSCORES")},
		{"epsilon", routeQuery(routeKey, 8, "COUNT", "100", "EPSILON", "0.3", "WITHSCORES")},
		{"ele", []string{"VSIM", routeKey, "ELE", "e7", "TRUTH", "COUNT", "10", "WITHSCORES"}},
		{"reduce", routeQuery("rkr", 9, "COUNT", "20", "WITHSCORES")},
		{"q8", routeQuery(routeKey, 10, "COUNT", "20", "WITHSCORES")},
		{"noquant", routeQuery("rkn", 12, "COUNT", "20", "WITHSCORES")},
	}
	gpu := make([]resp.Value, len(cases))
	for i, tc := range cases {
		before := routeSearches(f)
		gpu[i] = routeDo(t, c, tc.cmd)
		if n := routeSearches(f) - before; n != 1 {
			t.Fatalf("%s: %d searches reached the helper, want 1", tc.name, n)
		}
	}
	for reason, n := range s.GPU().Stats().Fallback {
		if n != 0 {
			t.Fatalf("fallback %s counted %d: some replies came from the CPU", reason, n)
		}
	}
	routeCPUOff(t, s, c)
	for i, tc := range cases {
		routeSame(t, tc.name, gpu[i], routeDo(t, c, tc.cmd))
	}
}

// routeVAddAt returns VADD key VALUES ... name with the vector of seed, so
// the element is the nearest to routeQuery(key, seed).
func routeVAddAt(key string, seed int64, name string) []string {
	cmd := append([]string{"VADD", key}, mirrorVec(rand.New(rand.NewSource(seed)))...)
	return append(cmd, name)
}

// routeHasName reports whether a VSIM reply without scores names name.
func routeHasName(v resp.Value, name string) bool {
	for _, e := range v.Elems {
		if string(e.Str) == name {
			return true
		}
	}
	return false
}

// TestRouteVersionChangeFallsBack checks a VADD made while the helper
// searches makes the search run again on the CPU: the reply is the CPU's
// for the new state, and the version fallback is counted.
func TestRouteVersionChangeFallsBack(t *testing.T) {
	f, s, c := startRouteServer(t, "vset-gpu-timeout-ms", "5000")
	w := testutil.MustDial(t, s.Addr())
	f.SetSearchAction(server.FakeSearchBlock)
	before := routeSearches(f)
	q := routeQuery(routeKey, 20, "COUNT", "10")
	if err := c.Send(q...); err != nil {
		t.Fatal(err)
	}
	f.WaitCount(gpuproto.KindSearch, before+1, 3*time.Second)
	routeDo(t, w, routeVAddAt(routeKey, 20, "newest"))
	f.Release()
	got, err := c.Read()
	if err != nil || got.Type == '-' {
		t.Fatalf("VSIM: %v %s", err, got.Str)
	}
	if !routeHasName(got, "newest") {
		t.Fatalf("reply misses the element added during the search: %s", testutil.Render(got, false))
	}
	if n := s.GPU().Stats().Fallback["version"]; n != 1 {
		t.Fatalf("version fallback %d, want 1", n)
	}
	routeCPUOff(t, s, c)
	routeSame(t, "version", got, routeDo(t, c, q))
}

// TestRouteTimeoutFallsBack checks a helper that never answers costs the
// search vset-gpu-timeout-ms (set to 50 ms here) on top of the CPU search,
// and counts the timeout.
func TestRouteTimeoutFallsBack(t *testing.T) {
	f, s, c := startRouteServer(t, "vset-gpu-timeout-ms", "50")
	f.SetSearchAction(server.FakeSearchNoReply)
	before := routeSearches(f)
	q := routeQuery(routeKey, 21, "COUNT", "10")
	start := time.Now()
	got := routeDo(t, c, q)
	routed := time.Since(start)
	if n := routeSearches(f) - before; n != 1 {
		t.Fatalf("%d searches reached the helper, want 1", n)
	}
	if n := s.GPU().Stats().Fallback["timeout"]; n != 1 {
		t.Fatalf("timeout fallback %d, want 1", n)
	}
	routeCPUOff(t, s, c)
	start = time.Now()
	want := routeDo(t, c, q)
	cpu := time.Since(start)
	// 50 ms plus the CPU search, with room for a loaded -race run.
	if limit := 50*time.Millisecond + 2*cpu + 100*time.Millisecond; routed > limit {
		t.Fatalf("search with a silent helper took %v, want under %v (CPU alone %v)", routed, limit, cpu)
	}
	routeSame(t, "timeout", got, want)
}

// TestRouteHelperDiesMidBatch checks the helper going away while it holds a
// search gives the CPU's reply and counts an error fallback.
func TestRouteHelperDiesMidBatch(t *testing.T) {
	f, s, c := startRouteServer(t, "vset-gpu-timeout-ms", "5000")
	f.SetSearchAction(server.FakeSearchBlock)
	before := routeSearches(f)
	q := routeQuery(routeKey, 22, "COUNT", "10", "WITHSCORES")
	if err := c.Send(q...); err != nil {
		t.Fatal(err)
	}
	f.WaitCount(gpuproto.KindSearch, before+1, 3*time.Second)
	start := time.Now()
	f.CloseConns()
	got, err := c.Read()
	if err != nil || got.Type == '-' {
		t.Fatalf("VSIM: %v %s", err, got.Str)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("reply %v after the helper went away; it waited for the timeout", d)
	}
	if n := s.GPU().Stats().Fallback["error"]; n != 1 {
		t.Fatalf("error fallback %d, want 1", n)
	}
	routeCPUOff(t, s, c)
	routeSame(t, "died", got, routeDo(t, c, q))
}

// TestRouteNoLockHeld checks a routed search waiting on the helper holds no
// shard lock: VADDs to the same key complete at once meanwhile.
func TestRouteNoLockHeld(t *testing.T) {
	f, s, c := startRouteServer(t, "vset-gpu-timeout-ms", "5000")
	w := testutil.MustDial(t, s.Addr())
	f.SetSearchAction(server.FakeSearchBlock)
	before := routeSearches(f)
	if err := c.Send(routeQuery(routeKey, 23, "COUNT", "10")...); err != nil {
		t.Fatal(err)
	}
	f.WaitCount(gpuproto.KindSearch, before+1, 3*time.Second)
	// The best of three, so one scheduling hiccup under -race does not
	// fail the test; a held lock would make every VADD wait for Release.
	best := time.Hour
	for i := range 3 {
		start := time.Now()
		routeDo(t, w, routeVAddAt(routeKey, int64(100+i), "nolock"+strconv.Itoa(i)))
		best = min(best, time.Since(start))
	}
	f.Release()
	if v, err := c.Read(); err != nil || v.Type == '-' {
		t.Fatalf("VSIM: %v %s", err, v.Str)
	}
	if best > 10*time.Millisecond {
		t.Fatalf("VADD during a routed search took %v, want under 10ms", best)
	}
}

// TestRouteFilterStaysCPU checks a TRUTH search with FILTER never reaches
// the helper.
func TestRouteFilterStaysCPU(t *testing.T) {
	f, _, c := startRouteServer(t)
	before := routeSearches(f)
	routeDo(t, c, routeQuery(routeKey, 24, "COUNT", "10", "FILTER", ".n >= 0"))
	if n := routeSearches(f) - before; n != 0 {
		t.Fatalf("%d FILTER searches reached the helper", n)
	}
	routeDo(t, c, routeQuery(routeKey, 24, "COUNT", "10"))
	if n := routeSearches(f) - before; n != 1 {
		t.Fatalf("%d searches reached the helper without FILTER, want 1", n)
	}
}

// TestRouteSkippedInMulti checks a TRUTH search queued in MULTI runs on the
// CPU: EXEC holds its locks for the whole transaction.
func TestRouteSkippedInMulti(t *testing.T) {
	f, _, c := startRouteServer(t)
	before := routeSearches(f)
	if got := c.DoS("MULTI"); got != "+OK" {
		t.Fatalf("MULTI: %s", got)
	}
	if got := c.DoS(routeQuery(routeKey, 25, "COUNT", "10")...); got != "+QUEUED" {
		t.Fatalf("VSIM in MULTI: %s", got)
	}
	v := routeDo(t, c, []string{"EXEC"})
	if len(v.Elems) != 1 || len(v.Elems[0].Elems) != 10 {
		t.Fatalf("EXEC: %s", testutil.Render(v, false))
	}
	if n := routeSearches(f) - before; n != 0 {
		t.Fatalf("%d searches in MULTI reached the helper", n)
	}
}

// TestRouteNormalVSIMIdleStaysCPU checks that with vset-gpu auto a search
// without TRUTH on an idle server (no other search in flight) stays on the
// CPU.
func TestRouteNormalVSIMIdleStaysCPU(t *testing.T) {
	f, s, c := startRouteServer(t, "vset-gpu", "auto")
	before := routeSearches(f)
	cmd := append([]string{"VSIM", routeKey}, mirrorVec(rand.New(rand.NewSource(26)))...)
	routeDo(t, c, append(cmd, "COUNT", "10"))
	if n := routeSearches(f) - before; n != 0 {
		t.Fatalf("%d searches without TRUTH reached the helper", n)
	}
	if st := s.GPU().Stats(); st.RoutedTruth != 0 || st.RoutedBusy != 0 {
		t.Fatalf("routed truth %d busy %d, want 0", st.RoutedTruth, st.RoutedBusy)
	}
}

// TestRouteTiesIdenticalToCPU checks equal distances come back in the CPU's
// order, and that a run of them cut by COUNT keeps the same elements: twelve
// elements share one vector, added with names in descending order and one of
// them into a slot freed by VREM, so neither name nor insertion order is
// slot order. COUNT 5 cuts the run, COUNT 12 ends exactly at it, COUNT 20
// takes it whole and more; Q8 and NOQUANT.
func TestRouteTiesIdenticalToCPU(t *testing.T) {
	f, s, c := startRouteServer(t)
	rng := rand.New(rand.NewSource(31))
	routeFill(t, c, rng, "rkn", 600, []string{"NOQUANT"})
	for _, key := range []string{routeKey, "rkn"} {
		var quant []string
		if key == "rkn" {
			quant = []string{"NOQUANT"}
		}
		var cmds [][]string
		for i := 10; i >= 0; i-- {
			cmds = append(cmds, append(routeVAddAt(key, 40, "tie"+strconv.Itoa(i)), quant...))
		}
		mirrorPipeline(t, c, cmds)
		if got := c.DoS("VREM", key, "e5"); got != ":1" {
			t.Fatalf("VREM %s e5: %s", key, got)
		}
		mirrorPipeline(t, c, [][]string{append(routeVAddAt(key, 40, "tie-late"), quant...)})
		if key == routeKey {
			// Already mirrored: a search now would count a stale fallback.
			mirrorWaitEqual(t, f, s, key, 10*time.Second)
		} else {
			routeWarm(t, f, s, c, key)
		}
	}
	var cmds [][]string
	for _, key := range []string{routeKey, "rkn"} {
		for _, n := range []string{"5", "12", "20"} {
			cmds = append(cmds,
				routeQuery(key, 40, "COUNT", n, "WITHSCORES"),
				routeQuery(key, 40, "COUNT", n))
		}
	}
	gpu := make([]resp.Value, len(cmds))
	for i, cmd := range cmds {
		before := routeSearches(f)
		gpu[i] = routeDo(t, c, cmd)
		if n := routeSearches(f) - before; n != 1 {
			t.Fatalf("%v: %d searches reached the helper, want 1", cmd[1:], n)
		}
	}
	for reason, n := range s.GPU().Stats().Fallback {
		if n != 0 {
			t.Fatalf("fallback %s counted %d: some replies came from the CPU", reason, n)
		}
	}
	routeCPUOff(t, s, c)
	for i, cmd := range cmds {
		want := routeDo(t, c, cmd)
		routeSame(t, cmd[1]+" query "+strconv.Itoa(i), gpu[i], want)
		if len(want.Elems) == 0 || !strings.HasPrefix(string(want.Elems[0].Str), "tie") {
			t.Fatalf("%s query %d does not start with the tied run: %s", cmd[1], i, testutil.Render(want, false))
		}
	}
}

// busyClients and busyRounds are the parallel clients of the busy tests and
// the searches each sends. The tests set the busy signal themselves
// (setBusy), so these only need to give the routing some concurrency.
const (
	busyClients = 8
	busyRounds  = 150
)

// busySeeds are the query vectors the busy tests search with, unless a
// test picks its own.
var busySeeds = []int64{60, 61, 62, 63}

// setBusy makes the busy sampler see n goroutines waiting for a CPU and
// waits until the signal it keeps is n.
func setBusy(t *testing.T, s *server.Server, n int64) {
	t.Helper()
	s.SetGPURunnable(n)
	gpuWaitFor(t, "busy signal", 3*time.Second, func() bool { return s.GPURunnable() == n })
}

// busyQuery returns VSIM routeKey VALUES ... COUNT 10 EF 10 WITHSCORES,
// without TRUTH, with the vector of seed; with truth set, the same with
// TRUTH. EF 10 keeps the graph search narrow, so for some vectors it misses
// one of the exact ten.
func busyQuery(seed int64, truth bool) []string {
	cmd := append([]string{"VSIM", routeKey}, mirrorVec(rand.New(rand.NewSource(seed)))...)
	if truth {
		cmd = append(cmd, "TRUTH")
	}
	return append(cmd, "COUNT", "10", "EF", "10", "WITHSCORES")
}

// busyRun has busyClients new clients send busyRounds searches without
// TRUTH each, all at once, cycling through seeds, and returns the rendered
// replies by seed index. dial runs on the test goroutine and may check each
// client before it starts.
func busyRun(t *testing.T, seeds []int64, dial func() *testutil.Client) [][]string {
	t.Helper()
	clients := make([]*testutil.Client, busyClients)
	for i := range clients {
		clients[i] = dial()
	}
	cmds := make([][]string, len(seeds))
	for i, seed := range seeds {
		cmds[i] = busyQuery(seed, false)
	}
	var (
		mu      sync.Mutex
		replies = make([][]string, len(seeds))
		wg      sync.WaitGroup
		errs    = make(chan error, busyClients)
		start   = make(chan struct{})
	)
	for ci, c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for r := range busyRounds {
				qi := (ci + r) % len(cmds)
				v, err := c.Do(cmds[qi]...)
				if err == nil && v.Type == '-' {
					err = fmt.Errorf("%s", v.Str)
				}
				if err != nil {
					errs <- fmt.Errorf("client %d round %d: %w", ci, r, err)
					return
				}
				mu.Lock()
				replies[qi] = append(replies[qi], testutil.Render(v, false))
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	return replies
}

// busyCPUReplies turns the helper off and returns, by seed index, the CPU's
// replies to the TRUTH search and to the search without TRUTH.
func busyCPUReplies(t *testing.T, s *server.Server, c *testutil.Client, seeds []int64) (truth, plain []string) {
	t.Helper()
	routeCPUOff(t, s, c)
	for _, seed := range seeds {
		truth = append(truth, testutil.Render(routeDo(t, c, busyQuery(seed, true)), false))
		plain = append(plain, testutil.Render(routeDo(t, c, busyQuery(seed, false)), false))
	}
	return truth, plain
}

// busyNoFallback fails if any fallback was counted: every search sent to
// the helper was answered from it.
func busyNoFallback(t *testing.T, s *server.Server) {
	t.Helper()
	for reason, n := range s.GPU().Stats().Fallback {
		if n != 0 {
			t.Fatalf("fallback %s counted %d", reason, n)
		}
	}
}

// busyDifferingSeeds returns up to four seeds, from 60 on, for which the
// graph search without TRUTH (on the CPU: the server is idle, so it is not
// routed) answers differently from the TRUTH search, and fails when it
// finds none in 200: a routed search can then be told from a CPU one by its
// reply.
func busyDifferingSeeds(t *testing.T, c *testutil.Client) []int64 {
	t.Helper()
	var seeds []int64
	for seed := int64(60); seed < 260 && len(seeds) < 4; seed++ {
		plain := testutil.Render(routeDo(t, c, busyQuery(seed, false)), false)
		truth := testutil.Render(routeDo(t, c, busyQuery(seed, true)), false)
		if plain != truth {
			seeds = append(seeds, seed)
		}
	}
	if len(seeds) == 0 {
		t.Fatal("no seed in 60..259 where the graph search misses an exact result; widen the search")
	}
	return seeds
}

// TestBusyRoutes checks that with a saturated CPU (the sampler sees 1000
// goroutines waiting, vset-gpu-busy 1) and eight clients searching at once,
// searches without TRUTH reach the helper (counted as
// routed busy), and that every reply is either the exact one (the CPU's
// TRUTH reply), which a routed search gives, or the CPU's reply to the same
// search. The seeds are ones where the two differ, so a routed reply is
// told apart: there are at least as many exact replies as routed searches,
// and with no fallback counted every routed search was answered by the
// helper.
func TestBusyRoutes(t *testing.T) {
	f, s, c := startRouteServer(t, "vset-gpu", "auto", "vset-gpu-timeout-ms", "5000")
	seeds := busyDifferingSeeds(t, c)
	if got := c.DoS("CONFIG", "SET", "vset-gpu-busy", "1"); got != "+OK" {
		t.Fatalf("CONFIG SET vset-gpu-busy 1: %s", got)
	}
	setBusy(t, s, 1000)
	before := routeSearches(f)
	pre := s.GPU().Stats()
	replies := busyRun(t, seeds, func() *testutil.Client { return testutil.MustDial(t, s.Addr()) })
	sent := routeSearches(f) - before
	st := s.GPU().Stats()
	routed := st.RoutedBusy - pre.RoutedBusy
	if sent == 0 || routed == 0 {
		t.Fatalf("%d searches reached the helper, routed busy %d: want some of %d", sent, routed, busyClients*busyRounds)
	}
	if st.RoutedTruth != pre.RoutedTruth {
		t.Fatalf("routed truth %d -> %d during searches without TRUTH", pre.RoutedTruth, st.RoutedTruth)
	}
	if uint64(sent) != routed {
		t.Fatalf("%d searches reached the helper, routed busy %d", sent, routed)
	}
	busyNoFallback(t, s)
	truth, plain := busyCPUReplies(t, s, c, seeds)
	exact := 0
	for qi, got := range replies {
		if truth[qi] == plain[qi] {
			t.Fatalf("seed %d: the CPU's replies with and without TRUTH are now equal", seeds[qi])
		}
		for _, r := range got {
			switch r {
			case truth[qi]:
				exact++
			case plain[qi]:
			default:
				t.Fatalf("seed %d: reply is neither the exact nor the CPU's\n got %s\nexact %s\n  cpu %s", seeds[qi], r, truth[qi], plain[qi])
			}
		}
	}
	if uint64(exact) != routed {
		t.Fatalf("%d exact replies, want one per routed search (%d)", exact, routed)
	}
}

// TestBusyTruthOnlyMode checks that with vset-gpu truth-only a busy CPU
// sends no search without TRUTH to the helper, while TRUTH still goes.
func TestBusyTruthOnlyMode(t *testing.T) {
	f, s, c := startRouteServer(t, "vset-gpu", "truth-only", "vset-gpu-busy", "1")
	s.SetGPURunnable(1000)
	before := routeSearches(f)
	busyRun(t, busySeeds, func() *testutil.Client { return testutil.MustDial(t, s.Addr()) })
	if n := routeSearches(f) - before; n != 0 {
		t.Fatalf("%d searches without TRUTH reached the helper in truth-only", n)
	}
	if st := s.GPU().Stats(); st.RoutedBusy != 0 {
		t.Fatalf("routed busy %d in truth-only", st.RoutedBusy)
	}
	routeDo(t, c, busyQuery(busySeeds[0], true))
	if n := routeSearches(f) - before; n != 1 {
		t.Fatalf("%d TRUTH searches reached the helper in truth-only, want 1", n)
	}
	busyNoFallback(t, s)
}

// TestBusyDefaultTruthOnly checks that the default vset-gpu is truth-only:
// with a saturated CPU and vset-gpu-busy 1, searches without TRUTH stay on
// the CPU and the sampler keeps no busy signal, so the default costs the
// search path nothing for busy routing.
func TestBusyDefaultTruthOnly(t *testing.T) {
	f, s, c := startRouteServer(t, "vset-gpu-busy", "1")
	if got := c.DoS("CONFIG", "GET", "vset-gpu"); got != `*["vset-gpu", "truth-only"]` {
		t.Fatalf("CONFIG GET vset-gpu: %s", got)
	}
	s.SetGPURunnable(1000)
	time.Sleep(250 * time.Millisecond) // more than two idle checks of the sampler
	if n := s.GPURunnable(); n != 0 {
		t.Fatalf("busy signal %d with the default vset-gpu, want 0", n)
	}
	before := routeSearches(f)
	busyRun(t, busySeeds, func() *testutil.Client { return testutil.MustDial(t, s.Addr()) })
	if n := routeSearches(f) - before; n != 0 {
		t.Fatalf("%d searches without TRUTH reached the helper with the default vset-gpu", n)
	}
	if st := s.GPU().Stats(); st.RoutedBusy != 0 {
		t.Fatalf("routed busy %d with the default vset-gpu", st.RoutedBusy)
	}
}

// TestBusyIdleNotRouted checks that while no goroutine waits for a CPU,
// eight clients searching at once with vset-gpu-busy 1 all stay on the CPU:
// searches running at the same time alone do not make the CPU busy.
func TestBusyIdleNotRouted(t *testing.T) {
	f, s, _ := startRouteServer(t, "vset-gpu", "auto", "vset-gpu-busy", "1")
	setBusy(t, s, 0)
	before := routeSearches(f)
	busyRun(t, busySeeds, func() *testutil.Client { return testutil.MustDial(t, s.Addr()) })
	if n := routeSearches(f) - before; n != 0 {
		t.Fatalf("%d searches reached the helper with an idle CPU", n)
	}
	if st := s.GPU().Stats(); st.RoutedBusy != 0 {
		t.Fatalf("routed busy %d with an idle CPU", st.RoutedBusy)
	}
}

// TestBusyLimit checks vset-gpu-busy against the sampled run queue: 3
// goroutines waiting route with a limit of 3, not with 4, and the default 0
// means GOMAXPROCS.
func TestBusyLimit(t *testing.T) {
	f, s, c := startRouteServer(t, "vset-gpu", "auto", "vset-gpu-busy", "4")
	setBusy(t, s, 3)
	q := busyQuery(busySeeds[0], false)
	before := routeSearches(f)
	routeDo(t, c, q)
	if n := routeSearches(f) - before; n != 0 {
		t.Fatalf("3 waiting with vset-gpu-busy 4: %d searches routed", n)
	}
	if got := c.DoS("CONFIG", "SET", "vset-gpu-busy", "3"); got != "+OK" {
		t.Fatalf("CONFIG SET vset-gpu-busy 3: %s", got)
	}
	routeDo(t, c, q)
	if n := routeSearches(f) - before; n != 1 {
		t.Fatalf("3 waiting with vset-gpu-busy 3: %d searches routed, want 1", n)
	}
	if got := c.DoS("CONFIG", "SET", "vset-gpu-busy", "0"); got != "+OK" {
		t.Fatalf("CONFIG SET vset-gpu-busy 0: %s", got)
	}
	procs := int64(runtime.GOMAXPROCS(0))
	setBusy(t, s, procs-1)
	routeDo(t, c, q)
	if n := routeSearches(f) - before; n != 1 {
		t.Fatalf("GOMAXPROCS-1 waiting with vset-gpu-busy 0: %d searches routed, want 1", n)
	}
	setBusy(t, s, procs)
	routeDo(t, c, q)
	if n := routeSearches(f) - before; n != 2 {
		t.Fatalf("GOMAXPROCS waiting with vset-gpu-busy 0: %d searches routed, want 2", n)
	}
}

// TestBusySignalFollowsMode checks the sampler keeps the busy signal only
// while busy routing is possible: it drops to 0 under vset-gpu truth-only
// and comes back with auto.
func TestBusySignalFollowsMode(t *testing.T) {
	_, s, c := startRouteServer(t, "vset-gpu", "auto")
	setBusy(t, s, 50)
	if got := c.DoS("CONFIG", "SET", "vset-gpu", "truth-only"); got != "+OK" {
		t.Fatalf("CONFIG SET vset-gpu truth-only: %s", got)
	}
	gpuWaitFor(t, "signal 0 in truth-only", 3*time.Second, func() bool { return s.GPURunnable() == 0 })
	if got := c.DoS("CONFIG", "SET", "vset-gpu", "auto"); got != "+OK" {
		t.Fatalf("CONFIG SET vset-gpu auto: %s", got)
	}
	gpuWaitFor(t, "signal back in auto", 3*time.Second, func() bool { return s.GPURunnable() == 50 })
}
