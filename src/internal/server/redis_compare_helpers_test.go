// Helpers for the side-by-side reply comparisons in redis_compare_*_test.go:
// every command is sent to an in-process DistCache and to a real Redis and
// the two replies must render the same. Without a Redis (see
// testutil.StartRedis) the commands still run on DistCache, each reply is
// logged, and the test is then skipped. None of these tests may be parallel:
// an external Redis is shared.
package server_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// compareEnv is one DistCache and, when available, one Redis to compare it
// with.
type compareEnv struct {
	t         *testing.T
	dcAddr    string
	redisAddr string
	hasRedis  bool
}

// newCompare starts the pair of servers for one test.
func newCompare(t *testing.T) *compareEnv {
	t.Helper()
	redisAddr, ok := testutil.StartRedis(t)
	_, dcAddr := testutil.StartServer(t, nil)
	return &compareEnv{t: t, dcAddr: dcAddr, redisAddr: redisAddr, hasRedis: ok}
}

// done ends a comparison test: without a Redis nothing was compared, so the
// test is reported as skipped rather than passed.
func (e *compareEnv) done() {
	e.t.Helper()
	if !e.hasRedis {
		e.t.Skip("redis-server not available (install it or set REDIS_SERVER_ADDR); ran the commands on DistCache only")
	}
}

// comparePair is one connection to each server, driven in lockstep. r is nil
// without a Redis.
type comparePair struct {
	e    *compareEnv
	d, r *testutil.Client
}

// pair opens a new connection to each server.
func (e *compareEnv) pair() *comparePair {
	e.t.Helper()
	p := &comparePair{e: e, d: testutil.MustDial(e.t, e.dcAddr)}
	if e.hasRedis {
		p.r = testutil.MustDial(e.t, e.redisAddr)
	}
	return p
}

// comparison says how two replies of one command are compared.
type comparison struct {
	// sorted ignores the order of the top-level elements.
	sorted bool
	// norm, when non-nil, rewrites the parts of a rendered reply that cannot
	// match (times, ids) before comparing.
	norm func(string) string
}

// check compares the next reply of both connections, labelled what. A
// difference is reported without stopping the test, so one run shows all of
// them.
func (p *comparePair) check(what string, how comparison) {
	t := p.e.t
	t.Helper()
	read := func(who string, c *testutil.Client) string {
		t.Helper()
		v, err := c.Read()
		if err != nil {
			t.Fatalf("%s: %s: %v", what, who, err)
		}
		s := testutil.Render(v, how.sorted)
		if how.norm != nil {
			s = how.norm(s)
		}
		return s
	}
	got := read("distcache", p.d)
	if p.r == nil {
		t.Logf("%s -> %s", what, got)
		return
	}
	if want := read("redis", p.r); got != want {
		t.Errorf("%s:\n  distcache %s\n  redis     %s", what, got, want)
	}
}

// exchange sends a command to each server (the two may differ in server
// specific arguments such as client ids) and compares the replies.
func (p *comparePair) exchange(how comparison, dcCmd, redisCmd []string) {
	t := p.e.t
	t.Helper()
	testutil.RecordCommands(t)(dcCmd[0])
	if err := p.d.Send(dcCmd...); err != nil {
		t.Fatalf("%q: distcache: %v", dcCmd, err)
	}
	if p.r != nil {
		if err := p.r.Send(redisCmd...); err != nil {
			t.Fatalf("%q: redis: %v", redisCmd, err)
		}
	}
	p.check(quoteCmd(dcCmd), how)
}

// run compares the replies to cmd.
func (p *comparePair) run(cmd ...string) {
	p.e.t.Helper()
	p.exchange(comparison{}, cmd, cmd)
}

// sorted compares the replies to cmd ignoring the order of the elements.
func (p *comparePair) sorted(cmd ...string) {
	p.e.t.Helper()
	p.exchange(comparison{sorted: true}, cmd, cmd)
}

// normalized compares the replies to cmd after applying norm to both.
func (p *comparePair) normalized(norm func(string) string, cmd ...string) {
	p.e.t.Helper()
	p.exchange(comparison{norm: norm}, cmd, cmd)
}

// script runs one command per non-empty line of text, split at spaces. The
// word "" stands for an empty argument and lines starting with # are
// comments.
func (p *comparePair) script(text string) {
	p.e.t.Helper()
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		for i := range f {
			if f[i] == `""` {
				f[i] = ""
			}
		}
		p.run(f...)
	}
}

// setup sends cmd to both servers without comparing the replies, for
// handshakes whose replies differ by design (HELLO) and for cleanup.
func (p *comparePair) setup(cmd ...string) {
	t := p.e.t
	t.Helper()
	for _, c := range []*testutil.Client{p.d, p.r} {
		if c == nil {
			continue
		}
		if _, err := c.Do(cmd...); err != nil {
			t.Fatalf("%q: %v", cmd, err)
		}
	}
}

// quoteCmd renders a command for a failure message, shortening long
// arguments.
func quoteCmd(cmd []string) string {
	parts := make([]string, len(cmd))
	for i, a := range cmd {
		if len(a) > 60 {
			a = a[:60] + "..."
		}
		if a == "" || strings.ContainsFunc(a, func(r rune) bool { return r <= ' ' || r > '~' }) {
			a = `"` + strings.NewReplacer("\r", `\r`, "\n", `\n`).Replace(a) + `"`
		}
		parts[i] = a
	}
	return strings.Join(parts, " ")
}

// replaceAll returns a normalizer that applies the regular expression
// replacements, given as pattern, replacement pairs, in order.
func replaceAll(pairs ...string) func(string) string {
	res := make([]*regexp.Regexp, 0, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		res = append(res, regexp.MustCompile(pairs[i]))
	}
	return func(s string) string {
		for i, re := range res {
			s = re.ReplaceAllString(s, pairs[2*i+1])
		}
		return s
	}
}
