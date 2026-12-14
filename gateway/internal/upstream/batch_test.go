// Tests of Batch against the fake RESP server: one ordered pipeline on a
// single node, grouping by node on a cluster with slot-split MGETs, MOVED
// within a batch, plain errors not retried, and a node failure confined to
// its own commands.

package upstream

import (
	"slices"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/gateway/internal/fakeresp"
)

// cmd is a single-key command of a batch.
func cmd(args ...string) Cmd {
	a := make([][]byte, len(args))
	for i, s := range args {
		a[i] = b(s)
	}
	return Cmd{Key: a[1], Args: a}
}

// mgetCmd is an MGET of a batch.
func mgetCmd(keys ...string) Cmd {
	k := make([][]byte, len(keys))
	for i, s := range keys {
		k[i] = b(s)
	}
	return Cmd{Keys: k}
}

// commands returns the names of the commands f received, without the
// topology discovery.
func commands(f *fakeresp.Server) []string {
	var out []string
	for _, c := range f.Log() {
		if c[0] != "CLUSTER" {
			out = append(out, strings.Join(c, " "))
		}
	}
	return out
}

func TestBatchSingleNodeInOrder(t *testing.T) {
	f := startFake(t)
	f.Set("text", "abc")
	c := newClient(t, Options{Addrs: []string{f.Addr()}})
	res := c.Batch(ctxT(t), Credentials{}, []Cmd{
		cmd("SET", "a", "1"),
		cmd("INCRBY", "a", "2"),
		cmd("GET", "a"),
		mgetCmd("a", "missing", "text"),
		cmd("INCRBY", "text", "1"),
		cmd("DEL", "a"),
	})
	if len(res) != 6 {
		t.Fatalf("%d results", len(res))
	}
	for i, r := range res {
		if r.Err != nil {
			t.Fatalf("result %d: %v", i, r.Err)
		}
	}
	if string(res[0].Value.Str) != "OK" || res[1].Value.Int != 3 || string(res[2].Value.Str) != "3" || res[5].Value.Int != 1 {
		t.Errorf("results %+v", res)
	}
	m := res[3].Value
	if m.Kind != KindArray || len(m.Array) != 3 || string(m.Array[0].Str) != "3" || !m.Array[1].Null || string(m.Array[2].Str) != "abc" {
		t.Errorf("MGET = %+v", m)
	}
	if res[4].Value.Kind != KindError {
		t.Errorf("INCRBY on text = %+v, want an error reply", res[4].Value)
	}
	want := []string{"SET a 1", "INCRBY a 2", "GET a", "MGET a missing text", "INCRBY text 1", "DEL a"}
	if got := commands(f); !slices.Equal(got, want) {
		t.Errorf("commands %q, want %q (one per op, in order; error replies not retried)", got, want)
	}
}

func TestBatchClusterGroupsByNode(t *testing.T) {
	a, bn := startFake(t), startFake(t)
	ranges := []fakeresp.SlotRange{{From: 0, To: 8191, Addr: a.Addr()}, {From: 8192, To: SlotCount - 1, Addr: bn.Addr()}}
	a.SetSlots(ranges)
	bn.SetSlots(ranges)
	// foo (12182), hello (866), bar (5061); {t}x and {t}y share a slot.
	keys := []string{"foo", "hello", "bar", "{t}x", "{t}y"}
	node := func(k string) *fakeresp.Server {
		if Slot(b(k)) < 8192 {
			return a
		}
		return bn
	}
	for _, k := range keys {
		node(k).Set(k, "v-"+k)
	}
	c := newClient(t, Options{Addrs: []string{a.Addr()}})
	res := c.Batch(ctxT(t), Credentials{}, []Cmd{
		cmd("GET", "foo"),
		cmd("SET", "hello", "new"),
		mgetCmd("foo", "hello", "missing", "{t}y", "bar", "{t}x"),
		cmd("GET", "hello"),
		cmd("GET", "bar"),
	})
	for i, r := range res {
		if r.Err != nil {
			t.Fatalf("result %d: %v", i, r.Err)
		}
	}
	if string(res[0].Value.Str) != "v-foo" || string(res[3].Value.Str) != "new" || string(res[4].Value.Str) != "v-bar" {
		t.Errorf("results %+v", res)
	}
	got := []string{}
	for _, v := range res[2].Value.Array {
		got = append(got, string(v.Str))
	}
	if want := []string{"v-foo", "new", "", "v-{t}y", "v-bar", "v-{t}x"}; !slices.Equal(got, want) || !res[2].Value.Array[2].Null {
		t.Errorf("MGET = %q, want %q", got, want)
	}
	for _, f := range []*fakeresp.Server{a, bn} {
		for _, c := range f.Log() {
			if c[0] == "CLUSTER" {
				continue
			}
			for _, k := range c[1:] {
				if c[0] == "SET" && k != c[1] {
					break
				}
				if node(k) != f {
					t.Errorf("%v reached the node that does not own %q", c, k)
				}
			}
			if c[0] == "MGET" {
				s := Slot(b(c[1]))
				for _, k := range c[2:] {
					if Slot(b(k)) != s {
						t.Errorf("cross-slot MGET sent: %v", c)
					}
				}
			}
		}
	}
	// hello's SET and GET went to its node in request order.
	var helloCmds []string
	for _, c := range commands(node("hello")) {
		if strings.HasSuffix(c, "hello") || strings.Contains(c, "hello ") {
			helloCmds = append(helloCmds, c)
		}
	}
	if !slices.Equal(helloCmds[:2], []string{"SET hello new", "MGET hello"}) || helloCmds[len(helloCmds)-1] != "GET hello" {
		t.Errorf("commands naming hello: %q", helloCmds)
	}
}

func TestBatchFollowsMoved(t *testing.T) {
	a, bn, c := twoNodes(t)
	s := Slot(b("k"))
	a.SetIntercept(func(_ *fakeresp.Conn, args []string) []byte {
		if len(args) > 1 && args[1] == "k" {
			return fakeresp.Err("MOVED " + itoa(s) + " " + bn.Addr())
		}
		if len(args) > 1 && args[1] == "bad" {
			return fakeresp.Err("ERR something else")
		}
		return nil
	})
	bn.Set("k", "on-b")
	a.Set("other", "on-a")
	res := c.Batch(ctxT(t), Credentials{}, []Cmd{cmd("GET", "other"), cmd("GET", "k"), cmd("GET", "bad"), mgetCmd("k")})
	if string(res[0].Value.Str) != "on-a" || string(res[1].Value.Str) != "on-b" {
		t.Errorf("results %+v", res)
	}
	if res[2].Value.Kind != KindError || countKey(a, "GET", "bad") != 1 {
		t.Errorf("a plain error reply = %+v, sent %d times; want it returned after one send", res[2].Value, countKey(a, "GET", "bad"))
	}
	if res[3].Err != nil || len(res[3].Value.Array) != 1 || string(res[3].Value.Array[0].Str) != "on-b" {
		t.Errorf("MGET after MOVED = %+v", res[3])
	}
}

func TestBatchNodeFailureIsPerCommand(t *testing.T) {
	a, bn := startFake(t), startFake(t)
	ranges := []fakeresp.SlotRange{{From: 0, To: 8191, Addr: a.Addr()}, {From: 8192, To: SlotCount - 1, Addr: bn.Addr()}}
	a.SetSlots(ranges)
	bn.SetSlots(ranges)
	a.Set("hello", "on-a") // slot 866
	c := newClient(t, Options{Addrs: []string{a.Addr()}})
	if err := c.Refresh(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	bn.Close()
	res := c.Batch(ctxT(t), Credentials{}, []Cmd{cmd("GET", "foo"), cmd("GET", "hello"), mgetCmd("hello", "foo")})
	if res[0].Err == nil {
		t.Error("GET on the closed node succeeded")
	}
	if res[1].Err != nil || string(res[1].Value.Str) != "on-a" {
		t.Errorf("GET on the live node = %+v", res[1])
	}
	if res[2].Err == nil {
		t.Error("an MGET with a key on the closed node succeeded")
	}
}
