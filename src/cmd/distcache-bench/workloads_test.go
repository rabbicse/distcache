// Tests for the generators that need prefilled data or more than one key.

package main

import (
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// addedTests are the tests covered by this file.
var addedTests = []string{
	"hget", "hgetall", "lrange", "spop", "sismember", "zrange", "zrank",
	"mget", "mset", "del", "exists", "expire", "xadd", "eval",
}

// wire renders args as the RESP request a generator should produce.
func wire(args ...string) string { return string(resp.AppendCommandStrings(nil, args...)) }

func TestAddedGenerators_WireFormat(t *testing.T) {
	rnd := rand.New(rand.NewPCG(7, 8))
	cases := []struct {
		test   string
		spread bool
		want   string // exact request, or its fixed beginning
	}{
		{"hget", false, "*3\r\n$4\r\nHGET\r\n$10\r\nbench:hash\r\n$"},
		{"hget", true, "*3\r\n$4\r\nHGET\r\n$16\r\nbench:hash:key:1\r\n$"},
		{"hgetall", false, wire("HGETALL", "bench:record")},
		{"hgetall", true, wire("HGETALL", "bench:record:key:1")},
		{"lrange", false, wire("LRANGE", "bench:list", "0", "99")},
		{"lrange", true, wire("LRANGE", "bench:list:key:1", "0", "99")},
		{"spop", false, wire("SPOP", "bench:spop")},
		{"spop", true, wire("SPOP", "bench:spop:key:1")},
		{"sismember", false, "*3\r\n$9\r\nSISMEMBER\r\n$9\r\nbench:set\r\n$"},
		{"zrange", false, wire("ZRANGE", "bench:zset", "0", "99")},
		{"zrank", false, "*3\r\n$5\r\nZRANK\r\n$10\r\nbench:zset\r\n$"},
		{"del", false, wire("DEL", "del:key:1")},
		{"exists", false, wire("EXISTS", "key:1")},
		{"expire", false, wire("EXPIRE", "key:1", "3600")},
		{"xadd", false, wire("XADD", "mystream", "*", "field", "vv")},
		{"xadd", true, wire("XADD", "mystream:key:1", "*", "field", "vv")},
		{"eval", false, wire("EVAL", "return redis.call('INCR',KEYS[1])", "1", "evalcounter:key:1")},
	}
	for _, c := range cases {
		gen, ok := generator(c.test, Config{})
		if !ok {
			t.Errorf("%s: no generator", c.test)
			continue
		}
		if got := string(gen(nil, "key:1", "vv", rnd, c.spread)); !strings.HasPrefix(got, c.want) {
			t.Errorf("%s spread=%v: got %q, want %q", c.test, c.spread, got, c.want)
		}
	}
}

// TestMultiKeyGenerators checks that MGET and MSET name ten keys drawn from
// the key space.
func TestMultiKeyGenerators(t *testing.T) {
	rnd := rand.New(rand.NewPCG(9, 10))
	for test, perKey := range map[string]int{"mget": 1, "mset": 2} {
		gen, ok := generator(test, Config{KeySpace: 1000})
		if !ok {
			t.Fatalf("%s: no generator", test)
		}
		v, err := resp.NewReader(strings.NewReader(string(gen(nil, "key:1", "vv", rnd, false))), 4096).ReadValue()
		if err != nil {
			t.Fatalf("%s: %v", test, err)
		}
		if len(v.Elems) != 1+10*perKey {
			t.Fatalf("%s: got %d arguments, want %d", test, len(v.Elems), 1+10*perKey)
		}
		if got := string(v.Elems[0].Str); got != strings.ToUpper(test) {
			t.Errorf("%s: command = %q", test, got)
		}
		distinct := map[string]bool{}
		for i := 1; i < len(v.Elems); i += perKey {
			k := string(v.Elems[i].Str)
			n, err := strconv.Atoi(strings.TrimPrefix(k, "key:"))
			if !strings.HasPrefix(k, "key:") || err != nil || n < 0 || n >= 1000 {
				t.Errorf("%s: key %q outside the key space", test, k)
			}
			distinct[k] = true
			if perKey == 2 && string(v.Elems[i+1].Str) != "vv" {
				t.Errorf("%s: value = %q, want vv", test, v.Elems[i+1].Str)
			}
		}
		if len(distinct) < 2 {
			t.Errorf("%s: all ten keys are the same: %v", test, distinct)
		}
	}
}

// checkEveryRequestHits prefills the data of one test, sends exactly
// cfg.Requests generated commands one at a time and fails on an error reply or
// on a reply that shows the command found nothing.
func checkEveryRequestHits(t *testing.T, cfg Config, name string) {
	t.Helper()
	s, err := newShared(cfg, name)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if err := s.prefill(); err != nil {
		t.Fatalf("%s: prefill: %v", name, err)
	}
	c := testutil.MustDial(t, cfg.Addr)
	rnd := rand.New(rand.NewPCG(11, 12))
	for i := range cfg.Requests {
		req := s.gen(nil, s.key(rnd), s.val, rnd, cfg.Spread)
		if _, err := c.Conn.Write(req); err != nil {
			t.Fatalf("%s: write: %v", name, err)
		}
		v, err := c.Read()
		if err != nil {
			t.Fatalf("%s: read: %v", name, err)
		}
		got := testutil.Render(v, false)
		miss := v.Type == '-' || v.Null || got == ":0" && name != "zrank" ||
			(v.Type == '*' && len(v.Elems) == 0)
		for _, e := range v.Elems {
			miss = miss || e.Null
		}
		if miss {
			t.Fatalf("%s spread=%v: request %d %q got %s", name, cfg.Spread, i, req, got)
		}
	}
}

// addedConfig is a small run that still spreads over several keys.
func addedConfig(addr string, spread bool) Config {
	return Config{Addr: addr, Clients: 1, Requests: 300, Pipeline: 1, DataSize: 8, KeySpace: 20, Spread: spread}
}

func TestPrefill_EveryRequestHits(t *testing.T) {
	for _, spread := range []bool{false, true} {
		_, addr := testutil.StartServer(t, nil)
		for _, name := range addedTests {
			checkEveryRequestHits(t, addedConfig(addr, spread), name)
		}
	}
}

// TestPrefill_AgainstRedis repeats the check against a real Redis, when one
// is available, so both servers are measured on the same data.
func TestPrefill_AgainstRedis(t *testing.T) {
	addr, ok := testutil.StartRedis(t)
	if !ok {
		t.Skip("no redis-server available")
	}
	for _, spread := range []bool{false, true} {
		for _, name := range addedTests {
			checkEveryRequestHits(t, addedConfig(addr, spread), name)
		}
	}
}

// TestRun_AddedTests runs the new tests the way the command line does, with
// several clients and a pipeline; Run fails on any error reply.
func TestRun_AddedTests(t *testing.T) {
	for _, c := range []struct {
		name     string
		keySpace int
		spread   bool
	}{
		{"one key", 0, false},
		{"key space", 50, false},
		{"spread", 50, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, addr := testutil.StartServer(t, nil)
			res, err := Run(Config{Addr: addr, Clients: 4, Requests: 400, Pipeline: 8, KeySpace: c.keySpace, Spread: c.spread, Tests: addedTests})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if len(res) != len(addedTests) {
				t.Fatalf("got %d results, want %d", len(res), len(addedTests))
			}
			for i, r := range res {
				if r.Test != addedTests[i] || r.Requests != 400 {
					t.Errorf("result %d = %s/%d, want %s/400", i, r.Test, r.Requests, addedTests[i])
				}
			}
		})
	}
}

// TestRun_SpopAndDelConsumeTheirData checks that SPOP and DEL are given
// exactly one item per request on a single key space.
func TestRun_SpopAndDelConsumeTheirData(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	if _, err := Run(Config{Addr: addr, Clients: 3, Requests: 1200, Pipeline: 7, Tests: []string{"spop", "del"}}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	c := testutil.MustDial(t, addr)
	if got := c.DoS("DBSIZE"); got != ":0" {
		t.Errorf("DBSIZE after spop and del = %s, want :0", got)
	}
}

// TestPrefill_ReplacesOldData checks that a second run does not grow the
// list a read test measures.
func TestPrefill_ReplacesOldData(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	for range 2 {
		if _, err := Run(Config{Addr: addr, Clients: 1, Requests: 4, Tests: []string{"lrange"}}); err != nil {
			t.Fatalf("Run: %v", err)
		}
	}
	c := testutil.MustDial(t, addr)
	if got := c.DoS("LLEN", "bench:list"); got != ":1000" {
		t.Errorf("LLEN = %s, want :1000", got)
	}
}

// TestRun_PrefillIsNotTimed checks that the measured interval does not
// include the prefill, which here is far larger than the run itself.
func TestRun_PrefillIsNotTimed(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	start := time.Now()
	res, err := Run(Config{Addr: addr, Clients: 1, Requests: 1, KeySpace: 100_000, Tests: []string{"exists"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if total := time.Since(start).Seconds(); res[0].Seconds > total/4 {
		t.Errorf("measured %.4fs of a %.4fs run; the prefill seems to be timed", res[0].Seconds, total)
	}
}

func TestRun_PrefillErrorIsReported(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	if got := c.DoS("CONFIG", "SET", "maxmemory", "1"); got != "+OK" {
		t.Fatalf("CONFIG SET: %s", got)
	}
	_, err := Run(Config{Addr: addr, Clients: 1, Requests: 4, KeySpace: 10, Tests: []string{"exists"}})
	if err == nil || !strings.Contains(err.Error(), "prefill") || !strings.Contains(err.Error(), "OOM") {
		t.Fatalf("got %v, want a prefill OOM error", err)
	}
}

// TestRun_ConsumingTestsNeedARequestCount checks that tests which use up
// their data refuse a run of unknown length.
func TestRun_ConsumingTestsNeedARequestCount(t *testing.T) {
	for _, name := range []string{"spop", "del"} {
		_, err := Run(Config{Addr: "127.0.0.1:1", Duration: time.Second, Tests: []string{name}})
		if err == nil || !strings.Contains(err.Error(), "-duration") {
			t.Errorf("%s: got %v, want an error about -duration", name, err)
		}
	}
}
