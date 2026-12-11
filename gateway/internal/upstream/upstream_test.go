// Tests of the upstream client against the fake RESP server: the reply
// parser, hash slots, authentication, pooling, cluster redirects (MOVED,
// ASK, TRYAGAIN), slot-split MGET and subscriptions.

package upstream

import (
	"bufio"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/fakeresp"
)

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func startFake(t *testing.T) *fakeresp.Server {
	t.Helper()
	s, err := fakeresp.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func newClient(t *testing.T, opts Options) *Client {
	t.Helper()
	c, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func b(s string) []byte { return []byte(s) }

func TestSlot(t *testing.T) {
	if got := crc16(b("123456789")); got != 0x31C3 {
		t.Errorf("crc16(123456789) = %#x, want 0x31c3", got)
	}
	for key, want := range map[string]int{"foo": 12182, "bar": 5061, "hello": 866} {
		if got := Slot(b(key)); got != want {
			t.Errorf("Slot(%q) = %d, want %d", key, got, want)
		}
	}
	if Slot(b("{user1000}.following")) != Slot(b("{user1000}.followers")) {
		t.Error("keys with the same hash tag are in different slots")
	}
	if Slot(b("{user1000}.following")) != Slot(b("user1000")) {
		t.Error("the hash tag is not what is hashed")
	}
	// An empty tag hashes the whole key; only the first '{' counts.
	if Slot(b("foo{}{bar}")) != int(crc16(b("foo{}{bar}")))&(SlotCount-1) {
		t.Error("empty hash tag not ignored")
	}
	if Slot(b("foo{{bar}}zap")) != Slot(b("{bar")) {
		t.Error("foo{{bar}}zap must hash \"{bar\"")
	}
}

func TestReadValue(t *testing.T) {
	in := "+OK\r\n-ERR bad\r\n:42\r\n$3\r\nabc\r\n$-1\r\n*2\r\n$1\r\nx\r\n:-7\r\n*-1\r\n$0\r\n\r\n"
	r := bufio.NewReader(strings.NewReader(in))
	want := []Value{
		{Kind: KindStatus, Str: b("OK")},
		{Kind: KindError, Str: b("ERR bad")},
		{Kind: KindInt, Int: 42},
		{Kind: KindBulk, Str: b("abc")},
		{Kind: KindBulk, Null: true},
		{Kind: KindArray, Array: []Value{{Kind: KindBulk, Str: b("x")}, {Kind: KindInt, Int: -7}}},
		{Kind: KindArray, Null: true},
		{Kind: KindBulk, Str: b("")},
	}
	for i, w := range want {
		v, err := readValue(r)
		if err != nil {
			t.Fatalf("value %d: %v", i, err)
		}
		if v.Kind != w.Kind || string(v.Str) != string(w.Str) || v.Int != w.Int || v.Null != w.Null || len(v.Array) != len(w.Array) {
			t.Errorf("value %d = %+v, want %+v", i, v, w)
		}
	}
	for _, bad := range []string{"?x\r\n", "$5\r\nab\r\n", "$-2\r\n", ":x\r\n", "+OK\n", "$99999999999\r\n", "*2000000\r\n"} {
		if _, err := readValue(bufio.NewReader(strings.NewReader(bad))); err == nil {
			t.Errorf("readValue(%q) succeeded", bad)
		}
	}
}

func TestAppendCommand(t *testing.T) {
	got := string(appendCommand(nil, [][]byte{b("SET"), b("k"), b("a\r\nb")}))
	want := "*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$4\r\na\r\nb\r\n"
	if got != want {
		t.Errorf("appendCommand = %q, want %q", got, want)
	}
}

func TestStandaloneWithAuth(t *testing.T) {
	f := startFake(t)
	f.SetUsers(map[string]string{"default": "pw", "app": "apppw"})
	c := newClient(t, Options{Addrs: []string{f.Addr()}, Credentials: Credentials{Password: "pw"}})
	ctx := ctxT(t)
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if c.Cluster() {
		t.Error("standalone fake reported as a cluster")
	}
	app := Credentials{User: "app", Password: "apppw"}
	if v, err := c.Do(ctx, app, b("k"), b("SET"), b("k"), b("v")); err != nil || v.Err() != nil {
		t.Fatalf("SET: %v %v", v, err)
	}
	v, err := c.Do(ctx, app, b("k"), b("GET"), b("k"))
	if err != nil || string(v.Str) != "v" {
		t.Fatalf("GET = %q, %v", v.Str, err)
	}
	_, err = c.Do(ctx, Credentials{User: "app", Password: "wrong"}, b("k"), b("GET"), b("k"))
	var e Error
	if !errors.As(err, &e) || e.Prefix() != "WRONGPASS" {
		t.Fatalf("wrong password: err = %v, want WRONGPASS", err)
	}
	if strings.Contains(err.Error(), "wrong") {
		t.Errorf("error %q contains the password", err)
	}
}

func TestPoolReusesConnections(t *testing.T) {
	f := startFake(t)
	f.SetUsers(map[string]string{"default": "pw"})
	c := newClient(t, Options{Addrs: []string{f.Addr()}, Credentials: Credentials{Password: "pw"}})
	ctx := ctxT(t)
	for range 20 {
		if _, err := c.Do(ctx, Credentials{Password: "pw"}, b("k"), b("GET"), b("k")); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.Count("AUTH"); n != 1 {
		t.Errorf("AUTH sent %d times for 20 sequential commands, want 1", n)
	}
}

func TestStaleIdleConnectionIsReplaced(t *testing.T) {
	f := startFake(t)
	c := newClient(t, Options{Addrs: []string{f.Addr()}})
	ctx := ctxT(t)
	f.Set("k", "v")
	if _, err := c.Do(ctx, Credentials{}, b("k"), b("GET"), b("k")); err != nil {
		t.Fatal(err)
	}
	f.DropConns()
	time.Sleep(50 * time.Millisecond)
	v, err := c.Do(ctx, Credentials{}, b("k"), b("GET"), b("k"))
	if err != nil || string(v.Str) != "v" {
		t.Fatalf("GET after the server dropped the idle connection = %q, %v", v.Str, err)
	}
}

// twoNodes starts fakes a and b and a client whose map puts every slot on a.
func twoNodes(t *testing.T) (a, bn *fakeresp.Server, c *Client) {
	t.Helper()
	a, bn = startFake(t), startFake(t)
	a.SetSlots([]fakeresp.SlotRange{{From: 0, To: SlotCount - 1, Addr: a.Addr()}})
	c = newClient(t, Options{Addrs: []string{a.Addr()}})
	if err := c.Refresh(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if !c.Cluster() {
		t.Fatal("client did not see a cluster")
	}
	return a, bn, c
}

func countKey(f *fakeresp.Server, cmd, key string) int {
	n := 0
	for _, a := range f.Log() {
		if strings.EqualFold(a[0], cmd) && len(a) > 1 && a[1] == key {
			n++
		}
	}
	return n
}

func TestMovedIsFollowedAndRemembered(t *testing.T) {
	a, bn, c := twoNodes(t)
	s := Slot(b("k"))
	// The slot moves to b; a now says so in CLUSTER SLOTS and in MOVED.
	a.SetSlots([]fakeresp.SlotRange{
		{From: 0, To: s - 1, Addr: a.Addr()},
		{From: s, To: s, Addr: bn.Addr()},
		{From: s + 1, To: SlotCount - 1, Addr: a.Addr()},
	})
	a.SetIntercept(func(_ *fakeresp.Conn, args []string) []byte {
		if len(args) > 1 && args[1] == "k" {
			return fakeresp.Err("MOVED " + itoa(s) + " " + bn.Addr())
		}
		return nil
	})
	bn.Set("k", "on-b")
	ctx := ctxT(t)
	for i := range 3 {
		v, err := c.Do(ctx, Credentials{}, b("k"), b("GET"), b("k"))
		if err != nil || string(v.Str) != "on-b" {
			t.Fatalf("GET %d = %q, %v", i, v.Str, err)
		}
	}
	if n := countKey(a, "GET", "k"); n != 1 {
		t.Errorf("a got GET k %d times, want 1 (the map must remember the MOVED)", n)
	}
	if n := countKey(bn, "GET", "k"); n != 3 {
		t.Errorf("b got GET k %d times, want 3", n)
	}
}

func TestMovedWithEmptyHost(t *testing.T) {
	slot, addr, ok := parseRedirect("MOVED 12 :6380", "10.1.2.3:7000")
	if !ok || slot != 12 || addr != "10.1.2.3:6380" {
		t.Errorf("parseRedirect = %d %q %v", slot, addr, ok)
	}
	if _, _, ok := parseRedirect("MOVED x 1.2.3.4:5", ""); ok {
		t.Error("bad slot accepted")
	}
	if _, _, ok := parseRedirect("MOVED 99999 1.2.3.4:5", ""); ok {
		t.Error("slot out of range accepted")
	}
}

func TestAskSendsAskingAndKeepsTheMap(t *testing.T) {
	a, bn, c := twoNodes(t)
	s := Slot(b("k"))
	a.SetIntercept(func(_ *fakeresp.Conn, args []string) []byte {
		if len(args) > 1 && args[1] == "k" {
			return fakeresp.Err("ASK " + itoa(s) + " " + bn.Addr())
		}
		return nil
	})
	bn.SetIntercept(func(cn *fakeresp.Conn, args []string) []byte {
		if len(args) > 1 && args[1] == "k" && !cn.Asking {
			return fakeresp.Err("MOVED " + itoa(s) + " " + a.Addr())
		}
		return nil
	})
	bn.Set("k", "importing")
	ctx := ctxT(t)
	for i := range 2 {
		v, err := c.Do(ctx, Credentials{}, b("k"), b("GET"), b("k"))
		if err != nil || string(v.Str) != "importing" {
			t.Fatalf("GET %d = %q, %v", i, v.Str, err)
		}
	}
	if n := countKey(a, "GET", "k"); n != 2 {
		t.Errorf("a got GET k %d times, want 2 (ASK must not change the map)", n)
	}
	if n := bn.Count("ASKING"); n != 2 {
		t.Errorf("b got ASKING %d times, want 2", n)
	}
}

func TestTryAgainIsRetried(t *testing.T) {
	f := startFake(t)
	tries := 0
	f.SetIntercept(func(_ *fakeresp.Conn, args []string) []byte {
		if strings.EqualFold(args[0], "GET") {
			tries++
			if tries == 1 {
				return fakeresp.Err("TRYAGAIN Multiple keys request during rehashing of slot")
			}
		}
		return nil
	})
	f.Set("k", "v")
	c := newClient(t, Options{Addrs: []string{f.Addr()}})
	v, err := c.Do(ctxT(t), Credentials{}, b("k"), b("GET"), b("k"))
	if err != nil || string(v.Str) != "v" {
		t.Fatalf("GET = %q, %v", v.Str, err)
	}
}

func TestRedirectLoopIsBounded(t *testing.T) {
	f := startFake(t)
	f.SetIntercept(func(_ *fakeresp.Conn, args []string) []byte {
		if strings.EqualFold(args[0], "GET") {
			return fakeresp.Err("MOVED 1 " + f.Addr())
		}
		return nil
	})
	c := newClient(t, Options{Addrs: []string{f.Addr()}, MaxRedirects: 3})
	v, err := c.Do(ctxT(t), Credentials{}, b("k"), b("GET"), b("k"))
	if err != nil || v.Kind != KindError {
		t.Fatalf("GET = %+v, %v; want the MOVED error after the hop limit", v, err)
	}
	if n := f.Count("GET"); n != 4 {
		t.Errorf("GET sent %d times, want 4 (1 + 3 redirects)", n)
	}
}

func TestMGetSplitsBySlot(t *testing.T) {
	a, bn := startFake(t), startFake(t)
	ranges := []fakeresp.SlotRange{{From: 0, To: 8191, Addr: a.Addr()}, {From: 8192, To: SlotCount - 1, Addr: bn.Addr()}}
	a.SetSlots(ranges)
	bn.SetSlots(ranges)
	keys := []string{"foo", "bar", "hello", "{t}x", "{t}y", "missing"}
	for _, k := range keys[:5] {
		if Slot(b(k)) < 8192 {
			a.Set(k, "v-"+k)
		} else {
			bn.Set(k, "v-"+k)
		}
	}
	c := newClient(t, Options{Addrs: []string{a.Addr()}})
	bk := make([][]byte, len(keys))
	for i, k := range keys {
		bk[i] = b(k)
	}
	out, err := c.MGet(ctxT(t), Credentials{}, bk)
	if err != nil {
		t.Fatal(err)
	}
	for i, k := range keys[:5] {
		if string(out[i].Str) != "v-"+k {
			t.Errorf("MGET[%d] (%s) = %q", i, k, out[i].Str)
		}
	}
	if !out[5].Null {
		t.Errorf("MGET of a missing key = %+v, want null", out[5])
	}
	for _, f := range []*fakeresp.Server{a, bn} {
		for _, cmd := range f.Log() {
			if cmd[0] != "MGET" {
				continue
			}
			s := Slot(b(cmd[1]))
			for _, k := range cmd[2:] {
				if Slot(b(k)) != s {
					t.Errorf("cross-slot MGET sent: %v", cmd)
				}
			}
		}
	}
	if a.Count("MGET")+bn.Count("MGET") != 5 {
		t.Errorf("MGET commands = %d, want 5 (one per slot; {t}x and {t}y share one)", a.Count("MGET")+bn.Count("MGET"))
	}
}

func TestMGetFollowsMovedPerGroup(t *testing.T) {
	a, bn, c := twoNodes(t)
	a.SetIntercept(func(_ *fakeresp.Conn, args []string) []byte {
		if args[0] == "MGET" && slices.Contains(args, "bar") {
			return fakeresp.Err("MOVED " + itoa(Slot(b("bar"))) + " " + bn.Addr())
		}
		return nil
	})
	a.Set("foo", "1")
	bn.Set("bar", "2")
	out, err := c.MGet(ctxT(t), Credentials{}, [][]byte{b("foo"), b("bar")})
	if err != nil || string(out[0].Str) != "1" || string(out[1].Str) != "2" {
		t.Fatalf("MGET = %+v, %v", out, err)
	}
}

func TestSubscribeAndPublish(t *testing.T) {
	f := startFake(t)
	c := newClient(t, Options{Addrs: []string{f.Addr()}})
	ctx := ctxT(t)
	sub, err := c.Subscribe(ctx, Credentials{}, b("news"))
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	n, err := c.Publish(ctx, Credentials{}, b("news"), b("hi"))
	if err != nil || n != 1 {
		t.Fatalf("PUBLISH = %d, %v", n, err)
	}
	select {
	case m := <-sub.Messages():
		if string(m.Channel) != "news" || string(m.Payload) != "hi" {
			t.Errorf("message = %s %s", m.Channel, m.Payload)
		}
	case <-ctx.Done():
		t.Fatal("no message")
	}
	f.Close()
	select {
	case _, ok := <-sub.Messages():
		if ok {
			t.Fatal("message after the server closed")
		}
		if sub.Err() == nil {
			t.Error("Err is nil after the upstream went away")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("subscription did not end when the server closed")
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
