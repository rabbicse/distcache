//go:build !windows

// Cluster mode tests: six server processes made into a cluster of three
// primaries and three replicas with plain CLUSTER commands, then used
// through go-redis's ClusterClient: reads and writes across slots, hash
// tags, transactions, scripts, pub/sub, failover, slot migration and reads
// from replicas.
package e2e

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// clusterNodeTimeout is the cluster-node-timeout of the test clusters, in
// milliseconds.
const clusterNodeTimeout = 2000

// The slot ranges of the three primaries, as redis-cli --cluster create
// splits them.
var clusterRanges = [3][2]int{{0, 5460}, {5461, 10922}, {10923, 16383}}

// clusterNode is one server process of a test cluster.
type clusterNode struct {
	p       *proc
	dir     string
	port    int
	busPort int
	id      string
	// follows is the index of the node it replicates, -1 for a primary.
	follows int
}

// addr is the node's client address.
func (n *clusterNode) addr() string { return "127.0.0.1:" + strconv.Itoa(n.port) }

// clusterArgs are the server arguments of a cluster node on busPort.
func clusterArgs(busPort int) []string {
	return []string{"--cluster-enabled", "yes", "--cluster-port", strconv.Itoa(busPort),
		"--cluster-node-timeout", strconv.Itoa(clusterNodeTimeout)}
}

// startClusterNode starts a cluster node in dir. port 0 picks a free port;
// a bus port is always picked explicitly, since a free client port + 10000
// may be past 65535.
func startClusterNode(t *testing.T, dir string, port, busPort int) *clusterNode {
	t.Helper()
	// The node writes nodes.conf in its dir, which must exist (as for
	// Redis); the server does not create it.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if busPort == 0 {
		busPort = freePort(t)
	}
	args := clusterArgs(busPort)
	if port != 0 {
		args = append(args, "--port", strconv.Itoa(port)) // later flags win
	}
	p := startProc(t, dir, args...)
	_, ps, err := net.SplitHostPort(p.rc.Options().Addr)
	if err != nil {
		t.Fatal(err)
	}
	n := &clusterNode{p: p, dir: dir, busPort: busPort, follows: -1}
	n.port, _ = strconv.Atoi(ps)
	if n.id, err = p.rc.ClusterMyID(context.Background()).Result(); err != nil {
		t.Fatalf("CLUSTER MYID: %v", err)
	}
	return n
}

// startCluster starts six nodes and makes them a cluster of three primaries
// (nodes 0 to 2, with clusterRanges) and three replicas (node 3+i follows
// node i), using only CLUSTER commands, and waits until every node reports
// cluster_state:ok and every replica's link is up.
func startCluster(t *testing.T) []*clusterNode {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	nodes := make([]*clusterNode, 6)
	for i := range nodes {
		nodes[i] = startClusterNode(t, filepath.Join(root, strconv.Itoa(i)), 0, 0)
	}
	for i, r := range clusterRanges {
		mustDo(t, nodes[i].p.rc, "CLUSTER", "ADDSLOTSRANGE", r[0], r[1])
		mustDo(t, nodes[i].p.rc, "CLUSTER", "SET-CONFIG-EPOCH", i+1)
	}
	for _, n := range nodes[1:] {
		mustDo(t, nodes[0].p.rc, "CLUSTER", "MEET", "127.0.0.1", n.port, n.busPort)
	}
	waitFor(t, 20*time.Second, "every node to know all six", func() bool {
		for _, n := range nodes {
			out, err := n.p.rc.ClusterNodes(ctx).Result()
			if err != nil || strings.Count(strings.TrimSpace(out), "\n") != 5 || strings.Contains(out, "handshake") {
				return false
			}
		}
		return true
	})
	for i := 3; i < 6; i++ {
		nodes[i].follows = i - 3
		mustDo(t, nodes[i].p.rc, "CLUSTER", "REPLICATE", nodes[i-3].id)
	}
	waitClusterOK(t, nodes)
	return nodes
}

// waitClusterOK waits until every running node reports cluster_state:ok and
// every replica among them has its replication link up.
func waitClusterOK(t *testing.T, nodes []*clusterNode) {
	t.Helper()
	ctx := context.Background()
	waitFor(t, 30*time.Second, "cluster_state:ok and replica links up", func() bool {
		for _, n := range nodes {
			if n == nil {
				continue
			}
			info, err := n.p.rc.ClusterInfo(ctx).Result()
			if err != nil || !strings.Contains(info, "cluster_state:ok") {
				return false
			}
			if n.follows >= 0 && infoField(t, n.p.rc, "replication", "master_link_status") != "up" {
				return false
			}
		}
		return true
	})
}

// mustDo runs a command on rc and fails the test on an error.
func mustDo(t *testing.T, rc *redis.Client, args ...any) any {
	t.Helper()
	v, err := rc.Do(context.Background(), args...).Result()
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return v
}

// clusterClient returns a go-redis ClusterClient for nodes, closed on
// cleanup.
func clusterClient(t *testing.T, nodes []*clusterNode, readOnly bool) *redis.ClusterClient {
	t.Helper()
	var addrs []string
	for _, n := range nodes {
		if n != nil {
			addrs = append(addrs, n.addr())
		}
	}
	cc := redis.NewClusterClient(&redis.ClusterOptions{Addrs: addrs, ReadOnly: readOnly, MaxRedirects: 8})
	t.Cleanup(func() { _ = cc.Close() }) // best-effort: teardown
	return cc
}

// keySlot returns the hash slot of key as the cluster computes it.
func keySlot(t *testing.T, rc *redis.Client, key string) int {
	t.Helper()
	s, err := rc.ClusterKeySlot(context.Background(), key).Result()
	if err != nil {
		t.Fatalf("CLUSTER KEYSLOT: %v", err)
	}
	return int(s)
}

// primaryOf returns the index (0 to 2) of the primary that clusterRanges
// gives slot.
func primaryOf(slot int) int {
	for i, r := range clusterRanges {
		if slot >= r[0] && slot <= r[1] {
			return i
		}
	}
	return -1
}

func TestClusterProcess(t *testing.T) {
	nodes := startCluster(t)
	ctx := context.Background()
	cc := clusterClient(t, nodes, false)

	t.Run("ReadWriteAcrossSlots", func(t *testing.T) {
		const n = 10000
		pipe := cc.Pipeline()
		for i := range n {
			pipe.Set(ctx, "key:"+strconv.Itoa(i), i, 0)
		}
		if _, err := pipe.Exec(ctx); err != nil {
			t.Fatalf("pipelined SET: %v", err)
		}
		gets := cc.Pipeline()
		cmds := make([]*redis.StringCmd, n)
		for i := range n {
			cmds[i] = gets.Get(ctx, "key:"+strconv.Itoa(i))
		}
		if _, err := gets.Exec(ctx); err != nil {
			t.Fatalf("pipelined GET: %v", err)
		}
		for i, c := range cmds {
			if c.Val() != strconv.Itoa(i) {
				t.Fatalf("key:%d = %q", i, c.Val())
			}
		}
		// Every primary holds a share, and DBSIZE adds up.
		total := int64(0)
		for _, nd := range nodes[:3] {
			size, err := nd.p.rc.DBSize(ctx).Result()
			if err != nil || size == 0 {
				t.Fatalf("DBSIZE on %s: %d %v", nd.addr(), size, err)
			}
			total += size
		}
		if total != n {
			t.Fatalf("primaries hold %d keys, want %d", total, n)
		}
		for i := 0; i < 200; i++ {
			if v, err := cc.Get(ctx, "key:"+strconv.Itoa(i)).Result(); err != nil || v != strconv.Itoa(i) {
				t.Fatalf("GET key:%d: %q %v", i, v, err)
			}
		}
	})

	t.Run("HashTagsAndCrossSlot", func(t *testing.T) {
		if err := cc.MSet(ctx, "{user:7}:name", "ann", "{user:7}:city", "oslo").Err(); err != nil {
			t.Fatalf("MSET with a hash tag: %v", err)
		}
		vals, err := cc.MGet(ctx, "{user:7}:name", "{user:7}:city").Result()
		if err != nil || fmt.Sprint(vals) != "[ann oslo]" {
			t.Fatalf("MGET with a hash tag: %v %v", vals, err)
		}
		a, b := "cross:a", "cross:b"
		if keySlot(t, nodes[0].p.rc, a) == keySlot(t, nodes[0].p.rc, b) {
			t.Fatal("test keys share a slot")
		}
		err = cc.MGet(ctx, a, b).Err()
		if err == nil || !strings.HasPrefix(err.Error(), "CROSSSLOT Keys in request don't hash to the same slot") {
			t.Fatalf("cross-slot MGET: %v", err)
		}
	})

	t.Run("TransactionInOneSlot", func(t *testing.T) {
		pipe := cc.TxPipeline()
		incr := pipe.Incr(ctx, "{tx}:counter")
		pipe.Set(ctx, "{tx}:last", "x", 0)
		if _, err := pipe.Exec(ctx); err != nil {
			t.Fatalf("MULTI/EXEC: %v", err)
		}
		if incr.Val() != 1 {
			t.Fatalf("INCR in a transaction: %d", incr.Val())
		}
		err := cc.Watch(ctx, func(tx *redis.Tx) error {
			v, err := tx.Get(ctx, "{tx}:counter").Int()
			if err != nil {
				return err
			}
			_, err = tx.TxPipelined(ctx, func(p redis.Pipeliner) error {
				p.Set(ctx, "{tx}:counter", v+10, 0)
				return nil
			})
			return err
		}, "{tx}:counter")
		if err != nil {
			t.Fatalf("WATCH transaction: %v", err)
		}
		if v, _ := cc.Get(ctx, "{tx}:counter").Result(); v != "11" {
			t.Fatalf("{tx}:counter = %q", v)
		}
	})

	t.Run("ScriptWithHashTags", func(t *testing.T) {
		script := redis.NewScript(`redis.call('SET', KEYS[1], ARGV[1]); return redis.call('INCRBY', KEYS[2], ARGV[1])`)
		v, err := script.Run(ctx, cc, []string{"{lua}:a", "{lua}:b"}, 5).Int()
		if err != nil || v != 5 {
			t.Fatalf("EVAL with hash tags: %d %v", v, err)
		}
		err = cc.Eval(ctx, "return redis.call('GET', KEYS[1])", []string{"{lua}:a", "other"}).Err()
		if err == nil || !strings.HasPrefix(err.Error(), "CROSSSLOT") {
			t.Fatalf("EVAL across slots: %v", err)
		}
		v2, err := cc.Eval(ctx, "#!lua flags=no-writes\nreturn redis.call('GET', KEYS[1])", []string{"{lua}:a"}).Text()
		if err != nil || v2 != "5" {
			t.Fatalf("EVAL with a shebang: %q %v", v2, err)
		}
	})

	t.Run("PubSub", func(t *testing.T) {
		// PUBLISH on one node reaches a subscriber on another.
		sub := nodes[0].p.rc.Subscribe(ctx, "news")
		defer func() { _ = sub.Close() }() // best-effort: teardown
		if _, err := sub.Receive(ctx); err != nil {
			t.Fatalf("SUBSCRIBE: %v", err)
		}
		if err := nodes[2].p.rc.Publish(ctx, "news", "hello").Err(); err != nil {
			t.Fatalf("PUBLISH: %v", err)
		}
		mctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		msg, err := sub.ReceiveMessage(mctx)
		if err != nil || msg.Payload != "hello" {
			t.Fatalf("message across nodes: %v %v", msg, err)
		}

		// SSUBSCRIBE and SPUBLISH go to the channel's shard.
		ssub := cc.SSubscribe(ctx, "{orders}:events")
		defer func() { _ = ssub.Close() }() // best-effort: teardown
		if _, err := ssub.Receive(ctx); err != nil {
			t.Fatalf("SSUBSCRIBE: %v", err)
		}
		n, err := cc.SPublish(ctx, "{orders}:events", "shipped").Result()
		if err != nil || n != 1 {
			t.Fatalf("SPUBLISH: %d %v", n, err)
		}
		smsg, err := ssub.ReceiveMessage(mctx)
		if err != nil || smsg.Payload != "shipped" {
			t.Fatalf("shard message: %v %v", smsg, err)
		}
		// On a node that does not serve the slot, SPUBLISH is redirected.
		slot := keySlot(t, nodes[0].p.rc, "{orders}:events")
		other := nodes[(primaryOf(slot)+1)%3]
		err = other.p.rc.SPublish(ctx, "{orders}:events", "x").Err()
		if err == nil || !strings.HasPrefix(err.Error(), "MOVED "+strconv.Itoa(slot)+" ") {
			t.Fatalf("SPUBLISH on the wrong node: %v", err)
		}
	})

	t.Run("ReadOnlyReplicas", func(t *testing.T) {
		for i := range 100 {
			if err := cc.Set(ctx, "ro:"+strconv.Itoa(i), i, 0).Err(); err != nil {
				t.Fatal(err)
			}
		}
		// A replica redirects plain clients to its primary.
		key := "ro:1"
		slot := keySlot(t, nodes[0].p.rc, key)
		primary, replica := nodes[primaryOf(slot)], nodes[primaryOf(slot)+3]
		err := replica.p.rc.Get(ctx, key).Err()
		if err == nil || err.Error() != "MOVED "+strconv.Itoa(slot)+" "+primary.addr() {
			t.Fatalf("GET on a replica without READONLY: %v", err)
		}
		// After READONLY it answers on the same connection.
		conn := replica.p.rc.Conn()
		defer func() { _ = conn.Close() }() // best-effort: teardown
		if err := conn.ReadOnly(ctx).Err(); err != nil {
			t.Fatalf("READONLY: %v", err)
		}
		waitFor(t, 5*time.Second, "the replica to have "+key, func() bool {
			v, err := conn.Get(ctx, key).Result()
			return err == nil && v == "1"
		})
		if err := conn.Set(ctx, key, "x", 0).Err(); err == nil || !strings.HasPrefix(err.Error(), "MOVED ") {
			t.Fatalf("SET on a replica after READONLY: %v", err)
		}

		// A ReadOnly ClusterClient reads from replicas.
		before := replicaGets(t, nodes)
		ro := clusterClient(t, nodes, true)
		for i := range 100 {
			k := "ro:" + strconv.Itoa(i)
			waitFor(t, 5*time.Second, k+" through a read-only client", func() bool {
				v, err := ro.Get(ctx, k).Result()
				return err == nil && v == strconv.Itoa(i)
			})
		}
		if after := replicaGets(t, nodes); after-before < 100 {
			t.Fatalf("replicas served %d GETs of 100", after-before)
		}
	})

	t.Run("MovedAfterMigration", func(t *testing.T) {
		key := "migrate:me"
		slot := keySlot(t, nodes[0].p.rc, key)
		src, dst := nodes[primaryOf(slot)], nodes[(primaryOf(slot)+1)%3]
		if err := cc.Set(ctx, key, "v1", 0).Err(); err != nil {
			t.Fatal(err)
		}
		// Move the slot by hand, as redis-cli --cluster reshard does. While
		// it is open, the old owner answers ASK for a key already moved.
		mustDo(t, dst.p.rc, "CLUSTER", "SETSLOT", slot, "IMPORTING", src.id)
		mustDo(t, src.p.rc, "CLUSTER", "SETSLOT", slot, "MIGRATING", dst.id)
		mustDo(t, src.p.rc, "MIGRATE", "127.0.0.1", dst.port, "", 0, 5000, "KEYS", key)
		err := src.p.rc.Get(ctx, key).Err()
		if err == nil || err.Error() != "ASK "+strconv.Itoa(slot)+" "+dst.addr() {
			t.Fatalf("GET of a migrated key during the move: %v", err)
		}
		if v, err := cc.Get(ctx, key).Result(); err != nil || v != "v1" {
			t.Fatalf("ClusterClient GET during the move: %q %v", v, err)
		}
		for _, n := range []*clusterNode{dst, src, nodes[(primaryOf(slot)+2)%3]} {
			mustDo(t, n.p.rc, "CLUSTER", "SETSLOT", slot, "NODE", dst.id)
		}
		err = src.p.rc.Get(ctx, key).Err()
		if err == nil || err.Error() != "MOVED "+strconv.Itoa(slot)+" "+dst.addr() {
			t.Fatalf("GET on the old owner: %v", err)
		}
		// The client's slot map is stale; MOVED sends it to the new owner.
		if err := cc.Set(ctx, key, "v2", 0).Err(); err != nil {
			t.Fatalf("ClusterClient SET after the move: %v", err)
		}
		if v, err := dst.p.rc.Get(ctx, key).Result(); err != nil || v != "v2" {
			t.Fatalf("new owner has %q %v", v, err)
		}
		waitFor(t, 10*time.Second, "every node to agree on the slot owner", func() bool {
			for _, n := range nodes {
				out, err := n.p.rc.ClusterNodes(ctx).Result()
				if err != nil {
					return false
				}
				for _, line := range strings.Split(out, "\n") {
					if strings.HasPrefix(line, dst.id+" ") && !lineHasSlot(line, slot) {
						return false
					}
				}
			}
			return true
		})
	})
}

// replicaGets sums the GET calls the three replicas served.
func replicaGets(t *testing.T, nodes []*clusterNode) int {
	t.Helper()
	total := 0
	for _, n := range nodes[3:] {
		f := infoField(t, n.p.rc, "commandstats", "cmdstat_get")
		calls, _, _ := strings.Cut(strings.TrimPrefix(f, "calls="), ",")
		c, _ := strconv.Atoi(calls)
		total += c
	}
	return total
}

// nodeLine returns the line of CLUSTER NODES output out that describes the
// node id, or "".
func nodeLine(out, id string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, id+" ") {
			return line
		}
	}
	return ""
}

// lineHasSlot reports whether a CLUSTER NODES line lists slot among its
// slots or ranges.
func lineHasSlot(line string, slot int) bool {
	fields := strings.Fields(line)
	if len(fields) < 9 {
		return false
	}
	for _, f := range fields[8:] {
		lo, hi, isRange := strings.Cut(f, "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			continue // [slot->-node] migration entries
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil {
				continue
			}
		}
		if slot >= a && slot <= b {
			return true
		}
	}
	return false
}

func TestClusterProcessFailover(t *testing.T) {
	nodes := startCluster(t)
	ctx := context.Background()
	cc := clusterClient(t, nodes, false)

	// Keys on the primary that will die, written while it lives.
	victim := nodes[0]
	var keys []string
	for i := 0; len(keys) < 50; i++ {
		k := "fo:" + strconv.Itoa(i)
		if primaryOf(keySlot(t, nodes[1].p.rc, k)) == 0 {
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		if err := cc.Set(ctx, k, "before", 0).Err(); err != nil {
			t.Fatal(err)
		}
	}
	mustDo(t, victim.p.rc, "WAIT", 1, 5000)

	// A writer keeps going through the failover.
	var (
		mu       sync.Mutex
		failures int
		stop     = make(chan struct{})
		done     = make(chan struct{})
	)
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if err := cc.Set(ctx, "bg:"+strconv.Itoa(i), i, 0).Err(); err != nil {
				mu.Lock()
				failures++
				mu.Unlock()
				time.Sleep(20 * time.Millisecond)
			}
		}
	}()

	if err := victim.p.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_, _ = victim.p.cmd.Process.Wait()
	killed := time.Now()
	limit := 2*clusterNodeTimeout*time.Millisecond + 2*time.Second

	// The server side first: a surviving primary sees the replica promoted,
	// and the replica takes a write for the dead primary's slots.
	promoted, witness := nodes[3], nodes[1]
	var promotedAfter time.Duration
	for {
		out, _ := witness.p.rc.ClusterNodes(ctx).Result()
		if line := nodeLine(out, promoted.id); strings.Contains(line, "master") && lineHasSlot(line, clusterRanges[0][0]) &&
			promoted.p.rc.Set(ctx, keys[0], "after", 0).Err() == nil {
			promotedAfter = time.Since(killed)
			break
		}
		if time.Since(killed) > limit+10*time.Second {
			out, _ := witness.p.rc.ClusterNodes(ctx).Result()
			t.Fatalf("no promotion after %v; CLUSTER NODES on %s:\n%s", time.Since(killed), witness.addr(), out)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Logf("FAILOVER_SECONDS=%.2f (replica promoted and writable)", promotedAfter.Seconds())
	if promotedAfter > limit {
		t.Errorf("replica took writes after %v, want under %v (2 x node timeout + 2 s)", promotedAfter, limit)
	}

	// Then the client. go-redis reloads its slot map only on MOVED or ASK,
	// not when it cannot dial a node, so after a failed write it is told to
	// reload, as an application would.
	for {
		err := cc.Set(ctx, keys[0], "after", 0).Err()
		if err == nil {
			break
		}
		if time.Since(killed) > limit+10*time.Second {
			t.Fatalf("ClusterClient writes still fail after %v: %v", time.Since(killed), err)
		}
		cc.ReloadState(ctx)
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("ClusterClient writes resumed after %.2fs", time.Since(killed).Seconds())
	close(stop)
	<-done

	// The replica took over, with every key written before the kill.
	if role := infoField(t, promoted.p.rc, "replication", "role"); role != "master" {
		t.Fatalf("replica's role after the failover: %s", role)
	}
	for _, k := range keys[1:] {
		if v, err := cc.Get(ctx, k).Result(); err != nil || v != "before" {
			t.Fatalf("%s after the failover: %q %v", k, v, err)
		}
	}

	// The old primary comes back as a replica of the new one.
	nodes[0] = startClusterNode(t, victim.dir, victim.port, victim.busPort)
	if nodes[0].id != victim.id {
		t.Fatalf("restarted node has ID %s, was %s", nodes[0].id, victim.id)
	}
	nodes[0].follows, nodes[3].follows = 3, -1
	waitClusterOK(t, nodes)
	if role := infoField(t, nodes[0].p.rc, "replication", "role"); role != "slave" {
		t.Fatalf("restarted primary's role: %s", role)
	}
	// The restarted node knows its role at once; the new primary learns of
	// its replica from gossip a moment later, so wait for that.
	var reps []string
	var err error
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		reps, err = promoted.p.rc.ClusterSlaves(ctx, promoted.id).Result()
		if err == nil && len(reps) == 1 && strings.HasPrefix(reps[0], victim.id+" ") || time.Now().After(deadline) {
			break
		}
	}
	if err != nil || len(reps) != 1 || !strings.HasPrefix(reps[0], victim.id+" ") {
		t.Fatalf("CLUSTER REPLICAS of the new primary: %v %v", reps, err)
	}
	if v, err := cc.Get(ctx, keys[0]).Result(); err != nil || v != "after" {
		t.Fatalf("%s: %q %v", keys[0], v, err)
	}
	mu.Lock()
	t.Logf("background writes that failed during the failover: %d", failures)
	mu.Unlock()
}
