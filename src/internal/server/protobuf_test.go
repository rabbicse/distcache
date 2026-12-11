// Tests of the protobuf port: that it answers like the RESP port and that
// every protection of the RESP port applies to it.
package server_test

import (
	"bufio"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/pbwire"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// freePort returns a TCP port that was free a moment ago.
func freePort(t testing.TB) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

// startProtobuf starts a server with the protobuf port on.
func startProtobuf(t testing.TB, mutate func(c *config.Config)) (s *server.Server, respAddr, pbAddr string) {
	t.Helper()
	port := freePort(t)
	s, respAddr = testutil.StartServer(t, func(c *config.Config) {
		c.ProtobufPort = port
		if mutate != nil {
			mutate(c)
		}
	})
	return s, respAddr, net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}

// pbClient is a synchronous client of the protobuf port.
type pbClient struct {
	t    testing.TB
	conn net.Conn
	br   *bufio.Reader
}

func dialPB(t testing.TB, addr string) *pbClient {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &pbClient{t: t, conn: conn, br: bufio.NewReader(conn)}
}

func (c *pbClient) send(args ...string) {
	c.t.Helper()
	if _, err := c.conn.Write(pbwire.AppendRequestStrings(nil, args...)); err != nil {
		c.t.Fatalf("write: %v", err)
	}
}

func (c *pbClient) read() (resp.Value, error) {
	_ = c.conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	return pbwire.ReadReply(c.br)
}

func (c *pbClient) next() string {
	c.t.Helper()
	v, err := c.read()
	if err != nil {
		return "IOERR " + err.Error()
	}
	return testutil.Render(v, false)
}

func (c *pbClient) do(args ...string) string {
	c.t.Helper()
	c.send(args...)
	return c.next()
}

// closed reports that the server has closed the connection.
func (c *pbClient) closed() bool {
	_, err := c.read()
	var ne net.Error
	return err != nil && !(errors.As(err, &ne) && ne.Timeout())
}

// parityCommands exercises every reply type. The same sequence runs against
// two fresh servers, one over each port.
func parityCommands() [][]string {
	big := strings.Repeat("v", 200_000)
	cmds := [][]string{
		{"PING"}, {"PING", "hello"}, {"ECHO", ""},
		{"SET", "k", "v"}, {"GET", "k"}, {"GET", "missing"},
		{"SET", "bin", "a\r\nb\x00\xff"}, {"GET", "bin"},
		{"SET", "big", big}, {"GET", "big"}, {"STRLEN", "big"},
		{"INCR", "n"}, {"DECRBY", "n", "100"}, {"INCRBYFLOAT", "f", "1.5"},
		{"MGET", "k", "missing", "n"},
		{"NOSUCHCOMMAND", "a"}, {"GET"}, {"LPUSH", "k", "x"}, {"SET", "k", "v", "BADOPT"},
		{"HSET", "h", "a", "1", "b", "2"}, {"HGETALL", "h"}, {"HGETALL", "missing"},
		{"SADD", "s", "x"}, {"SMEMBERS", "s"}, {"SISMEMBER", "s", "x"}, {"SMISMEMBER", "s", "x", "y"},
		{"ZADD", "z", "1.5", "a", "2", "b", "+inf", "c"}, {"ZRANGE", "z", "0", "-1", "WITHSCORES"},
		{"ZSCORE", "z", "a"}, {"ZSCORE", "z", "c"}, {"ZSCORE", "z", "nope"},
		{"ZMSCORE", "z", "a", "nope"}, {"ZRANK", "z", "b", "WITHSCORE"},
		{"LPOP", "nolist"}, {"LPOP", "nolist", "2"}, {"BLPOP", "nolist", "0.01"},
		{"XADD", "x", "1-1", "f", "v"}, {"XADD", "x", "2-1", "f", "w"}, {"XRANGE", "x", "-", "+"},
		{"XREAD", "COUNT", "1", "STREAMS", "x", "0"}, {"XINFO", "STREAM", "x"},
		{"GEOADD", "g", "13.361389", "38.115556", "Palermo", "15.087269", "37.502669", "Catania"},
		{"GEODIST", "g", "Palermo", "Catania"}, {"GEOPOS", "g", "Palermo", "none"},
		{"GEOSEARCH", "g", "FROMLONLAT", "15", "37", "BYRADIUS", "200", "km", "ASC", "WITHCOORD", "WITHDIST"},
		{"EVAL", "return {1, {2, 'three', false}, {}, true}", "0"},
		{"EVAL", "return redis.status_reply('FINE')", "0"},
		{"EVAL", "redis.setresp(3) return {double=1.25}", "0"},
		{"EVAL", "return {big_number='123456789012345678901234567890'}", "0"},
		{"EVAL", "return {map={a=1}}", "0"},
		{"EVAL", "return {set={a=true}}", "0"},
		{"EVAL", "redis.setresp(3) return true", "0"},
		{"MULTI"}, {"INCR", "n"}, {"LPOP", "nolist"}, {"EXEC"},
		{"MULTI"}, {"NOSUCH"}, {"EXEC"},
		{"WATCH", "k"}, {"MULTI"}, {"SET", "k", "w"}, {"EXEC"},
		{"CONFIG", "GET", "maxmemory"}, {"MEMORY", "DOCTOR"}, {"LATENCY", "DOCTOR"},
		{"CLIENT", "SETNAME", "x"}, {"CLIENT", "GETNAME"},
		{"CLIENT", "REPLY", "SKIP"}, {"PING", "skipped"}, {"PING", "after"},
		{"SELECT", "1"}, {"DBSIZE"}, {"SELECT", "0"},
		{"COMMAND", "INFO", "get", "nosuch"}, {"COMMAND", "DOCS", "get"},
		{"OBJECT", "ENCODING", "h"}, {"TYPE", "h"}, {"TTL", "k"},
	}
	// A reply long enough to be flushed several times while it is written.
	rpush := []string{"RPUSH", "long"}
	for i := range 20_000 {
		rpush = append(rpush, "element-"+strconv.Itoa(i))
	}
	return append(cmds, rpush, []string{"LRANGE", "long", "0", "-1"}, []string{"PING"})
}

func TestProtobuf_SameRepliesAsRESP(t *testing.T) {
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
				if got := p.do("HELLO", "3"); !strings.HasPrefix(got, "%[") {
					t.Fatalf("HELLO 3: %s", got)
				}
			}
			for _, cmd := range parityCommands() {
				skipped := len(cmd) == 3 && cmd[1] == "REPLY"
				var skippedNext = len(cmd) == 2 && cmd[1] == "skipped"
				if err := r.Send(cmd...); err != nil {
					t.Fatal(err)
				}
				p.send(cmd...)
				if skipped || skippedNext {
					continue
				}
				rv, err := r.Read()
				if err != nil {
					t.Fatalf("%.80q over RESP: %v", cmd, err)
				}
				pv, err := p.read()
				if err != nil {
					t.Fatalf("%.80q over protobuf: %v", cmd, err)
				}
				want, got := testutil.Render(rv, false), testutil.Render(pv, false)
				// Distances are formatted text in RESP3 and numbers here.
				if cmd[0] == "GEODIST" || cmd[0] == "GEOSEARCH" {
					want, got = trimZeros(rv), trimZeros(pv)
				}
				if got != want {
					t.Errorf("%.80q:\n protobuf %.300s\n RESP     %.300s", cmd, got, want)
				}
			}
		})
	}
}

// trimZeros renders a reply with every double in its shortest form.
func trimZeros(v resp.Value) string {
	var fix func(v resp.Value) resp.Value
	fix = func(v resp.Value) resp.Value {
		if v.Type == ',' {
			v.Str = []byte(resp.FormatDouble(v.Float))
		}
		elems := make([]resp.Value, len(v.Elems))
		for i, e := range v.Elems {
			elems[i] = fix(e)
		}
		if v.Elems != nil {
			v.Elems = elems
		}
		return v
	}
	return testutil.Render(fix(v), false)
}

func TestProtobuf_OffByDefault(t *testing.T) {
	if got := config.Default().ProtobufPort; got != 0 {
		t.Fatalf("protobuf-port defaults to %d", got)
	}
}

func TestProtobuf_SharesDataWithRESP(t *testing.T) {
	_, respAddr, pbAddr := startProtobuf(t, nil)
	r, p := testutil.MustDial(t, respAddr), dialPB(t, pbAddr)
	if got := p.do("SET", "k", "from-protobuf"); got != "+OK" {
		t.Fatal(got)
	}
	if got := r.DoS("GET", "k"); got != `"from-protobuf"` {
		t.Fatal(got)
	}
	if got := r.DoS("CONFIG", "GET", "protobuf-port"); !strings.Contains(got, strconv.Itoa(portOf(t, pbAddr))) {
		t.Fatal(got)
	}
	if got := r.DoS("CONFIG", "SET", "protobuf-port", "1"); !strings.HasPrefix(got, "-ERR") {
		t.Fatalf("protobuf-port changed at run time: %s", got)
	}
}

func portOf(t *testing.T, addr string) int {
	t.Helper()
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(p)
	return n
}

func TestProtobuf_Pipeline(t *testing.T) {
	_, _, addr := startProtobuf(t, nil)
	c := dialPB(t, addr)
	var req []byte
	const n = 5000
	for i := range n {
		req = pbwire.AppendRequestStrings(req, "INCR", "n")
		if i%100 == 0 {
			req = pbwire.AppendRequestStrings(req, "SET", "v", strings.Repeat("x", 3000))
		}
	}
	go func() { _, _ = c.conn.Write(req) }()
	for i := range n {
		if got, want := c.next(), ":"+strconv.Itoa(i+1); got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
		if i%100 == 0 {
			if got := c.next(); got != "+OK" {
				t.Fatal(got)
			}
		}
	}
}

func TestProtobuf_RequirePassAndUnauthenticatedLimits(t *testing.T) {
	s, _, addr := startProtobuf(t, func(c *config.Config) { c.SetRequirePass("secret", config.SourceConfigFile) })
	_ = s
	c := dialPB(t, addr)
	if got := c.do("GET", "k"); !strings.HasPrefix(got, "-NOAUTH") {
		t.Fatalf("got %s, want NOAUTH", got)
	}
	if got := c.do("AUTH", "wrong"); !strings.HasPrefix(got, "-WRONGPASS") {
		t.Fatalf("got %s, want WRONGPASS", got)
	}
	// AUTH followed at once by a request only an authenticated client may send.
	req := pbwire.AppendRequestStrings(nil, "AUTH", "secret")
	req = pbwire.AppendRequestStrings(req, "SET", "k", strings.Repeat("v", 100_000))
	if _, err := c.conn.Write(req); err != nil {
		t.Fatal(err)
	}
	if a, b := c.next(), c.next(); a != "+OK" || b != "+OK" {
		t.Fatalf("got %s %s", a, b)
	}

	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"large argument": {[]string{"AUTH", strings.Repeat("p", 20_000)}, "unauthenticated bulk length"},
		"many arguments": {strings.Fields("a b c d e f g h i j k"), "unauthenticated multibulk length"},
		"large request":  {[]string{"AUTH", strings.Repeat("p", 200_000)}, "unauthenticated protobuf message length"},
	} {
		c := dialPB(t, addr)
		// The server may close before the whole request is written.
		_, _ = c.conn.Write(pbwire.AppendRequestStrings(nil, tc.args...))
		if got := c.next(); !strings.Contains(got, tc.want) && !strings.HasPrefix(got, "IOERR") {
			t.Errorf("%s: got %s, want %s", name, got, tc.want)
		}
		if !c.closed() {
			t.Errorf("%s: connection left open", name)
		}
	}
}

func TestProtobuf_ACL(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, nil)
	admin := testutil.MustDial(t, respAddr)
	if got := admin.DoS("ACL", "SETUSER", "reader", "on", ">pw", "~ok:*", "+get"); got != "+OK" {
		t.Fatal(got)
	}
	c := dialPB(t, addr)
	if got := c.do("AUTH", "reader", "pw"); got != "+OK" {
		t.Fatal(got)
	}
	if got := c.do("GET", "ok:1"); got != "(nil)" {
		t.Fatal(got)
	}
	if got := c.do("GET", "other"); !strings.HasPrefix(got, "-NOPERM") {
		t.Fatal(got)
	}
	if got := c.do("SET", "ok:1", "v"); !strings.HasPrefix(got, "-NOPERM") {
		t.Fatal(got)
	}
	// Deleting the user closes the connection, as on the RESP port.
	if got := admin.DoS("ACL", "DELUSER", "reader"); got != ":1" {
		t.Fatal(got)
	}
	if !c.closed() {
		t.Fatal("connection of a deleted user left open")
	}
}

func TestProtobuf_MaxClients(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, func(c *config.Config) { c.MaxClients.Store(2) })
	r := testutil.MustDial(t, respAddr)
	a := dialPB(t, addr)
	if r.DoS("PING") != "+PONG" || a.do("PING") != "+PONG" {
		t.Fatal("the first two clients should be served")
	}
	b := dialPB(t, addr)
	if got := b.next(); got != "-ERR max number of clients reached" {
		t.Fatalf("got %s", got)
	}
	if !b.closed() {
		t.Fatal("left open")
	}
}

func TestProtobuf_AuthThrottle(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, func(c *config.Config) { c.SetRequirePass("secret", config.SourceConfigFile) })
	c := dialPB(t, addr)
	// Ten failures are free; later attempts from the source are paced.
	for range 11 {
		if got := c.do("AUTH", "wrong"); !strings.HasPrefix(got, "-WRONGPASS") {
			t.Fatal(got)
		}
	}
	start := time.Now()
	for range 5 {
		c.do("AUTH", "wrong")
	}
	if d := time.Since(start); d < 300*time.Millisecond {
		t.Fatalf("5 attempts took %v; they were not paced", d)
	}
	// The failures count against the same source on the RESP port.
	r := testutil.MustDial(t, respAddr)
	start = time.Now()
	for range 4 {
		r.DoS("AUTH", "wrong")
	}
	if d := time.Since(start); d < 200*time.Millisecond {
		t.Fatalf("RESP attempts took %v; the throttle is not shared", d)
	}
}

// While an AUTH is paced the server reads ahead to notice a disconnect. What
// it reads must not be judged by the limits of a client that has yet to
// authenticate: it runs after the AUTH, as over RESP.
func TestProtobuf_PipelineBehindPacedAuth(t *testing.T) {
	mset := []string{"MSET"}
	for i := range 6 {
		mset = append(mset, "k"+strconv.Itoa(i), "v")
	}
	for name, next := range map[string][]string{
		"large argument": {"SET", "k", strings.Repeat("v", 20_000)},
		"many arguments": mset,
		"large request":  {"SET", "k", strings.Repeat("v", 500_000)},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, addr := startProtobuf(t, func(c *config.Config) { c.SetRequirePass("secret", config.SourceConfigFile) })
			bad := dialPB(t, addr)
			for range 15 {
				bad.do("AUTH", "wrong")
			}
			c := dialPB(t, addr)
			req := pbwire.AppendRequestStrings(pbwire.AppendRequestStrings(nil, "AUTH", "secret"), next...)
			start := time.Now()
			if _, err := c.conn.Write(req); err != nil {
				t.Fatal(err)
			}
			if a, b := c.next(), c.next(); a != "+OK" || b != "+OK" {
				t.Fatalf("got %s and %s, want +OK +OK", a, b)
			}
			if d := time.Since(start); d < 20*time.Millisecond {
				t.Fatalf("answered after %v: the AUTH was not paced, so this tested nothing", d)
			}
		})
	}
}

// A bad request behind a blocking command is answered when its turn comes, as
// over RESP, not the moment it is read ahead.
func TestProtobuf_BadRequestBehindBlockingCommand(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, nil)
	r := testutil.MustDial(t, respAddr)
	c := dialPB(t, addr)
	req := append(pbwire.AppendRequestStrings(nil, "BLPOP", "q", "0"), 2, 0x10, 1)
	if _, err := c.conn.Write(req); err != nil {
		t.Fatal(err)
	}
	waitInfo(t, r, "clients", "blocked_clients:1")
	time.Sleep(100 * time.Millisecond)
	if got := r.DoS("INFO", "clients"); !strings.Contains(got, "blocked_clients:1") {
		t.Fatal("the client was dropped while still blocked")
	}
	r.DoS("RPUSH", "q", "x")
	if got := c.next(); got != `*["q", "x"]` {
		t.Fatalf("got %s, want the popped element", got)
	}
	if got := c.next(); got != "-ERR Protocol error: invalid protobuf request" {
		t.Fatalf("got %s, want the protocol error", got)
	}
	if !c.closed() {
		t.Fatal("left open")
	}
}

func TestProtobuf_OutputBufferLimit(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, nil)
	r := testutil.MustDial(t, respAddr)
	val := strings.Repeat("x", 1000)
	for range 2000 {
		r.DoS("RPUSH", "l", val)
	}
	r.DoS("SET", "big", strings.Repeat("x", 2<<20))
	if got := r.DoS("CONFIG", "SET", "client-output-buffer-limit", "normal 1mb 0 0"); got != "+OK" {
		t.Fatal(got)
	}
	// An array is held until it is complete, a string is not: both must be cut.
	for _, cmd := range [][]string{{"LRANGE", "l", "0", "-1"}, {"GET", "big"}} {
		c := dialPB(t, addr)
		c.send(cmd...)
		if !c.closed() {
			t.Errorf("%v: reply over the limit was delivered", cmd)
		}
	}
	if got := r.DoS("INFO", "stats"); !strings.Contains(got, "client_output_buffer_limit_disconnections:2") {
		t.Errorf("disconnections not counted: %s", got[strings.Index(got, "client_output"):][:60])
	}
}

func TestProtobuf_QueryLimits(t *testing.T) {
	_, _, addr := startProtobuf(t, func(c *config.Config) {
		c.ProtoMaxBulkLen.Store(1 << 20)
		c.ClientQueryBufLimit.Store(2 << 20)
	})
	c := dialPB(t, addr)
	if got := c.do("SET", "k", strings.Repeat("v", 1<<20)); got != "+OK" {
		t.Fatal(got)
	}
	_, _ = c.conn.Write(pbwire.AppendRequestStrings(nil, "SET", "k", strings.Repeat("v", 1<<20+1)))
	if got := c.next(); got != "-ERR Protocol error: invalid bulk length" && !strings.HasPrefix(got, "IOERR") {
		t.Fatal(got)
	}
	if !c.closed() {
		t.Fatal("left open")
	}
	c = dialPB(t, addr)
	// Only the length is sent: the refusal must not wait for the body.
	_, _ = c.conn.Write([]byte{0x80, 0x80, 0x80, 0x02})
	if got := c.next(); got != "-ERR Protocol error: too big protobuf request" {
		t.Fatal(got)
	}
	if !c.closed() {
		t.Fatal("left open")
	}
}

func TestProtobuf_MalformedInputClosesWithError(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, nil)
	for name, in := range map[string]string{
		"RESP":          "*1\r\n$4\r\nPING\r\n" + strings.Repeat(" ", 64),
		"HTTP":          "GET / HTTP/1.1\r\nHost: localhost\r\n" + strings.Repeat(" ", 64),
		"bad varint":    strings.Repeat("\xff", 16),
		"unknown field": "\x02\x10\x01",
		"truncated arg": "\x03\x0a\x09a",
	} {
		c := dialPB(t, addr)
		if _, err := io.WriteString(c.conn, in); err != nil {
			t.Fatal(err)
		}
		if got := c.next(); !strings.HasPrefix(got, "-ERR Protocol error") {
			t.Errorf("%s: got %s", name, got)
		}
		if !c.closed() {
			t.Errorf("%s: left open", name)
		}
	}
	if got := testutil.MustDial(t, respAddr).DoS("PING"); got != "+PONG" {
		t.Fatal(got)
	}
}

func TestProtobuf_ClientPause(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, nil)
	r := testutil.MustDial(t, respAddr)
	c := dialPB(t, addr)
	c.do("PING")
	if got := r.DoS("CLIENT", "PAUSE", "400", "WRITE"); got != "+OK" {
		t.Fatal(got)
	}
	start := time.Now()
	if got := c.do("SET", "k", "v"); got != "+OK" {
		t.Fatal(got)
	}
	if d := time.Since(start); d < 300*time.Millisecond {
		t.Fatalf("write ran during the pause, after %v", d)
	}
}

func TestProtobuf_MonitorAndSlowlog(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, nil)
	r := testutil.MustDial(t, respAddr)
	r.DoS("CONFIG", "SET", "slowlog-log-slower-than", "0")
	mon := dialPB(t, addr)
	if got := mon.do("MONITOR"); got != "+OK" {
		t.Fatal(got)
	}
	c := dialPB(t, addr)
	c.do("SET", "watched", "v")
	if got := mon.next(); !strings.Contains(got, `"SET" "watched" "v"`) || !strings.Contains(got, c.conn.LocalAddr().String()) {
		t.Fatalf("MONITOR over protobuf: %s", got)
	}
	// AUTH arguments are hidden here too.
	c.do("AUTH", "u", "hunter2")
	log := r.DoS("SLOWLOG", "GET", "20")
	if !strings.Contains(log, "watched") || !strings.Contains(log, c.conn.LocalAddr().String()) {
		t.Fatalf("not in the slow log: %s", log)
	}
	if strings.Contains(log, "hunter2") {
		t.Fatal("password in the slow log")
	}
	if got := r.DoS("CLIENT", "LIST"); !strings.Contains(got, "laddr="+addr) {
		t.Fatalf("not in CLIENT LIST: %s", got)
	}
}

func TestProtobuf_PubSub(t *testing.T) {
	for _, version := range []string{"2", "3"} {
		_, respAddr, addr := startProtobuf(t, nil)
		pub := testutil.MustDial(t, respAddr)
		sub := dialPB(t, addr)
		kind := "*["
		if version == "3" {
			sub.do("HELLO", "3")
			kind = ">["
		}
		sub.send("SUBSCRIBE", "a", "b")
		if a, b := sub.next(), sub.next(); a != kind+`"subscribe", "a", :1]` || b != kind+`"subscribe", "b", :2]` {
			t.Fatal(a, b)
		}
		big := strings.Repeat("m", 100_000)
		if got := pub.DoS("PUBLISH", "a", big); got != ":1" {
			t.Fatal(got)
		}
		if got, want := sub.next(), kind+`"message", "a", "`+big+`"]`; got != want {
			t.Fatalf("got %.80s", got)
		}
		if version == "2" {
			if got := sub.do("GET", "k"); !strings.HasPrefix(got, "-ERR Can't execute") {
				t.Fatal(got)
			}
		}
		// And the other direction.
		if got := dialPB(t, addr).do("PUBLISH", "b", "x"); got != ":1" {
			t.Fatal(got)
		}
	}
}

func TestProtobuf_BlockingCommand(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, nil)
	r := testutil.MustDial(t, respAddr)
	c := dialPB(t, addr)
	// A command pipelined behind the blocking one runs after it.
	req := pbwire.AppendRequestStrings(pbwire.AppendRequestStrings(nil, "BLPOP", "q", "0"), "PING")
	if _, err := c.conn.Write(req); err != nil {
		t.Fatal(err)
	}
	waitInfo(t, r, "clients", "blocked_clients:1")
	r.DoS("RPUSH", "q", "x")
	if a, b := c.next(), c.next(); a != `*["q", "x"]` || b != "+PONG" {
		t.Fatal(a, b)
	}
	// A client that leaves while blocked must not take an element with it.
	gone := dialPB(t, addr)
	gone.send("BLPOP", "q", "0")
	waitInfo(t, r, "clients", "blocked_clients:1")
	_ = gone.conn.Close()
	waitInfo(t, r, "clients", "blocked_clients:0")
	r.DoS("RPUSH", "q", "y")
	if got := r.DoS("LLEN", "q"); got != ":1" {
		t.Fatal(got)
	}
}

// waitInfo polls INFO section until it contains want.
func waitInfo(t *testing.T, r *testutil.Client, section, want string) {
	t.Helper()
	for range 500 {
		if strings.Contains(r.DoS("INFO", section), want) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("INFO %s never showed %s", section, want)
}

func TestProtobuf_RefusesReplication(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, nil)
	c := dialPB(t, addr)
	for _, cmd := range [][]string{{"SYNC"}, {"PSYNC", "?", "-1"}, {"psync", "x", "0", "FAILOVER"}} {
		if got := c.do(cmd...); got != "-ERR SYNC and PSYNC are not available on the protobuf port" {
			t.Fatalf("%v: %s", cmd, got)
		}
	}
	// The connection is still an ordinary one.
	if got := c.do("PING"); got != "+PONG" {
		t.Fatal(got)
	}
	r := testutil.MustDial(t, respAddr)
	if got := r.DoS("INFO", "replication"); !strings.Contains(got, "connected_slaves:0") {
		t.Fatal(got)
	}
}

func TestProtobuf_QuitAndShutdownCloseTheListener(t *testing.T) {
	s, _, addr := startProtobuf(t, nil)
	c := dialPB(t, addr)
	if got := c.do("QUIT"); got != "+OK" {
		t.Fatal(got)
	}
	if !c.closed() {
		t.Fatal("open after QUIT")
	}
	idle := dialPB(t, addr)
	idle.do("PING")
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	if !idle.closed() {
		t.Fatal("client left open by shutdown")
	}
	if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		_ = conn.Close()
		t.Fatal("still listening after shutdown")
	}
}

func TestProtobuf_ClientSideCaching(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, nil)
	c := dialPB(t, addr)
	c.do("HELLO", "3")
	if got := c.do("CLIENT", "TRACKING", "ON"); got != "+OK" {
		t.Fatal(got)
	}
	c.do("GET", "tracked")
	testutil.MustDial(t, respAddr).DoS("SET", "tracked", "v")
	if got, want := c.next(), `>["invalidate", *["tracked"]]`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

// The Lua debugger reads from the connection itself; its input is translated
// like any other.
func TestProtobuf_ScriptDebugger(t *testing.T) {
	_, _, addr := startProtobuf(t, nil)
	c := dialPB(t, addr)
	if got := c.do("SCRIPT", "DEBUG", "SYNC"); got != "+OK" {
		t.Fatal(got)
	}
	if got := c.do("EVAL", "return 7", "0"); !strings.Contains(got, "Stopped at 1") {
		t.Fatal(got)
	}
	if got := c.do("continue"); !strings.Contains(got, "<endsession>") {
		t.Fatal(got)
	}
	if got := c.next(); got != ":7" {
		t.Fatal(got)
	}
	if !c.closed() {
		t.Fatal("open after the session")
	}
}

// INFO counts the bytes on the wire, not the RESP they stand for.
func TestProtobuf_NetworkBytesCountedOnTheWire(t *testing.T) {
	_, respAddr, addr := startProtobuf(t, nil)
	r := testutil.MustDial(t, respAddr)
	c := dialPB(t, addr)
	c.do("PING")
	input := func() int {
		_, rest, ok := strings.Cut(r.DoS("INFO", "stats"), "total_net_input_bytes:")
		if !ok {
			t.Fatal("no total_net_input_bytes")
		}
		digits := rest[:strings.IndexFunc(rest, func(ch rune) bool { return ch < '0' || ch > '9' })]
		n, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := input()
	overhead := input() - before // what one INFO request adds
	req := pbwire.AppendRequestStrings(nil, "SET", "k", strings.Repeat("v", 10_000))
	before = input()
	if _, err := c.conn.Write(req); err != nil {
		t.Fatal(err)
	}
	c.next()
	if got := input() - before - overhead; got != len(req) {
		t.Fatalf("counted %d bytes, sent %d", got, len(req))
	}
}

func TestProtobuf_PortInUseFailsStartup(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	err = testutil.StartServerErr(t, testutil.Options{Mutate: func(c *config.Config) {
		c.ProtobufPort = ln.Addr().(*net.TCPAddr).Port
	}})
	if err == nil || !strings.Contains(err.Error(), "protobuf-port") {
		t.Fatalf("got %v", err)
	}
}
