// Integration test of --cluster against real DistCache cluster nodes
// started in-process: create with replicas, check, info, call, reshard,
// add-node, rebalance (filling and draining a node) and del-node, with
// keys written through -c that must survive every move.

package cli

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/cluster"
	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// cmTiming shortens the cluster protocol's delays, as the server's own
// cluster tests do.
var cmTiming = cluster.Timing{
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

// cmServer is one in-process cluster node.
type cmServer struct {
	addr string
	c    *testutil.Client
}

// startClusterServers starts n cluster-enabled DistCache servers.
func startClusterServers(t *testing.T, n int) []cmServer {
	t.Helper()
	out := make([]cmServer, n)
	for i := range out {
		_, addr := testutil.StartServerOpts(t, testutil.Options{
			Mutate: func(c *config.Config) {
				for name, value := range map[string]string{"cluster-enabled": "yes", "cluster-node-timeout": "1000"} {
					if err := c.Set(name, value, true); err != nil {
						t.Fatal(err)
					}
				}
			},
			BeforeStart: func(s *server.Server) { s.SetClusterTiming(cmTiming) },
		})
		c := testutil.MustDial(t, addr)
		t.Cleanup(func() { _ = c.Close() })
		out[i] = cmServer{addr: addr, c: c}
	}
	return out
}

// myID returns a node's ID.
func (s cmServer) myID(t *testing.T) string {
	t.Helper()
	v, err := s.c.Do("CLUSTER", "MYID")
	if err != nil {
		t.Fatal(err)
	}
	return string(v.Str)
}

// eventuallyCheckOK runs --cluster check until it passes.
func eventuallyCheckOK(t *testing.T, addr string) result {
	t.Helper()
	return eventuallyCheck(t, addr, "")
}

// eventuallyCheck runs --cluster check against addr until it passes and,
// when want is not empty, its output contains want. A node that has just
// joined reaches addr through gossip, so a check can pass before addr
// lists it.
func eventuallyCheck(t *testing.T, addr, want string) result {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		r := runCM(t, "", "--cluster", "check", addr)
		if r.status == 0 && strings.Contains(r.stdout, want) {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("--cluster check never passed; last run:\n%s\n%s", r.stdout, r.stderr)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func TestClusterManagerAgainstDistCache(t *testing.T) {
	old := cmSleep
	cmSleep = func(time.Duration) { time.Sleep(100 * time.Millisecond) }
	t.Cleanup(func() { cmSleep = old })

	nodes := startClusterServers(t, 7)
	addrs := make([]string, 6)
	for i := range addrs {
		addrs[i] = nodes[i].addr
	}

	r := runCM(t, "", append(append([]string{"--cluster", "create"}, addrs...), "--cluster-replicas", "1", "--cluster-yes")...)
	if r.status != 0 {
		t.Fatalf("create: %+v", r)
	}
	wantInOrder(t, r.stdout, "Master[0] -> Slots 0 - 5460\n", "Waiting for the cluster to join\n", ">>> Performing Cluster Check")
	r = eventuallyCheckOK(t, addrs[0])
	wantInOrder(t, r.stdout, "[OK] All nodes agree about slots configuration.\n", "[OK] All 16384 slots covered.\n")
	if strings.Count(r.stdout, "1 additional replica(s)") != 3 {
		t.Errorf("replicas:\n%s", r.stdout)
	}

	const numKeys = 50
	for i := range numKeys {
		if r := runCLI(t, addrs[0], "", "-c", "SET", fmt.Sprintf("key:%d", i), strconv.Itoa(i)); r.status != 0 {
			t.Fatalf("SET: %+v", r)
		}
	}
	// checkKeys reads every key back through -c.
	checkKeys := func(when string) {
		t.Helper()
		for i := range numKeys {
			r := runCLI(t, addrs[1], "", "-c", "GET", fmt.Sprintf("key:%d", i))
			if r.stdout != strconv.Itoa(i)+"\n" {
				t.Fatalf("%s: key:%d = %q (%s)", when, i, r.stdout, r.stderr)
			}
		}
	}
	checkKeys("after create")

	r = runCM(t, "", "--cluster", "info", addrs[2])
	if r.status != 0 || !strings.Contains(r.stdout, fmt.Sprintf("[OK] %d keys in 3 masters.\n", numKeys)) {
		t.Errorf("info: %+v", r)
	}
	r = runCM(t, "", "--cluster", "call", addrs[0], "DBSIZE", "--cluster-only-masters")
	total := 0
	for _, line := range strings.Split(strings.TrimSpace(r.stdout), "\n")[1:] {
		_, n, _ := strings.Cut(line, ": ")
		k, _ := strconv.Atoi(n)
		total += k
	}
	if r.status != 0 || total != numKeys {
		t.Errorf("call DBSIZE: total %d\n%s", total, r.stdout)
	}

	// Move 100 slots, keys included, from the first master to the second.
	id0, id1 := nodes[0].myID(t), nodes[1].myID(t)
	r = runCM(t, "", "--cluster", "reshard", addrs[0], "--cluster-from", id0, "--cluster-to", id1,
		"--cluster-slots", "100", "--cluster-yes", "--cluster-pipeline", "3")
	if r.status != 0 || !strings.Contains(r.stdout, "Moving slot 99 from "+addrs[0]+" to "+addrs[1]) {
		t.Fatalf("reshard: %+v", r)
	}
	eventuallyCheckOK(t, addrs[0])
	checkKeys("after reshard")

	// A seventh node joins as a master and gets 50 slots.
	extra := nodes[6].addr
	r = runCM(t, "", "--cluster", "add-node", extra, addrs[0])
	if r.status != 0 || !strings.Contains(r.stdout, "[OK] New node added correctly.\n") {
		t.Fatalf("add-node: %+v", r)
	}
	id6 := nodes[6].myID(t)
	for _, a := range addrs[:6] { // every node must know it before slots move
		eventuallyCheck(t, a, "M: "+id6+" ")
	}
	r = runCM(t, "", "--cluster", "reshard", addrs[0], "--cluster-from", "all", "--cluster-to", id6,
		"--cluster-slots", "50", "--cluster-yes")
	if r.status != 0 {
		t.Fatalf("reshard to the new node: %+v", r)
	}
	r = eventuallyCheckOK(t, addrs[0])
	// redis-cli's proportional split can fall a slot or two short of 50.
	if !strings.Contains(r.stdout, "M: "+id6+" "+extra+"\n   slots:[") {
		t.Errorf("new node got no slots:\n%s", r.stdout)
	}
	checkKeys("after reshard to the new node")

	// Weight 0 drains it; the others even out.
	r = runCM(t, "", "--cluster", "rebalance", addrs[0], "--cluster-weight", id6[:8]+"=0")
	if r.status != 0 || !strings.Contains(r.stdout, ">>> Rebalancing across 4 nodes. Total weight = 3.00\n") {
		t.Fatalf("rebalance: %+v", r)
	}
	eventuallyCheckOK(t, addrs[0])
	checkKeys("after rebalance")

	r = runCM(t, "", "--cluster", "del-node", addrs[0], id6)
	if r.status != 0 || !strings.Contains(r.stdout, ">>> Sending CLUSTER RESET SOFT to the deleted node.\n") {
		t.Fatalf("del-node: %+v", r)
	}
	r = eventuallyCheckOK(t, addrs[0])
	if strings.Contains(r.stdout, extra) {
		t.Errorf("deleted node still listed:\n%s", r.stdout)
	}
	checkKeys("after del-node")

	r = runCM(t, "", "--cluster", "rebalance", addrs[0])
	if r.status != 0 || !strings.Contains(r.stdout, "*** No rebalancing needed!") {
		t.Errorf("balanced cluster: %+v", r)
	}
}
