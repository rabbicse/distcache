// End-to-end checks of the one-probe new-key path of SET, SETNX and GETSET:
// keyspace notifications fire for a created key, and what the AOF recorded
// (the propagated form) rebuilds the same keys and TTLs after a restart.
package server_test

import (
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestInsert_NotifiesNewKey subscribes to keyspace events and creates keys
// with each SET form; every creation must announce at least one event for
// its key. A DEL of a sentinel key after each command marks where that
// command's events end, so the test does not depend on the event names.
func TestInsert_NotifiesNewKey(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	if got := c.DoS("CONFIG", "SET", "notify-keyspace-events", "KEA"); got != "+OK" {
		t.Fatalf("CONFIG SET notify-keyspace-events: %s", got)
	}
	sub := testutil.MustDial(t, addr)
	if err := sub.Send("PSUBSCRIBE", "__keyspace@0__:*"); err != nil {
		t.Fatal(err)
	}
	if _, err := sub.Read(); err != nil {
		t.Fatal(err)
	}
	const sentinel = "__keyspace@0__:sentinel"
	for _, cmd := range [][]string{
		{"SET", "n1", "v"},
		{"SET", "n2", "v", "EX", "100"},
		{"SET", "n3", "v", "NX"},
		{"SET", "n4", "v", "GET"},
		{"SET", "n5", "v", "KEEPTTL"},
		{"SETNX", "n6", "v"},
		{"GETSET", "n7", "v"},
	} {
		c.DoS(cmd...)
		c.DoS("SET", "sentinel", "x")
		var events []string
		for {
			v, err := sub.Read()
			if err != nil {
				t.Fatal(err)
			}
			if len(v.Elems) != 4 {
				t.Fatalf("%v: unexpected message %s", cmd, testutil.Render(v, false))
			}
			ch := string(v.Elems[2].Str)
			if ch == sentinel {
				break
			}
			if ch != "__keyspace@0__:"+cmd[1] {
				t.Fatalf("%v: event on %s", cmd, ch)
			}
			events = append(events, string(v.Elems[3].Str))
		}
		if len(events) == 0 {
			t.Errorf("%v: no keyspace event for the created key", cmd)
		}
	}
}

// TestInsert_AOFRebuildsNewKeys creates keys with every SET form that
// creates one, restarts from the AOF and compares values and TTLs.
func TestInsert_AOFRebuildsNewKeys(t *testing.T) {
	dir := t.TempDir()
	start := func() (*testutil.Client, func()) {
		s, addr := testutil.StartServer(t, func(c *config.Config) {
			c.Dir = dir
			c.AppendOnly.Store(true)
			c.AppendFsync = "always"
		})
		return testutil.MustDial(t, addr), func() {
			if err := s.Shutdown(false); err != nil {
				t.Fatal(err)
			}
		}
	}
	c, stop := start()
	cmds := [][]string{
		{"SET", "a1", "v1"},
		{"SET", "a2", "v2", "EX", "1000"},
		{"SET", "a3", "v3", "PXAT", "99999999999999"},
		{"SET", "a4", "v4", "KEEPTTL"},
		{"SET", "a5", "v5", "NX", "PX", "500000"},
		{"SET", "a6", "v6", "GET"},
		{"SET", "a7", "v7", "XX"}, // creates nothing
		{"SET", "a8", "v8", "EXAT", "1"},
		{"SETNX", "a9", "v9"},
		{"GETSET", "a10", "v10"},
		{"SET", "a11", "v11", "COMPRESS"},
	}
	for _, cmd := range cmds {
		if got := c.DoS(cmd...); strings.HasPrefix(got, "-") {
			t.Fatalf("%v: %s", cmd, got)
		}
	}
	type keyState struct{ val, ttl string }
	read := func(c *testutil.Client) map[string]keyState {
		out := map[string]keyState{}
		for _, cmd := range cmds {
			k := cmd[1]
			out[k] = keyState{c.DoS("GET", k), c.DoS("PEXPIRETIME", k)}
		}
		return out
	}
	before := read(c)
	stop()
	c, stop = start()
	defer stop()
	after := read(c)
	for k, b := range before {
		if a := after[k]; a != b {
			t.Errorf("%s: before restart %+v, after %+v", k, b, a)
		}
	}
	if b := before["a7"]; b.val != "(nil)" {
		t.Errorf("SET XX created a7: %+v", b)
	}
	if b := before["a8"]; b.val != "(nil)" {
		t.Errorf("SET EXAT 1 created a8: %+v", b)
	}
	if b := before["a2"]; b.ttl == ":-1" || b.ttl == ":-2" {
		t.Errorf("a2 lost its TTL: %+v", b)
	}
}
