// Tests of cluster mode with TLS: three nodes meet over a TLS bus, as in
// Redis redirects and the CLUSTER replies carry the nodes' TLS ports to a
// client connected over TLS and their plain ports to one on the plain port
// (with tls-cluster yes or no), the bus refuses a peer that does not speak
// TLS, and MIGRATE moves keys over TLS.

package server_test

import (
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/cluster"
	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// tlsClNode is a cluster node with a TLS port and, unless it is TLS-only
// (port 0), a plain port.
type tlsClNode struct {
	clNode
	tlsAddr string
	tlsPort int
	// plainBus says the node runs with tls-cluster no.
	plainBus bool
}

// tlsClOptions varies the nodes tlsClStartOpts starts.
type tlsClOptions struct {
	// plainBus leaves tls-cluster off, so the bus is plain.
	plainBus bool
	// tlsOnly lists the indexes of the nodes started with port 0, without
	// a plain port.
	tlsOnly []int
}

// tlsClStart starts n cluster nodes with tls-cluster and tls-replication
// yes; each has a plain port (for the test's own client), a tls-port and a
// cluster-port, all free ports.
func tlsClStart(t *testing.T, pki *testutil.TLSPKI, n int) []*tlsClNode {
	t.Helper()
	return tlsClStartOpts(t, pki, n, tlsClOptions{})
}

// tlsClStartOpts is tlsClStart with the variations of o. The client of a
// TLS-only node (clNode.c) is connected over TLS, and its port is 0.
func tlsClStartOpts(t *testing.T, pki *testutil.TLSPKI, n int, o tlsClOptions) []*tlsClNode {
	t.Helper()
	nodes := make([]*tlsClNode, n)
	for i := range nodes {
		tlsOnly := slices.Contains(o.tlsOnly, i)
		s, addr := testutil.StartServerOpts(t, testutil.Options{
			Mutate: func(c *config.Config) {
				c.Port = testutil.FreePort(t)
				if tlsOnly {
					c.Port = 0
				}
				pki.Configure(t, c, testutil.FreePort(t))
				mustSet(t, c, "cluster-enabled", "yes")
				mustSet(t, c, "cluster-node-timeout", "1000")
				mustSet(t, c, "cluster-port", strconv.Itoa(testutil.FreePort(t)))
				if !o.plainBus {
					mustSet(t, c, "tls-cluster", "yes")
				}
				mustSet(t, c, "tls-replication", "yes")
			},
			BeforeStart: func(s *server.Server) { s.SetClusterTiming(clTiming) },
		})
		nodes[i] = &tlsClNode{
			tlsAddr:  s.TLSAddr(),
			tlsPort:  tlsPortOf(t, s.TLSAddr()),
			plainBus: o.plainBus,
		}
		if tlsOnly {
			c, err := testutil.DialTLS(addr, pki.ClientConfig(t, true))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			nodes[i].clNode = clNode{s: s, addr: addr, c: c}
			continue
		}
		_, p, _ := strings.Cut(addr, ":")
		port, _ := strconv.Atoi(p)
		nodes[i].clNode = clNode{s: s, addr: addr, port: port, c: testutil.MustDial(t, addr)}
	}
	return nodes
}

// tlsClMeet introduces every node to the first one by its client port of the
// bus's kind (the TLS port with tls-cluster yes) and bus port, and waits
// until all know each other.
func tlsClMeet(t *testing.T, nodes []*tlsClNode) {
	t.Helper()
	for _, n := range nodes[1:] {
		port := n.tlsPort
		if n.plainBus {
			port = n.port
		}
		if got := nodes[0].c.DoS("CLUSTER", "MEET", "127.0.0.1", strconv.Itoa(port), strconv.Itoa(n.s.ClusterBusPort())); got != "+OK" {
			t.Fatalf("CLUSTER MEET: %s", got)
		}
	}
	want := strconv.Itoa(len(nodes))
	for _, n := range nodes {
		clEventually(t, "every node to know the others over the TLS bus", 15*time.Second, func() bool {
			return clField(n.c, "cluster_known_nodes", "CLUSTER", "INFO") == want &&
				!strings.Contains(n.c.DoS("CLUSTER", "NODES"), "handshake")
		})
	}
}

// TestTLS_Cluster checks three nodes form a cluster over the TLS bus, that
// MOVED, CLUSTER NODES and CLUSTER SLOTS give a TLS client the TLS ports,
// that it follows a redirect, and that MIGRATE moves a key over TLS.
func TestTLS_Cluster(t *testing.T) {
	pki := testutil.NewTLSPKI(t)
	nodes := tlsClStart(t, pki, 3)
	ranges := [][2]int{{0, 5460}, {5461, 10922}, {10923, 16383}}
	for i, n := range nodes {
		if got := n.c.DoS("CLUSTER", "ADDSLOTSRANGE", strconv.Itoa(ranges[i][0]), strconv.Itoa(ranges[i][1])); got != "+OK" {
			t.Fatalf("ADDSLOTSRANGE: %s", got)
		}
	}
	tlsClMeet(t, nodes)
	clWaitOK(t, nodes[0].c0(), nodes[1].c0(), nodes[2].c0())

	k := keyIn(5461, 10922)
	t0 := tlsClDial(t, pki, nodes[0])
	want := fmt.Sprintf("-MOVED %d 127.0.0.1:%d", cluster.Slot(k), nodes[1].tlsPort)
	if got := t0.DoS("SET", k, "v"); got != want {
		t.Errorf("SET on the wrong node: %s, want %s", got, want)
	}
	tc := tlsClDial(t, pki, nodes[1])
	if got := tc.DoS("SET", k, "v"); got != "+OK" {
		t.Errorf("SET on the owner over TLS: %s", got)
	}

	nodesReply := t0.DoS("CLUSTER", "NODES")
	for _, n := range nodes {
		addr := fmt.Sprintf("127.0.0.1:%d@%d", n.tlsPort, n.s.ClusterBusPort())
		if !strings.Contains(nodesReply, addr) {
			t.Errorf("CLUSTER NODES has no %s: %s", addr, nodesReply)
		}
	}
	slots := tlsClDial(t, pki, nodes[2]).DoS("CLUSTER", "SLOTS")
	for _, n := range nodes {
		if !strings.Contains(slots, ":"+strconv.Itoa(n.tlsPort)) {
			t.Errorf("CLUSTER SLOTS has no port %d: %s", n.tlsPort, slots)
		}
	}

	// MIGRATE dials the target's TLS port with TLS.
	k0 := keyIn(0, 5460)
	mustDo(t, nodes[0].c, "+OK", "SET", k0, "moving")
	slot := strconv.Itoa(int(cluster.Slot(k0)))
	id0, id1 := clID(t, &nodes[0].clNode), clID(t, &nodes[1].clNode)
	mustDo(t, nodes[1].c, "+OK", "CLUSTER", "SETSLOT", slot, "IMPORTING", id0)
	mustDo(t, nodes[0].c, "+OK", "CLUSTER", "SETSLOT", slot, "MIGRATING", id1)
	if got := nodes[0].c.DoS("MIGRATE", "127.0.0.1", strconv.Itoa(nodes[1].tlsPort), k0, "0", "5000"); got != "+OK" {
		t.Fatalf("MIGRATE over TLS: %s", got)
	}
	if got := nodes[1].c.DoS("ASKING"); got != "+OK" {
		t.Fatalf("ASKING: %s", got)
	}
	if got := nodes[1].c.DoS("GET", k0); got != `"moving"` {
		t.Errorf("GET of the migrated key on the target: %s", got)
	}
}

// tlsClDial connects to n's tls-port with a client certificate; the client
// is closed when the test ends.
func tlsClDial(t *testing.T, pki *testutil.TLSPKI, n *tlsClNode) *testutil.Client {
	t.Helper()
	c, err := testutil.DialTLS(n.tlsAddr, pki.ClientConfig(t, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// slotsPorts returns the ports of every node CLUSTER SLOTS lists, in order.
func slotsPorts(t *testing.T, c *testutil.Client) []int64 {
	t.Helper()
	v, err := c.Do("CLUSTER", "SLOTS")
	if err != nil || v.Type != '*' {
		t.Fatalf("CLUSTER SLOTS: %v %s", err, testutil.Render(v, false))
	}
	var ports []int64
	for _, rg := range v.Elems {
		for _, n := range rg.Elems[2:] {
			ports = append(ports, n.Elems[1].Int)
		}
	}
	return ports
}

// shardsPorts returns, by node ID, the port and tls-port fields CLUSTER
// SHARDS lists (-1 for a missing field).
func shardsPorts(t *testing.T, c *testutil.Client) map[string][2]int64 {
	t.Helper()
	v, err := c.Do("CLUSTER", "SHARDS")
	if err != nil || v.Type != '*' {
		t.Fatalf("CLUSTER SHARDS: %v %s", err, testutil.Render(v, false))
	}
	out := map[string][2]int64{}
	for _, sh := range v.Elems {
		for i := 0; i+1 < len(sh.Elems); i += 2 {
			if string(sh.Elems[i].Str) != "nodes" {
				continue
			}
			for _, n := range sh.Elems[i+1].Elems {
				id, ports := "", [2]int64{-1, -1}
				for j := 0; j+1 < len(n.Elems); j += 2 {
					switch string(n.Elems[j].Str) {
					case "id":
						id = string(n.Elems[j+1].Str)
					case "port":
						ports[0] = n.Elems[j+1].Int
					case "tls-port":
						ports[1] = n.Elems[j+1].Int
					}
				}
				out[id] = ports
			}
		}
	}
	return out
}

// TestTLS_ClusterPortPerConnection checks the ports a client is given in
// MOVED, ASK, CLUSTER SLOTS, NODES and SHARDS, against what Redis 8.4 gives
// for the same setups: whatever tls-cluster says, a client connected over
// TLS gets every node's TLS port and one on the plain port the plain ports,
// a TLS-only node being given to it with port 0; CLUSTER SHARDS lists port
// (when the node has one) and tls-port to both.
func TestTLS_ClusterPortPerConnection(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    tlsClOptions
	}{
		{"tls-cluster yes, node 0 TLS-only", tlsClOptions{tlsOnly: []int{0}}},
		{"tls-cluster no", tlsClOptions{plainBus: true}},
	} {
		t.Run(tc.name, func(t *testing.T) { testClusterPortPerConnection(t, tc.o) })
	}
}

// testClusterPortPerConnection runs TestTLS_ClusterPortPerConnection on
// three nodes started with o, asking node 1 (which has both ports).
func testClusterPortPerConnection(t *testing.T, o tlsClOptions) {
	pki := testutil.NewTLSPKI(t)
	nodes := tlsClStartOpts(t, pki, 3, o)
	ranges := [][2]int{{0, 5460}, {5461, 10922}, {10923, 16383}}
	for i, n := range nodes {
		mustDo(t, n.c, "+OK", "CLUSTER", "ADDSLOTSRANGE", strconv.Itoa(ranges[i][0]), strconv.Itoa(ranges[i][1]))
	}
	tlsClMeet(t, nodes)
	clWaitOK(t, nodes[0].c0(), nodes[1].c0(), nodes[2].c0())
	plain, overTLS := nodes[1].c, tlsClDial(t, pki, nodes[1])
	clients := []struct {
		name string
		c    *testutil.Client
		// port is the port of n this client is to be given.
		port func(n *tlsClNode) int
	}{
		{"plain", plain, func(n *tlsClNode) int { return n.port }},
		{"TLS", overTLS, func(n *tlsClNode) int { return n.tlsPort }},
	}
	// The other client port travels in the heartbeat extension, which a
	// node sends once its peer has said it reads it.
	for _, cl := range clients {
		clEventually(t, cl.name+" client: node 1 to learn every node's port", 15*time.Second, func() bool {
			text := cl.c.DoS("CLUSTER", "NODES")
			for _, n := range nodes {
				if !strings.Contains(text, fmt.Sprintf("127.0.0.1:%d@%d", cl.port(n), n.s.ClusterBusPort())) {
					return false
				}
			}
			return true
		})
	}

	k := keyIn(0, 5460)
	for _, cl := range clients {
		want := fmt.Sprintf("-MOVED %d 127.0.0.1:%d", cluster.Slot(k), cl.port(nodes[0]))
		if got := cl.c.DoS("GET", k); got != want {
			t.Errorf("%s client: GET on the wrong node: %s, want %s", cl.name, got, want)
		}

		text := cl.c.DoS("CLUSTER", "NODES")
		for _, n := range nodes {
			for _, other := range []int{n.port, n.tlsPort} {
				if other == cl.port(n) {
					continue
				}
				if bad := fmt.Sprintf(":%d@%d", other, n.s.ClusterBusPort()); strings.Contains(text, bad) {
					t.Errorf("%s client: CLUSTER NODES has %s: %s", cl.name, bad, text)
				}
			}
		}
		got := slotsPorts(t, cl.c)
		want = fmt.Sprint([]int64{int64(cl.port(nodes[0])), int64(cl.port(nodes[1])), int64(cl.port(nodes[2]))})
		if fmt.Sprint(got) != want {
			t.Errorf("%s client: CLUSTER SLOTS ports %v, want %v", cl.name, got, want)
		}
		shards := shardsPorts(t, cl.c)
		for _, n := range nodes {
			id := clID(t, n.c0())
			plainPort := int64(n.port)
			if plainPort == 0 {
				plainPort = -1 // no port field
			}
			if want := [2]int64{plainPort, int64(n.tlsPort)}; shards[id] != want {
				t.Errorf("%s client: CLUSTER SHARDS port, tls-port of %s = %v, want %v", cl.name, id, shards[id], want)
			}
		}
	}

	// ASK: a slot of node 1 migrating to node 0, the key absent.
	k1 := keyIn(5461, 10922)
	slot := strconv.Itoa(int(cluster.Slot(k1)))
	id0, id1 := clID(t, nodes[0].c0()), clID(t, nodes[1].c0())
	mustDo(t, nodes[0].c, "+OK", "CLUSTER", "SETSLOT", slot, "IMPORTING", id1)
	mustDo(t, nodes[1].c, "+OK", "CLUSTER", "SETSLOT", slot, "MIGRATING", id0)
	for _, cl := range clients {
		want := fmt.Sprintf("-ASK %s 127.0.0.1:%d", slot, cl.port(nodes[0]))
		if got := cl.c.DoS("GET", k1); got != want {
			t.Errorf("%s client: GET of a key moving away: %s, want %s", cl.name, got, want)
		}
	}
}

// TestTLS_ClusterAnnouncePortIsPlainOnly checks, against what Redis 8.4
// gives, that cluster-announce-port replaces only a node's plain port, also
// with tls-cluster yes and no cluster-announce-tls-port: plain clients see
// the announced port, TLS clients (asking another node or the node itself)
// the real TLS port, CLUSTER SHARDS lists port 9001 and the real tls-port,
// and the bus port is unchanged.
func TestTLS_ClusterAnnouncePortIsPlainOnly(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    tlsClOptions
	}{
		{"tls-cluster yes", tlsClOptions{}},
		{"tls-cluster no", tlsClOptions{plainBus: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pki := testutil.NewTLSPKI(t)
			nodes := tlsClStartOpts(t, pki, 2, tc.o)
			mustDo(t, nodes[0].c, "+OK", "CLUSTER", "ADDSLOTSRANGE", "0", "8191")
			mustDo(t, nodes[1].c, "+OK", "CLUSTER", "ADDSLOTSRANGE", "8192", "16383")
			tlsClMeet(t, nodes)
			clWaitOK(t, nodes[0].c0(), nodes[1].c0())
			mustDo(t, nodes[0].c, "+OK", "CONFIG", "SET", "cluster-announce-port", "9001")
			n0, bus0 := nodes[0], nodes[0].s.ClusterBusPort()
			id0 := clID(t, n0.c0())
			plain, overTLS := nodes[1].c, tlsClDial(t, pki, nodes[1])
			plainWant := fmt.Sprintf("127.0.0.1:9001@%d", bus0)
			clEventually(t, "node 1 to learn node 0's announced port", 15*time.Second, func() bool {
				return strings.Contains(plain.DoS("CLUSTER", "NODES"), plainWant)
			})
			tlsWant := fmt.Sprintf("127.0.0.1:%d@%d", n0.tlsPort, bus0)
			if text := overTLS.DoS("CLUSTER", "NODES"); !strings.Contains(text, tlsWant) {
				t.Errorf("TLS client of node 1: CLUSTER NODES has no %s: %s", tlsWant, text)
			}
			self := tlsClDial(t, pki, n0).DoS("CLUSTER", "NODES")
			if want := tlsWant + " myself"; !strings.Contains(self, want) {
				t.Errorf("TLS client of node 0: CLUSTER NODES has no %s: %s", want, self)
			}
			if self := n0.c.DoS("CLUSTER", "NODES"); n0.port != 0 && !strings.Contains(self, plainWant+" myself") {
				t.Errorf("plain client of node 0: CLUSTER NODES has no %s myself: %s", plainWant, self)
			}
			for name, c := range map[string]*testutil.Client{"plain": plain, "TLS": overTLS} {
				port := int64(9001)
				if name == "TLS" {
					port = int64(n0.tlsPort)
				}
				if got := slotsPorts(t, c); len(got) != 2 || got[0] != port {
					t.Errorf("%s client: CLUSTER SLOTS ports %v, want node 0 on %d", name, got, port)
				}
				if got, want := shardsPorts(t, c)[id0], [2]int64{9001, int64(n0.tlsPort)}; got != want {
					t.Errorf("%s client: CLUSTER SHARDS port, tls-port of node 0 = %v, want %v", name, got, want)
				}
			}
		})
	}
}

// c0 returns the node as the plain cluster test helpers take it.
func (n *tlsClNode) c0() *clNode { return &n.clNode }

// TestTLS_ClusterBusRefusesPlain checks the bus of a tls-cluster node
// answers a plain peer with nothing it could parse and closes it, and the
// node keeps serving.
func TestTLS_ClusterBusRefusesPlain(t *testing.T) {
	pki := testutil.NewTLSPKI(t)
	n := tlsClStart(t, pki, 1)[0]
	conn, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(n.s.ClusterBusPort()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = conn.Write([]byte("DCBS\x00\x01\x00\x64\x00\x00\x00\x00"))
	buf := make([]byte, 64)
	for {
		m, err := conn.Read(buf)
		if m > 0 && string(buf[:min(m, 4)]) == "DCBS" {
			t.Fatalf("the bus answered a plain peer: %q", buf[:m])
		}
		if err != nil {
			if err != io.EOF && !isReset(err) {
				t.Errorf("read ended with %v, want the bus to close", err)
			}
			break
		}
	}
	if got := n.c.DoS("PING"); got != "+PONG" {
		t.Errorf("PING after a plain bus peer: %s", got)
	}
}
