// Tests of cluster mode against in-process servers: the CLUSTER replies and
// errors, routing (MOVED, ASK, TRYAGAIN, CROSSSLOT, CLUSTERDOWN), slot
// migration, replicas and failover, and that cluster mode off is unchanged.
package server_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/cluster"
	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// clTiming shortens the cluster protocol's delays for tests.
var clTiming = cluster.Timing{
	Tick:               50 * time.Millisecond,
	WritableDelay:      -1,
	RejoinDelayMax:     -1,
	RejoinDelayMin:     -1,
	ElectionDelay:      50 * time.Millisecond,
	ElectionJitter:     50 * time.Millisecond,
	RankDelay:          200 * time.Millisecond,
	MinElectionTimeout: time.Second,
	ReplicaPingPeriod:  time.Second,
}

// clNode is one in-process cluster node with a client connected to it.
type clNode struct {
	s    *server.Server
	addr string
	port int
	c    *testutil.Client
}

// clStart starts n cluster nodes with a node timeout of 1s.
func clStart(t *testing.T, n int) []*clNode {
	t.Helper()
	nodes := make([]*clNode, n)
	for i := range nodes {
		s, addr := testutil.StartServerOpts(t, testutil.Options{
			Mutate: func(c *config.Config) {
				mustSet(t, c, "cluster-enabled", "yes")
				mustSet(t, c, "cluster-node-timeout", "1000")
			},
			BeforeStart: func(s *server.Server) { s.SetClusterTiming(clTiming) },
		})
		_, p, _ := strings.Cut(addr, ":")
		port, _ := strconv.Atoi(p)
		c := testutil.MustDial(t, addr)
		t.Cleanup(func() { _ = c.Close() })
		nodes[i] = &clNode{s: s, addr: addr, port: port, c: c}
	}
	return nodes
}

// mustSet sets a startup config parameter.
func mustSet(t *testing.T, c *config.Config, name, value string) {
	t.Helper()
	if err := c.Set(name, value, true); err != nil {
		t.Fatal(err)
	}
}

// clEventually polls cond until it holds, failing after timeout.
func clEventually(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// clField returns field of the text reply of args (CLUSTER INFO, INFO ...).
func clField(c *testutil.Client, field string, args ...string) string {
	v, err := c.Do(args...)
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(v.Str), "\r\n") {
		if k, val, ok := strings.Cut(l, ":"); ok && k == field {
			return val
		}
	}
	return ""
}

// clID returns the node ID of n.
func clID(t *testing.T, n *clNode) string {
	t.Helper()
	v, err := n.c.Do("CLUSTER", "MYID")
	if err != nil || len(v.Str) != 40 {
		t.Fatalf("CLUSTER MYID: %v %q", err, v.Str)
	}
	return string(v.Str)
}

// clMeet introduces every node to the first one and waits until all know
// each other.
func clMeet(t *testing.T, nodes []*clNode) {
	t.Helper()
	for _, n := range nodes[1:] {
		if got := nodes[0].c.DoS("CLUSTER", "MEET", "127.0.0.1", strconv.Itoa(n.port), strconv.Itoa(n.s.ClusterBusPort())); got != "+OK" {
			t.Fatalf("CLUSTER MEET: %s", got)
		}
	}
	want := strconv.Itoa(len(nodes))
	for _, n := range nodes {
		clEventually(t, "every node to know the others", 15*time.Second, func() bool {
			return clField(n.c, "cluster_known_nodes", "CLUSTER", "INFO") == want &&
				!strings.Contains(n.c.DoS("CLUSTER", "NODES"), "handshake")
		})
	}
}

// clWaitOK waits until every node reports cluster_state:ok.
func clWaitOK(t *testing.T, nodes ...*clNode) {
	t.Helper()
	for _, n := range nodes {
		clEventually(t, "cluster_state:ok on "+n.addr, 15*time.Second, func() bool {
			return clField(n.c, "cluster_state", "CLUSTER", "INFO") == "ok"
		})
	}
}

// keyIn returns a key whose slot is in [lo, hi].
func keyIn(lo, hi int) string {
	for i := 0; ; i++ {
		k := "key:" + strconv.Itoa(i)
		if s := int(cluster.Slot(k)); s >= lo && s <= hi {
			return k
		}
	}
}

func TestCluster_OffUnchanged(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	defer func() { _ = c.Close() }()
	for _, cmd := range [][]string{{"CLUSTER", "INFO"}, {"CLUSTER", "NODES"}, {"CLUSTER", "HELP"}, {"READONLY"}, {"READWRITE"}, {"ASKING"}} {
		if got := c.DoS(cmd...); got != "-ERR This instance has cluster support disabled" {
			t.Errorf("%v: %s", cmd, got)
		}
	}
	if got := clField(c, "cluster_enabled", "INFO", "cluster"); got != "0" {
		t.Errorf("cluster_enabled = %q", got)
	}
	if got := clField(c, "redis_mode", "INFO", "server"); got != "standalone" {
		t.Errorf("redis_mode = %q", got)
	}
	for _, cmd := range [][]string{{"SELECT", "1"}, {"MSET", "a", "1", "b", "2"}, {"MOVE", "a", "0"}, {"SWAPDB", "0", "1"}, {"SELECT", "0"}} {
		if got := c.DoS(cmd...); strings.HasPrefix(got, "-") && !strings.Contains(got, "source and destination") {
			t.Errorf("%v: %s", cmd, got)
		}
	}
	if got := c.DoS("CONFIG", "GET", "cluster-enabled"); got != `*["cluster-enabled", "no"]` {
		t.Errorf("CONFIG GET cluster-enabled: %s", got)
	}
	if got := c.DoS("CONFIG", "SET", "cluster-enabled", "yes"); !strings.Contains(got, "can't set immutable config") {
		t.Errorf("CONFIG SET cluster-enabled: %s", got)
	}
}

// TestCluster_OffMatchesRedis compares the cluster-disabled replies with a
// real Redis started without cluster mode.
func TestCluster_OffMatchesRedis(t *testing.T) {
	raddr, ok := testutil.StartRedis(t)
	if !ok {
		t.Skip("no Redis available")
	}
	_, addr := testutil.StartServer(t, nil)
	d := testutil.MustDial(t, addr)
	defer func() { _ = d.Close() }()
	r := testutil.MustDial(t, raddr)
	defer func() { _ = r.Close() }()
	for _, cmd := range [][]string{{"CLUSTER", "INFO"}, {"CLUSTER", "KEYSLOT", "foo"}, {"READONLY"}, {"READWRITE"}, {"ASKING"}} {
		if got, want := d.DoS(cmd...), r.DoS(cmd...); got != want {
			t.Errorf("%v: got %s, Redis %s", cmd, got, want)
		}
	}
}

func TestCluster_SingleNode(t *testing.T) {
	n := clStart(t, 1)[0]
	c := n.c
	id := clID(t, n)

	if got := c.DoS("CLUSTER", "KEYSLOT", "foo"); got != ":12182" {
		t.Errorf("KEYSLOT foo: %s", got)
	}
	if a, b := c.DoS("CLUSTER", "KEYSLOT", "{user1000}.following"), c.DoS("CLUSTER", "KEYSLOT", "{user1000}.followers"); a != b {
		t.Errorf("hash tags: %s != %s", a, b)
	}
	if got := c.DoS("GET", "foo"); got != "-CLUSTERDOWN Hash slot not served" {
		t.Errorf("GET before ADDSLOTS: %s", got)
	}
	if got := c.DoS("PING"); got != "+PONG" {
		t.Errorf("PING: %s", got)
	}
	if got := c.DoS("CLUSTER", "ADDSLOTSRANGE", "0", "16383"); got != "+OK" {
		t.Fatalf("ADDSLOTSRANGE: %s", got)
	}
	clWaitOK(t, n)

	// Info and introspection.
	for field, want := range map[string]string{"cluster_slots_assigned": "16384", "cluster_known_nodes": "1", "cluster_size": "1"} {
		if got := clField(c, field, "CLUSTER", "INFO"); got != want {
			t.Errorf("CLUSTER INFO %s = %q, want %q", field, got, want)
		}
	}
	if got := clField(c, "cluster_enabled", "INFO", "cluster"); got != "1" {
		t.Errorf("cluster_enabled = %q", got)
	}
	if got := clField(c, "redis_mode", "INFO", "server"); got != "cluster" {
		t.Errorf("redis_mode = %q", got)
	}
	nodes := c.DoS("CLUSTER", "NODES")
	if !strings.Contains(nodes, id+" ") || !strings.Contains(nodes, "myself,master") || !strings.Contains(nodes, " 0-16383") {
		t.Errorf("CLUSTER NODES: %s", nodes)
	}
	v, err := c.Do("CLUSTER", "SLOTS")
	if err != nil || len(v.Elems) != 1 || len(v.Elems[0].Elems) != 3 {
		t.Fatalf("CLUSTER SLOTS: %v %s", err, testutil.Render(v, false))
	}
	rng := v.Elems[0].Elems
	if rng[0].Int != 0 || rng[1].Int != 16383 || len(rng[2].Elems) != 4 || rng[2].Elems[1].Int != int64(n.port) ||
		string(rng[2].Elems[2].Str) != id || rng[2].Elems[3].Type != '*' || len(rng[2].Elems[3].Elems) != 0 {
		t.Errorf("CLUSTER SLOTS range: %s", testutil.Render(v, false))
	}
	v, _ = c.Do("CLUSTER", "SHARDS")
	if len(v.Elems) != 1 || !strings.Contains(testutil.Render(v, false), `"slots", *[:0, :16383], "nodes"`) ||
		!strings.Contains(testutil.Render(v, false), `"role", "master"`) {
		t.Errorf("CLUSTER SHARDS: %s", testutil.Render(v, false))
	}
	if got := c.DoS("CLUSTER", "LINKS"); got != "*[]" {
		t.Errorf("CLUSTER LINKS: %s", got)
	}
	v, _ = c.Do("CLUSTER", "HELP")
	if len(v.Elems) == 0 || string(v.Elems[0].Str) != "CLUSTER <subcommand> [<arg> [value] [opt] ...]. Subcommands are:" {
		t.Errorf("CLUSTER HELP: %s", testutil.Render(v, false))
	}
	if got := c.DoS("CLUSTER", "MYSHARDID"); len(got) != 42 {
		t.Errorf("CLUSTER MYSHARDID: %s", got)
	}

	// HELLO reports cluster mode.
	v, _ = c.Do("HELLO", "3")
	if r := testutil.Render(v, false); !strings.Contains(r, `"mode", "cluster"`) {
		t.Errorf("HELLO: %s", r)
	}
	// RESP3 replies: CLUSTER INFO is a verbatim string, LINKS maps.
	if v, _ = c.Do("CLUSTER", "INFO"); v.Type != '=' {
		t.Errorf("CLUSTER INFO under RESP3 is %c", v.Type)
	}
	if _, err := c.Do("HELLO", "2"); err != nil {
		t.Fatal(err)
	}

	// Keys, slots and the database 0 rule.
	if got := c.DoS("SET", "foo", "bar"); got != "+OK" {
		t.Fatalf("SET: %s", got)
	}
	if got := c.DoS("MSET", "a", "1", "b", "2"); got != "-CROSSSLOT Keys in request don't hash to the same slot" {
		t.Errorf("MSET cross slot: %s", got)
	}
	if got := c.DoS("MSET", "{t}a", "1", "{t}b", "2"); got != "+OK" {
		t.Errorf("MSET same slot: %s", got)
	}
	if got := c.DoS("CLUSTER", "COUNTKEYSINSLOT", "12182"); got != ":1" {
		t.Errorf("COUNTKEYSINSLOT: %s", got)
	}
	if got := c.DoS("CLUSTER", "GETKEYSINSLOT", "12182", "10"); got != `*["foo"]` {
		t.Errorf("GETKEYSINSLOT: %s", got)
	}
	errs := []struct {
		cmd  []string
		want string
	}{
		{[]string{"SELECT", "1"}, "-ERR SELECT is not allowed in cluster mode"},
		{[]string{"SELECT", "0"}, "+OK"},
		{[]string{"MOVE", "foo", "1"}, "-ERR MOVE is not allowed in cluster mode"},
		{[]string{"SWAPDB", "0", "1"}, "-ERR SWAPDB is not allowed in cluster mode"},
		{[]string{"COPY", "{t}a", "{t}c", "DB", "1"}, "-ERR Copying to another database is not allowed in cluster mode"},
		{[]string{"REPLICAOF", "127.0.0.1", "1"}, "-ERR REPLICAOF not allowed in cluster mode."},
		{[]string{"FAILOVER"}, "-ERR FAILOVER not allowed in cluster mode. Use CLUSTER FAILOVER command instead."},
		{[]string{"READONLY"}, "+OK"},
		{[]string{"READWRITE"}, "+OK"},
		{[]string{"ASKING"}, "+OK"},
		{[]string{"CLUSTER", "NOPE"}, "-ERR unknown subcommand 'NOPE'. Try CLUSTER HELP."},
		{[]string{"CLUSTER", "KEYSLOT"}, "-ERR wrong number of arguments for 'cluster|keyslot' command"},
		{[]string{"CLUSTER", "INFO", "x"}, "-ERR wrong number of arguments for 'cluster|info' command"},
		{[]string{"CLUSTER", "ADDSLOTS", "16384"}, "-ERR Invalid or out of range slot"},
		{[]string{"CLUSTER", "ADDSLOTS", "x"}, "-ERR Invalid or out of range slot"},
		{[]string{"CLUSTER", "ADDSLOTS", "0"}, "-ERR Slot 0 is already busy"},
		{[]string{"CLUSTER", "ADDSLOTSRANGE", "1", "2", "3"}, "-ERR wrong number of arguments for 'cluster|addslotsrange' command"},
		{[]string{"CLUSTER", "DELSLOTSRANGE", "5", "1"}, "-ERR start slot number 5 is greater than end slot number 1"},
		{[]string{"CLUSTER", "COUNTKEYSINSLOT", "16384"}, "-ERR Invalid slot"},
		{[]string{"CLUSTER", "COUNTKEYSINSLOT", "x"}, "-ERR value is not an integer or out of range"},
		{[]string{"CLUSTER", "GETKEYSINSLOT", "0", "-1"}, "-ERR Invalid slot or number of keys"},
		{[]string{"CLUSTER", "FORGET", id}, "-ERR I tried hard but I can't forget myself..."},
		{[]string{"CLUSTER", "FORGET", "nosuchnode"}, "-ERR Unknown node nosuchnode"},
		{[]string{"CLUSTER", "REPLICATE", id}, "-ERR Can't replicate myself"},
		{[]string{"CLUSTER", "REPLICAS", "nosuchnode"}, "-ERR Unknown node nosuchnode"},
		{[]string{"CLUSTER", "COUNT-FAILURE-REPORTS", id}, ":0"},
		{[]string{"CLUSTER", "FAILOVER"}, "-ERR You should send CLUSTER FAILOVER to a replica"},
		{[]string{"CLUSTER", "FAILOVER", "NOW"}, "-ERR syntax error"},
		{[]string{"CLUSTER", "RESET", "MAYBE"}, "-ERR syntax error"},
		{[]string{"CLUSTER", "RESET"}, "-ERR CLUSTER RESET can't be called with master nodes containing keys"},
		{[]string{"CLUSTER", "FLUSHSLOTS"}, "-ERR DB must be empty to perform CLUSTER FLUSHSLOTS."},
		{[]string{"CLUSTER", "MEET", "nonsense", "7000"}, "-ERR Invalid node address specified: nonsense:7000"},
		{[]string{"CLUSTER", "MEET", "127.0.0.1", "x"}, "-ERR Invalid base port specified: x"},
		{[]string{"CLUSTER", "MEET", "127.0.0.1", "7000", "y"}, "-ERR Invalid bus port specified: y"},
		{[]string{"CLUSTER", "SETSLOT", "1", "BLAH"}, "-ERR Invalid CLUSTER SETSLOT action or number of arguments. Try CLUSTER HELP"},
		{[]string{"CLUSTER", "SETSLOT", "99999", "STABLE"}, "-ERR Invalid or out of range slot"},
		{[]string{"CLUSTER", "SETSLOT", "1", "MIGRATING", "nosuchnode"}, "-ERR I don't know about node nosuchnode"},
		{[]string{"CLUSTER", "SETSLOT", "1", "MIGRATING", id}, "-ERR Can't MIGRATE hash slot to myself"},
		{[]string{"CLUSTER", "SETSLOT", "1", "IMPORTING", id}, "-ERR I'm already the owner of hash slot 1"},
		{[]string{"CLUSTER", "SETSLOT", "1", "STABLE"}, "+OK"},
		{[]string{"CLUSTER", "SET-CONFIG-EPOCH", "x"}, "-ERR value is not an integer or out of range"},
		{[]string{"CLUSTER", "SET-CONFIG-EPOCH", "-1"}, "-ERR Invalid config epoch specified: -1"},
		{[]string{"CLUSTER", "SAVECONFIG"}, "+OK"},
	}
	for _, e := range errs {
		if got := c.DoS(e.cmd...); got != e.want {
			t.Errorf("%v: got %s, want %s", e.cmd, got, e.want)
		}
	}
	if got := c.DoS("CLUSTER", "BUMPEPOCH"); !strings.HasPrefix(got, "+BUMPED ") {
		t.Errorf("BUMPEPOCH: %s", got)
	}
	if got := c.DoS("CLUSTER", "BUMPEPOCH"); !strings.HasPrefix(got, "+STILL ") {
		t.Errorf("BUMPEPOCH again: %s", got)
	}
	if got := c.DoS("CLUSTER", "SET-CONFIG-EPOCH", "5"); got != "-ERR Node config epoch is already non-zero" {
		t.Errorf("SET-CONFIG-EPOCH: %s", got)
	}

	// Transactions stay in one slot.
	if _, err := c.Do("MULTI"); err != nil {
		t.Fatal(err)
	}
	if got := c.DoS("SET", "a", "1"); got != "+QUEUED" {
		t.Fatalf("queued SET: %s", got)
	}
	if _, err := c.Do("SET", "b", "1"); err != nil {
		t.Fatal(err)
	}
	if got := c.DoS("EXEC"); got != "-CROSSSLOT Keys in request don't hash to the same slot" {
		t.Errorf("EXEC across slots: %s", got)
	}
	if got := c.DoS("EXEC"); got != "-ERR EXEC without MULTI" {
		t.Errorf("EXEC after a CROSSSLOT EXEC: %s", got)
	}
	if _, err := c.Do("MULTI"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do("SET", "{x}a", "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do("INCR", "{x}b"); err != nil {
		t.Fatal(err)
	}
	if got := c.DoS("EXEC"); got != `*[+OK, :1]` {
		t.Errorf("EXEC in one slot: %s", got)
	}

	// Scripts.
	if got := c.DoS("EVAL", "return redis.call('get', KEYS[1])", "1", "foo"); got != `"bar"` {
		t.Errorf("EVAL: %s", got)
	}
	if got := c.DoS("EVAL", "return 1", "2", "a", "b"); got != "-CROSSSLOT Keys in request don't hash to the same slot" {
		t.Errorf("EVAL with keys of two slots: %s", got)
	}
	if got := c.DoS("EVAL", "redis.call('get','a'); redis.call('get','b'); return 1", "0"); got != ":1" {
		t.Errorf("EVAL without shebang across slots: %s", got)
	}
	if got := c.DoS("EVAL", "#!lua\nredis.call('get','a'); redis.call('get','b'); return 1", "0"); !strings.HasPrefix(got,
		"-ERR Script attempted to access keys that do not hash to the same slot script:") {
		t.Errorf("EVAL with shebang across slots: %s", got)
	}
	if got := c.DoS("EVAL", "#!lua flags=allow-cross-slot-keys\nredis.call('get','a'); redis.call('get','b'); return 1", "0"); got != ":1" {
		t.Errorf("EVAL allow-cross-slot-keys: %s", got)
	}
	if got := c.DoS("EVAL", "#!lua\nreturn redis.call('get','a')", "1", "b"); !strings.HasPrefix(got,
		"-ERR Script attempted to access keys that do not hash to the same slot script:") {
		t.Errorf("EVAL accessing another slot than declared: %s", got)
	}
	if got := c.DoS("EVAL", "#!lua flags=no-cluster\nreturn 1", "0"); got != "-ERR Can not run script on cluster, 'no-cluster' flag is set." {
		t.Errorf("EVAL no-cluster: %s", got)
	}

	// CLUSTER RESET HARD on an empty node: new ID, no slots.
	if _, err := c.Do("FLUSHALL"); err != nil {
		t.Fatal(err)
	}
	if got := c.DoS("CLUSTER", "RESET", "HARD"); got != "+OK" {
		t.Fatalf("CLUSTER RESET HARD: %s", got)
	}
	if clID(t, n) == id {
		t.Error("CLUSTER RESET HARD kept the node ID")
	}
	if got := c.DoS("GET", "foo"); got != "-CLUSTERDOWN Hash slot not served" {
		t.Errorf("GET after RESET: %s", got)
	}
}

func TestCluster_Config(t *testing.T) {
	n := clStart(t, 1)[0]
	c := n.c
	for _, kv := range [][2]string{{"cluster-enabled", "yes"}, {"cluster-node-timeout", "1000"},
		{"cluster-config-file", "nodes.conf"}, {"cluster-port", "0"}, {"cluster-require-full-coverage", "yes"},
		{"cluster-replica-no-failover", "no"}, {"cluster-announce-ip", ""}, {"cluster-announce-port", "0"}} {
		if got, want := c.DoS("CONFIG", "GET", kv[0]), fmt.Sprintf("*[%q, %q]", kv[0], kv[1]); got != want {
			t.Errorf("CONFIG GET %s: %s, want %s", kv[0], got, want)
		}
	}
	for _, kv := range [][2]string{{"cluster-node-timeout", "2000"}, {"cluster-require-full-coverage", "no"},
		{"cluster-replica-no-failover", "yes"}, {"cluster-announce-port", "7001"}} {
		if got := c.DoS("CONFIG", "SET", kv[0], kv[1]); got != "+OK" {
			t.Errorf("CONFIG SET %s: %s", kv[0], got)
		}
	}
	if got := c.DoS("CLUSTER", "NODES"); !strings.Contains(got, ":7001@") || !strings.Contains(got, "nofailover") {
		t.Errorf("CLUSTER NODES after CONFIG SET: %s", got)
	}
	for _, name := range []string{"cluster-enabled", "cluster-config-file", "cluster-port"} {
		if got := c.DoS("CONFIG", "SET", name, "1"); !strings.Contains(got, "can't set immutable config") {
			t.Errorf("CONFIG SET %s: %s", name, got)
		}
	}
	// With full coverage not required, a key of a served slot works while
	// others are unassigned.
	if _, err := c.Do("CLUSTER", "ADDSLOTS", "12182"); err != nil {
		t.Fatal(err)
	}
	clWaitOK(t, n)
	if got := c.DoS("SET", "foo", "1"); got != "+OK" {
		t.Errorf("SET with partial coverage: %s", got)
	}
	if got := c.DoS("SET", "bar", "1"); got != "-CLUSTERDOWN Hash slot not served" {
		t.Errorf("SET in an unassigned slot: %s", got)
	}
	if _, err := c.Do("CONFIG", "SET", "cluster-require-full-coverage", "yes"); err != nil {
		t.Fatal(err)
	}
	clEventually(t, "cluster_state:fail", 5*time.Second, func() bool {
		return clField(c, "cluster_state", "CLUSTER", "INFO") == "fail"
	})
	if got := c.DoS("GET", "foo"); got != "-CLUSTERDOWN The cluster is down" {
		t.Errorf("GET while the cluster is down: %s", got)
	}
	if got := c.DoS("DBSIZE"); got != ":1" {
		t.Errorf("a keyless command while down: %s", got)
	}
}

// clRouted runs a command on the right node, following MOVED replies.
func clRouted(t *testing.T, nodes []*clNode, args ...string) resp.Value {
	t.Helper()
	n := nodes[0]
	for range 5 {
		v, err := n.c.Do(args...)
		if err != nil {
			t.Fatal(err)
		}
		if v.Type != '-' || !strings.HasPrefix(string(v.Str), "MOVED ") {
			return v
		}
		addr := strings.Fields(string(v.Str))[2]
		n = nil
		for _, m := range nodes {
			if m.addr == addr {
				n = m
			}
		}
		if n == nil {
			t.Fatalf("MOVED to unknown address %s", addr)
		}
	}
	t.Fatalf("%v: too many redirections", args)
	return resp.Value{}
}

func TestCluster_ThreeNodes(t *testing.T) {
	nodes := clStart(t, 3)
	ranges := [][2]int{{0, 5460}, {5461, 10922}, {10923, 16383}}
	for i, n := range nodes {
		if got := n.c.DoS("CLUSTER", "ADDSLOTSRANGE", strconv.Itoa(ranges[i][0]), strconv.Itoa(ranges[i][1])); got != "+OK" {
			t.Fatalf("ADDSLOTSRANGE: %s", got)
		}
	}
	clMeet(t, nodes)
	clWaitOK(t, nodes...)

	// A key of the second node's range, asked on the first, is redirected.
	k := keyIn(5461, 10922)
	slot := cluster.Slot(k)
	want := fmt.Sprintf("-MOVED %d %s", slot, nodes[1].addr)
	if got := nodes[0].c.DoS("SET", k, "v"); got != want {
		t.Errorf("SET on the wrong node: %s, want %s", got, want)
	}
	if got := nodes[1].c.DoS("SET", k, "v"); got != "+OK" {
		t.Errorf("SET on the owner: %s", got)
	}
	// Keys spread over the three nodes.
	for i := range 200 {
		key := "user:" + strconv.Itoa(i)
		if v := clRouted(t, nodes, "SET", key, strconv.Itoa(i)); v.Type != '+' {
			t.Fatalf("SET %s: %s", key, testutil.Render(v, false))
		}
	}
	total := 0
	for _, n := range nodes {
		v, _ := n.c.Do("DBSIZE")
		if v.Int == 0 {
			t.Errorf("node %s holds no key", n.addr)
		}
		total += int(v.Int)
	}
	if total != 201 {
		t.Errorf("keys over the nodes: %d, want 201", total)
	}
	for i := range 200 {
		key := "user:" + strconv.Itoa(i)
		if v := clRouted(t, nodes, "GET", key); string(v.Str) != strconv.Itoa(i) {
			t.Fatalf("GET %s: %s", key, testutil.Render(v, false))
		}
	}
	if v, _ := nodes[2].c.Do("CLUSTER", "SLOTS"); len(v.Elems) != 3 {
		t.Errorf("CLUSTER SLOTS: %s", testutil.Render(v, false))
	}
	if got := clField(nodes[0].c, "cluster_size", "CLUSTER", "INFO"); got != "3" {
		t.Errorf("cluster_size = %s", got)
	}

	// PUBLISH reaches subscribers on every node.
	sub := testutil.MustDial(t, nodes[2].addr)
	defer func() { _ = sub.Close() }()
	if v, err := sub.Do("SUBSCRIBE", "news"); err != nil || len(v.Elems) != 3 {
		t.Fatalf("SUBSCRIBE: %v", err)
	}
	if _, err := nodes[0].c.Do("PUBLISH", "news", "hello"); err != nil {
		t.Fatal(err)
	}
	if v, err := sub.Read(); err != nil || testutil.Render(v, false) != `*["message", "news", "hello"]` {
		t.Errorf("message from another node: %v %s", err, testutil.Render(v, false))
	}

	// Shard channels route by slot.
	ch := keyIn(10923, 16383)
	want = fmt.Sprintf("-MOVED %d %s", cluster.Slot(ch), nodes[2].addr)
	if got := nodes[0].c.DoS("SPUBLISH", ch, "x"); got != want {
		t.Errorf("SPUBLISH on the wrong node: %s, want %s", got, want)
	}
	ssub := testutil.MustDial(t, nodes[2].addr)
	defer func() { _ = ssub.Close() }()
	if v, err := ssub.Do("SSUBSCRIBE", ch); err != nil || len(v.Elems) != 3 {
		t.Fatalf("SSUBSCRIBE: %v %s", err, testutil.Render(v, false))
	}
	if got := nodes[2].c.DoS("SPUBLISH", ch, "x"); got != ":1" {
		t.Errorf("SPUBLISH on the owner: %s", got)
	}
	if got := nodes[1].c.DoS("SSUBSCRIBE", ch); got != want {
		t.Errorf("SSUBSCRIBE on the wrong node: %s", got)
	}
}

func TestCluster_SlotMigration(t *testing.T) {
	nodes := clStart(t, 2)
	a, b := nodes[0], nodes[1]
	if _, err := a.c.Do("CLUSTER", "ADDSLOTSRANGE", "0", "16383"); err != nil {
		t.Fatal(err)
	}
	clMeet(t, nodes)
	clWaitOK(t, a, b)
	idA, idB := clID(t, a), clID(t, b)

	slot := cluster.Slot("foo")
	s := strconv.Itoa(int(slot))
	if _, err := a.c.Do("SET", "foo", "bar"); err != nil {
		t.Fatal(err)
	}
	if got := b.c.DoS("GET", "foo"); got != fmt.Sprintf("-MOVED %d %s", slot, a.addr) {
		t.Errorf("GET on a node without slots: %s", got)
	}
	if got := b.c.DoS("CLUSTER", "SETSLOT", s, "IMPORTING", idA); got != "+OK" {
		t.Fatalf("SETSLOT IMPORTING: %s", got)
	}
	if got := a.c.DoS("CLUSTER", "SETSLOT", s, "MIGRATING", idB); got != "+OK" {
		t.Fatalf("SETSLOT MIGRATING: %s", got)
	}
	ask := fmt.Sprintf("-ASK %d %s", slot, b.addr)
	if got := a.c.DoS("GET", "foo"); got != `"bar"` {
		t.Errorf("GET of a present key while migrating: %s", got)
	}
	if got := a.c.DoS("GET", "{foo}x"); got != ask {
		t.Errorf("GET of an absent key while migrating: %s, want %s", got, ask)
	}
	if got := a.c.DoS("MSET", "foo", "1", "{foo}x", "2"); got != "-TRYAGAIN Multiple keys request during rehashing of slot" {
		t.Errorf("MSET with one key absent: %s", got)
	}
	if got := b.c.DoS("GET", "{foo}x"); got != fmt.Sprintf("-MOVED %d %s", slot, a.addr) {
		t.Errorf("GET on the importing node without ASKING: %s", got)
	}
	if _, err := b.c.Do("ASKING"); err != nil {
		t.Fatal(err)
	}
	if got := b.c.DoS("GET", "{foo}x"); got != "(nil)" {
		t.Errorf("GET on the importing node after ASKING: %s", got)
	}
	if got := b.c.DoS("GET", "{foo}x"); !strings.HasPrefix(got, "-MOVED ") {
		t.Errorf("ASKING lasted more than one command: %s", got)
	}

	// MIGRATE sends RESTORE-ASKING, which the importing node serves.
	if got := a.c.DoS("MIGRATE", "127.0.0.1", strconv.Itoa(b.port), "", "0", "5000", "KEYS", "foo"); got != "+OK" {
		t.Fatalf("MIGRATE: %s", got)
	}
	if got := a.c.DoS("GET", "foo"); got != ask {
		t.Errorf("GET after the key left: %s", got)
	}
	if _, err := b.c.Do("ASKING"); err != nil {
		t.Fatal(err)
	}
	if got := b.c.DoS("GET", "foo"); got != `"bar"` {
		t.Errorf("GET of the migrated key with ASKING: %s", got)
	}
	if got := a.c.DoS("CLUSTER", "COUNTKEYSINSLOT", s); got != ":0" {
		t.Errorf("COUNTKEYSINSLOT on the source: %s", got)
	}
	for _, n := range []*clNode{b, a} {
		if got := n.c.DoS("CLUSTER", "SETSLOT", s, "NODE", idB); got != "+OK" {
			t.Fatalf("SETSLOT NODE on %s: %s", n.addr, got)
		}
	}
	clEventually(t, "the slot to move", 10*time.Second, func() bool {
		return a.c.DoS("GET", "foo") == fmt.Sprintf("-MOVED %d %s", slot, b.addr)
	})
	if got := b.c.DoS("GET", "foo"); got != `"bar"` {
		t.Errorf("GET on the new owner: %s", got)
	}
}

// clRole returns the role field of INFO replication.
func clRole(n *clNode) string { return clField(n.c, "role", "INFO", "replication") }

func TestCluster_ReplicaAndFailover(t *testing.T) {
	nodes := clStart(t, 4)
	p1, p2, p3, r1 := nodes[0], nodes[1], nodes[2], nodes[3]
	ranges := [][2]int{{0, 5460}, {5461, 10922}, {10923, 16383}}
	for i, n := range nodes[:3] {
		if _, err := n.c.Do("CLUSTER", "ADDSLOTSRANGE", strconv.Itoa(ranges[i][0]), strconv.Itoa(ranges[i][1])); err != nil {
			t.Fatal(err)
		}
	}
	clMeet(t, nodes)
	clWaitOK(t, nodes...)
	id1 := clID(t, p1)

	if got := r1.c.DoS("CLUSTER", "REPLICATE", id1); got != "+OK" {
		t.Fatalf("CLUSTER REPLICATE: %s", got)
	}
	clEventually(t, "the replica's link", 15*time.Second, func() bool {
		return clField(r1.c, "master_link_status", "INFO", "replication") == "up"
	})
	clEventually(t, "the primary to list its replica", 10*time.Second, func() bool {
		v, _ := p2.c.Do("CLUSTER", "REPLICAS", id1)
		return len(v.Elems) == 1
	})

	k := keyIn(0, 5460)
	slot := cluster.Slot(k)
	if got := p1.c.DoS("SET", k, "one"); got != "+OK" {
		t.Fatal(got)
	}
	if _, err := p1.c.Do("WAIT", "1", "5000"); err != nil {
		t.Fatal(err)
	}
	moved := fmt.Sprintf("-MOVED %d %s", slot, p1.addr)
	if got := r1.c.DoS("GET", k); got != moved {
		t.Errorf("GET on the replica without READONLY: %s", got)
	}
	if _, err := r1.c.Do("READONLY"); err != nil {
		t.Fatal(err)
	}
	if got := r1.c.DoS("GET", k); got != `"one"` {
		t.Errorf("GET on the replica with READONLY: %s", got)
	}
	if got := r1.c.DoS("SET", k, "x"); got != moved {
		t.Errorf("SET on the replica with READONLY: %s", got)
	}
	if _, err := r1.c.Do("READWRITE"); err != nil {
		t.Fatal(err)
	}
	if got := r1.c.DoS("GET", k); got != moved {
		t.Errorf("GET on the replica after READWRITE: %s", got)
	}

	// A manual failover swaps the roles.
	if got := r1.c.DoS("CLUSTER", "FAILOVER"); got != "+OK" {
		t.Fatalf("CLUSTER FAILOVER: %s", got)
	}
	clEventually(t, "the replica to take over", 15*time.Second, func() bool {
		return clRole(r1) == "master" && clRole(p1) == "slave" &&
			p2.c.DoS("SET", k, "two") == fmt.Sprintf("-MOVED %d %s", slot, r1.addr)
	})
	clEventually(t, "the new primary to accept writes", 10*time.Second, func() bool {
		return r1.c.DoS("SET", k, "two") == "+OK"
	})
	clEventually(t, "the old primary to follow", 15*time.Second, func() bool {
		return clField(p1.c, "master_link_status", "INFO", "replication") == "up"
	})
	if _, err := r1.c.Do("WAIT", "1", "5000"); err != nil {
		t.Fatal(err)
	}
	if got := p1.c.DoS("GET", k); got != fmt.Sprintf("-MOVED %d %s", slot, r1.addr) {
		t.Errorf("GET on the demoted primary: %s", got)
	}

	// Killing the primary promotes its replica without help.
	if err := r1.s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	clEventually(t, "the replica to be promoted after its primary died", 30*time.Second, func() bool {
		return clRole(p1) == "master"
	})
	clEventually(t, "writes to succeed again", 15*time.Second, func() bool {
		return p1.c.DoS("SET", "{"+k+"}2", "3") == "+OK"
	})
	if got := p1.c.DoS("GET", k); got != `"two"` {
		t.Errorf("data after the failover: %s", got)
	}
	for _, n := range []*clNode{p2, p3} {
		clEventually(t, "the others to route to the new primary", 15*time.Second, func() bool {
			return n.c.DoS("GET", k) == fmt.Sprintf("-MOVED %d %s", slot, p1.addr)
		})
	}
}
