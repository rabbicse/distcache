package cluster

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeHost is a Host that records what the cluster asked of it.
type fakeHost struct {
	mu          sync.Mutex
	offset      int64
	down        time.Duration
	follows     []string
	becamePrim  int
	pauses      int
	resumes     int
	paused      bool
	published   []published
	dropped     []uint16
	pauseHook   func()
	followOrder []string // "follow:addr", "primary", "pause", "resume" in order
}

type published struct {
	channel, message string
	sharded          bool
}

func (h *fakeHost) ReplicationOffset() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.offset
}

func (h *fakeHost) setOffset(v int64) {
	h.mu.Lock()
	h.offset = v
	h.mu.Unlock()
}

func (h *fakeHost) PrimaryLinkDownFor() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.down
}

func (h *fakeHost) FollowPrimary(host string, port int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	addr := fmt.Sprintf("%s:%d", host, port)
	h.follows = append(h.follows, addr)
	h.followOrder = append(h.followOrder, "follow:"+addr)
}

func (h *fakeHost) BecomePrimary() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.becamePrim++
	h.followOrder = append(h.followOrder, "primary")
}

func (h *fakeHost) PauseWrites(until time.Time) {
	h.mu.Lock()
	hook := h.pauseHook
	h.pauses++
	h.paused = true
	h.followOrder = append(h.followOrder, "pause")
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
}

func (h *fakeHost) ResumeWrites() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.resumes++
	h.paused = false
	h.followOrder = append(h.followOrder, "resume")
}

func (h *fakeHost) DeliverPublish(channel, message []byte, sharded bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.published = append(h.published, published{string(channel), string(message), sharded})
}

func (h *fakeHost) DropSlots(slots []uint16) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropped = append(h.dropped, slots...)
}

func (h *fakeHost) snapshot() (follows []string, prim, pauses, resumes int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.follows...), h.becamePrim, h.pauses, h.resumes
}

// testTiming makes every delay short; the node timeout is 600ms.
func testTiming() Timing {
	return Timing{
		Tick:                  20 * time.Millisecond,
		WritableDelay:         -1,
		RejoinDelayMax:        -1,
		RejoinDelayMin:        -1,
		ElectionDelay:         50 * time.Millisecond,
		ElectionJitter:        50 * time.Millisecond,
		RankDelay:             200 * time.Millisecond,
		MinElectionTimeout:    time.Second,
		ManualFailoverTimeout: 5 * time.Second,
		MinHandshakeTimeout:   3 * time.Second,
		ForgetTTL:             time.Minute,
		ReplicaPingPeriod:     time.Second,
	}
}

const testNodeTimeout = 600 * time.Millisecond

var nextDataPort atomic.Int32

// tnode is a cluster node of a test, with its fake host.
type tnode struct {
	t       *testing.T
	c       *Cluster
	h       *fakeHost
	cfg     Config
	busPort int
}

// testLogger logs to stderr when DISTCACHE_CLUSTER_TEST_LOG is set.
func testLogger(name string) *slog.Logger {
	if os.Getenv("DISTCACHE_CLUSTER_TEST_LOG") == "" {
		return nil
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug})).With("node", name)
}

// startNode starts a node on 127.0.0.1 with a random bus port. mutate may
// change the configuration first.
func startNode(t *testing.T, mutate ...func(*Config)) *tnode {
	t.Helper()
	port := int(nextDataPort.Add(1)) + 21000
	cfg := Config{
		File:        filepath.Join(t.TempDir(), "nodes.conf"),
		BusListen:   []string{"127.0.0.1:0"},
		Port:        port,
		AnnounceIP:  "127.0.0.1",
		NodeTimeout: testNodeTimeout,
		Timing:      testTiming(),
	}
	for _, f := range mutate {
		f(&cfg)
	}
	n := &tnode{t: t, h: &fakeHost{}, cfg: cfg}
	cfg.Logger = testLogger(fmt.Sprint(port))
	n.cfg = cfg
	c, err := New(cfg, n.h)
	if err != nil {
		t.Fatal(err)
	}
	n.c, n.busPort = c, c.BusPort()
	c.Start()
	t.Cleanup(func() { _ = n.c.Close() })
	return n
}

// restart closes the node and starts it again from its nodes.conf, on the
// same bus port.
func (n *tnode) restart() {
	n.t.Helper()
	_ = n.c.Close()
	cfg := n.cfg
	cfg.BusListen = []string{fmt.Sprintf("127.0.0.1:%d", n.busPort)}
	c, err := New(cfg, n.h)
	if err != nil {
		n.t.Fatal(err)
	}
	n.c = c
	c.Start()
	n.t.Cleanup(func() { _ = n.c.Close() })
}

func (n *tnode) id() string { return n.c.MyID() }

// meet makes n meet other.
func (n *tnode) meet(other *tnode) {
	n.t.Helper()
	if err := n.c.Meet("127.0.0.1", other.cfg.Port, other.busPort); err != nil {
		n.t.Fatal(err)
	}
}

// nodeLine is a parsed line of CLUSTER NODES.
type nodeLine struct {
	id, addr, flags, primary, link string
	epoch                          uint64
	slots                          []string
}

// lines parses n's CLUSTER NODES by node ID.
func (n *tnode) lines() map[string]nodeLine {
	out := map[string]nodeLine{}
	for _, l := range strings.Split(strings.TrimSpace(n.c.NodesText(false)), "\n") {
		f := strings.Fields(l)
		if len(f) < 8 {
			continue
		}
		var epoch uint64
		_, _ = fmt.Sscan(f[6], &epoch)
		out[f[0]] = nodeLine{id: f[0], addr: f[1], flags: f[2], primary: f[3], epoch: epoch, link: f[7], slots: f[8:]}
	}
	return out
}

// hasFlag reports whether n sees node id with the flag.
func (n *tnode) hasFlag(id, flag string) bool {
	l, ok := n.lines()[id]
	if !ok {
		return false
	}
	for _, f := range strings.Split(l.flags, ",") {
		if f == flag {
			return true
		}
	}
	return false
}

// waitFor polls cond until it holds or the time is up.
func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", d, what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitForHostFollow waits until n's host was last told to follow addr. The
// cluster makes Host calls after it publishes the snapshot and saves
// nodes.conf, so a test that has seen the new role must still wait for them.
func waitForHostFollow(t *testing.T, n *tnode, addr string) {
	t.Helper()
	waitFor(t, 10*time.Second, "the host to be told to follow "+addr, func() bool {
		follows, _, _, _ := n.h.snapshot()
		return len(follows) > 0 && follows[len(follows)-1] == addr
	})
}

// logStateOnFailure logs every node's CLUSTER NODES and host calls if the
// test fails, so a flaky failover shows which node saw what. Registered
// after the nodes' own cleanups, it runs before they close (a restarted
// node is already closed by then, but keeps its last view).
func logStateOnFailure(t *testing.T, nodes ...*tnode) {
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, n := range nodes {
			follows, prim, pauses, resumes := n.h.snapshot()
			t.Logf("node port %d (%s): follows=%v becamePrimary=%d pauses=%d resumes=%d\n%s",
				n.cfg.Port, n.id(), follows, prim, pauses, resumes, n.c.NodesText(false))
		}
	})
}

// waitConverged waits until every node knows exactly the others, with no
// handshake pending.
func waitConverged(t *testing.T, nodes ...*tnode) {
	t.Helper()
	waitFor(t, 15*time.Second, "the nodes to know each other", func() bool {
		for _, n := range nodes {
			ls := n.lines()
			if len(ls) != len(nodes) {
				return false
			}
			for _, o := range nodes {
				l, ok := ls[o.id()]
				if !ok || strings.Contains(l.flags, "handshake") || strings.Contains(l.flags, "noaddr") {
					return false
				}
			}
		}
		return true
	})
}

// waitOK waits until every node reports the cluster state ok.
func waitOK(t *testing.T, nodes ...*tnode) {
	t.Helper()
	waitFor(t, 15*time.Second, "cluster state ok", func() bool {
		for _, n := range nodes {
			if !n.c.Snapshot().OK() {
				return false
			}
		}
		return true
	})
}

// slotsOf returns start..end.
func slotsOf(start, end int) []int {
	var s []int
	for i := start; i <= end; i++ {
		s = append(s, i)
	}
	return s
}

// slotRanges are the slot ranges of three primaries.
var slotRanges = [][2]int{{0, 5460}, {5461, 10922}, {10923, 16383}}

// rangeOf returns the slots of primary i of n, which together cover all slots.
func rangeOf(i, n int) (int, int) {
	if n == 3 {
		return slotRanges[i][0], slotRanges[i][1]
	}
	per := NumSlots / n
	start, end := i*per, (i+1)*per-1
	if i == n-1 {
		end = NumSlots - 1
	}
	return start, end
}

// buildCluster starts primaries (up to three, owning a third of the slots
// each) and replicas (the k-th of the primary k mod primaries), joins them
// and waits until the cluster is ok and every replica is attached.
func buildCluster(t *testing.T, primaries, replicas int, mutate ...func(*Config)) (ps, rs []*tnode) {
	t.Helper()
	for i := range primaries {
		n := startNode(t, mutate...)
		start, end := rangeOf(i, primaries)
		if err := n.c.AddSlots(slotsOf(start, end)); err != nil {
			t.Fatal(err)
		}
		if err := n.c.SetConfigEpoch(int64(i + 1)); err != nil {
			t.Fatal(err)
		}
		ps = append(ps, n)
	}
	for range replicas {
		rs = append(rs, startNode(t, mutate...))
	}
	all := append(append([]*tnode(nil), ps...), rs...)
	logStateOnFailure(t, all...)
	for _, n := range all[1:] {
		all[0].meet(n)
	}
	waitConverged(t, all...)
	for k, r := range rs {
		if err := r.c.Replicate(ps[k%primaries].id(), false); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, 15*time.Second, "replicas to be known as such", func() bool {
		for _, n := range all {
			for k, r := range rs {
				l, ok := n.lines()[r.id()]
				if !ok || l.primary != ps[k%primaries].id() {
					return false
				}
			}
		}
		return true
	})
	waitOK(t, all...)
	return ps, rs
}
