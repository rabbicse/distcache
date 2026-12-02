// Package functional_test is the functional (black-box scenario) suite for
// DistCache.
//
// Unlike the per-command integration tests in internal/server, each test here
// models how an application really uses a cache server: a read-through cache,
// a session store, a job queue, a leaderboard, a rate limiter, a distributed
// lock and so on. Several commands cooperate, often from concurrent clients,
// and everything is observed only through the RESP wire protocol. Every test
// boots its own in-process server on a random port. Anything time based uses
// short TTLs and deadline polling instead of fixed sleeps.
//
// This file holds the shared helpers.
package functional_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// newClient starts a default server and returns a client plus the address.
func newClient(t *testing.T) (*testutil.Client, string) {
	t.Helper()
	_, addr := testutil.StartServer(t, nil)
	return testutil.MustDial(t, addr), addr
}

// waitFor polls cond every few milliseconds until it holds, failing the test
// with msg after the deadline.
func waitFor(t *testing.T, msg string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for: %s", msg)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// expect fails the test unless the rendered reply to args equals want.
func expect(t *testing.T, c *testutil.Client, want string, args ...string) {
	t.Helper()
	if got := c.DoS(args...); got != want {
		t.Fatalf("%s = %s, want %s", strings.Join(args, " "), got, want)
	}
}

// integer runs a command that must reply with an integer.
func integer(t *testing.T, c *testutil.Client, args ...string) int64 {
	t.Helper()
	v, err := c.Do(args...)
	if err != nil || v.Type != ':' {
		t.Fatalf("%s = %v (err %v), want integer", strings.Join(args, " "), v.Type, err)
	}
	return v.Int
}

// strs runs a command that must reply with an array of bulk strings (nil
// elements become "").
func strs(t *testing.T, c *testutil.Client, args ...string) []string {
	t.Helper()
	v, err := c.Do(args...)
	if err != nil || (v.Type != '*' && v.Type != '~') {
		t.Fatalf("%s = %q (err %v), want array", strings.Join(args, " "), testutil.Render(v, false), err)
	}
	return flatten(v)
}

// flatten converts the elements of an array reply to strings.
func flatten(v resp.Value) []string {
	out := make([]string, len(v.Elems))
	for i, e := range v.Elems {
		out[i] = string(e.Str)
	}
	return out
}

// join comma-separates a string slice for readable comparisons.
func join(s []string) string { return strings.Join(s, ",") }

// itoa is a short strconv.Itoa.
func itoa(i int) string { return strconv.Itoa(i) }

// infoField reads one "name:value" field from INFO section.
func infoField(c *testutil.Client, section, name string) string {
	v, err := c.Do("INFO", section)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(v.Str), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), name+":"); ok {
			return rest
		}
	}
	return ""
}
