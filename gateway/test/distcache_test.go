//go:build !windows

// The gateway in front of real DistCache servers: one node with a password
// and a per-token ACL user, and a three-primary cluster where a slot is
// moved (MOVED) and migrated (ASK) while the gateway is serving.

package e2e

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/auth"
	"github.com/rabbicse/distcache/gateway/internal/upstream"
)

var allOps = []string{"read", "write", "publish", "subscribe"}

func TestSingleNodeWithACLUsers(t *testing.T) {
	n := startNode(t, "adminpw")
	n.must(t, "ACL", "SETUSER", "app", "on", ">apppw", "~app:alice:*", "&chat:alice:*",
		"+get", "+set", "+del", "+incrby", "+mget", "+publish", "+subscribe")
	t.Setenv("GW_E2E_APP_PASSWORD", "apppw")
	alice := auth.Entry{Name: "alice", SHA256: auth.HashToken("tok-alice"), Subject: "alice", KeyPrefix: "app:{sub}:", ChannelPrefix: "chat:{sub}:",
		Ops: allOps, Rate: 1000, UpstreamUser: "app", UpstreamPasswordEnv: "GW_E2E_APP_PASSWORD"}
	// A token whose prefix the ACL user may not touch: DistCache refuses
	// even though the gateway allows it (defence in depth).
	stray := auth.Entry{Name: "stray", SHA256: auth.HashToken("tok-stray"), KeyPrefix: "other:", Ops: []string{"read", "write"}, Rate: 1000,
		UpstreamUser: "app", UpstreamPasswordEnv: "GW_E2E_APP_PASSWORD"}
	svc := auth.Entry{Name: "svc", SHA256: auth.HashToken("tok-svc"), KeyPrefix: "svc:", Ops: []string{"read", "write"}, Rate: 1000}
	g := startGateway(t, []string{n.addr}, upstream.Credentials{Password: "adminpw"}, alice, stray, svc)

	g.expect("PUT", "/v1/kv/name?ttl=100", "tok-alice", "Alice", 200)
	if v := n.must(t, "GET", "app:alice:name"); v != "Alice" {
		t.Errorf("stored %q", v)
	}
	if ttl, _ := strconv.Atoi(n.must(t, "TTL", "app:alice:name")); ttl <= 0 || ttl > 100 {
		t.Errorf("TTL = %d, want 1..100", ttl)
	}
	if m := g.expect("GET", "/v1/kv/name", "tok-alice", "", 200); m["value"] != "Alice" {
		t.Errorf("GET = %v", m)
	}
	g.expect("PUT", "/v1/kv/name?nx", "tok-alice", "again", 412)
	if m := g.expect("POST", "/v1/kv/visits/incr?by=3", "tok-alice", "", 200); m["value"] != 3.0 {
		t.Errorf("incr = %v", m)
	}
	m := g.expect("POST", "/v1/mget", "tok-alice", `{"keys":["name","visits","nope"]}`, 200, "Content-Type", "application/json")
	vals, _ := m["values"].([]any)
	if len(vals) != 3 || vals[2] != nil || vals[0].(map[string]any)["value"] != "Alice" || vals[1].(map[string]any)["value"] != "3" {
		t.Errorf("mget = %v", m)
	}
	g.expect("PUT", "/v1/kv/bin", "tok-alice", "\xff\xfe", 200)
	if m := g.expect("GET", "/v1/kv/bin", "tok-alice", "", 200); m["encoding"] != "base64" || m["value"] != "//4=" {
		t.Errorf("binary GET = %v", m)
	}
	n.must(t, "RPUSH", "app:alice:list", "x")
	if _, m := g.call("GET", "/v1/kv/list", "tok-alice", ""); m["error"].(map[string]any)["code"] != "wrong_type" {
		t.Errorf("GET of a list = %v", m)
	}
	if m := g.expect("DELETE", "/v1/kv/name", "tok-alice", "", 200); m["deleted"] != 1.0 {
		t.Errorf("DELETE = %v", m)
	}
	if _, m := g.call("PUT", "/v1/kv/x", "tok-stray", "v"); m["error"].(map[string]any)["code"] != "forbidden" {
		t.Errorf("PUT outside the ACL user's keys = %v, want forbidden", m)
	}
	if v, _ := n.do("EXISTS", "other:x"); v != "0" {
		t.Error("the ACL let a stray key through")
	}
	g.expect("PUT", "/v1/kv/k", "tok-svc", "v", 200)
	if v := n.must(t, "GET", "svc:k"); v != "v" {
		t.Errorf("svc stored %q", v)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	br := g.subscribe(ctx, "/v1/subscribe/room", "tok-alice")
	if m := g.expect("POST", "/v1/publish/room", "tok-alice", "hello", 200); m["receivers"] != 1.0 {
		t.Errorf("publish = %v", m)
	}
	if d := nextData(t, br); d != `{"channel":"room","data":"hello","encoding":"utf8"}` {
		t.Errorf("event data %q", d)
	}
	if v := n.must(t, "PUBLISH", "chat:alice:room", "direct"); v != "1" {
		t.Errorf("direct PUBLISH reached %s subscribers", v)
	}
	if d := nextData(t, br); !strings.Contains(d, `"data":"direct"`) {
		t.Errorf("event data %q", d)
	}

	if code, _ := g.call("GET", "/healthz", "", ""); code != 200 {
		t.Errorf("healthz = %d", code)
	}
}

// The primaries' slot ranges, as redis-cli --cluster create splits them.
var ranges = [3][2]int{{0, 5460}, {5461, 10922}, {10923, 16383}}

// cluster is three primaries and their node IDs.
type cluster struct {
	nodes [3]*node
	ids   [3]string
}

// owner returns the index of the node that started with slot.
func owner(slot int) int {
	for i, r := range ranges {
		if slot >= r[0] && slot <= r[1] {
			return i
		}
	}
	return -1
}

func startCluster(t *testing.T) *cluster {
	t.Helper()
	c := &cluster{}
	for i := range c.nodes {
		bus := freePort(t)
		c.nodes[i] = startNode(t, "", "--cluster-enabled", "yes", "--cluster-port", strconv.Itoa(bus), "--cluster-node-timeout", "2000")
		c.nodes[i].bus = bus
		c.ids[i] = c.nodes[i].must(t, "CLUSTER", "MYID")
	}
	for i, r := range ranges {
		c.nodes[i].must(t, "CLUSTER", "ADDSLOTSRANGE", strconv.Itoa(r[0]), strconv.Itoa(r[1]))
		c.nodes[i].must(t, "CLUSTER", "SET-CONFIG-EPOCH", strconv.Itoa(i+1))
	}
	for _, n := range c.nodes[1:] {
		c.nodes[0].must(t, "CLUSTER", "MEET", "127.0.0.1", strconv.Itoa(n.port), strconv.Itoa(n.bus))
	}
	waitFor(t, 30*time.Second, "cluster_state:ok on every node", func() bool {
		for _, n := range c.nodes {
			info, err := n.do("CLUSTER", "INFO")
			if err != nil || !strings.Contains(info, "cluster_state:ok") {
				return false
			}
			nodes, err := n.do("CLUSTER", "NODES")
			if err != nil || strings.Count(strings.TrimSpace(nodes), "\n") != 2 || strings.Contains(nodes, "handshake") {
				return false
			}
		}
		return true
	})
	return c
}

func clusterToken() auth.Entry {
	return auth.Entry{Name: "alice", SHA256: auth.HashToken("tok-alice"), Subject: "alice", KeyPrefix: "app:{sub}:", ChannelPrefix: "chat:{sub}:", Ops: allOps, Rate: 10000, Burst: 10000}
}

func TestClusterAcrossSlots(t *testing.T) {
	c := startCluster(t)
	g := startGateway(t, []string{c.nodes[0].addr}, upstream.Credentials{}, clusterToken())
	const n = 60
	var keys []string
	for i := range n {
		k := "k" + strconv.Itoa(i)
		keys = append(keys, `"`+k+`"`)
		g.expect("PUT", "/v1/kv/"+k, "tok-alice", "v"+strconv.Itoa(i), 200)
	}
	total := 0
	for i, nd := range c.nodes {
		cnt, _ := strconv.Atoi(nd.must(t, "DBSIZE"))
		if cnt == 0 {
			t.Errorf("node %d holds no keys: keys did not spread", i)
		}
		total += cnt
	}
	if total != n {
		t.Errorf("cluster holds %d keys, want %d", total, n)
	}
	for i := range n {
		if m := g.expect("GET", "/v1/kv/k"+strconv.Itoa(i), "tok-alice", "", 200); m["value"] != "v"+strconv.Itoa(i) {
			t.Errorf("GET k%d = %v", i, m)
		}
	}
	m := g.expect("POST", "/v1/mget", "tok-alice", `{"keys":[`+strings.Join(keys, ",")+`,"missing"]}`, 200, "Content-Type", "application/json")
	vals, _ := m["values"].([]any)
	if len(vals) != n+1 || vals[n] != nil {
		t.Fatalf("mget returned %d values", len(vals))
	}
	for i := range n {
		if v, _ := vals[i].(map[string]any); v["value"] != "v"+strconv.Itoa(i) {
			t.Errorf("mget[%d] = %v", i, vals[i])
		}
	}
	if m := g.expect("POST", "/v1/kv/c/incr", "tok-alice", "", 200); m["value"] != 1.0 {
		t.Errorf("incr = %v", m)
	}
	// Pub/sub crosses nodes: the stream and the publish may land on
	// different nodes.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	br := g.subscribe(ctx, "/v1/subscribe/room", "tok-alice")
	c.nodes[2].must(t, "PUBLISH", "chat:alice:room", "from-node-2")
	if d := nextData(t, br); !strings.Contains(d, "from-node-2") {
		t.Errorf("event data %q", d)
	}
}

// A slot moved to another node while the gateway holds the old map: the
// old owner answers MOVED, the gateway follows and remembers.
func TestClusterMovedAfterSlotMove(t *testing.T) {
	c := startCluster(t)
	g := startGateway(t, []string{c.nodes[0].addr}, upstream.Credentials{}, clusterToken())
	key := "app:alice:moving"
	slot := upstream.Slot([]byte(key))
	src := owner(slot)
	dst := (src + 1) % 3
	g.expect("GET", "/v1/kv/moving", "tok-alice", "", 404) // loads the map
	for _, i := range []int{dst, src, (src + 2) % 3} {
		c.nodes[i].must(t, "CLUSTER", "SETSLOT", strconv.Itoa(slot), "NODE", c.ids[dst])
	}
	g.expect("PUT", "/v1/kv/moving", "tok-alice", "here", 200)
	if v := c.nodes[dst].must(t, "GET", key); v != "here" {
		t.Errorf("new owner has %q", v)
	}
	if m := g.expect("GET", "/v1/kv/moving", "tok-alice", "", 200); m["value"] != "here" {
		t.Errorf("GET after the move = %v", m)
	}
}

// A slot being migrated: a key not yet on the source is created on the
// target through ASK + ASKING; once the move ends, MOVED takes over.
func TestClusterAskDuringMigration(t *testing.T) {
	c := startCluster(t)
	g := startGateway(t, []string{c.nodes[0].addr}, upstream.Credentials{}, clusterToken())
	key := "app:alice:migrating"
	slot := upstream.Slot([]byte(key))
	src := owner(slot)
	dst := (src + 1) % 3
	s := strconv.Itoa(slot)
	g.expect("GET", "/v1/kv/migrating", "tok-alice", "", 404) // loads the map
	c.nodes[dst].must(t, "CLUSTER", "SETSLOT", s, "IMPORTING", c.ids[src])
	c.nodes[src].must(t, "CLUSTER", "SETSLOT", s, "MIGRATING", c.ids[dst])

	g.expect("PUT", "/v1/kv/migrating", "tok-alice", "on-target", 200)
	// A migrating source answers a keyed command about a key it does not
	// hold with ASK (as Redis does), so EXISTS there cannot return 0: the
	// ASK itself, and an empty source, show the key is not on it.
	if v, err := c.nodes[src].do("EXISTS", key); err == nil || !strings.HasPrefix(err.Error(), "ASK "+s+" ") {
		t.Errorf("EXISTS on the migrating source = %q, %v; want ASK %s: the key was written there", v, err, s)
	}
	if n := c.nodes[src].must(t, "DBSIZE"); n != "0" {
		t.Errorf("the migrating source holds %s keys, want 0", n)
	}
	if v, err := c.nodes[dst].asking("GET", key); err != nil || v != "on-target" {
		t.Errorf("target has %q, %v", v, err)
	}
	if m := g.expect("GET", "/v1/kv/migrating", "tok-alice", "", 200); m["value"] != "on-target" {
		t.Errorf("GET during migration = %v", m)
	}
	for _, i := range []int{dst, src, (src + 2) % 3} {
		c.nodes[i].must(t, "CLUSTER", "SETSLOT", s, "NODE", c.ids[dst])
	}
	if m := g.expect("GET", "/v1/kv/migrating", "tok-alice", "", 200); m["value"] != "on-target" {
		t.Errorf("GET after the migration = %v", m)
	}
}
