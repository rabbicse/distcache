package cluster

import (
	"bufio"
	"fmt"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestMeetAndGossipConverge(t *testing.T) {
	a := startNode(t, func(c *Config) { c.AnnounceIP = "" }) // learns its address from the peers
	b := startNode(t)
	c := startNode(t)
	a.meet(b)
	a.meet(c) // b and c learn of each other from gossip
	waitConverged(t, a, b, c)
	waitFor(t, 5*time.Second, "a to learn its own address", func() bool {
		return strings.HasPrefix(a.lines()[a.id()].addr, "127.0.0.1:")
	})

	for _, viewer := range []*tnode{a, b, c} {
		for _, n := range []*tnode{a, b, c} {
			want := fmt.Sprintf("127.0.0.1:%d@%d", n.cfg.Port, n.busPort)
			if got := viewer.lines()[n.id()].addr; got != want {
				t.Errorf("node %d sees %d at %q, want %q", viewer.cfg.Port, n.cfg.Port, got, want)
			}
		}
	}
	if !strings.Contains(a.lines()[a.id()].flags, "myself") {
		t.Errorf("a does not flag itself: %q", a.lines()[a.id()].flags)
	}
	for _, n := range []*tnode{a, b, c} {
		if got := n.c.KnownNodes(); got != 3 {
			t.Errorf("known nodes = %d, want 3", got)
		}
	}
}

func TestSlotPropagationAndRouting(t *testing.T) {
	ps, _ := buildCluster(t, 3, 0)
	for vi, viewer := range ps {
		snap := viewer.c.Snapshot()
		for oi, owner := range ps {
			for _, slot := range []int{slotRanges[oi][0], slotRanges[oi][1], (slotRanges[oi][0] + slotRanges[oi][1]) / 2} {
				r := snap.Route(uint16(slot))
				if vi == oi {
					if r.Owner != OwnerSelf {
						t.Errorf("node %d slot %d: owner %v, want self", vi, slot, r.Owner)
					}
					continue
				}
				wantAddr := fmt.Sprintf("127.0.0.1:%d", owner.cfg.Port)
				if r.Owner != OwnerOther || r.Node.Addr != wantAddr || r.Node.Port != owner.cfg.Port {
					t.Errorf("node %d slot %d: route %+v, want other at %s", vi, slot, r, wantAddr)
				}
			}
		}
	}
}

func TestReplicaRouting(t *testing.T) {
	ps, rs := buildCluster(t, 3, 1)
	snap := rs[0].c.Snapshot()
	if !snap.IsReplica() {
		t.Fatal("replica does not know it is one")
	}
	r := snap.Route(100)
	if r.Owner != OwnerOther || !r.ReplicaOfOwner || r.Node.Port != ps[0].cfg.Port {
		t.Errorf("replica route for its primary's slot: %+v", r)
	}
	if r := snap.Route(6000); r.ReplicaOfOwner {
		t.Errorf("replica claims to replicate the owner of another slot: %+v", r)
	}
	if follows, _, _, _ := rs[0].h.snapshot(); len(follows) == 0 || follows[len(follows)-1] != fmt.Sprintf("127.0.0.1:%d", ps[0].cfg.Port) {
		t.Errorf("host was told to follow %v", follows)
	}
	// The primaries list the replica.
	lines, err := ps[0].c.Replicas(ps[0].id(), false)
	if err != nil || len(lines) != 1 || !strings.HasPrefix(lines[0], rs[0].id()+" ") {
		t.Errorf("Replicas = %q, %v", lines, err)
	}
	if _, err := ps[0].c.Replicas(rs[0].id(), false); err != ErrNotPrimary {
		t.Errorf("Replicas of a replica: %v", err)
	}
	if _, err := ps[0].c.Replicas("nope", false); err == nil || err.Error() != "ERR Unknown node nope" {
		t.Errorf("Replicas of an unknown node: %v", err)
	}
	slots := ps[1].c.Slots(false)
	if len(slots) != 3 || slots[0].Start != 0 || slots[0].End != 5460 || len(slots[0].Replicas) != 1 || slots[0].Replicas[0].ID != rs[0].id() {
		t.Errorf("Slots() = %+v", slots)
	}
	shards := ps[1].c.Shards()
	if len(shards) != 3 {
		t.Fatalf("Shards() = %+v", shards)
	}
	for _, s := range shards {
		if len(s.Slots) != 1 {
			t.Errorf("shard with %d slot ranges", len(s.Slots))
		}
		if s.Slots[0].Start == 0 && len(s.Nodes) != 2 {
			t.Errorf("first shard has %d nodes, want primary and replica", len(s.Nodes))
		}
	}
}

func TestFailureDetectionMarksFail(t *testing.T) {
	ps, _ := buildCluster(t, 3, 0)
	dead := ps[2]
	deadID := dead.id()
	_ = dead.c.Close()

	waitFor(t, 10*time.Second, "both survivors to flag the node fail", func() bool {
		return ps[0].hasFlag(deadID, "fail") && ps[1].hasFlag(deadID, "fail")
	})
	// With full coverage required the survivors refuse key commands.
	waitFor(t, 5*time.Second, "state fail", func() bool { return !ps[0].c.Snapshot().OK() && !ps[1].c.Snapshot().OK() })
	if got := ps[0].c.InfoText(); !strings.Contains(got, "cluster_state:fail\r\n") || !strings.Contains(got, "cluster_slots_fail:5461\r\n") {
		t.Errorf("INFO after failure:\n%s", got)
	}
}

func TestPartialCoverageKeepsServing(t *testing.T) {
	ps, _ := buildCluster(t, 3, 0, func(c *Config) { c.AllowPartialCoverage = true })
	deadID := ps[2].id()
	_ = ps[2].c.Close()
	waitFor(t, 10*time.Second, "fail flag", func() bool { return ps[0].hasFlag(deadID, "fail") && ps[1].hasFlag(deadID, "fail") })
	for _, n := range ps[:2] {
		if !n.c.Snapshot().OK() {
			t.Error("a majority is reachable and partial coverage is allowed, but the state is not ok")
		}
	}
}

func TestMinorityStopsWrites(t *testing.T) {
	ps, _ := buildCluster(t, 3, 0, func(c *Config) { c.AllowPartialCoverage = true })
	_ = ps[1].c.Close()
	_ = ps[2].c.Close()
	start := time.Now()
	waitFor(t, 10*time.Second, "the lone primary to stop serving", func() bool { return !ps[0].c.Snapshot().OK() })
	if d := time.Since(start); d < testNodeTimeout/4 {
		t.Errorf("stopped after %v, before the node timeout could have passed", d)
	}
	if _, prim, _, _ := ps[0].h.snapshot(); prim != 0 {
		t.Error("the minority primary changed role")
	}
}

func TestAutomaticFailoverAndReturnOfOldPrimary(t *testing.T) {
	ps, rs := buildCluster(t, 3, 3)
	old, repl := ps[2], rs[2]
	if !strings.Contains(repl.lines()[repl.id()].flags, "slave") {
		t.Fatal("setup: not a replica")
	}
	oldID, replID := old.id(), repl.id()
	oldEpoch := old.c.ConfigEpoch()
	_ = old.c.Close()

	waitFor(t, 20*time.Second, "the replica to take over", func() bool {
		return !repl.c.Snapshot().IsReplica() && repl.c.Snapshot().Route(12000).Owner == OwnerSelf && repl.c.Snapshot().OK()
	})
	if follows, prim, _, _ := repl.h.snapshot(); prim != 1 || len(follows) == 0 {
		t.Errorf("promotion: becamePrimary = %d, follows = %v", prim, follows)
	}
	if e := repl.c.ConfigEpoch(); e <= oldEpoch {
		t.Errorf("the new primary's config epoch %d is not above the old one %d", e, oldEpoch)
	}
	for _, n := range ps[:2] {
		want := fmt.Sprintf("127.0.0.1:%d", repl.cfg.Port)
		waitFor(t, 10*time.Second, "other primaries to route to the new owner", func() bool {
			r := n.c.Snapshot().Route(12000)
			return r.Owner == OwnerOther && r.Node.Addr == want && n.c.Snapshot().OK()
		})
	}
	// The other replicas stay put.
	for _, r := range rs[:2] {
		if _, prim, _, _ := r.h.snapshot(); prim != 0 {
			t.Error("a replica of a healthy primary was promoted")
		}
	}

	// The old primary returns: it must become a replica of the new owner.
	old.restart()
	waitFor(t, 20*time.Second, "the old primary to become a replica", func() bool {
		return old.c.Snapshot().IsReplica() && old.c.Snapshot().Route(12000).Owner == OwnerOther
	})
	// The snapshot turns before the queued FollowPrimary call is made (after
	// nodes.conf is synced), so wait for the host call rather than read it.
	waitForHostFollow(t, old, fmt.Sprintf("127.0.0.1:%d", repl.cfg.Port))
	waitFor(t, 10*time.Second, "the cluster to show the old primary as a replica", func() bool {
		l := repl.lines()[oldID]
		return strings.Contains(l.flags, "slave") && l.primary == replID && !strings.Contains(l.flags, "fail")
	})
	if got := repl.c.Snapshot().Route(12000).Owner; got != OwnerSelf {
		t.Errorf("new primary lost its slot to %v", got)
	}
}

func TestFailoverRankPrefersFreshestReplica(t *testing.T) {
	ps, _ := buildCluster(t, 3, 0)
	stale, fresh := startNode(t), startNode(t)
	ps[0].meet(stale)
	ps[0].meet(fresh)
	waitConverged(t, ps[0], ps[1], ps[2], stale, fresh)
	stale.h.setOffset(50)
	fresh.h.setOffset(100)
	for _, r := range []*tnode{stale, fresh} {
		if err := r.c.Replicate(ps[2].id(), false); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, 10*time.Second, "replicas to be known", func() bool {
		l := ps[0].lines()
		return l[stale.id()].primary == ps[2].id() && l[fresh.id()].primary == ps[2].id()
	})
	_ = ps[2].c.Close()
	waitFor(t, 20*time.Second, "the freshest replica to take over", func() bool {
		return !fresh.c.Snapshot().IsReplica() && fresh.c.Snapshot().Route(12000).Owner == OwnerSelf
	})
	waitFor(t, 10*time.Second, "the stale replica to follow it", func() bool {
		follows, _, _, _ := stale.h.snapshot()
		return len(follows) > 0 && follows[len(follows)-1] == fmt.Sprintf("127.0.0.1:%d", fresh.cfg.Port)
	})
	if _, prim, _, _ := stale.h.snapshot(); prim != 0 {
		t.Error("the stale replica promoted itself")
	}
}

func TestReplicaNoFailoverDoesNotPromote(t *testing.T) {
	ps, rs := buildCluster(t, 3, 1, func(c *Config) { c.ReplicaNoFailover = true })
	_ = ps[0].c.Close()
	deadID := ps[0].id()
	waitFor(t, 10*time.Second, "fail", func() bool { return ps[1].hasFlag(deadID, "fail") })
	time.Sleep(3 * time.Second) // far past the election delays
	if _, prim, _, _ := rs[0].h.snapshot(); prim != 0 || !rs[0].c.Snapshot().IsReplica() {
		t.Error("a nofailover replica promoted itself")
	}
	if !strings.Contains(ps[1].lines()[rs[0].id()].flags, "nofailover") {
		t.Errorf("flags %q lack nofailover", ps[1].lines()[rs[0].id()].flags)
	}
}

func TestManualFailoverDefault(t *testing.T) {
	ps, rs := buildCluster(t, 3, 1)
	old, repl := ps[0], rs[0]
	old.h.setOffset(100)
	repl.h.setOffset(90) // still behind
	// A Host that calls back into the cluster from PauseWrites must not deadlock.
	old.h.mu.Lock()
	old.h.pauseHook = func() { _ = old.c.InfoText(); _ = old.c.NodesText(false); _ = old.c.Snapshot() }
	old.h.mu.Unlock()

	if err := repl.c.Failover(FailoverDefault); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the primary to pause writes", func() bool {
		_, _, pauses, _ := old.h.snapshot()
		return pauses == 1
	})
	time.Sleep(400 * time.Millisecond)
	if !repl.c.Snapshot().IsReplica() {
		t.Fatal("the replica took over before it had caught up")
	}
	repl.h.setOffset(100)
	waitFor(t, 20*time.Second, "the replica to take over", func() bool {
		return !repl.c.Snapshot().IsReplica() && repl.c.Snapshot().Route(100).Owner == OwnerSelf
	})
	// The snapshot shows the new role before the queued BecomePrimary call is
	// made (after nodes.conf is synced); only the snapshot's ok state waits
	// for that call.
	waitFor(t, 10*time.Second, "the replica's host to be promoted", func() bool {
		_, prim, _, _ := repl.h.snapshot()
		return prim >= 1
	})
	waitFor(t, 20*time.Second, "the old primary to follow", func() bool {
		return old.c.Snapshot().IsReplica() && old.c.Snapshot().Route(100).Owner == OwnerOther
	})
	waitFor(t, 5*time.Second, "writes to resume on the old primary", func() bool {
		_, _, _, resumes := old.h.snapshot()
		return resumes >= 1
	})
	old.h.mu.Lock()
	order := strings.Join(old.h.followOrder, ",")
	old.h.mu.Unlock()
	iPause, iFollow, iResume := strings.Index(order, "pause"), strings.Index(order, "follow:"), strings.LastIndex(order, "resume")
	if !(iPause >= 0 && iPause < iFollow && iFollow < iResume) {
		t.Errorf("old primary host calls out of order: %s", order)
	}
	if _, prim, _, _ := repl.h.snapshot(); prim != 1 {
		t.Errorf("BecomePrimary called %d times", prim)
	}
}

func TestManualFailoverForceAndErrors(t *testing.T) {
	ps, rs := buildCluster(t, 3, 1)
	old, repl := ps[0], rs[0]
	if err := old.c.Failover(FailoverDefault); err != ErrFailoverOnPrimary {
		t.Errorf("failover on a primary: %v", err)
	}
	if err := repl.c.Failover(FailoverForce); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "the replica to take over", func() bool {
		return !repl.c.Snapshot().IsReplica() && repl.c.Snapshot().Route(100).Owner == OwnerSelf
	})
	waitFor(t, 20*time.Second, "the old primary to follow", func() bool { return old.c.Snapshot().IsReplica() })
	if _, _, pauses, _ := old.h.snapshot(); pauses != 0 {
		t.Error("FORCE paused the primary")
	}
}

func TestManualFailoverDefaultRefusedWhenPrimaryDown(t *testing.T) {
	ps, rs := buildCluster(t, 3, 1, func(c *Config) { c.ReplicaNoFailover = true })
	_ = ps[0].c.Close()
	waitFor(t, 10*time.Second, "link to drop", func() bool { return rs[0].lines()[ps[0].id()].link == "disconnected" })
	err := rs[0].c.Failover(FailoverDefault)
	if err != ErrFailoverPrimaryDown || err.Error() != "ERR Master is down or failed, please use CLUSTER FAILOVER FORCE" {
		t.Errorf("err = %v", err)
	}
	// FORCE works even then, since the other primaries still vote.
	if err := rs[0].c.Failover(FailoverForce); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "forced takeover", func() bool { return !rs[0].c.Snapshot().IsReplica() })
}

func TestManualFailoverTakeoverNeedsNoVotes(t *testing.T) {
	ps, rs := buildCluster(t, 3, 1)
	_ = ps[1].c.Close()
	_ = ps[2].c.Close()
	oldEpoch := rs[0].c.ConfigEpoch()
	if err := rs[0].c.Failover(FailoverTakeover); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "takeover", func() bool {
		return !rs[0].c.Snapshot().IsReplica() && rs[0].c.Snapshot().Route(100).Owner == OwnerSelf
	})
	if e := rs[0].c.ConfigEpoch(); e <= oldEpoch {
		t.Errorf("epoch %d did not grow past %d", e, oldEpoch)
	}
	waitFor(t, 10*time.Second, "the old primary to follow", func() bool { return ps[0].c.Snapshot().IsReplica() })
}

func TestConfigEpochCollisionIsResolved(t *testing.T) {
	a, b := startNode(t), startNode(t)
	if err := a.c.AddSlots(slotsOf(0, 99)); err != nil {
		t.Fatal(err)
	}
	if err := b.c.AddSlots(slotsOf(100, 199)); err != nil {
		t.Fatal(err)
	}
	a.meet(b)
	waitConverged(t, a, b)
	waitFor(t, 10*time.Second, "different config epochs", func() bool {
		return a.c.ConfigEpoch() != b.c.ConfigEpoch()
	})
	hi, lo := a, b
	if b.c.ConfigEpoch() > a.c.ConfigEpoch() {
		hi, lo = b, a
	}
	if hi.c.ConfigEpoch() == 0 || lo.c.ConfigEpoch() > hi.c.ConfigEpoch() {
		t.Errorf("epochs %d and %d", hi.c.ConfigEpoch(), lo.c.ConfigEpoch())
	}
	// The node with the smaller ID is the one that moved.
	if a.id() < b.id() && a.c.ConfigEpoch() == 0 || b.id() < a.id() && b.c.ConfigEpoch() == 0 {
		t.Error("the node with the smaller ID kept epoch 0")
	}
}

func TestPublishReachesOtherNodes(t *testing.T) {
	ps, rs := buildCluster(t, 3, 1)
	// A publish goes out only over links the publisher already holds, as in
	// Redis; the node tables can agree through gossip before node 1 has
	// opened its own link to every peer, so wait for those links first.
	waitFor(t, 10*time.Second, "node 1 to link to every peer", func() bool {
		ls := ps[1].lines()
		for _, n := range []*tnode{ps[0], ps[2], rs[0]} {
			if ls[n.id()].link != "connected" {
				return false
			}
		}
		return true
	})
	ps[1].c.Publish([]byte("news"), []byte("hello"), false)
	for _, n := range []*tnode{ps[0], ps[2], rs[0]} {
		waitFor(t, 5*time.Second, "publish to arrive", func() bool {
			n.h.mu.Lock()
			defer n.h.mu.Unlock()
			return len(n.h.published) == 1 && n.h.published[0] == published{"news", "hello", false}
		})
	}
	ps[1].h.mu.Lock()
	if len(ps[1].h.published) != 0 {
		t.Error("the publisher got its own message back")
	}
	ps[1].h.mu.Unlock()

	// A sharded message goes to the shard only: primary 0 and its replica.
	waitFor(t, 10*time.Second, "node 0 to link to its replica", func() bool {
		return ps[0].lines()[rs[0].id()].link == "connected"
	})
	ps[0].c.Publish([]byte("sh"), []byte("x"), true)
	waitFor(t, 5*time.Second, "sharded publish to arrive", func() bool {
		rs[0].h.mu.Lock()
		defer rs[0].h.mu.Unlock()
		return len(rs[0].h.published) == 2 && rs[0].h.published[1] == published{"sh", "x", true}
	})
	time.Sleep(200 * time.Millisecond)
	for _, n := range []*tnode{ps[1], ps[2]} {
		n.h.mu.Lock()
		for _, p := range n.h.published {
			if p.sharded {
				t.Error("a sharded message left its shard")
			}
		}
		n.h.mu.Unlock()
	}
}

func TestForgetKeepsNodeOut(t *testing.T) {
	ps, _ := buildCluster(t, 3, 0)
	victim := ps[2].id()
	if err := ps[0].c.Forget(victim); err != nil {
		t.Fatal(err)
	}
	if ps[0].c.NodeExists(victim) {
		t.Fatal("node still known after FORGET")
	}
	// Its slots become unassigned here, and gossip from the others does not
	// bring it back while it is blacklisted.
	if got := ps[0].c.Snapshot().Route(12000).Owner; got != OwnerNone {
		t.Errorf("slot owner after forget: %v", got)
	}
	time.Sleep(1500 * time.Millisecond)
	if ps[0].c.NodeExists(victim) {
		t.Error("gossip brought a forgotten node back")
	}

	if err := ps[0].c.Forget(ps[0].id()); err != ErrForgetMyself {
		t.Errorf("forget myself: %v", err)
	}
	if err := ps[0].c.Forget("0000"); err == nil || err.Error() != "ERR Unknown node 0000" {
		t.Errorf("forget unknown: %v", err)
	}
}

func TestForgetMyPrimary(t *testing.T) {
	ps, rs := buildCluster(t, 3, 1)
	if err := rs[0].c.Forget(ps[0].id()); err != ErrForgetPrimary {
		t.Errorf("err = %v", err)
	}
}

func TestSetSlotMigrationFlow(t *testing.T) {
	ps, rs := buildCluster(t, 2, 1)
	src, dst := ps[0], ps[1]
	const slot = 100

	if err := src.c.SetSlotMigrating(slot, dst.id()); err != nil {
		t.Fatal(err)
	}
	if err := dst.c.SetSlotImporting(slot, src.id()); err != nil {
		t.Fatal(err)
	}
	r := src.c.Snapshot().Route(slot)
	if r.Owner != OwnerSelf || !r.Migrating || r.Target.Port != dst.cfg.Port {
		t.Errorf("source route %+v", r)
	}
	r = dst.c.Snapshot().Route(slot)
	if r.Owner != OwnerOther || !r.Importing || r.Node.Port != src.cfg.Port {
		t.Errorf("target route %+v", r)
	}
	if !strings.Contains(src.c.NodesText(false), fmt.Sprintf("[%d->-%s]", slot, dst.id())) {
		t.Errorf("migrating mark missing from CLUSTER NODES:\n%s", src.c.NodesText(false))
	}
	if !strings.Contains(dst.c.NodesText(false), fmt.Sprintf("[%d-<-%s]", slot, src.id())) {
		t.Errorf("importing mark missing from CLUSTER NODES:\n%s", dst.c.NodesText(false))
	}

	// The source still holds keys: it may not give the slot away.
	err := src.c.SetSlotNode(slot, dst.id(), 3)
	if err == nil || err.Error() != "ERR Can't assign hashslot 100 to a different node while I still hold keys for this hash slot." {
		t.Errorf("SETSLOT NODE with keys: %v", err)
	}

	// The target takes the slot: it bumps its epoch, and every node follows.
	before := dst.c.ConfigEpoch()
	if err := dst.c.SetSlotNode(slot, dst.id(), 0); err != nil {
		t.Fatal(err)
	}
	if dst.c.ConfigEpoch() < before {
		t.Errorf("epoch went down: %d -> %d", before, dst.c.ConfigEpoch())
	}
	if r := dst.c.Snapshot().Route(slot); r.Owner != OwnerSelf || r.Importing {
		t.Errorf("target after takeover %+v", r)
	}
	for _, n := range []*tnode{src, rs[0]} {
		waitFor(t, 10*time.Second, "the others to learn the new owner", func() bool {
			r := n.c.Snapshot().Route(slot)
			return r.Owner == OwnerOther && r.Node.Port == dst.cfg.Port
		})
	}
	// The source saw its slot taken by a newer epoch: no keys left to drop,
	// but the host is told (it deletes whatever is there).
	waitFor(t, 5*time.Second, "the source to be told to drop the slot", func() bool {
		src.h.mu.Lock()
		defer src.h.mu.Unlock()
		return len(src.h.dropped) == 1 && src.h.dropped[0] == slot
	})
	if r := src.c.Snapshot().Route(slot); r.Migrating {
		t.Error("source still migrating after losing the slot")
	}
	// The source keeps the rest of its slots and does not become a replica.
	if src.c.Snapshot().IsReplica() {
		t.Error("source turned into a replica after giving up one slot")
	}
}

func TestSetSlotErrors(t *testing.T) {
	ps, rs := buildCluster(t, 2, 1)
	a, b := ps[0], ps[1]
	check := func(name string, err error, want string) {
		t.Helper()
		if err == nil || err.Error() != want {
			t.Errorf("%s: err = %v, want %q", name, err, want)
		}
	}
	check("migrating, not owner", a.c.SetSlotMigrating(9000, b.id()), "ERR I'm not the owner of hash slot 9000")
	check("migrating, unknown", a.c.SetSlotMigrating(5, "nobody"), "ERR I don't know about node nobody")
	check("migrating to myself", a.c.SetSlotMigrating(5, a.id()), "ERR Can't MIGRATE hash slot to myself")
	check("migrating to replica", a.c.SetSlotMigrating(5, rs[0].id()), "ERR Target node is not a master")
	check("importing, owner", a.c.SetSlotImporting(5, b.id()), "ERR I'm already the owner of hash slot 5")
	check("importing, unknown", a.c.SetSlotImporting(9000, "nobody"), "ERR I don't know about node nobody")
	check("importing from myself", a.c.SetSlotImporting(9000, a.id()), "ERR Can't IMPORT hash slot from myself")
	check("node, unknown", a.c.SetSlotNode(5, "nobody", 0), "ERR Unknown node nobody")
	check("node, replica", a.c.SetSlotNode(5, rs[0].id(), 0), "ERR Target node is not a master")
	check("bad slot", a.c.SetSlotStable(16384), "ERR Invalid or out of range slot")
	check("on a replica", rs[0].c.SetSlotStable(1), "ERR Please use SETSLOT only with masters.")
}

func TestOperationErrorsOnOneNode(t *testing.T) {
	n := startNode(t)
	check := func(name string, err error, want string) {
		t.Helper()
		if err == nil || err.Error() != want {
			t.Errorf("%s: err = %v, want %q", name, err, want)
		}
	}
	if err := n.c.AddSlots([]int{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	check("addslots busy", n.c.AddSlots([]int{9, 2}), "ERR Slot 2 is already busy")
	check("addslots dup", n.c.AddSlots([]int{7, 7}), "ERR Slot 7 specified multiple times")
	check("addslots range", n.c.AddSlots([]int{16384}), "ERR Invalid or out of range slot")
	if n.c.SlotOwnerID(7) != "" || n.c.SlotOwnerID(9) != "" {
		t.Error("a failed ADDSLOTS assigned some slots")
	}
	check("delslots unassigned", n.c.DelSlots([]int{1, 50}), "ERR Slot 50 is already unassigned")
	if n.c.SlotOwnerID(1) == "" {
		t.Error("a failed DELSLOTS removed a slot")
	}
	if err := n.c.DelSlots([]int{1}); err != nil {
		t.Fatal(err)
	}
	check("flushslots with keys", n.c.FlushSlots(true), "ERR DB must be empty to perform CLUSTER FLUSHSLOTS.")
	check("failover on primary", n.c.Failover(FailoverDefault), "ERR You should send CLUSTER FAILOVER to a replica")
	check("replicate unknown", n.c.Replicate("zzz", false), "ERR Unknown node zzz")
	check("replicate myself", n.c.Replicate(n.id(), false), "ERR Can't replicate myself")
	if _, err := n.c.Reset(false, true); err == nil || err.Error() != "ERR CLUSTER RESET can't be called with master nodes containing keys" {
		t.Errorf("reset with keys: %v", err)
	}
	_, err := n.c.CountFailureReports("zzz")
	check("count-failure-reports", err, "ERR Unknown node zzz")
	check("set-config-epoch negative", n.c.SetConfigEpoch(-1), "ERR Invalid config epoch specified: -1")
	if err := n.c.SetConfigEpoch(5); err != nil {
		t.Fatal(err)
	}
	check("set-config-epoch twice", n.c.SetConfigEpoch(6), "ERR Node config epoch is already non-zero")
	if err := n.c.Meet("not an ip", 1, 2); err == nil || err.Error() != "ERR Invalid node address specified: not an ip:1" {
		t.Errorf("meet: %v", err)
	}
}

func TestEpochOperations(t *testing.T) {
	a, b := startNode(t), startNode(t)
	bumped, epoch := a.c.BumpEpoch()
	if !bumped || epoch != 1 {
		t.Errorf("first bump = %v, %d", bumped, epoch)
	}
	if bumped, epoch = a.c.BumpEpoch(); bumped || epoch != 1 {
		t.Errorf("second bump = %v, %d; the node already has the greatest epoch", bumped, epoch)
	}
	a.meet(b)
	waitConverged(t, a, b)
	if err := a.c.SetConfigEpoch(9); err != ErrConfigEpochKnowsNodes {
		t.Errorf("SET-CONFIG-EPOCH with other nodes known: %v", err)
	}
	if got := a.c.CurrentEpoch(); got < 1 {
		t.Errorf("current epoch %d", got)
	}
}

func TestResetHardAndSoft(t *testing.T) {
	ps, _ := buildCluster(t, 2, 1)
	n := ps[1]
	oldID := n.id()
	flush, err := n.c.Reset(true, false)
	if err != nil || flush {
		t.Fatalf("hard reset of a primary: flush=%v err=%v", flush, err)
	}
	if n.id() == oldID {
		t.Error("hard reset kept the node ID")
	}
	if n.c.KnownNodes() != 1 || n.c.CurrentEpoch() != 0 || n.c.ConfigEpoch() != 0 {
		t.Errorf("after hard reset: nodes=%d epoch=%d/%d", n.c.KnownNodes(), n.c.CurrentEpoch(), n.c.ConfigEpoch())
	}
	if n.c.SlotOwnerID(6000) != "" || n.c.Snapshot().OK() {
		t.Error("slots or ok state survived the reset")
	}
	if got := n.c.NodesText(false); strings.Count(got, "\n") != 1 {
		t.Errorf("CLUSTER NODES after reset:\n%s", got)
	}
}

func TestResetReplicaBecomesPrimary(t *testing.T) {
	_, rs := buildCluster(t, 3, 1)
	r := rs[0]
	flush, err := r.c.Reset(false, true) // keys do not matter for a replica
	if err != nil || !flush {
		t.Fatalf("flush=%v err=%v", flush, err)
	}
	// Reset makes the queued Host calls itself unless another goroutine is
	// already making them, so the call may land just after Reset returns.
	waitFor(t, 5*time.Second, "BecomePrimary to be called", func() bool {
		_, prim, _, _ := r.h.snapshot()
		return prim >= 1
	})
	if _, prim, _, _ := r.h.snapshot(); prim != 1 {
		t.Errorf("BecomePrimary calls = %d", prim)
	}
	if r.c.Snapshot().IsReplica() {
		t.Error("still a replica")
	}
}

func TestReplicateRequiresEmptyPrimary(t *testing.T) {
	ps, _ := buildCluster(t, 2, 0)
	if err := ps[0].c.Replicate(ps[1].id(), false); err != ErrReplicateNotEmpty {
		t.Errorf("with slots: %v", err)
	}
	extra := startNode(t)
	ps[0].meet(extra)
	waitConverged(t, ps[0], ps[1], extra)
	if err := extra.c.Replicate(ps[0].id(), true); err != ErrReplicateNotEmpty {
		t.Errorf("with keys: %v", err)
	}
	if err := extra.c.Replicate(ps[0].id(), false); err != nil {
		t.Fatal(err)
	}
	if err := extra.c.Replicate(extra.id(), false); err != ErrReplicateMyself {
		t.Errorf("replicate self: %v", err)
	}
	waitFor(t, 5*time.Second, "extra to be known as a replica", func() bool {
		return ps[1].lines()[extra.id()].primary == ps[0].id()
	})
	third := startNode(t)
	ps[0].meet(third)
	waitConverged(t, ps[0], ps[1], extra, third)
	waitFor(t, 5*time.Second, "third to see extra as a replica", func() bool {
		return strings.Contains(third.lines()[extra.id()].flags, "slave")
	})
	if err := third.c.Replicate(extra.id(), false); err != ErrReplicateReplica {
		t.Errorf("replicate a replica: %v", err)
	}
}

var nodeLineRE = regexp.MustCompile(`^[0-9a-f]{40} 127\.0\.0\.1:\d+@\d+ myself,master - 0 0 0 connected 0-16383\n$`)

func TestNodesTextAndInfoOfSingleNode(t *testing.T) {
	n := startNode(t)
	if err := n.c.AddSlots(slotsOf(0, 16383)); err != nil {
		t.Fatal(err)
	}
	waitOK(t, n)
	if got := n.c.NodesText(false); !nodeLineRE.MatchString(got) {
		t.Errorf("CLUSTER NODES = %q", got)
	}
	info := n.c.InfoText()
	for _, want := range []string{
		"cluster_state:ok\r\n", "cluster_slots_assigned:16384\r\n", "cluster_slots_ok:16384\r\n",
		"cluster_slots_pfail:0\r\n", "cluster_slots_fail:0\r\n", "cluster_known_nodes:1\r\n",
		"cluster_size:1\r\n", "cluster_current_epoch:0\r\n", "cluster_my_epoch:0\r\n",
		"cluster_stats_messages_sent:", "cluster_stats_messages_received:",
		"total_cluster_links_buffer_limit_exceeded:0\r\n",
	} {
		if !strings.Contains(info, want) {
			t.Errorf("CLUSTER INFO lacks %q:\n%s", want, info)
		}
	}
	if !strings.HasPrefix(info, "cluster_state:") {
		t.Errorf("CLUSTER INFO starts with %q", info[:20])
	}
	if !strings.HasSuffix(info, "total_cluster_links_buffer_limit_exceeded:0\r\n"+
		"cluster_slot_migration_active_tasks:0\r\n"+
		"cluster_slot_migration_active_trim_running:0\r\n"+
		"cluster_slot_migration_active_trim_current_job_keys:0\r\n"+
		"cluster_slot_migration_active_trim_current_job_trimmed:0\r\n"+
		"cluster_slot_migration_stats_active_trim_started:0\r\n"+
		"cluster_slot_migration_stats_active_trim_completed:0\r\n"+
		"cluster_slot_migration_stats_active_trim_cancelled:0\r\n") {
		t.Errorf("CLUSTER INFO does not end with Redis 8.4's slot migration fields:\n%s", info)
	}
	if len(n.c.MyShardID()) != 40 || len(n.id()) != 40 {
		t.Error("IDs are not 40 characters")
	}
	shards := n.c.Shards()
	if len(shards) != 1 || len(shards[0].Nodes) != 1 || shards[0].Nodes[0].Role != "master" || shards[0].Nodes[0].Health != "online" ||
		len(shards[0].Slots) != 1 || shards[0].Slots[0] != (SlotRange{0, 16383}) {
		t.Errorf("Shards() = %+v", shards)
	}
}

func TestLinksListBothDirections(t *testing.T) {
	ps, _ := buildCluster(t, 2, 0)
	waitFor(t, 5*time.Second, "links in both directions", func() bool {
		var to, from int
		for _, l := range ps[0].c.Links() {
			if l.Node != ps[1].id() {
				return false
			}
			switch l.Direction {
			case "to":
				to++
			case "from":
				from++
			}
		}
		return to == 1 && from == 1
	})
}

func TestRestartKeepsIdentityAndRole(t *testing.T) {
	ps, rs := buildCluster(t, 3, 1)
	r := rs[0]
	id, shard := r.id(), r.c.MyShardID()
	epoch := ps[0].c.ConfigEpoch()
	r.restart()
	if r.id() != id || r.c.MyShardID() != shard {
		t.Error("identity changed across a restart")
	}
	if !r.c.Snapshot().IsReplica() {
		t.Error("role not restored")
	}
	waitFor(t, 5*time.Second, "the host to be told to follow again", func() bool {
		follows, _, _, _ := r.h.snapshot()
		return len(follows) >= 2 && follows[len(follows)-1] == fmt.Sprintf("127.0.0.1:%d", ps[0].cfg.Port)
	})
	waitFor(t, 10*time.Second, "routing to be restored", func() bool {
		return r.c.Snapshot().Route(6000).Owner == OwnerOther && r.c.Snapshot().OK()
	})
	ps[0].restart()
	if ps[0].c.ConfigEpoch() != epoch || ps[0].c.Snapshot().Route(100).Owner != OwnerSelf {
		t.Error("a primary's slots or epoch were lost across a restart")
	}
}

func TestSnapshotRouteDoesNotAllocate(t *testing.T) {
	ps, _ := buildCluster(t, 2, 0)
	snap := ps[0].c.Snapshot()
	var sink Route
	if n := testing.AllocsPerRun(1000, func() {
		sink = snap.Route(9000)
		sink = ps[0].c.Snapshot().Route(100)
	}); n != 0 {
		t.Errorf("Route allocates %v times", n)
	}
	_ = sink
}

func TestCloseStopsEverything(t *testing.T) {
	a, b := startNode(t), startNode(t)
	a.meet(b)
	waitConverged(t, a, b)
	done := make(chan struct{})
	go func() {
		_ = a.c.Close()
		_ = b.c.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not return")
	}
	if err := a.c.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if _, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", a.busPort), time.Second); err == nil {
		t.Error("the bus still accepts connections after Close")
	}
}

// ---- bus authentication ----

func withPassword(pw string) func(*Config) {
	return func(c *Config) { c.Password = func() string { return pw } }
}

func TestBusAuthAccepted(t *testing.T) {
	a, b, c := startNode(t, withPassword("s3cret")), startNode(t, withPassword("s3cret")), startNode(t, withPassword("s3cret"))
	a.meet(b)
	a.meet(c)
	waitConverged(t, a, b, c)
}

func TestBusAuthRejectsWrongPassword(t *testing.T) {
	a, b := startNode(t, withPassword("s3cret")), startNode(t, withPassword("other"))
	a.meet(b)
	b.meet(a)
	time.Sleep(1500 * time.Millisecond)
	for _, n := range []*tnode{a, b} {
		for id, l := range n.lines() {
			if id != n.id() && !strings.Contains(l.flags, "handshake") {
				t.Errorf("node %d joined a peer with another password: %+v", n.cfg.Port, l)
			}
		}
	}
}

func TestBusAuthRejectsPeerWithoutPassword(t *testing.T) {
	a, b := startNode(t, withPassword("s3cret")), startNode(t)
	a.meet(b)
	b.meet(a)
	time.Sleep(1500 * time.Millisecond)
	for _, n := range []*tnode{a, b} {
		for id, l := range n.lines() {
			if id != n.id() && !strings.Contains(l.flags, "handshake") {
				t.Errorf("node %d joined a peer without password: %+v", n.cfg.Port, l)
			}
		}
	}
}

// expectClosed reads from conn until it fails, and fails the test if the peer
// keeps the connection open.
func expectClosed(t *testing.T, conn net.Conn, what string) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 4096)
	for {
		if _, err := conn.Read(buf); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Errorf("%s: connection was not closed", what)
			}
			return
		}
	}
}

func fakePing(t *testing.T, typ messageType) []byte {
	t.Helper()
	m := &message{typ: typ, header: header{
		sender: newID(), shardID: newID(), flags: FlagPrimary, port: 7000, busPort: 17000, ip: "127.0.0.1",
	}}
	return appendFrame(nil, typ, mustEncode(t, m))
}

func TestBusAuthRawConnections(t *testing.T) {
	n := startNode(t, withPassword("s3cret"))
	addr := fmt.Sprintf("127.0.0.1:%d", n.busPort)

	// A message without the handshake.
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(fakePing(t, msgPing)); err != nil {
		t.Fatal(err)
	}
	expectClosed(t, conn, "unauthenticated ping")
	_ = conn.Close()

	// A handshake with a wrong proof.
	conn, err = net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = writeAuthFrame(conn, frameAuthHello, make([]byte, nonceLen))
	if _, err := readAuthFrame(conn, frameAuthChallenge, nonceLen); err != nil {
		t.Fatalf("challenge: %v", err)
	}
	_ = writeAuthFrame(conn, frameAuthProof, make([]byte, macLen))
	expectClosed(t, conn, "wrong proof")
	_ = conn.Close()

	// The client handshake with the wrong password fails on the client side.
	conn, err = net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := clientHandshake(conn, "wrong"); err == nil {
		t.Error("handshake with the wrong password succeeded")
	}
	_ = conn.Close()

	// The right password: frames need a valid MAC, and then get answered.
	conn, err = net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	keys, err := clientHandshake(conn, "s3cret")
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	frame := fakePing(t, msgPing)
	wire := append(append([]byte(nil), frame...), frameMAC(keys.send, 0, frame[:frameHeader], frame[frameHeader:])...)
	if _, err := conn.Write(wire); err != nil {
		t.Fatal(err)
	}
	var seq uint64
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	typ, payload, err := readFrame(bufio.NewReader(conn), keys.recv, &seq, MaxFrameSize)
	if err != nil || typ != msgPong {
		t.Fatalf("answer: type %d, err %v", typ, err)
	}
	m, err := decodeMessage(typ, payload)
	if err != nil {
		t.Fatal(err)
	}
	if m.sender != n.id() {
		t.Fatalf("pong from %q, want %q", m.sender, n.id())
	}

	// A second frame with a bad MAC ends the connection.
	bad := append(append([]byte(nil), frame...), make([]byte, macLen)...)
	if _, err := conn.Write(bad); err != nil {
		t.Fatal(err)
	}
	expectClosed(t, conn, "frame with a bad MAC")
}

func TestBusRejectsMalformedFrames(t *testing.T) {
	n := startNode(t)
	addr := fmt.Sprintf("127.0.0.1:%d", n.busPort)
	for name, data := range map[string][]byte{
		"garbage":          []byte("GET / HTTP/1.1\r\n\r\n"),
		"truncated header": fakePing(t, msgPing)[:7],
		"bad payload":      appendFrame(nil, msgPing, []byte("short")),
		"huge length":      append([]byte("DCBS\x00\x01\x00\x00\xff\xff\xff\xff"), 1, 2, 3),
	} {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = conn.Write(data)
		if name == "truncated header" {
			_ = conn.(*net.TCPConn).CloseWrite()
		}
		expectClosed(t, conn, name)
		_ = conn.Close()
	}
	// The node is still alive and answers a valid MEET.
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = conn.Write(fakePing(t, msgPing))
	var seq uint64
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	typ, _, err := readFrame(bufio.NewReader(conn), nil, &seq, MaxFrameSize)
	if err != nil || typ != msgPong {
		t.Fatalf("after malformed input: type %d, err %v", typ, err)
	}
}
