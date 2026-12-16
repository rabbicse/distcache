// Tests of cluster mode with tls-cluster yes: three nodes meet over a TLS
// bus, redirects and the CLUSTER replies carry the nodes' TLS ports, the bus
// refuses a peer that does not speak TLS, and MIGRATE moves keys over TLS.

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
// MOVED, CLUSTER NODES and CLUSTER SLOTS give the TLS ports, that a TLS
// client follows a redirect, and that MIGRATE moves a key over TLS.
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
	want := fmt.Sprintf("-MOVED %d 127.0.0.1:%d", cluster.Slot(k), nodes[1].tlsPort)
	if got := nodes[0].c.DoS("SET", k, "v"); got != want {
		t.Errorf("SET on the wrong node: %s, want %s", got, want)
	}
	tc, err := testutil.DialTLS(nodes[1].tlsAddr, pki.ClientConfig(t, true))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tc.Close() }()
	if got := tc.DoS("SET", k, "v"); got != "+OK" {
		t.Errorf("SET on the owner over TLS: %s", got)
	}

	nodesReply := nodes[0].c.DoS("CLUSTER", "NODES")
	for _, n := range nodes {
		addr := fmt.Sprintf("127.0.0.1:%d@%d", n.tlsPort, n.s.ClusterBusPort())
		if !strings.Contains(nodesReply, addr) {
			t.Errorf("CLUSTER NODES has no %s: %s", addr, nodesReply)
		}
	}
	slots := nodes[2].c.DoS("CLUSTER", "SLOTS")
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
