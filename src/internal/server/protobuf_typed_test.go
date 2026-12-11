// Tests of the protobuf port's typed operations: each must answer as the
// command it stands for does over RESP, go through the same command path, and
// be refused cleanly when malformed.
package server_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/pbwire"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// pbMsg builds the message of a typed operation.
type pbMsg []byte

func (m pbMsg) b(num int, s string) pbMsg  { return pbwire.AppendBytesField(m, num, []byte(s)) }
func (m pbMsg) v(num int, v uint64) pbMsg  { return pbwire.AppendVarintField(m, num, v) }
func (m pbMsg) sub(num int, s pbMsg) pbMsg { return pbwire.AppendBytesField(m, num, s) }
func pbKey(key string) pbMsg               { return pbMsg(nil).b(1, key) }
func pbZigzag(v int64) uint64              { return uint64(v<<1) ^ uint64(v>>63) }
func pbPair(key, value string) pbMsg       { return pbMsg(nil).b(1, key).b(2, value) }
func pbKeys(keys ...string) (m pbMsg) {
	for _, k := range keys {
		m = m.b(1, k)
	}
	return m
}

// sendOp sends one typed operation.
func (c *pbClient) sendOp(op pbwire.Op, body pbMsg) {
	c.t.Helper()
	if _, err := c.conn.Write(pbwire.AppendOpRequest(nil, op, body)); err != nil {
		c.t.Fatalf("write: %v", err)
	}
}

// doOp sends one typed operation and returns its rendered reply.
func (c *pbClient) doOp(op pbwire.Op, body pbMsg) string {
	c.t.Helper()
	c.sendOp(op, body)
	return c.next()
}

// typedCase is a typed operation and the command it stands for.
type typedCase struct {
	op   pbwire.Op
	body pbMsg
	cmd  []string
}

// typedCases covers every operation and option the server accepts today.
func typedCases() []typedCase {
	return []typedCase{
		{pbwire.OpGet, pbKey("s"), []string{"GET", "s"}},
		{pbwire.OpSet, pbPair("s", "v1"), []string{"SET", "s", "v1"}},
		{pbwire.OpGet, pbKey("s"), []string{"GET", "s"}},
		{pbwire.OpSet, pbPair("s", "v2").v(6, 1), []string{"SET", "s", "v2", "GET"}},
		{pbwire.OpSet, pbPair("s", "v3").v(4, 1), []string{"SET", "s", "v3", "NX"}},
		{pbwire.OpSet, pbPair("new", "v").v(4, 1), []string{"SET", "new", "v", "NX"}},
		{pbwire.OpSet, pbPair("none", "v").v(4, 2), []string{"SET", "none", "v", "XX"}},
		{pbwire.OpSet, pbPair("s", "v4").v(4, 2).v(6, 1), []string{"SET", "s", "v4", "XX", "GET"}},
		{pbwire.OpSet, pbPair("t", "v").v(3, 100_000), []string{"SET", "t", "v", "PX", "100000"}},
		{pbwire.OpSet, pbPair("t", "w").v(7, 1), []string{"SET", "t", "w", "KEEPTTL"}},
		{pbwire.OpSet, pbPair("t", "w").v(3, 10).v(7, 1), []string{"SET", "t", "w", "PX", "10", "KEEPTTL"}},
		{pbwire.OpSet, pbPair("bin", "a\r\nb\x00\xff"), []string{"SET", "bin", "a\r\nb\x00\xff"}},
		{pbwire.OpSet, pbKey("empty"), []string{"SET", "empty", ""}},
		{pbwire.OpMGet, pbKeys("s", "nope", "bin", "empty"), []string{"MGET", "s", "nope", "bin", "empty"}},
		{pbwire.OpMGet, nil, []string{"MGET"}},
		{pbwire.OpMSet, pbMsg(nil).sub(1, pbPair("a", "1")).sub(1, pbPair("b", "2")), []string{"MSET", "a", "1", "b", "2"}},
		{pbwire.OpMSet, pbMsg(nil).sub(1, pbPair("a", "1")).sub(1, pbKey("b")), []string{"MSET", "a", "1", "b", ""}},
		{pbwire.OpMSet, nil, []string{"MSET"}},
		{pbwire.OpExists, pbKeys("a", "a", "nope"), []string{"EXISTS", "a", "a", "nope"}},
		{pbwire.OpIncr, pbKey("n"), []string{"INCR", "n"}},
		{pbwire.OpIncrBy, pbKey("n").v(2, pbZigzag(41)), []string{"INCRBY", "n", "41"}},
		{pbwire.OpIncrBy, pbKey("n").v(2, pbZigzag(-50)), []string{"INCRBY", "n", "-50"}},
		{pbwire.OpIncrBy, pbKey("n"), []string{"INCRBY", "n", "0"}},
		{pbwire.OpIncr, pbKey("s"), []string{"INCR", "s"}},
		{pbwire.OpIncrBy, pbKey("n").v(2, pbZigzag(1<<62)), []string{"INCRBY", "n", strconv.FormatInt(1<<62, 10)}},
		{pbwire.OpIncrBy, pbKey("n").v(2, pbZigzag(1<<62)), []string{"INCRBY", "n", strconv.FormatInt(1<<62, 10)}},
		{pbwire.OpTTL, pbKey("a"), []string{"PTTL", "a"}},
		{pbwire.OpTTL, pbKey("nope"), []string{"PTTL", "nope"}},
		{pbwire.OpExpire, pbKey("a").v(2, 500_000), []string{"PEXPIRE", "a", "500000"}},
		{pbwire.OpExpire, pbKey("nope").v(2, 500_000), []string{"PEXPIRE", "nope", "500000"}},
		{pbwire.OpExpire, pbKey("b"), []string{"PEXPIRE", "b", "0"}},
		{pbwire.OpExists, pbKeys("b"), []string{"EXISTS", "b"}},
		{pbwire.OpGet, pbKey("h"), []string{"GET", "h"}}, // WRONGTYPE after the HSET below
		{pbwire.OpDel, pbKeys("a", "s", "nope"), []string{"DEL", "a", "s", "nope"}},
		{pbwire.OpDel, nil, []string{"DEL"}},
		{pbwire.OpMGet, pbKeys("a", "s"), []string{"MGET", "a", "s"}},
	}
}

func TestProtobufTyped_SameRepliesAsRESP(t *testing.T) {
	for _, version := range []string{"2", "3"} {
		t.Run("RESP"+version, func(t *testing.T) {
			_, respAddr, _ := startProtobuf(t, nil)
			_, _, pbAddr := startProtobuf(t, nil)
			r := testutil.MustDial(t, respAddr)
			p := dialPB(t, pbAddr)
			if version == "3" {
				if _, err := r.Do("HELLO", "3"); err != nil {
					t.Fatal(err)
				}
				p.do("HELLO", "3")
			}
			r.DoS("HSET", "h", "f", "v")
			p.do("HSET", "h", "f", "v")
			for _, tc := range typedCases() {
				want, got := r.DoS(tc.cmd...), p.doOp(tc.op, tc.body)
				if strings.HasPrefix(tc.cmd[0], "PTTL") && strings.HasPrefix(want, ":") && want != ":-1" && want != ":-2" {
					want, got = want[:2], got[:2] // milliseconds elapse
				}
				if got != want {
					t.Errorf("%q: protobuf %s, RESP %s", tc.cmd, got, want)
				}
			}
			// The same data, read back through args.
			for _, k := range []string{"s", "t", "bin", "empty", "n", "a", "b", "new", "none"} {
				if want, got := r.DoS("GET", k), p.do("GET", k); got != want {
					t.Errorf("GET %s: protobuf %s, RESP %s", k, got, want)
				}
			}
		})
	}
}

func TestProtobufTyped_TTLIsMilliseconds(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, nil)
	p := dialPB(t, addr)
	if got := p.doOp(pbwire.OpSet, pbPair("k", "v").v(3, 60_000)); got != "+OK" {
		t.Fatal(got)
	}
	got := p.doOp(pbwire.OpTTL, pbKey("k"))
	if ms, err := strconv.Atoi(strings.TrimPrefix(got, ":")); err != nil || ms <= 50_000 || ms > 60_000 {
		t.Fatalf("Ttl after a 60 s Set: %s", got)
	}
	if got := testutil.MustDial(t, respAddr).DoS("TTL", "k"); got != ":60" && got != ":59" {
		t.Fatalf("TTL over RESP: %s", got)
	}
}

func TestProtobufTyped_Refusals(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, nil)
	frame := func(m pbMsg) []byte { return append(binaryUvarint(len(m)), m...) }
	for name, tc := range map[string]struct {
		in   []byte
		want string
	}{
		"args and op":      {frame(pbMsg(nil).b(1, "GET").b(1, "k").sub(2, pbKey("k"))), "both args and an operation"},
		"two ops":          {frame(pbMsg(nil).sub(2, pbKey("k")).sub(7, pbKey("k"))), "more than one operation"},
		"unknown enum":     {pbwire.AppendOpRequest(nil, pbwire.OpSet, pbPair("k", "v").v(4, 9)), "unknown Set.condition 9"},
		"unknown compress": {pbwire.AppendOpRequest(nil, pbwire.OpSet, pbPair("k", "v").v(5, 3)), "unknown Set.compression 3"},
		"missing key":      {pbwire.AppendOpRequest(nil, pbwire.OpGet, nil), "Get without a key"},
		"set missing key":  {pbwire.AppendOpRequest(nil, pbwire.OpSet, pbMsg(nil).b(2, "v")), "Set without a key"},
		"unknown field":    {pbwire.AppendOpRequest(nil, pbwire.OpGet, pbKey("k").b(9, "x")), "invalid protobuf request"},
		"unknown op":       {frame(pbMsg(nil).sub(15, pbKey("k"))), "invalid protobuf request"},
	} {
		c := dialPB(t, addr)
		// A good request first: it is answered before the refusal.
		c.send("PING")
		if _, err := c.conn.Write(tc.in); err != nil {
			t.Fatal(err)
		}
		if got := c.next(); got != "+PONG" {
			t.Errorf("%s: PING got %s", name, got)
		}
		if got := c.next(); !strings.HasPrefix(got, "-ERR Protocol error") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: got %s, want %q", name, got, tc.want)
		}
		if !c.closed() {
			t.Errorf("%s: left open", name)
		}
	}
	// Nothing ran.
	if got := testutil.MustDial(t, respAddr).DoS("DBSIZE"); got != ":0" {
		t.Fatalf("DBSIZE %s", got)
	}
}

// binaryUvarint is n as a protobuf varint.
func binaryUvarint(n int) []byte {
	var b []byte
	for n >= 0x80 {
		b = append(b, byte(n)|0x80)
		n >>= 7
	}
	return append(b, byte(n))
}

func TestProtobufTyped_PipelineMixedWithArgs(t *testing.T) {
	_, _, addr := startProtobuf(t, nil)
	c := dialPB(t, addr)
	var req []byte
	const n = 3000
	for i := range n {
		key := "k" + strconv.Itoa(i)
		req = pbwire.AppendOpRequest(req, pbwire.OpSet, pbPair(key, strconv.Itoa(i)))
		req = pbwire.AppendRequestStrings(req, "GET", key)
		req = pbwire.AppendOpRequest(req, pbwire.OpIncrBy, pbKey(key).v(2, pbZigzag(-1)))
		req = pbwire.AppendRequestStrings(req, "INCR", "total")
		req = pbwire.AppendOpRequest(req, pbwire.OpGet, pbKey(key))
	}
	go func() { _, _ = c.conn.Write(req) }()
	for i := range n {
		want := []string{"+OK", strconv.Quote(strconv.Itoa(i)), ":" + strconv.Itoa(i-1), ":" + strconv.Itoa(i+1),
			strconv.Quote(strconv.Itoa(i - 1))}
		for j, w := range want {
			if got := c.next(); got != w {
				t.Fatalf("request %d.%d: got %s, want %s", i, j, got, w)
			}
		}
	}
}

func TestProtobufTyped_MultiExec(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, nil)
	c := dialPB(t, addr)
	if got := c.do("MULTI"); got != "+OK" {
		t.Fatal(got)
	}
	for _, op := range []struct {
		op   pbwire.Op
		body pbMsg
	}{
		{pbwire.OpSet, pbPair("k", "v")},
		{pbwire.OpIncr, pbKey("n")},
		{pbwire.OpIncrBy, pbKey("n").v(2, pbZigzag(9))},
		{pbwire.OpMGet, pbKeys("k", "n")},
		{pbwire.OpDel, pbKeys("k")},
	} {
		if got := c.doOp(op.op, op.body); got != "+QUEUED" {
			t.Fatalf("queued %d: %s", op.op, got)
		}
	}
	if got, want := c.do("EXEC"), `*[+OK, :1, :10, *["v", "10"], :1]`; got != want {
		t.Fatalf("EXEC: %s, want %s", got, want)
	}
	r := testutil.MustDial(t, respAddr)
	if got := r.DoS("EXISTS", "k"); got != ":0" {
		t.Fatal(got)
	}
	if got := r.DoS("GET", "n"); got != `"10"` {
		t.Fatal(got)
	}
	// A WATCH broken by a typed write on another connection aborts EXEC.
	w := dialPB(t, addr)
	w.do("WATCH", "n")
	w.do("MULTI")
	w.doOp(pbwire.OpIncr, pbKey("n"))
	if got := c.doOp(pbwire.OpIncr, pbKey("n")); got != ":11" {
		t.Fatal(got)
	}
	if got := w.do("EXEC"); got != "(nil-array)" {
		t.Fatalf("EXEC after a touched WATCH: %s", got)
	}
}

func TestProtobufTyped_ACL(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, nil)
	admin := testutil.MustDial(t, respAddr)
	if got := admin.DoS("ACL", "SETUSER", "reader", "on", ">pw", "~ok:*", "+get", "+mget"); got != "+OK" {
		t.Fatal(got)
	}
	c := dialPB(t, addr)
	if got := c.do("AUTH", "reader", "pw"); got != "+OK" {
		t.Fatal(got)
	}
	for name, tc := range map[string]struct {
		op   pbwire.Op
		body pbMsg
		want string
	}{
		"allowed get":      {pbwire.OpGet, pbKey("ok:1"), "(nil)"},
		"allowed mget":     {pbwire.OpMGet, pbKeys("ok:1", "ok:2"), "*[(nil), (nil)]"},
		"key not allowed":  {pbwire.OpGet, pbKey("other"), "-NOPERM"},
		"mget one denied":  {pbwire.OpMGet, pbKeys("ok:1", "other"), "-NOPERM"},
		"set not allowed":  {pbwire.OpSet, pbPair("ok:1", "v"), "-NOPERM"},
		"incr not allowed": {pbwire.OpIncr, pbKey("ok:n"), "-NOPERM"},
		"del not allowed":  {pbwire.OpDel, pbKeys("ok:1"), "-NOPERM"},
	} {
		if got := c.doOp(tc.op, tc.body); !strings.HasPrefix(got, tc.want) {
			t.Errorf("%s: got %s, want %s", name, got, tc.want)
		}
	}
	// The denial is logged as the command it stands for.
	if got := admin.DoS("ACL", "LOG"); !strings.Contains(got, "set") {
		t.Errorf("ACL LOG does not name SET: %.300s", got)
	}
}

// A typed write reaches MONITOR and keyspace notifications as the command it
// stands for.
func TestProtobufTyped_SeenAsCommand(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, nil)
	m := testutil.MustDial(t, respAddr)
	if got := m.DoS("MONITOR"); got != "+OK" {
		t.Fatal(got)
	}
	c := dialPB(t, addr)
	if got := c.doOp(pbwire.OpSet, pbPair("k", "v").v(3, 5000).v(4, 1)); got != "+OK" {
		t.Fatal(got)
	}
	v, err := m.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := testutil.Render(v, false); !strings.Contains(got, `"SET" "k" "v" "PX" "5000" "NX"`) {
		t.Fatalf("MONITOR: %s", got)
	}
}
