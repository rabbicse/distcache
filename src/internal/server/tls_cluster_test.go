// Tests of cluster mode with tls-cluster yes: three nodes meet over a TLS
// bus, redirects and the CLUSTER replies carry the nodes' TLS ports to a
// client connected over TLS and their plain ports to one on the plain port,
// the bus refuses a peer that does not speak TLS, and MIGRATE moves keys over
// TLS.

package server_test

import (
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/cluster"
	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// tlsClNode is a cluster node with a plain and a TLS port.
type tlsClNode struct {
	clNode
	tlsAddr string
	tlsPort int
}

// tlsClStart starts n cluster nodes with tls-cluster and tls-replication
// yes; each has a plain port (for the test's own client), a tls-port and a
// cluster-port, all free ports.
func tlsClStart(t *testing.T, pki *testutil.TLSPKI, n int) []*tlsClNode {
	t.Helper()
	nodes := make([]*tlsClNode, n)
	for i := range nodes {
		s, addr := testutil.StartServerOpts(t, testutil.Options{
			Mutate: func(c *config.Config) {
				c.Port = testutil.FreePort(t)
				pki.Configure(t, c, testutil.FreePort(t))
				mustSet(t, c, "cluster-enabled", "yes")
				mustSet(t, c, "cluster-node-timeout", "1000")
				mustSet(t, c, "cluster-port", strconv.Itoa(testutil.FreePort(t)))
				mustSet(t, c, "tls-cluster", "yes")
				mustSet(t, c, "tls-replication", "yes")
			},
			BeforeStart: func(s *server.Server) { s.SetClusterTiming(clTiming) },
		})
		_, p, _ := strings.Cut(addr, ":")
		port, _ := strconv.Atoi(p)
		c := testutil.MustDial(t, addr)
		nodes[i] = &tlsClNode{
			clNode:  clNode{s: s, addr: addr, port: port, c: c},
			tlsAddr: s.TLSAddr(),
			tlsPort: tlsPortOf(t, s.TLSAddr()),
		}
	}
	return nodes
}

// tlsClMeet introduces every node to the first one by its TLS port and bus
// port, and waits until all know each other.
func tlsClMeet(t *testing.T, nodes []*tlsClNode) {
	t.Helper()
	for _, n := range nodes[1:] {
		if got := nodes[0].c.DoS("CLUSTER", "MEET", "127.0.0.1", strconv.Itoa(n.tlsPort), strconv.Itoa(n.s.ClusterBusPort())); got != "+OK" {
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

// TestTLS_ClusterPortPerConnection checks that with tls-cluster yes, as in
// Redis, MOVED, ASK, CLUSTER SLOTS and CLUSTER NODES give a client connected
// on the plain port the nodes' plain ports and one connected over TLS their
// TLS ports, and that CLUSTER SHARDS gives both of them port and tls-port.
func TestTLS_ClusterPortPerConnection(t *testing.T) {
	pki := testutil.NewTLSPKI(t)
	nodes := tlsClStart(t, pki, 2)
	mustDo(t, nodes[0].c, "+OK", "CLUSTER", "ADDSLOTSRANGE", "0", "8191")
	mustDo(t, nodes[1].c, "+OK", "CLUSTER", "ADDSLOTSRANGE", "8192", "16383")
	tlsClMeet(t, nodes)
	clWaitOK(t, nodes[0].c0(), nodes[1].c0())
	plain, overTLS := nodes[0].c, tlsClDial(t, pki, nodes[0])
	// The plain port travels in the heartbeat extension, which a node sends
	// once its peer has said it reads it.
	clEventually(t, "node 0 to learn node 1's plain port", 15*time.Second, func() bool {
		return strings.Contains(plain.DoS("CLUSTER", "NODES"), fmt.Sprintf("127.0.0.1:%d@", nodes[1].port))
	})

	k := keyIn(8192, 16383)
	for _, tc := range []struct {
		name string
		c    *testutil.Client
		port int
	}{{"plain", plain, nodes[1].port}, {"TLS", overTLS, nodes[1].tlsPort}} {
		want := fmt.Sprintf("-MOVED %d 127.0.0.1:%d", cluster.Slot(k), tc.port)
		if got := tc.c.DoS("GET", k); got != want {
			t.Errorf("%s client: GET on the wrong node: %s, want %s", tc.name, got, want)
		}
	}

	for _, tc := range []struct {
		name      string
		c         *testutil.Client
		port, not func(*tlsClNode) int
	}{
		{"plain", plain, func(n *tlsClNode) int { return n.port }, func(n *tlsClNode) int { return n.tlsPort }},
		{"TLS", overTLS, func(n *tlsClNode) int { return n.tlsPort }, func(n *tlsClNode) int { return n.port }},
	} {
		text := tc.c.DoS("CLUSTER", "NODES")
		for _, n := range nodes {
			want := fmt.Sprintf("127.0.0.1:%d@%d", tc.port(n), n.s.ClusterBusPort())
			if !strings.Contains(text, want) {
				t.Errorf("%s client: CLUSTER NODES has no %s: %s", tc.name, want, text)
			}
			if bad := fmt.Sprintf(":%d@", tc.not(n)); strings.Contains(text, bad) {
				t.Errorf("%s client: CLUSTER NODES has %s: %s", tc.name, bad, text)
			}
		}
		got := slotsPorts(t, tc.c)
		want := []int64{int64(tc.port(nodes[0])), int64(tc.port(nodes[1]))}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s client: CLUSTER SLOTS ports %v, want %v", tc.name, got, want)
		}
		shards := shardsPorts(t, tc.c)
		for _, n := range nodes {
			id := clID(t, n.c0())
			if want := [2]int64{int64(n.port), int64(n.tlsPort)}; shards[id] != want {
				t.Errorf("%s client: CLUSTER SHARDS port, tls-port of %s = %v, want %v", tc.name, id, shards[id], want)
			}
		}
	}

	// ASK: slot of k0 migrating from node 0 to node 1, k0 absent.
	k0 := keyIn(0, 8191)
	slot := strconv.Itoa(int(cluster.Slot(k0)))
	id0, id1 := clID(t, nodes[0].c0()), clID(t, nodes[1].c0())
	mustDo(t, nodes[1].c, "+OK", "CLUSTER", "SETSLOT", slot, "IMPORTING", id0)
	mustDo(t, nodes[0].c, "+OK", "CLUSTER", "SETSLOT", slot, "MIGRATING", id1)
	for _, tc := range []struct {
		name string
		c    *testutil.Client
		port int
	}{{"plain", plain, nodes[1].port}, {"TLS", overTLS, nodes[1].tlsPort}} {
		want := fmt.Sprintf("-ASK %s 127.0.0.1:%d", slot, tc.port)
		if got := tc.c.DoS("GET", k0); got != want {
			t.Errorf("%s client: GET of a key moving away: %s, want %s", tc.name, got, want)
		}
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
