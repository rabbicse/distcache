// Integration tests for client-side caching (CLIENT TRACKING, CACHING,
// GETREDIR, TRACKINGINFO): invalidation pushes over RESP3, RESP2 redirection
// to __redis__:invalidate, BCAST prefixes, OPTIN/OPTOUT, NOLOOP, flushes,
// expiry, tracking-table-max-keys, MULTI/EXEC and Lua, the order of an
// invalidation and the replies around it, and concurrent readers and
// writers. Expected replies follow Redis 8.4's tracking.c and networking.c.
package server_test

import (
	"math/rand/v2"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// trackClient is a test connection that checks the frames it reads.
type trackClient struct {
	t *testing.T
	*testutil.Client
}

// dialTrack connects to addr, switching to RESP3 when resp3 is set.
func dialTrack(t *testing.T, addr string, resp3 bool) *trackClient {
	t.Helper()
	c := &trackClient{t: t, Client: testutil.MustDial(t, addr)}
	if resp3 {
		if v, err := c.Do("HELLO", "3"); err != nil || v.Type != '%' {
			t.Fatalf("HELLO 3: %v %s", err, testutil.Render(v, false))
		}
	}
	return c
}

// id returns the connection's CLIENT ID.
func (c *trackClient) id() string {
	c.t.Helper()
	got := c.DoS("CLIENT", "ID")
	if !strings.HasPrefix(got, ":") {
		c.t.Fatalf("CLIENT ID: %s", got)
	}
	return got[1:]
}

// do sends cmd and fails unless the next frame renders as want.
func (c *trackClient) do(want string, cmd ...string) {
	c.t.Helper()
	testutil.RecordCommands(c.t)(cmd[0])
	if err := c.Send(cmd...); err != nil {
		c.t.Fatal(err)
	}
	c.expect(want)
}

// expect fails unless the next frame renders as want.
func (c *trackClient) expect(want string) {
	c.t.Helper()
	v, err := c.Read()
	if err != nil {
		c.t.Fatalf("read (want %s): %v", want, err)
	}
	if got := testutil.Render(v, false); got != want {
		c.t.Fatalf("got %s, want %s", got, want)
	}
}

// quiet fails if a frame other than PING's reply arrives within a short
// wait: invalidations are queued while the write runs, so one that was due
// shows up before the second PONG.
func (c *trackClient) quiet() {
	c.t.Helper()
	time.Sleep(30 * time.Millisecond)
	v, err := c.Do("PING")
	if err != nil {
		c.t.Fatal(err)
	}
	if got := testutil.Render(v, false); got != "+PONG" {
		c.t.Fatalf("unexpected frame %s", got)
	}
}

// pushInv renders the RESP3 invalidation push for keys ("(nil)" alone for a
// flush).
func pushInv(keys ...string) string {
	if len(keys) == 1 && keys[0] == "(nil)" {
		return `>["invalidate", (nil)]`
	}
	return `>["invalidate", ` + quotedArray(keys) + `]`
}

// quotedArray renders keys as an array reply.
func quotedArray(keys []string) string {
	q := make([]string, len(keys))
	for i, k := range keys {
		q[i] = strconv.Quote(k)
	}
	return "*[" + strings.Join(q, ", ") + "]"
}

func TestTracking_RESP3InvalidatesReader(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	r.do("+OK", "CLIENT", "TRACKING", "ON")
	r.do("(nil)", "GET", "k")
	w.do("+OK", "SET", "k", "v1")
	r.expect(pushInv("k"))
	// The entry is gone after one invalidation: a second write is silent.
	w.do("+OK", "SET", "k", "v2")
	r.quiet()
	// Read again, and every key of a multi-key read is tracked.
	r.do(`*["v2", (nil)]`, "MGET", "k", "other")
	w.do("+OK", "SET", "other", "x")
	r.expect(pushInv("other"))
	w.do(":1", "DEL", "k")
	r.expect(pushInv("k"))
	// OFF stops it.
	r.do(`(nil)`, "GET", "k")
	r.do("+OK", "CLIENT", "TRACKING", "OFF")
	w.do("+OK", "SET", "k", "v3")
	r.quiet()
}

// The tracking table is not per database, as in Redis: a write in another
// database invalidates a key of the same name.
func TestTracking_KeysAreNotPerDB(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	r.do("+OK", "CLIENT", "TRACKING", "ON")
	r.do("(nil)", "GET", "k")
	w.do("+OK", "SELECT", "3")
	w.do("+OK", "SET", "k", "v")
	r.expect(pushInv("k"))
}

// A client's own write sends its invalidation after the write's reply, and
// after the whole EXEC or script reply (Redis's tracking_pending_keys).
func TestTracking_SelfInvalidationFollowsReply(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	r.do("+OK", "CLIENT", "TRACKING", "ON")
	r.do("(nil)", "GET", "k")
	r.do("+OK", "SET", "k", "1")
	r.expect(pushInv("k"))

	r.do(`"1"`, "GET", "k")
	r.do("+OK", "MULTI")
	r.do("+QUEUED", "INCR", "k")
	r.do("+QUEUED", "INCR", "k")
	r.do("*[:2, :3]", "EXEC")
	r.expect(pushInv("k"))

	r.do(`"3"`, "GET", "k")
	r.do(":4", "EVAL", "return redis.call('INCR', KEYS[1])", "1", "k")
	r.expect(pushInv("k"))

	// Pipelined: the GET reply, then the SET reply, then the invalidation.
	if err := r.Send("GET", "k"); err != nil {
		t.Fatal(err)
	}
	if err := r.Send("SET", "k", "5"); err != nil {
		t.Fatal(err)
	}
	r.expect(`"4"`)
	r.expect("+OK")
	r.expect(pushInv("k"))
}

func TestTracking_NoLoop(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	r.do("+OK", "CLIENT", "TRACKING", "ON", "NOLOOP")
	r.do("(nil)", "GET", "k")
	r.do("+OK", "SET", "k", "mine")
	r.quiet()
	// The own write still dropped the entry, so another client's write
	// is silent until the key is read again.
	w.do("+OK", "SET", "k", "theirs")
	r.quiet()
	r.do(`"theirs"`, "GET", "k")
	w.do("+OK", "SET", "k", "again")
	r.expect(pushInv("k"))
}

func TestTracking_RESP2Redirect(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	sub := dialTrack(t, addr, false)
	r := dialTrack(t, addr, false)
	w := dialTrack(t, addr, false)
	subID := sub.id()
	sub.do(`*["subscribe", "__redis__:invalidate", :1]`, "SUBSCRIBE", "__redis__:invalidate")
	r.do("+OK", "CLIENT", "TRACKING", "ON", "REDIRECT", subID)
	r.do(":"+subID, "CLIENT", "GETREDIR")
	r.do("(nil)", "GET", "k")
	w.do("+OK", "SET", "k", "v")
	sub.expect(`*["message", "__redis__:invalidate", *["k"]]`)
	// A flush is a null in the tracking client's protocol.
	r.do(`"v"`, "GET", "k")
	w.do("+OK", "FLUSHALL")
	sub.expect(`*["message", "__redis__:invalidate", (nil)]`)
}

// A RESP2 client tracking without a redirect is accepted but gets nothing:
// RESP2 has no pushes.
func TestTracking_RESP2WithoutRedirectGetsNothing(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, false)
	w := dialTrack(t, addr, false)
	r.do("+OK", "CLIENT", "TRACKING", "ON")
	r.do("(nil)", "GET", "k")
	w.do("+OK", "SET", "k", "v")
	r.quiet()
	r.do("+OK", "SET", "k", "w")
	r.quiet()
}

// A RESP3 redirect target receives pushes without subscribing.
func TestTracking_RESP3Redirect(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	target := dialTrack(t, addr, true)
	r := dialTrack(t, addr, false)
	w := dialTrack(t, addr, false)
	r.do("+OK", "CLIENT", "TRACKING", "ON", "REDIRECT", target.id())
	r.do("(nil)", "GET", "k")
	w.do("+OK", "SET", "k", "v")
	target.expect(pushInv("k"))
	// The redirect target's own write of a key the tracking client holds.
	// Redis delays a push only for the tracking client's own command, so
	// it writes this one before SET's +OK; here the target, which does not
	// track, gets the two in either order.
	r.do(`"v"`, "GET", "k")
	if err := target.Send("SET", "k", "t"); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for i := 0; i < 2; i++ {
		v, err := target.Read()
		if err != nil {
			t.Fatal(err)
		}
		got[testutil.Render(v, false)] = true
	}
	if !got["+OK"] || !got[pushInv("k")] {
		t.Fatalf("target's SET: %v", got)
	}
}

func TestTracking_BrokenRedirect(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	gone := dialTrack(t, addr, false)
	goneID := gone.id()
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	r.do("+OK", "CLIENT", "TRACKING", "ON", "REDIRECT", goneID)
	r.do("(nil)", "GET", "k")
	_ = gone.Close()
	// The server notices the close asynchronously.
	deadline := time.Now().Add(5 * time.Second)
	for strings.Contains(w.DoS("CLIENT", "LIST"), "id="+goneID+" ") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	w.do("+OK", "SET", "k", "v")
	r.expect(`>["tracking-redir-broken", :` + goneID + `]`)
	r.do(`%["flags", ~["on", "broken_redirect"], "redirect", :`+goneID+`, "prefixes", *[]]`, "CLIENT", "TRACKINGINFO")
	info := r.DoS("CLIENT", "INFO")
	if !strings.Contains(info, " flags=tR ") || !strings.Contains(info, " redir="+goneID+" ") {
		t.Fatalf("CLIENT INFO: %s", info)
	}
}

func TestTracking_Bcast(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	r.do("+OK", "CLIENT", "TRACKING", "ON", "BCAST", "PREFIX", "user:", "PREFIX", "obj:")
	w.do("+OK", "SET", "user:1", "a")
	r.expect(pushInv("user:1"))
	w.do("+OK", "SET", "other", "a")
	r.quiet()
	// One message per command, with every matching key.
	w.do("+OK", "MSET", "obj:1", "a", "x", "b", "obj:2", "c")
	r.expect(pushInv("obj:1", "obj:2"))
	// BCAST keys need no read; reads do not add table entries.
	r.do(`"b"`, "GET", "x")
	w.do("+OK", "SET", "x", "z")
	r.quiet()
	// Its own writes come back after the reply unless NOLOOP.
	r.do("+OK", "SET", "user:2", "b")
	r.expect(pushInv("user:2"))
	r.do("+OK", "CLIENT", "TRACKING", "ON", "BCAST", "NOLOOP")
	r.do("+OK", "SET", "user:3", "b")
	r.quiet()
	r.do(`%["flags", ~["on", "bcast", "noloop"], "redirect", :0, "prefixes", *["", "obj:", "user:"]]`, "CLIENT", "TRACKINGINFO")
	info := r.DoS("CLIENT", "INFO")
	if !strings.Contains(info, " flags=tB ") || !strings.Contains(info, " redir=0 ") {
		t.Fatalf("CLIENT INFO: %s", info)
	}
	// With the "" prefix every key now matches.
	w.do("+OK", "SET", "anything", "1")
	r.expect(pushInv("anything"))
	r.do("+OK", "CLIENT", "TRACKING", "OFF")
	w.do("+OK", "SET", "user:4", "1")
	r.quiet()
	r.do(`%["flags", ~["off"], "redirect", :-1, "prefixes", *[]]`, "CLIENT", "TRACKINGINFO")
}

func TestTracking_OptinOptout(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	r.do("+OK", "CLIENT", "TRACKING", "ON", "OPTIN")
	r.do("(nil)", "GET", "a")
	w.do("+OK", "SET", "a", "1")
	r.quiet()
	r.do("+OK", "CLIENT", "CACHING", "YES")
	r.do(`%["flags", ~["on", "optin", "caching-yes"], "redirect", :0, "prefixes", *[]]`, "CLIENT", "TRACKINGINFO")
	r.do(`"1"`, "GET", "a")
	// CACHING lasted for one command (CLIENT itself does not count).
	r.do("(nil)", "GET", "b")
	w.do("+OK", "MSET", "a", "2", "b", "2")
	r.expect(pushInv("a"))
	r.quiet()
	// Inside MULTI it covers the whole transaction.
	r.do("+OK", "CLIENT", "CACHING", "YES")
	r.do("+OK", "MULTI")
	r.do("+QUEUED", "GET", "a")
	r.do("+QUEUED", "GET", "b")
	r.do(`*["2", "2"]`, "EXEC")
	r.do("(nil)", "GET", "c")
	w.do("+OK", "MSET", "a", "3", "b", "3", "c", "3")
	r.expect(pushInv("a"))
	r.expect(pushInv("b"))
	r.quiet()

	r.do("-ERR You can't switch OPTIN/OPTOUT mode before disabling tracking for this client, and then re-enabling it with a different mode.", "CLIENT", "TRACKING", "ON", "OPTOUT")
	r.do("+OK", "CLIENT", "TRACKING", "OFF")
	r.do("+OK", "CLIENT", "TRACKING", "ON", "OPTOUT")
	r.do("-ERR CLIENT CACHING YES is only valid when tracking is enabled in OPTIN mode.", "CLIENT", "CACHING", "YES")
	r.do("+OK", "CLIENT", "CACHING", "NO")
	r.do(`%["flags", ~["on", "optout", "caching-no"], "redirect", :0, "prefixes", *[]]`, "CLIENT", "TRACKINGINFO")
	r.do(`"3"`, "GET", "a")
	r.do(`"3"`, "GET", "b")
	w.do("+OK", "MSET", "a", "4", "b", "4")
	r.expect(pushInv("b"))
	r.quiet()
}

func TestTracking_Flush(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	b := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	r.do("+OK", "CLIENT", "TRACKING", "ON")
	// Every tracking client gets the null, whatever its mode.
	b.do("+OK", "CLIENT", "TRACKING", "ON", "BCAST", "PREFIX", "zzz")
	r.do("(nil)", "GET", "k")
	w.do("+OK", "FLUSHDB")
	r.expect(pushInv("(nil)"))
	b.expect(pushInv("(nil)"))
	// The table was emptied.
	if got := infoStr(t, w.Client, "stats", "tracking_total_keys"); got != "0" {
		t.Fatalf("tracking_total_keys: %s", got)
	}
	// Own flush: the reply first.
	r.do("+OK", "FLUSHALL")
	r.expect(pushInv("(nil)"))
	b.expect(pushInv("(nil)"))
	// SWAPDB invalidates nothing, as in Redis.
	r.do("(nil)", "GET", "k")
	w.do("+OK", "SWAPDB", "0", "1")
	r.quiet()
}

func TestTracking_Errors(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := dialTrack(t, addr, true)
	for _, tc := range []struct {
		want string
		cmd  []string
	}{
		{"-ERR wrong number of arguments for 'client|tracking' command", []string{"CLIENT", "TRACKING"}},
		{"-ERR wrong number of arguments for 'client|caching' command", []string{"CLIENT", "CACHING"}},
		{"-ERR wrong number of arguments for 'client|caching' command", []string{"CLIENT", "CACHING", "YES", "NO"}},
		{"-ERR wrong number of arguments for 'client|getredir' command", []string{"CLIENT", "GETREDIR", "x"}},
		{"-ERR wrong number of arguments for 'client|trackinginfo' command", []string{"CLIENT", "TRACKINGINFO", "x"}},
		{"-ERR syntax error", []string{"CLIENT", "TRACKING", "maybe"}},
		{"-ERR syntax error", []string{"CLIENT", "TRACKING", "on", "bogus"}},
		{"-ERR syntax error", []string{"CLIENT", "TRACKING", "on", "REDIRECT"}},
		{"-ERR syntax error", []string{"CLIENT", "TRACKING", "on", "PREFIX"}},
		{"-ERR value is not an integer or out of range", []string{"CLIENT", "TRACKING", "on", "REDIRECT", "x"}},
		{"-ERR The client ID you want redirect to does not exist", []string{"CLIENT", "TRACKING", "on", "REDIRECT", "999999"}},
		{"-ERR The client ID you want redirect to does not exist", []string{"CLIENT", "TRACKING", "off", "REDIRECT", "0"}},
		{"-ERR PREFIX option requires BCAST mode to be enabled", []string{"CLIENT", "TRACKING", "on", "PREFIX", "a"}},
		{"-ERR OPTIN and OPTOUT are not compatible with BCAST", []string{"CLIENT", "TRACKING", "on", "BCAST", "OPTIN"}},
		{"-ERR OPTIN and OPTOUT are not compatible with BCAST", []string{"CLIENT", "TRACKING", "on", "BCAST", "OPTOUT"}},
		{"-ERR You can't specify both OPTIN mode and OPTOUT mode", []string{"CLIENT", "TRACKING", "on", "OPTIN", "OPTOUT"}},
		{"-ERR Prefix 'a' overlaps with another provided prefix 'ab'. Prefixes for a single client must not overlap.", []string{"CLIENT", "TRACKING", "on", "BCAST", "PREFIX", "a", "PREFIX", "ab"}},
		{"-ERR Prefix 'ab' overlaps with another provided prefix 'a'. Prefixes for a single client must not overlap.", []string{"CLIENT", "TRACKING", "on", "BCAST", "PREFIX", "ab", "PREFIX", "a"}},
		{"-ERR CLIENT CACHING can be called only when the client is in tracking mode with OPTIN or OPTOUT mode enabled", []string{"CLIENT", "CACHING", "YES"}},
		{":-1", []string{"CLIENT", "GETREDIR"}},
		{`%["flags", ~["off"], "redirect", :-1, "prefixes", *[]]`, []string{"CLIENT", "TRACKINGINFO"}},
	} {
		c.do(tc.want, tc.cmd...)
	}
	id := c.id()
	c.do("-ERR A client can only redirect to a single other client", "CLIENT", "TRACKING", "on", "REDIRECT", id, "REDIRECT", id)
	c.do("+OK", "CLIENT", "TRACKING", "on")
	c.do("-ERR CLIENT CACHING YES is only valid when tracking is enabled in OPTIN mode.", "CLIENT", "CACHING", "YES")
	c.do("-ERR CLIENT CACHING NO is only valid when tracking is enabled in OPTOUT mode.", "CLIENT", "CACHING", "NO")
	c.do("-ERR syntax error", "CLIENT", "CACHING", "maybe")
	c.do("-ERR You can't switch BCAST mode on/off before disabling tracking for this client, and then re-enabling it with a different mode.", "CLIENT", "TRACKING", "on", "BCAST")
	c.do("+OK", "CLIENT", "TRACKING", "off")
	c.do("+OK", "CLIENT", "TRACKING", "on", "BCAST", "PREFIX", "a")
	c.do("-ERR You can't switch BCAST mode on/off before disabling tracking for this client, and then re-enabling it with a different mode.", "CLIENT", "TRACKING", "on")
	c.do("-ERR Prefix 'ab' overlaps with an existing prefix 'a'. Prefixes for a single client must not overlap.", "CLIENT", "TRACKING", "on", "BCAST", "PREFIX", "ab")
	c.do("-ERR Prefix '' overlaps with an existing prefix 'a'. Prefixes for a single client must not overlap.", "CLIENT", "TRACKING", "on", "BCAST", "PREFIX", "")
	// A new, separate prefix is added to the existing ones.
	c.do("+OK", "CLIENT", "TRACKING", "on", "BCAST", "PREFIX", "b")
	c.do(`%["flags", ~["on", "bcast"], "redirect", :0, "prefixes", *["a", "b"]]`, "CLIENT", "TRACKINGINFO")
	// OFF accepts the options and ignores them.
	c.do("+OK", "CLIENT", "TRACKING", "off", "BCAST", "OPTIN")
}

// TRACKINGINFO over RESP2 renders the map and set as arrays; GETREDIR and
// CLIENT LIST show the redirect.
func TestTracking_InfoRESP2AndClientList(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	other := dialTrack(t, addr, false)
	c := dialTrack(t, addr, false)
	oid := other.id()
	c.do("+OK", "CLIENT", "TRACKING", "on", "REDIRECT", oid, "OPTIN", "NOLOOP")
	c.do("+OK", "CLIENT", "CACHING", "yes")
	c.do(`*["flags", *["on", "optin", "caching-yes", "noloop"], "redirect", :`+oid+`, "prefixes", *[]]`, "CLIENT", "TRACKINGINFO")
	c.do(":"+oid, "CLIENT", "GETREDIR")
	cid := c.id()
	lv, err := other.Do("CLIENT", "LIST")
	if err != nil {
		t.Fatal(err)
	}
	var line string
	for _, l := range strings.Split(string(lv.Str), "\n") {
		if strings.HasPrefix(l, "id="+cid+" ") {
			line = l
		}
	}
	if !strings.Contains(line, " flags=t ") || !strings.Contains(line, " redir="+oid+" ") {
		t.Fatalf("CLIENT LIST line: %q", line)
	}
	if !strings.Contains(other.DoS("CLIENT", "INFO"), " redir=-1 ") {
		t.Fatalf("non-tracking CLIENT INFO should show redir=-1")
	}
	// RESET turns tracking off.
	c.do("+RESET", "RESET")
	c.do(":-1", "CLIENT", "GETREDIR")
	help := c.DoS("CLIENT", "HELP")
	for _, want := range []string{"+CACHING (YES|NO),", "+GETREDIR,", "+TRACKING (ON|OFF) [REDIRECT <id>] [BCAST] [PREFIX <prefix> [...]],", "+         [OPTIN] [OPTOUT] [NOLOOP],", "+TRACKINGINFO,"} {
		if !strings.Contains(help, want) {
			t.Errorf("CLIENT HELP lacks %s", want)
		}
	}
}

func TestTracking_InfoFields(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	a := dialTrack(t, addr, true)
	b := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	a.do("+OK", "CLIENT", "TRACKING", "ON")
	b.do("+OK", "CLIENT", "TRACKING", "ON")
	a.do(`*[(nil), (nil)]`, "MGET", "k1", "k2")
	b.do("(nil)", "GET", "k1")
	for field, want := range map[string]string{"tracking_total_keys": "2", "tracking_total_items": "3", "tracking_total_prefixes": "0"} {
		if got := infoStr(t, w.Client, "stats", field); got != want {
			t.Errorf("%s: got %s want %s", field, got, want)
		}
	}
	if got := infoStr(t, w.Client, "clients", "tracking_clients"); got != "2" {
		t.Errorf("tracking_clients: got %s want 2", got)
	}
	w.do("+OK", "SET", "k1", "x")
	a.expect(pushInv("k1"))
	b.expect(pushInv("k1"))
	if got := infoStr(t, w.Client, "stats", "tracking_total_items"); got != "1" {
		t.Errorf("tracking_total_items after DEL: %s", got)
	}
	b.do("+OK", "CLIENT", "TRACKING", "OFF")
	b.do("+OK", "CLIENT", "TRACKING", "ON", "BCAST", "PREFIX", "p", "PREFIX", "q")
	a.do("+OK", "CLIENT", "TRACKING", "OFF")
	a.do("+OK", "CLIENT", "TRACKING", "ON", "BCAST")
	if got := infoStr(t, w.Client, "stats", "tracking_total_prefixes"); got != "3" {
		t.Errorf("tracking_total_prefixes: got %s want 3", got)
	}
	_ = b.Close()
	deadline := time.Now().Add(5 * time.Second)
	for infoStr(t, w.Client, "stats", "tracking_total_prefixes") != "1" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := infoStr(t, w.Client, "clients", "tracking_clients"); got != "1" {
		t.Errorf("tracking_clients after close: got %s want 1", got)
	}
}

// tracking-table-max-keys evicts keys from the table, invalidating them.
func TestTracking_TableMaxKeys(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	w.do(`*["tracking-table-max-keys", "1000000"]`, "CONFIG", "GET", "tracking-table-max-keys")
	w.do("+OK", "CONFIG", "SET", "tracking-table-max-keys", "2")
	w.do("-ERR CONFIG SET failed (possibly related to argument 'tracking-table-max-keys') - argument must be between 0 and 9223372036854775807 inclusive", "CONFIG", "SET", "tracking-table-max-keys", "-1")
	r.do("+OK", "CLIENT", "TRACKING", "ON")
	r.do(`*[(nil), (nil)]`, "MGET", "a", "b")
	r.do("(nil)", "GET", "c")
	// Over the limit by one: one random key is evicted and invalidated.
	v, err := r.Read()
	if err != nil {
		t.Fatal(err)
	}
	got := testutil.Render(v, false)
	if got != pushInv("a") && got != pushInv("b") && got != pushInv("c") {
		t.Fatalf("eviction push: %s", got)
	}
	if got := infoStr(t, w.Client, "stats", "tracking_total_keys"); got != "2" {
		t.Fatalf("tracking_total_keys: %s", got)
	}
	// Lowering the limit evicts without waiting for another tracked read.
	w.do("+OK", "CONFIG", "SET", "tracking-table-max-keys", "1")
	if v, err = r.Read(); err != nil {
		t.Fatal(err)
	}
	if got := testutil.Render(v, false); !strings.HasPrefix(got, `>["invalidate", *["`) {
		t.Fatalf("eviction push: %s", got)
	}
	if got := infoStr(t, w.Client, "stats", "tracking_total_keys"); got != "1" {
		t.Fatalf("tracking_total_keys: %s", got)
	}
}

// DEBUG RELOAD empties the dataset before loading it again, so tracking
// clients get the flush null, as with FLUSHALL.
func TestTracking_DebugReloadSendsFlushNull(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	w.do("+OK", "SET", "k", "v")
	r.do("+OK", "CLIENT", "TRACKING", "ON")
	r.do(`"v"`, "GET", "k")
	w.do("+OK", "DEBUG", "RELOAD")
	r.expect(pushInv("(nil)"))
	r.do(`"v"`, "GET", "k")
}

// Expired and evicted keys are invalidated like changed ones.
func TestTracking_ExpiryAndEviction(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	r.do("+OK", "CLIENT", "TRACKING", "ON")
	w.do("+OK", "SET", "e", "1", "PX", "30")
	r.do(`"1"`, "GET", "e")
	// Active expiry (or this lazy read on the writer) removes it.
	time.Sleep(60 * time.Millisecond)
	w.do("(nil)", "GET", "e")
	r.expect(pushInv("e"))

	w.do("+OK", "SET", "big", strings.Repeat("x", 4096))
	r.do(`"`+strings.Repeat("x", 4096)+`"`, "GET", "big")
	w.do("+OK", "CONFIG", "SET", "maxmemory-policy", "allkeys-random")
	w.do("+OK", "CONFIG", "SET", "maxmemory", "1")
	// The write may itself be refused once nothing more can be evicted;
	// the eviction before it invalidated the tracked key either way.
	if _, err := w.Do("SET", "trigger", "1"); err != nil {
		t.Fatal(err)
	}
	r.expect(pushInv("big"))
	w.do("+OK", "CONFIG", "SET", "maxmemory", "0")
}

// Commands that change only their destination invalidate only it.
func TestTracking_DestinationOnlyWrites(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	w.do(":1", "SADD", "s1", "a")
	w.do("+OK", "SET", "src", "v")
	r.do("+OK", "CLIENT", "TRACKING", "ON")
	r.do(`~["a"]`, "SMEMBERS", "s1")
	r.do(`"v"`, "GET", "src")
	r.do(`~[]`, "SMEMBERS", "dst")
	r.do(`(nil)`, "GET", "cp")
	w.do(":1", "SUNIONSTORE", "dst", "s1")
	r.expect(pushInv("dst"))
	w.do(":1", "COPY", "src", "cp")
	r.expect(pushInv("cp"))
	r.quiet()
	// RENAME changes both keys.
	w.do("+OK", "RENAME", "src", "s1")
	r.expect(pushInv("src"))
	r.expect(pushInv("s1"))
}

// Commands run by a script or a transaction remember keys for the calling
// client; EVAL_RO itself does not, its commands do.
func TestTracking_ScriptsAndTransactions(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	r.do("+OK", "CLIENT", "TRACKING", "ON")
	r.do(":1", "EVAL_RO", "redis.call('GET', KEYS[1]); return 1", "2", "a", "unread")
	r.do("+OK", "MULTI")
	r.do("+QUEUED", "GET", "b")
	r.do("*[(nil)]", "EXEC")
	r.do(`"tlib"`, "FUNCTION", "LOAD", "#!lua name=tlib\nredis.register_function{function_name='tget', callback=function(keys) redis.call('GET', keys[1]); return 1 end, flags={'no-writes'}}")
	r.do(":1", "FCALL_RO", "tget", "1", "c")
	w.do("+OK", "MSET", "a", "1", "b", "1", "c", "1", "unread", "1")
	r.expect(pushInv("a"))
	r.expect(pushInv("b"))
	r.expect(pushInv("c"))
	r.quiet()
	// NOLOOP covers writes made by the client's scripts.
	r.do("+OK", "CLIENT", "TRACKING", "ON", "NOLOOP")
	r.do(`"1"`, "GET", "a")
	r.do("+OK", "EVAL", "return redis.call('SET', KEYS[1], 'x')", "1", "a")
	r.quiet()
}

// A replica's tracking clients are invalidated by the writes it applies
// from its master.
func TestTracking_Replica(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	_, raddr := testutil.StartServer(t, nil)
	m := dialTrack(t, maddr, false)
	rc := dialTrack(t, raddr, false)
	host, port, _ := net.SplitHostPort(maddr)
	rc.do("+OK", "REPLICAOF", host, port)
	m.do("+OK", "SET", "k", "1")
	waitFor(t, "replica sync", func() bool { return rc.DoS("GET", "k") == `"1"` })
	r := dialTrack(t, raddr, true)
	r.do("+OK", "CLIENT", "TRACKING", "ON")
	r.do(`"1"`, "GET", "k")
	m.do("+OK", "SET", "k", "2")
	r.expect(pushInv("k"))
}

// TestTracking_NoStaleCache runs readers that cache what they read and drop
// what they are told is invalid, pipelining their reads, against writers
// on the same keys. Once the writers stop and the readers have seen every
// pending frame, each cached value must be the key's current value: an
// invalidation that overtook the reply it was about would leave a stale
// one.
func TestTracking_NoStaleCache(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	keys := []string{"k0", "k1", "k2", "k3", "k4", "k5", "k6", "k7"}
	var stop atomic.Bool
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		w := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			n := 0
			for !stop.Load() {
				n++
				k := keys[rand.IntN(len(keys))]
				if _, err := w.Do("SET", k, strconv.Itoa(n)); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	type cache map[string]string
	readers := make([]*trackClient, 4)
	caches := make([]cache, len(readers))
	for i := range readers {
		readers[i] = dialTrack(t, addr, true)
		readers[i].do("+OK", "CLIENT", "TRACKING", "ON")
		caches[i] = cache{}
	}
	// apply handles one frame: a reply to GET key (when key != "") or a
	// push.
	apply := func(c cache, v resp.Value, key string) bool {
		if v.Type == '>' {
			if len(v.Elems) != 2 || string(v.Elems[0].Str) != "invalidate" {
				t.Errorf("unexpected push %s", testutil.Render(v, false))
				return false
			}
			if v.Elems[1].Null || v.Elems[1].Type == '_' {
				clear(c)
			}
			for _, e := range v.Elems[1].Elems {
				delete(c, string(e.Str))
			}
			return false
		}
		if key != "" && v.Type == '$' && !v.Null {
			c[key] = string(v.Str)
		}
		return true
	}
	var rwg sync.WaitGroup
	for i, r := range readers {
		rwg.Add(1)
		go func() {
			defer rwg.Done()
			c := caches[i]
			for round := 0; round < 300 && !t.Failed(); round++ {
				batch := keys[:1+rand.IntN(len(keys))]
				for _, k := range batch {
					if err := r.Send("GET", k); err != nil {
						t.Error(err)
						return
					}
				}
				for j := 0; j < len(batch); {
					v, err := r.Read()
					if err != nil {
						t.Error(err)
						return
					}
					if apply(c, v, batch[j]) {
						j++
					}
				}
			}
		}()
	}
	rwg.Wait()
	stop.Store(true)
	wg.Wait()
	// Collect the invalidations still on their way: PING until a reply
	// arrives with nothing new for a while.
	for i, r := range readers {
		deadline := time.Now().Add(200 * time.Millisecond)
		for time.Now().Before(deadline) {
			if err := r.Send("PING"); err != nil {
				t.Fatal(err)
			}
			for {
				v, err := r.Read()
				if err != nil {
					t.Fatal(err)
				}
				if apply(caches[i], v, "") {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	check := testutil.MustDial(t, addr)
	for i, c := range caches {
		for k, v := range c {
			if got := check.DoS("GET", k); got != strconv.Quote(v) {
				t.Errorf("reader %d: cached %s=%q, current %s", i, k, v, got)
			}
		}
	}
}

// Many clients turning tracking on and off, reading, writing, flushing and
// closing at once, for the race detector.
func TestTracking_ConcurrentChurn(t *testing.T) {
	_, addr := testutil.StartServer(t, func(c *config.Config) { c.TrackingTableMaxKeys.Store(16) })
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for round := 0; round < 5; round++ {
				c, err := testutil.Dial(addr)
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = c.Do("HELLO", strconv.Itoa(2+i%2))
				opts := [][]string{{"ON"}, {"ON", "BCAST", "PREFIX", "k1"}, {"ON", "NOLOOP"}, {"ON", "OPTOUT"}}[i%4]
				_, _ = c.Do(append([]string{"CLIENT", "TRACKING"}, opts...)...)
				for j := 0; j < 50; j++ {
					k := "k" + strconv.Itoa(rand.IntN(40))
					switch rand.IntN(10) {
					case 0:
						_ = c.Send("SET", k, "v")
					case 1:
						_ = c.Send("MSET", k, "v", "k1x", "w")
					case 2:
						_ = c.Send("CLIENT", "TRACKING", "OFF")
					case 3:
						if j == 25 && i == 0 {
							_ = c.Send("FLUSHALL")
						} else {
							_ = c.Send("DEL", k)
						}
					default:
						_ = c.Send("GET", k)
					}
				}
				_ = c.Close()
			}
		}()
	}
	wg.Wait()
	c := testutil.MustDial(t, addr)
	if got := c.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING: %s", got)
	}
}

// An invalidation must not overtake the reply that carried the old value
// while that reply still waits in the reader's buffer: here the reader's
// GET reply is held back by a pipelined DEBUG SLEEP while another client
// overwrites the key.
func TestTracking_InvalidationWaitsForBufferedReply(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	w.do("+OK", "SET", "k", "old")
	r.do("+OK", "CLIENT", "TRACKING", "ON")
	batch := resp.AppendCommandStrings(resp.AppendCommandStrings(nil, "GET", "k"), "DEBUG", "SLEEP", "0.3")
	if _, err := r.Conn.Write(batch); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // the GET has run; DEBUG SLEEP is sleeping
	w.do("+OK", "SET", "k", "new")
	r.expect(`"old"`)
	r.expect("+OK")
	r.expect(pushInv("k"))
}

// The BCAST and flush variants of the test above: neither involves a
// tracked read, so only the busy period of the reading client keeps the
// push behind the reply it buffered before the write.
func TestTracking_BcastInvalidationWaitsForBufferedReply(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write []string
		push  string
	}{
		{"write", []string{"SET", "k", "new"}, pushInv("k")},
		{"flushall", []string{"FLUSHALL"}, pushInv("(nil)")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, addr := testutil.StartServer(t, nil)
			r := dialTrack(t, addr, true)
			w := dialTrack(t, addr, false)
			w.do("+OK", "SET", "k", "old")
			r.do("+OK", "CLIENT", "TRACKING", "ON", "BCAST")
			batch := resp.AppendCommandStrings(resp.AppendCommandStrings(nil, "GET", "k"), "DEBUG", "SLEEP", "0.3")
			if _, err := r.Conn.Write(batch); err != nil {
				t.Fatal(err)
			}
			time.Sleep(100 * time.Millisecond) // the GET has run; DEBUG SLEEP is sleeping
			w.do("+OK", tc.write...)
			r.expect(`"old"`)
			r.expect("+OK")
			r.expect(tc.push)
		})
	}
}

// A reply larger than the writer's 64 KiB auto-flush goes out in several
// writes; an invalidation that arrives while the client is still reading it
// must not land between two of them.
func TestTracking_InvalidationAfterChunkedReply(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	const n, size = 20000, 250
	elem := strings.Repeat("x", size)
	for i := 0; i < n; i += 1000 {
		args := []string{"RPUSH", "big"}
		for j := 0; j < 1000; j++ {
			args = append(args, elem)
		}
		if v, err := w.Do(args...); err != nil || v.Type != ':' {
			t.Fatalf("RPUSH: %v %s", err, testutil.Render(v, false))
		}
	}
	r.do("+OK", "CLIENT", "TRACKING", "ON")
	for round := 0; round < 3; round++ {
		r.do("(nil)", "GET", "k1")
		if err := r.Send("LRANGE", "big", "0", "-1"); err != nil {
			t.Fatal(err)
		}
		// The 5 MB reply fills the socket buffers, so the server is
		// between two writes of it when the invalidation is queued.
		time.Sleep(50 * time.Millisecond)
		w.do("+OK", "SET", "k1", "v")
		w.do(":1", "DEL", "k1")
		v, err := r.Read()
		if err != nil {
			t.Fatalf("round %d: LRANGE reply: %v", round, err)
		}
		if v.Type != '*' || len(v.Elems) != n {
			t.Fatalf("round %d: LRANGE reply type %c, %d elements", round, v.Type, len(v.Elems))
		}
		for i, e := range v.Elems {
			if e.Type != '$' || string(e.Str) != elem {
				t.Fatalf("round %d: element %d is %s", round, i, testutil.Render(e, false))
			}
		}
		r.expect(pushInv("k1"))
		r.quiet()
	}
}

// Invalidations parked while the client runs a command are queued output:
// they count toward client-output-buffer-limit like any other push.
func TestTracking_ParkedPushesHitOutputLimit(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	r.do("+OK", "CLIENT", "TRACKING", "ON")
	const n = 200
	for i := 0; i < n; i++ {
		r.do("(nil)", "GET", "tracked-key:"+strconv.Itoa(i))
	}
	w.do("+OK", "CONFIG", "SET", "client-output-buffer-limit", "normal 2kb 0 0")
	if err := r.Send("DEBUG", "SLEEP", "0.5"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	for i := 0; i < n; i++ { // ~7 KB of invalidations, parked
		w.do("+OK", "SET", "tracked-key:"+strconv.Itoa(i), "v")
	}
	if got := infoStr(t, w.Client, "stats", "client_output_buffer_limit_disconnections"); got != "1" {
		t.Fatalf("client_output_buffer_limit_disconnections: %s", got)
	}
	_ = r.Conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		if _, err := r.Read(); err != nil {
			break // closed, as Redis closes a client over its limit
		}
	}
}

// The same holds for a Pub/Sub message to a RESP3 client that never used
// tracking: the push goroutine waits for the reply's last write.
func TestPushAfterChunkedReply(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	const n, size = 20000, 250
	elem := strings.Repeat("x", size)
	for i := 0; i < n; i += 1000 {
		args := []string{"RPUSH", "big"}
		for j := 0; j < 1000; j++ {
			args = append(args, elem)
		}
		if _, err := w.Do(args...); err != nil {
			t.Fatal(err)
		}
	}
	r.do(`>["subscribe", "ch", :1]`, "SUBSCRIBE", "ch")
	if err := r.Send("LRANGE", "big", "0", "-1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	w.do(":1", "PUBLISH", "ch", "hi")
	v, err := r.Read()
	if err != nil || v.Type != '*' || len(v.Elems) != n {
		t.Fatalf("LRANGE reply: %v type %c, %d elements", err, v.Type, len(v.Elems))
	}
	for i, e := range v.Elems {
		if e.Type != '$' {
			t.Fatalf("element %d is %s", i, testutil.Render(e, false))
		}
	}
	r.expect(`>["message", "ch", "hi"]`)
}

// A reply an auto-flush split, followed by part of the next command in the
// same read: the reply's tail is sent at once, and a push queued while the
// partial command waits for its rest is delivered. This covers flushBatch
// writing the tail; the signal the push goroutine waits on is covered by
// TestPushAfterChunkedReply.
func TestPushWhilePartialCommandBuffered(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	r := dialTrack(t, addr, true)
	w := dialTrack(t, addr, false)
	const n = 2000 // 2000 x 250 B: several auto-flushes
	elem := strings.Repeat("x", 250)
	args := []string{"RPUSH", "big"}
	for i := 0; i < n; i++ {
		args = append(args, elem)
	}
	w.do(":"+strconv.Itoa(n), args...)
	r.do(`>["subscribe", "ch", :1]`, "SUBSCRIBE", "ch")
	batch := resp.AppendCommandStrings(nil, "LRANGE", "big", "0", "-1")
	batch = append(batch, "*1\r\n$4\r\nPI"...) // half a PING
	if _, err := r.Conn.Write(batch); err != nil {
		t.Fatal(err)
	}
	_ = r.Conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	v, err := r.Read()
	if err != nil || v.Type != '*' || len(v.Elems) != n {
		t.Fatalf("LRANGE reply: %v type %c, %d elements", err, v.Type, len(v.Elems))
	}
	w.do(":1", "PUBLISH", "ch", "hi")
	r.expect(`>["message", "ch", "hi"]`)
	if _, err := r.Conn.Write([]byte("NG\r\n")); err != nil {
		t.Fatal(err)
	}
	r.expect("+PONG")
	_ = r.Conn.SetReadDeadline(time.Time{})
}
