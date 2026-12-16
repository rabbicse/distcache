package cluster

import (
	"strings"
	"testing"
	"time"
)

// voteFixture is a voter with slots 0-99, a failed primary with slots
// 100-199 and that primary's replica, which asks for the vote.
type voteFixture struct {
	c       *Cluster
	primary *node
	replica *node
}

func newVoteFixture(t *testing.T) *voteFixture {
	t.Helper()
	c, err := New(Config{BusListen: []string{"127.0.0.1:0"}, Port: 7000, NodeTimeout: time.Second, Timing: testTiming()}, &fakeHost{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	f := &voteFixture{c: c}
	c.lock()
	defer c.unlock()
	f.primary = &node{id: strings.Repeat("1", idLen), shardID: newID(), flags: FlagPrimary | FlagFail, ip: "10.0.0.1", port: 1, busPort: 2, configEpoch: 3}
	f.replica = &node{id: strings.Repeat("2", idLen), shardID: newID(), flags: FlagReplica, ip: "10.0.0.2", port: 1, busPort: 2, primary: f.primary}
	c.nodes[f.primary.id], c.nodes[f.replica.id] = f.primary, f.replica
	for s := range 100 {
		c.assignLocked(c.myself, s)
	}
	for s := 100; s < 200; s++ {
		c.assignLocked(f.primary, s)
	}
	c.currentEpoch = 5
	return f
}

// TestHandshakePongCarriesEpochs is the CI flake of
// TestManualFailoverDefaultRefusedWhenPrimaryDown: the PONG that completes a
// handshake assigned the sender's slots but left its config epoch at 0. A
// node that died before its next heartbeat stayed at epoch 0 in that view, so
// its replica asked for votes with epoch 0 and the voters that knew the real
// epoch refused it forever.
func TestHandshakePongCarriesEpochs(t *testing.T) {
	c, err := New(Config{BusListen: []string{"127.0.0.1:0"}, Port: 7000, NodeTimeout: time.Second, Timing: testTiming()}, &fakeHost{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	c.lock()
	defer c.unlock()
	now := time.Now()
	c.startHandshakeLocked("10.0.0.4", 7004, 17004, true, now)
	var hs *node
	for _, n := range c.nodes {
		if n.flags.Has(FlagHandshake) {
			hs = n
		}
	}
	l := &link{c: c, node: hs, created: now}
	id := strings.Repeat("4", idLen)
	m := &message{typ: msgPong, sender: id, flags: FlagPrimary, port: 7004, busPort: 17004}
	m.currentEpoch, m.configEpoch, m.shardID = 9, 7, newID()
	for s := 300; s < 400; s++ {
		m.slots.set(s)
	}
	var deliver func()
	c.handleLocked(l, m, "10.0.0.4", "127.0.0.1", now, &deliver)
	n := c.nodes[id]
	if n == nil || n.flags.Has(FlagHandshake) {
		t.Fatalf("handshake did not complete: %+v", n)
	}
	if c.owner[300] != n {
		t.Fatal("slots of the handshake PONG not assigned")
	}
	if n.configEpoch != 7 {
		t.Errorf("config epoch = %d, want 7 from the handshake PONG", n.configEpoch)
	}
	if c.currentEpoch != 9 {
		t.Errorf("current epoch = %d, want 9 from the handshake PONG", c.currentEpoch)
	}
}

// request returns the replica's FAILOVER_AUTH_REQUEST for epoch.
func (f *voteFixture) request(epoch uint64) *message {
	m := &message{typ: msgAuthRequest}
	m.sender, m.flags, m.primary = f.replica.id, FlagReplica, f.primary.id
	m.currentEpoch, m.configEpoch = epoch, f.primary.configEpoch
	m.slots = f.primary.slots
	return m
}

// vote runs voteLocked the way the message handler does.
func (f *voteFixture) vote(m *message) bool {
	f.c.lock()
	defer f.c.unlock()
	if m.currentEpoch > f.c.currentEpoch {
		f.c.currentEpoch = m.currentEpoch
	}
	return f.c.voteLocked(f.replica, m, time.Now())
}

func TestVoteOncePerEpoch(t *testing.T) {
	f := newVoteFixture(t)
	if !f.vote(f.request(5)) {
		t.Fatal("the first request of the epoch was refused")
	}
	if f.c.lastVoteEpoch != 5 {
		t.Errorf("lastVoteEpoch = %d", f.c.lastVoteEpoch)
	}
	// The same epoch again, even from the same replica: no second vote.
	if f.vote(f.request(5)) {
		t.Error("voted twice in one epoch")
	}
	// Another replica of the failed primary in the same epoch: also no.
	other := &node{id: strings.Repeat("3", idLen), flags: FlagReplica, primary: f.primary}
	f.c.lock()
	f.c.nodes[other.id] = other
	f.c.unlock()
	m := f.request(5)
	m.sender = other.id
	f.c.lock()
	ok := f.c.voteLocked(other, m, time.Now())
	f.c.unlock()
	if ok {
		t.Error("voted for a second candidate in one epoch")
	}
	// A newer epoch is a new election, but the same primary is not voted on
	// again within twice the node timeout.
	if f.vote(f.request(6)) {
		t.Error("voted for the same failed primary again within 2 node timeouts")
	}
	f.primary.votedTime = time.Now().Add(-3 * time.Second)
	if !f.vote(f.request(6)) {
		t.Error("refused a request of a new epoch after the window")
	}
}

func TestVoteRefusals(t *testing.T) {
	t.Run("stale epoch", func(t *testing.T) {
		f := newVoteFixture(t)
		if f.vote(f.request(4)) {
			t.Error("voted for an epoch below the current one")
		}
	})
	t.Run("primary not failed", func(t *testing.T) {
		f := newVoteFixture(t)
		f.primary.flags = FlagPrimary
		if f.vote(f.request(5)) {
			t.Error("voted although the primary is not failed")
		}
		m := f.request(5)
		m.mflags = mflagForceAck
		if !f.vote(m) {
			t.Error("refused a forced request (manual failover)")
		}
	})
	t.Run("slot owned by a newer epoch", func(t *testing.T) {
		f := newVoteFixture(t)
		f.primary.configEpoch = 9 // we know a newer owner than the candidate claims
		m := f.request(5)
		m.configEpoch = 3
		if f.vote(m) {
			t.Error("voted for a candidate with a stale configuration")
		}
	})
	t.Run("voter without slots", func(t *testing.T) {
		f := newVoteFixture(t)
		f.c.lock()
		f.c.unassignAllLocked(f.c.myself)
		f.c.unlock()
		if f.vote(f.request(5)) {
			t.Error("a primary without slots voted")
		}
	})
	t.Run("voter is a replica", func(t *testing.T) {
		f := newVoteFixture(t)
		f.c.lock()
		f.c.setReplicaRoleLocked(f.c.myself, f.primary)
		f.c.unlock()
		if f.vote(f.request(5)) {
			t.Error("a replica voted")
		}
	})
	t.Run("candidate is a primary", func(t *testing.T) {
		f := newVoteFixture(t)
		f.replica.flags = FlagPrimary
		f.replica.primary = nil
		if f.vote(f.request(5)) {
			t.Error("voted for a primary")
		}
	})
}

func TestVoteIsPersistedBeforeAck(t *testing.T) {
	dir := t.TempDir()
	c, err := New(Config{File: dir + "/nodes.conf", BusListen: []string{"127.0.0.1:0"}, Port: 7001, NodeTimeout: time.Second, Timing: testTiming()}, &fakeHost{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	c.lock()
	c.lastVoteEpoch, c.currentEpoch = 42, 42
	c.changedLocked()
	c.afterSave = append(c.afterSave, func() {
		// By now nodes.conf holds the vote.
		got := c.encodeForTest()
		if !strings.Contains(got, "lastVoteEpoch 42") {
			t.Errorf("config at ack time: %q", got)
		}
	})
	c.unlock()
	c2, err := New(Config{File: dir + "/nodes.conf", BusListen: []string{"127.0.0.1:0"}, Port: 7001, NodeTimeout: time.Second}, &fakeHost{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c2.Close() }()
	if c2.currentEpoch != 42 || c2.lastVoteEpoch != 42 {
		t.Errorf("reloaded epochs %d/%d", c2.currentEpoch, c2.lastVoteEpoch)
	}
}

// encodeForTest returns the file as written, read back from disk.
func (c *Cluster) encodeForTest() string {
	data, err := readFile(c.cfg.File)
	if err != nil {
		return err.Error()
	}
	return string(data)
}
