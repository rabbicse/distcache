// Tests for the cluster parsers: CLUSTER INFO, CLUSTER NODES with migrating
// slots and failed nodes, CLUSTER SHARDS in RESP2 and RESP3 shapes, shard
// grouping and slot coverage.

package srvview

import (
	"reflect"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// Node IDs used by the cluster tests.
var (
	idA = strings.Repeat("a", 40)
	idB = strings.Repeat("b", 40)
	idC = strings.Repeat("c", 40)
	idD = strings.Repeat("d", 40)
	idE = strings.Repeat("e", 40)
	idX = strings.Repeat("f", 40) // a primary that is not in the list
)

// nodesText is a CLUSTER NODES reply with a migrating and an importing slot
// on this node, a failed primary, a suspected replica, a replica of an
// unknown primary and a handshake node without an address.
var nodesText = "txt:" + strings.Join([]string{
	idA + " 127.0.0.1:7000@17000 myself,master - 0 0 1 connected 0-5460 [5461->-" + idB + "] [100-<-" + idC + "]",
	idB + " 127.0.0.1:7001@17001,host-b master - 1700000000000 1700000001000 2 connected 5461-10922",
	idC + " 127.0.0.1:7002@17002 master,fail - 1700000000500 1699999000000 3 disconnected 10923-16000 16383",
	idD + " 127.0.0.1:7003@17003 slave,fail? " + idA + " 0 1700000002000 1 connected",
	idE + " 127.0.0.1:7004@17004 slave " + idX + " 0 1700000002000 4 connected",
	strings.Repeat("9", 40) + " :0@0 handshake,noaddr - 0 0 0 disconnected",
	"short line",
	"",
}, "\n")

// TestParseClusterInfo checks every field read from CLUSTER INFO.
func TestParseClusterInfo(t *testing.T) {
	text := "txt:cluster_state:fail\r\ncluster_slots_assigned:16000\r\ncluster_slots_ok:10000\r\ncluster_slots_pfail:1\r\ncluster_slots_fail:5999\r\ncluster_known_nodes:6\r\ncluster_size:3\r\ncluster_current_epoch:7\r\ncluster_my_epoch:2\r\ncluster_stats_messages_sent:10\r\n"
	want := ClusterInfo{State: "fail", SlotsAssigned: 16000, SlotsOK: 10000, SlotsPFail: 1, SlotsFail: 5999, KnownNodes: 6, Size: 3, CurrentEpoch: 7, MyEpoch: 2}
	if got := ParseClusterInfo(text); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// TestParseClusterNodes checks the fields, flags, slots and moves of each
// line and that short lines are skipped.
func TestParseClusterNodes(t *testing.T) {
	ns := ParseClusterNodes(nodesText)
	if len(ns) != 6 {
		t.Fatalf("got %d nodes, want 6: %+v", len(ns), ns)
	}
	a := ns[0]
	wantA := ClusterNode{
		ID: idA, Addr: "127.0.0.1:7000", BusPort: 17000, Flags: []string{"myself", "master"}, ConfigEpoch: 1, Connected: true,
		Slots: []SlotRange{{0, 5460}},
		Moves: []SlotMove{{Slot: 5461, Peer: idB}, {Slot: 100, Importing: true, Peer: idC}},
	}
	if !reflect.DeepEqual(a, wantA) {
		t.Errorf("node A: got %+v, want %+v", a, wantA)
	}
	if b := ns[1]; b.Hostname != "host-b" || b.Addr != "127.0.0.1:7001" || b.PingSent != 1700000000000 || b.PongRecv != 1700000001000 {
		t.Errorf("node B: %+v", b)
	}
	c := ns[2]
	if !c.Failed() || c.Connected || !reflect.DeepEqual(c.Slots, []SlotRange{{10923, 16000}, {16383, 16383}}) || c.SlotCount() != 5079 {
		t.Errorf("node C: %+v (count %d)", c, c.SlotCount())
	}
	d := ns[3]
	if !d.IsReplica() || !d.Failed() || d.PrimaryID != idA || d.Has("fail") {
		t.Errorf("node D: %+v", d)
	}
	h := ns[5]
	if !h.Has("handshake") || !h.Has("noaddr") || h.Addr != ":0" || h.IsReplica() {
		t.Errorf("handshake node: %+v", h)
	}
	if got := RangesText(c.Slots); got != "10923-16000, 16383" {
		t.Errorf("RangesText = %q", got)
	}
}

// TestGroupShards checks the group order (by first slot, slotless primaries
// next, orphans last) and that replicas follow their primary.
func TestGroupShards(t *testing.T) {
	gs := GroupShards(ParseClusterNodes(nodesText))
	var heads []string
	for _, g := range gs {
		h := "orphan"
		if g.Primary != nil {
			h = g.Primary.ID[:1]
		}
		var reps []string
		for _, r := range g.Replicas {
			reps = append(reps, r.ID[:1])
		}
		heads = append(heads, h+"["+strings.Join(reps, ",")+"]")
	}
	want := []string{"a[d]", "b[]", "c[]", "9[]", "orphan[e]"}
	if !reflect.DeepEqual(heads, want) {
		t.Fatalf("groups: got %v, want %v", heads, want)
	}
	if n := gs[0].Nodes(); len(n) != 2 || n[0].ID != idA || n[1].ID != idD {
		t.Errorf("Nodes(): %+v", n)
	}
	if got := SlotOwner(gs, 16383); got != 2 {
		t.Errorf("SlotOwner(16383) = %d, want 2", got)
	}
	if got := SlotOwner(gs, 16100); got != -1 {
		t.Errorf("SlotOwner(16100) = %d, want -1", got)
	}
}

// TestCoverage checks that segments cover every slot once, with gaps marked
// unassigned, adjacent ranges merged and overlaps clipped.
func TestCoverage(t *testing.T) {
	gs := GroupShards(ParseClusterNodes(nodesText))
	want := []Segment{
		{SlotRange{0, 5460}, 0},
		{SlotRange{5461, 10922}, 1},
		{SlotRange{10923, 16000}, 2},
		{SlotRange{16001, 16382}, -1},
		{SlotRange{16383, 16383}, 2},
	}
	if got := Coverage(gs); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got := Coverage(nil); !reflect.DeepEqual(got, []Segment{{SlotRange{0, NumSlots - 1}, -1}}) {
		t.Errorf("no nodes: %+v", got)
	}
	p := ClusterNode{ID: idA, Flags: []string{"master"}, Slots: []SlotRange{{0, 9}, {10, 19}, {15, 30}}}
	got := Coverage([]ShardGroup{{Primary: &p}})
	want = []Segment{{SlotRange{0, 30}, 0}, {SlotRange{31, NumSlots - 1}, -1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("merge and clip: got %+v, want %+v", got, want)
	}
}

// str builds a simple-string value; mapOf builds a RESP3 map.
func str(s string) resp.Value { return resp.Value{Type: '+', Str: []byte(s)} }

func mapOf(e ...resp.Value) resp.Value { return resp.Value{Type: '%', Elems: e} }

// TestParseClusterShards checks both the RESP3 map and the RESP2 array shape
// of CLUSTER SHARDS, including a failed node.
func TestParseClusterShards(t *testing.T) {
	node := func(wrap func(...resp.Value) resp.Value, id, role string, off int64, health string) resp.Value {
		return wrap(bulk("id"), bulk(id), bulk("port"), num(7000), bulk("ip"), bulk("127.0.0.1"),
			bulk("endpoint"), bulk("127.0.0.1"), bulk("role"), bulk(role),
			bulk("replication-offset"), num(off), bulk("health"), bulk(health))
	}
	want := []ClusterShard{
		{Slots: []SlotRange{{0, 5460}, {16383, 16383}}, Nodes: []ShardNode{
			{ID: idA, Role: "master", Offset: 42, Health: "online"},
			{ID: idD, Role: "replica", Offset: 40, Health: "fail"},
		}},
		{Nodes: []ShardNode{{ID: idB, Role: "master", Health: "online"}}},
	}
	for name, wrap := range map[string]func(...resp.Value) resp.Value{"resp3": mapOf, "resp2": arr} {
		reply := arr(
			wrap(bulk("slots"), arr(num(0), num(5460), num(16383), num(16383)), bulk("nodes"), arr(
				node(wrap, idA, "master", 42, "online"), node(wrap, idD, "replica", 40, "fail"))),
			wrap(str("slots"), arr(), str("nodes"), arr(node(wrap, idB, "master", 0, "online"))),
		)
		if got := ParseClusterShards(reply); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v, want %+v", name, got, want)
		}
	}
	if got := ParseClusterShards(resp.Value{Type: '-', Str: []byte("ERR")}); len(got) != 0 {
		t.Errorf("error reply: %+v", got)
	}
}
