// Tests of routing VSIM ... TRUTH to the distcache-gpu helper (gpu_route.go)
// against the in-process fake helper (gpu_fake_test.go): a routed search is
// answered from the helper with the reply the CPU gives, and a helper that
// is slow, silent, gone or overtaken by a write leaves the search to the CPU
// without the client seeing it. FILTER, MULTI and (until busy routing)
// searches without TRUTH never reach the helper.

package server_test

import (
	"math/rand"
	"strconv"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/gpuproto"
	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// routeKey is the 5,000 element Q8 set every routing test searches.
const routeKey = "rk"

// startRouteServer starts a fake helper and a server using it with
// vset-gpu-min-size 1000 and the settings in extra (name, value pairs),
// fills routeKey with 5,000 elements (every third with attributes), makes
// its mirror current and returns the fake, the server and a client.
func startRouteServer(t *testing.T, extra ...string) (*server.FakeGPU, *server.Server, *testutil.Client) {
	t.Helper()
	f := server.StartFakeGPU(t)
	s, addr := testutil.StartServerOpts(t, testutil.Options{
		Mutate: func(c *config.Config) {
			set := append([]string{"vset-gpu-socket", f.Path, "vset-gpu-min-size", "1000"}, extra...)
			for i := 0; i+1 < len(set); i += 2 {
				if err := c.Set(set[i], set[i+1], true); err != nil {
					t.Fatalf("%s: %v", set[i], err)
				}
			}
		},
	})
	gpuWaitFor(t, "connect", 3*time.Second, s.GPU().Connected)
	c := testutil.MustDial(t, addr)
	routeFill(t, c, rand.New(rand.NewSource(7)), routeKey, 5000, nil)
	routeWarm(t, f, s, c, routeKey)
	return f, s, c
}

// routeFill adds n elements e0..e(n-1) to key, every third with an
// attribute, with pre (REDUCE dim, or a quantization after the element)
// placed as VADD takes it: "REDUCE" words before the vector, others after
// the element.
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

// routeSame fails unless got and want, VSIM replies of per elements per
// result with the score at index score (-1 without scores), are the same
// list. Results of equal score may come in another order; when such a run
// reaches the end of the list, COUNT may have cut it at another element, so
// only its scores are compared.
func routeSame(t *testing.T, name string, got, want resp.Value, per, score int) {
	t.Helper()
	g, w := testutil.Render(got, false), testutil.Render(want, false)
	if g == w {
		return
	}
	if score < 0 || len(got.Elems) != len(want.Elems) || len(want.Elems)%per != 0 {
		t.Fatalf("%s: helper reply differs from the CPU's\n got %s\nwant %s", name, g, w)
	}
	entry := func(v resp.Value, i int) string {
		s := ""
		for j := range per {
			s += testutil.Render(v.Elems[i*per+j], false) + " "
		}
		return s
	}
	scoreOf := func(v resp.Value, i int) string { return testutil.Render(v.Elems[i*per+score], false) }
	n := len(want.Elems) / per
	for i := 0; i < n; {
		j := i
		for j < n && scoreOf(want, j) == scoreOf(want, i) {
			j++
		}
		wantSet, gotSet := map[string]int{}, map[string]int{}
		for k := i; k < j; k++ {
			if scoreOf(got, k) != scoreOf(want, k) {
				t.Fatalf("%s: result %d score %s, CPU %s\n got %s\nwant %s", name, k, scoreOf(got, k), scoreOf(want, k), g, w)
			}
			wantSet[entry(want, k)]++
			gotSet[entry(got, k)]++
		}
		if j < n {
			for e, cnt := range wantSet {
				if gotSet[e] != cnt {
					t.Fatalf("%s: tied results %d..%d differ\n got %s\nwant %s", name, i, j-1, g, w)
				}
			}
		}
		i = j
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
	routeFill(t, c, rng, "rkn", 2000, []string{"NOQUANT"})
	routeFill(t, c, rng, "rkr", 2000, []string{"REDUCE", "4"})
	routeWarm(t, f, s, c, "rkn")
	routeWarm(t, f, s, c, "rkr")
	cases := []struct {
		name       string
		cmd        []string
		per, score int
	}{
		{"withscores", routeQuery(routeKey, 3, "COUNT", "10", "WITHSCORES"), 2, 1},
		{"withattribs", routeQuery(routeKey, 4, "COUNT", "10", "WITHATTRIBS"), 2, -1},
		{"both", routeQuery(routeKey, 5, "COUNT", "10", "WITHSCORES", "WITHATTRIBS"), 3, 1},
		{"count1", routeQuery(routeKey, 6, "COUNT", "1"), 1, -1},
		{"count6000", routeQuery(routeKey, 7, "COUNT", "6000", "WITHSCORES"), 2, 1},
		{"epsilon", routeQuery(routeKey, 8, "COUNT", "100", "EPSILON", "0.3", "WITHSCORES"), 2, 1},
		{"ele", []string{"VSIM", routeKey, "ELE", "e7", "TRUTH", "COUNT", "10", "WITHSCORES"}, 2, 1},
		{"reduce", routeQuery("rkr", 9, "COUNT", "20", "WITHSCORES"), 2, 1},
		{"q8", routeQuery(routeKey, 10, "COUNT", "20", "WITHSCORES"), 2, 1},
		{"noquant", routeQuery("rkn", 12, "COUNT", "20", "WITHSCORES"), 2, 1},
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
		routeSame(t, tc.name, gpu[i], routeDo(t, c, tc.cmd), tc.per, tc.score)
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
	routeSame(t, "version", got, routeDo(t, c, q), 1, -1)
}

// TestRouteTimeoutFallsBack checks a helper that never answers costs the
// search vset-gpu-timeout-ms (50 ms) on top of the CPU search, and counts
// the timeout.
func TestRouteTimeoutFallsBack(t *testing.T) {
	f, s, c := startRouteServer(t)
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
	routeSame(t, "timeout", got, want, 1, -1)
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
	routeSame(t, "died", got, routeDo(t, c, q), 2, 1)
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

// TestRouteNormalVSIMNotRoutedYet checks that with vset-gpu auto a search
// without TRUTH stays on the CPU (busy routing comes later).
func TestRouteNormalVSIMNotRoutedYet(t *testing.T) {
	f, s, c := startRouteServer(t)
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
