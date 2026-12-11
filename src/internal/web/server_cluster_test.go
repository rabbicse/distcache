// Tests for the Cluster tab and the dashboard's cluster tile: cluster mode
// off, a single node serving every slot, two nodes with a migrating slot and
// a node that goes down, the key-to-slot helper, the live stream, and a user
// whose ACL denies the CLUSTER subcommands.

package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/cluster"
	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
	"github.com/rabbicse/distcache/src/internal/web/srvview"
)

// clusterTiming shortens the cluster protocol's delays for tests.
var clusterTiming = cluster.Timing{
	Tick:           50 * time.Millisecond,
	WritableDelay:  -1,
	RejoinDelayMax: -1,
	RejoinDelayMin: -1,
}

// startClusterNode starts a listening cluster-mode server with the test
// password and a node timeout of one second, and returns it with its config
// and address.
func startClusterNode(t *testing.T) (*server.Server, *config.Config, string) {
	t.Helper()
	var cfg *config.Config
	srv, addr := testutil.StartServerOpts(t, testutil.Options{
		Mutate: func(c *config.Config) {
			cfg = c
			for name, value := range map[string]string{"requirepass": testPass, "cluster-enabled": "yes", "cluster-node-timeout": "1000"} {
				if err := c.Set(name, value, true); err != nil {
					t.Fatal(err)
				}
			}
		},
		BeforeStart: func(s *server.Server) { s.SetClusterTiming(clusterTiming) },
	})
	return srv, cfg, addr
}

// newClusterEnv builds a console over a cluster-mode server and returns it
// with the server's address.
func newClusterEnv(t *testing.T) (*consoleEnv, string) {
	t.Helper()
	srv, cfg, addr := startClusterNode(t)
	log, lb := newBufLogger()
	c, err := New(Options{Server: srv, Config: cfg, Log: log})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ck := loginCookieOK(t, c)
	s := c.sessionByID(ck.Value)
	if s == nil {
		t.Fatal("no session for login cookie")
	}
	return &consoleEnv{c: c, srv: srv, ck: ck, s: s, lb: lb}, addr
}

// srvExec runs a command on srv and fails the test on an error reply.
func srvExec(t *testing.T, srv *server.Server, args ...string) resp.Value {
	t.Helper()
	v, err := srv.Exec(args...)
	if err != nil || v.Type == '-' || v.Type == '!' {
		t.Fatalf("%q: %v %q", args, err, v.Str)
	}
	return v
}

// clusterField returns field of srv's CLUSTER INFO.
func clusterField(t *testing.T, srv *server.Server, field string) string {
	t.Helper()
	info := srvview.ParseClusterInfo(string(srvExec(t, srv, "CLUSTER", "INFO").Str))
	switch field {
	case "cluster_state":
		return info.State
	case "cluster_known_nodes":
		return strconv.Itoa(info.KnownNodes)
	}
	t.Fatalf("clusterField: unsupported field %s", field)
	return ""
}

// waitUntil polls cond until it holds, failing after timeout.
func waitUntil(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// serveAll gives srv every slot and waits for cluster_state:ok.
func serveAll(t *testing.T, srv *server.Server) {
	t.Helper()
	srvExec(t, srv, "CLUSTER", "ADDSLOTSRANGE", "0", "16383")
	waitUntil(t, "cluster_state:ok", 15*time.Second, func() bool { return clusterField(t, srv, "cluster_state") == "ok" })
}

// wantAll fails the test for each of wants that body lacks.
func wantAll(t *testing.T, what, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("%s lacks %q", what, w)
		}
	}
}

// TestCluster_OffExplains checks that with cluster mode off the tab is listed
// and explains how to turn cluster mode on, without a stream, a key helper or
// a dashboard tile.
func TestCluster_OffExplains(t *testing.T) {
	e := newConsoleEnv(t)
	code, body := e.get("/server/cluster", nil)
	if code != http.StatusOK {
		t.Fatalf("got status %d, want 200", code)
	}
	wantAll(t, "page", body, `aria-current="page">Cluster</a>`, "Cluster mode is off", "cluster-enabled yes", `href="`+clusterDocsURL+`"`)
	for _, bad := range []string{"sse-connect", "Find slot", "form-error"} {
		if strings.Contains(body, bad) {
			t.Errorf("page has %q", bad)
		}
	}
	// Every Server tab lists Cluster.
	_, body = e.get("/server/slowlog", nil)
	wantAll(t, "slow log page", body, `<a href="/server/cluster">Cluster</a>`)
	if _, body = e.get("/", nil); strings.Contains(body, "cluster-tile") {
		t.Error("dashboard shows a cluster tile with cluster mode off")
	}
	if code, _ := e.get("/server/cluster/tile", nil); code != http.StatusNoContent {
		t.Errorf("tile: got status %d, want 204", code)
	}
}

// TestCluster_SingleNodeOK checks the health summary, the coverage bar, the
// nodes table, the key helper (with a hash tag) and the dashboard tile of a
// node that serves every slot.
func TestCluster_SingleNodeOK(t *testing.T) {
	e, _ := newClusterEnv(t)
	serveAll(t, e.srv)
	id := string(srvExec(t, e.srv, "CLUSTER", "MYID").Str)

	code, body := e.get("/server/cluster", nil)
	if code != http.StatusOK {
		t.Fatalf("got status %d, want 200", code)
	}
	wantAll(t, "page", body,
		`<span class="badge flag-ok">ok</span>`, "16384 (100%)", id, "1 primaries, 0 replicas",
		`sse-connect="/events/server?page=cluster"`, `class="cluster-bar"`,
		`<rect class="cluster-seg t-string" x="0" y="8" width="16384"`, "Shard 1", "0-16383",
		`<span class="badge flag-myself">myself</span>`, "connected", "Find slot")
	for _, bad := range []string{"cluster-gap", "cluster-move", "form-error", "Cluster mode is off"} {
		if strings.Contains(body, bad) {
			t.Errorf("page has %q", bad)
		}
	}

	_, body = e.get("/server/cluster?key=foo", nil)
	wantAll(t, "key foo", body, `id="cluster-keyslot"`, `slot <strong class="mono">12182</strong>`, `<span class="badge t-string">Shard 1</span>`)
	tagged := srvExec(t, e.srv, "CLUSTER", "KEYSLOT", "user1000").Int
	_, body = e.get("/server/cluster?"+url.Values{"key": {"{user1000}.following"}}.Encode(), nil)
	wantAll(t, "hash-tagged key", body, `slot <strong class="mono">`+strconv.FormatInt(tagged, 10)+`</strong>`)
	_, body = e.get("/server/cluster?key=", nil)
	wantAll(t, "empty key", body, "Type a key.")
	_, body = e.get("/server/cluster?"+url.Values{"key": {strings.Repeat("k", maxKeySlotKey+1)}}.Encode(), nil)
	wantAll(t, "long key", body, "at most 1024 bytes")

	_, body = e.get("/", nil)
	wantAll(t, "dashboard", body, "cluster-tile", `hx-get="/server/cluster/tile"`, "1 primaries, 0 replicas", "100% of slots", `href="/server/cluster"`)
	code, body = e.get("/server/cluster/tile", nil)
	if code != http.StatusOK {
		t.Fatalf("tile: got status %d, want 200", code)
	}
	wantAll(t, "tile", body, `<p class="big mono">ok</p>`, `aria-valuenow="100"`)
}

// TestCluster_StreamSendsBody checks that the server stream serves the
// Cluster tab.
func TestCluster_StreamSendsBody(t *testing.T) {
	e, _ := newClusterEnv(t)
	serveAll(t, e.srv)
	e.c.serverEvery = 20 * time.Millisecond
	ts := httptest.NewServer(e.c.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(http.DefaultClient.CloseIdleConnections)
	st := openServerStream(t, ts.URL, e, "page=cluster")
	if st.resp.StatusCode != http.StatusOK {
		t.Fatalf("got status %d, want 200", st.resp.StatusCode)
	}
	st.next(t, 2*time.Second, func(ev sseEvent) bool { return strings.Contains(ev.data, "cluster-bar") })
}

// TestCluster_MigratingAndDownNode checks that a migrating slot is marked on
// the bar, listed, and reported by the key helper, that a node without slots
// forms its own shard, and that a node that stops is shown failing.
func TestCluster_MigratingAndDownNode(t *testing.T) {
	e, _ := newClusterEnv(t)
	b, _, addrB := startClusterNode(t)
	serveAll(t, e.srv)
	_, portB, _ := strings.Cut(addrB, ":")
	srvExec(t, e.srv, "CLUSTER", "MEET", "127.0.0.1", portB, strconv.Itoa(b.ClusterBusPort()))
	waitUntil(t, "both nodes to know each other", 15*time.Second, func() bool {
		nodes := string(srvExec(t, e.srv, "CLUSTER", "NODES").Str)
		return clusterField(t, e.srv, "cluster_known_nodes") == "2" && !strings.Contains(nodes, "handshake")
	})
	idB := string(srvExec(t, b, "CLUSTER", "MYID").Str)
	slot := strconv.FormatInt(srvExec(t, e.srv, "CLUSTER", "KEYSLOT", "foo").Int, 10)
	srvExec(t, e.srv, "CLUSTER", "SETSLOT", slot, "MIGRATING", idB)

	_, body := e.get("/server/cluster", nil)
	wantAll(t, "page", body, `class="cluster-move"`, "Slot "+slot+": migrating",
		"Slot "+slot+" is migrating to "+addrB+".", "Shard 2", addrB, "2 primaries, 0 replicas")
	_, body = e.get("/server/cluster?key=foo", nil)
	wantAll(t, "key foo", body, "This node is migrating the slot")

	if err := b.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the stopped node to be flagged", 15*time.Second, func() bool {
		_, body = e.get("/server/cluster", nil)
		return strings.Contains(body, `flag-pfail">fail?`) || strings.Contains(body, `flag-fail">fail`)
	})
	wantAll(t, "page", body, "disconnected")
}

// TestCluster_ACLDenied checks that a user without the CLUSTER subcommands
// sees a "not allowed" message on the tab and the tile, and no cluster data.
func TestCluster_ACLDenied(t *testing.T) {
	e, _ := newClusterEnv(t)
	serveAll(t, e.srv)
	srvExec(t, e.srv, "ACL", "SETUSER", "viewer", "on", ">viewerpw", "~*", "&*", "+@all", "-cluster")
	rec := postLoginAs(t, e.c, "viewer", "viewerpw", nil)
	ck := findCookie(rec.Result().Cookies(), sessionCookie)
	if rec.Code != http.StatusSeeOther || ck == nil {
		t.Fatalf("viewer login: got %d", rec.Code)
	}
	rec = authedGet(e.c, "/server/cluster", ck, nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("got status %d, want 200", rec.Code)
	}
	wantAll(t, "page", body, "not allowed to run CLUSTER INFO and CLUSTER NODES")
	if strings.Contains(body, "cluster-bar") {
		t.Error("denied page shows the coverage bar")
	}
	body = authedGet(e.c, "/server/cluster?key=foo", ck, nil).Body.String()
	wantAll(t, "key helper", body, "not allowed to run CLUSTER KEYSLOT")
	body = authedGet(e.c, "/", ck, nil).Body.String()
	wantAll(t, "dashboard", body, "cluster-tile", "Not allowed for your user.")
}
