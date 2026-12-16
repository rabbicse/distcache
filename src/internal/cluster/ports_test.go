// Tests of the two client ports a node announces (plain and TLS) and of the
// port each kind of client is given.

package cluster

import (
	"crypto/tls"
	"strconv"
	"strings"
	"testing"
	"time"
)

// shardPorts returns the plain and TLS ports viewer's CLUSTER SHARDS lists
// for node id, and whether it lists the node.
func shardPorts(viewer *tnode, id string) (plain, tlsPort int, ok bool) {
	for _, sh := range viewer.c.Shards() {
		for _, n := range sh.Nodes {
			if n.ID == id {
				return n.Port, n.TLSPort, true
			}
		}
	}
	return 0, 0, false
}

// TestAltPortGossip checks nodes learn each other's other client port from
// the heartbeat extension, and a change of the announced one, over a plain
// bus where it is the TLS port, and that, as in Redis with tls-cluster no, a
// TLS client is then given the TLS ports and any other the plain ports.
func TestAltPortGossip(t *testing.T) {
	a := startNode(t, func(c *Config) { c.AltPort = 26001 })
	b := startNode(t, func(c *Config) { c.AltPort = 26002 })
	a.meet(b)
	waitConverged(t, a, b)
	waitFor(t, 10*time.Second, "each node to learn the other's TLS port", func() bool {
		pa, ta, okA := shardPorts(b, a.id())
		pb, tb, okB := shardPorts(a, b.id())
		return okA && okB && pa == a.cfg.Port && ta == 26001 && pb == b.cfg.Port && tb == 26002
	})
	for tlsClient, port := range map[bool]int{false: a.cfg.Port, true: 26001} {
		want := "127.0.0.1:" + strconv.Itoa(port) + "@"
		if l := b.c.NodesText(tlsClient); !strings.Contains(l, want) {
			t.Errorf("NodesText(%v) lacks %s:\n%s", tlsClient, want, l)
		}
	}
	a.c.SetAnnounce("127.0.0.1", 0, 26101, 0)
	waitFor(t, 10*time.Second, "b to learn a's new TLS port", func() bool {
		_, ta, _ := shardPorts(b, a.id())
		return ta == 26101
	})
	if l, want := b.c.NodesText(true), "127.0.0.1:26101@"; !strings.Contains(l, want) {
		t.Errorf("NodesText(true) lacks %s:\n%s", want, l)
	}
}

// TestClientPortWithPlainBus checks that with the bus plain (tls-cluster
// no), as in Redis, a client connected over TLS is given the TLS ports and
// any other the plain ports in redirects, CLUSTER NODES, SLOTS and REPLICAS,
// a node without a TLS port is given to a TLS client with port 0, and one
// whose TLS port is unknown (it predates the announcement) with its plain
// port to both.
func TestClientPortWithPlainBus(t *testing.T) {
	c, err := New(Config{BusListen: []string{"127.0.0.1:0"}, Port: 7100, AltPort: 27100}, &fakeHost{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	c.lock()
	p := &node{id: strings.Repeat("a", idLen), shardID: newID(), flags: FlagPrimary, ip: "10.0.0.1", port: 7101, busPort: 17101, altPort: 27101, altKnown: true, configEpoch: 1}
	r := &node{id: strings.Repeat("b", idLen), shardID: p.shardID, flags: FlagReplica, ip: "10.0.0.2", port: 7102, busPort: 17102, altPort: 27102, altKnown: true, primary: p}
	noTLS := &node{id: strings.Repeat("c", idLen), shardID: newID(), flags: FlagPrimary, ip: "10.0.0.3", port: 7103, busPort: 17103, altKnown: true, configEpoch: 2}
	old := &node{id: strings.Repeat("d", idLen), shardID: newID(), flags: FlagPrimary, ip: "10.0.0.4", port: 7104, busPort: 17104, configEpoch: 3}
	for _, n := range []*node{p, r, noTLS, old} {
		c.nodes[n.id] = n
	}
	c.assignLocked(p, 1)
	c.assignLocked(noTLS, 2)
	c.assignLocked(old, 3)
	c.assignLocked(c.myself, 4)
	c.migrating[4] = p
	c.changedLocked()
	c.unlock()

	snap := c.Snapshot()
	for _, tc := range []struct {
		slot      uint16
		tlsClient bool
		want      string
	}{
		{1, false, "10.0.0.1:7101"},
		{1, true, "10.0.0.1:27101"},
		{2, false, "10.0.0.3:7103"},
		{2, true, "10.0.0.3:0"},
		{3, false, "10.0.0.4:7104"},
		{3, true, "10.0.0.4:7104"},
	} {
		if got := snap.Route(tc.slot).Node.AddrFor(tc.tlsClient); got != tc.want {
			t.Errorf("MOVED for slot %d, TLS client %v: %s, want %s", tc.slot, tc.tlsClient, got, tc.want)
		}
	}
	for tlsClient, want := range map[bool]string{false: "10.0.0.1:7101", true: "10.0.0.1:27101"} {
		if got := snap.Route(4).Target.AddrFor(tlsClient); got != want {
			t.Errorf("ASK target, TLS client %v: %s, want %s", tlsClient, got, want)
		}
	}

	for tlsClient, want := range map[bool][]string{
		false: {"10.0.0.1:7101@17101", "10.0.0.2:7102@17102", "10.0.0.3:7103@17103", "10.0.0.4:7104@17104", ":7100@"},
		true:  {"10.0.0.1:27101@17101", "10.0.0.2:27102@17102", "10.0.0.3:0@17103", "10.0.0.4:7104@17104", ":27100@"},
	} {
		text := c.NodesText(tlsClient)
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("NodesText(%v) lacks %s:\n%s", tlsClient, w, text)
			}
		}
		reps, err := c.Replicas(p.id, tlsClient)
		if err != nil || len(reps) != 1 || !strings.Contains(reps[0], want[1]) {
			t.Errorf("Replicas(%v) = %q, %v", tlsClient, reps, err)
		}
	}

	for tlsClient, want := range map[bool][3]int{false: {7101, 7102, 7103}, true: {27101, 27102, 0}} {
		for _, rg := range c.Slots(tlsClient) {
			switch rg.Start {
			case 1:
				if rg.Primary.Port != want[0] || len(rg.Replicas) != 1 || rg.Replicas[0].Port != want[1] {
					t.Errorf("Slots(%v) range 1: %+v, want ports %v", tlsClient, rg, want)
				}
			case 2:
				if rg.Primary.Port != want[2] {
					t.Errorf("Slots(%v) range 2: %+v, want port %d", tlsClient, rg, want[2])
				}
			}
		}
	}

	wantShards := map[string][2]int{p.id: {7101, 27101}, r.id: {7102, 27102}, noTLS.id: {7103, 0}, old.id: {7104, 0}, c.MyID(): {7100, 27100}}
	for _, sh := range c.Shards() {
		for _, n := range sh.Nodes {
			if w := wantShards[n.ID]; n.Port != w[0] || n.TLSPort != w[1] {
				t.Errorf("Shards node %s: port %d, tls-port %d, want %v", n.ID, n.Port, n.TLSPort, w)
			}
		}
	}
}

// TestClientPortWithTLSBus checks that with the bus on TLS a client
// connected over TLS is given the TLS ports and any other the plain ports,
// in redirects, CLUSTER NODES, SLOTS and REPLICAS, that CLUSTER SHARDS lists
// both, that, as in Redis, a TLS-only node is given to a plain client with
// port 0, and that a node whose plain port is unknown (it predates the
// announcement) is given with its TLS port to both.
func TestClientPortWithTLSBus(t *testing.T) {
	c, err := New(Config{
		BusListen: []string{"127.0.0.1:0"},
		Port:      7100, // tls-port: the bus is TLS
		AltPort:   6100,
		ServerTLS: func() *tls.Config { return nil },
		ClientTLS: func() *tls.Config { return nil },
	}, &fakeHost{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	c.lock()
	p := &node{id: strings.Repeat("a", idLen), shardID: newID(), flags: FlagPrimary, ip: "10.0.0.1", port: 7101, busPort: 17101, altPort: 6101, altKnown: true, configEpoch: 1}
	r := &node{id: strings.Repeat("b", idLen), shardID: p.shardID, flags: FlagReplica, ip: "10.0.0.2", port: 7102, busPort: 17102, altPort: 6102, altKnown: true, primary: p}
	old := &node{id: strings.Repeat("c", idLen), shardID: newID(), flags: FlagPrimary, ip: "10.0.0.3", port: 7103, busPort: 17103, configEpoch: 2}
	tlsOnly := &node{id: strings.Repeat("d", idLen), shardID: newID(), flags: FlagPrimary, ip: "10.0.0.4", port: 7104, busPort: 17104, altKnown: true, configEpoch: 3}
	for _, n := range []*node{p, r, old, tlsOnly} {
		c.nodes[n.id] = n
	}
	c.assignLocked(p, 1)
	c.assignLocked(old, 2)
	c.assignLocked(c.myself, 3)
	c.migrating[3] = p
	c.assignLocked(tlsOnly, 4)
	c.changedLocked()
	c.unlock()

	snap := c.Snapshot()
	for _, tc := range []struct {
		slot      uint16
		tlsClient bool
		want      string
	}{
		{1, true, "10.0.0.1:7101"},
		{1, false, "10.0.0.1:6101"},
		{2, true, "10.0.0.3:7103"},
		{2, false, "10.0.0.3:7103"},
		{4, true, "10.0.0.4:7104"},
		{4, false, "10.0.0.4:0"},
	} {
		if got := snap.Route(tc.slot).Node.AddrFor(tc.tlsClient); got != tc.want {
			t.Errorf("MOVED for slot %d, TLS client %v: %s, want %s", tc.slot, tc.tlsClient, got, tc.want)
		}
	}
	if got := snap.Route(3).Target.AddrFor(false); got != "10.0.0.1:6101" {
		t.Errorf("ASK target for a plain client: %s", got)
	}
	if got := snap.Route(3).Target.AddrFor(true); got != "10.0.0.1:7101" {
		t.Errorf("ASK target for a TLS client: %s", got)
	}

	for tlsClient, want := range map[bool][]string{
		true:  {"10.0.0.1:7101@17101", "10.0.0.2:7102@17102", "10.0.0.3:7103@17103", "10.0.0.4:7104@17104", ":7100@"},
		false: {"10.0.0.1:6101@17101", "10.0.0.2:6102@17102", "10.0.0.3:7103@17103", "10.0.0.4:0@17104", ":6100@"},
	} {
		text := c.NodesText(tlsClient)
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("NodesText(%v) lacks %s:\n%s", tlsClient, w, text)
			}
		}
		reps, err := c.Replicas(p.id, tlsClient)
		if err != nil || len(reps) != 1 || !strings.Contains(reps[0], want[1]) {
			t.Errorf("Replicas(%v) = %q, %v", tlsClient, reps, err)
		}
	}

	for tlsClient, want := range map[bool][3]int{true: {7101, 7102, 7104}, false: {6101, 6102, 0}} {
		var found int
		for _, rg := range c.Slots(tlsClient) {
			switch rg.Start {
			case 1:
				found++
				if rg.Primary.Port != want[0] || len(rg.Replicas) != 1 || rg.Replicas[0].Port != want[1] {
					t.Errorf("Slots(%v) range 1: %+v, want ports %v", tlsClient, rg, want)
				}
			case 4:
				found++
				if rg.Primary.Port != want[2] {
					t.Errorf("Slots(%v) range 4: %+v, want port %d", tlsClient, rg, want[2])
				}
			}
		}
		if found != 2 {
			t.Errorf("Slots(%v) lacks slot 1 or 4", tlsClient)
		}
	}

	wantShards := map[string][2]int{p.id: {6101, 7101}, r.id: {6102, 7102}, old.id: {0, 7103}, tlsOnly.id: {0, 7104}, c.MyID(): {6100, 7100}}
	for _, sh := range c.Shards() {
		for _, n := range sh.Nodes {
			if w := wantShards[n.ID]; n.Port != w[0] || n.TLSPort != w[1] {
				t.Errorf("Shards node %s: port %d, tls-port %d, want %v", n.ID, n.Port, n.TLSPort, w)
			}
		}
	}
}
