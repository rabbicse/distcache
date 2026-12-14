// Unit tests of the cluster manager's arithmetic and parsing, without any
// server: slot allocation, replica placement and anti-affinity, the
// CLUSTER NODES parser and the config signature, the reshard table, the
// rebalance plan, the node listing and the --cluster option parsing.

package cli

import (
	"bufio"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// testManager returns a manager over nodes that writes to a buffer and
// uses a fixed random seed.
func testManager(nodes ...*cmNode) (*clusterManager, *strings.Builder) {
	var out strings.Builder
	o := clusterManagerDefaults
	m := &clusterManager{
		cli:   &CLI{opts: &Options{}},
		opts:  &o,
		out:   &out,
		errw:  &out,
		in:    bufio.NewReader(strings.NewReader("")),
		rng:   rand.New(rand.NewPCG(1, 2)),
		nodes: nodes,
	}
	return m, &out
}

// testNode returns a node at ip:port named by a 40-character ID built
// from name.
func testNode(name, ip string, port int) *cmNode {
	n := newCMNode(ip, port, port+clusterPortIncr)
	n.name = fmt.Sprintf("%040s", name)
	n.flags = []string{"master"}
	return n
}

// withSlots gives n the slots start..end.
func withSlots(n *cmNode, start, end int) *cmNode {
	for s := start; s <= end; s++ {
		n.setSlot(s, true)
	}
	return n
}

func TestAllocateSlots(t *testing.T) {
	tests := []struct {
		masters int
		want    [][2]int
	}{
		{3, [][2]int{{0, 5460}, {5461, 10922}, {10923, 16383}}},
		{4, [][2]int{{0, 4095}, {4096, 8191}, {8192, 12287}, {12288, 16383}}},
		{5, [][2]int{{0, 3276}, {3277, 6553}, {6554, 9829}, {9830, 13106}, {13107, 16383}}},
	}
	for _, tt := range tests {
		if got := allocateSlots(tt.masters); !slices.Equal(got, tt.want) {
			t.Errorf("%d masters: %v, want %v", tt.masters, got, tt.want)
		}
	}
	// Any count: contiguous ranges covering every slot once.
	for masters := 3; masters <= 200; masters++ {
		r := allocateSlots(masters)
		if len(r) != masters || r[0][0] != 0 || r[masters-1][1] != clusterSlots-1 {
			t.Fatalf("%d masters: %v", masters, r)
		}
		for i := 1; i < masters; i++ {
			if r[i][0] != r[i-1][1]+1 || r[i][1] < r[i][0] {
				t.Fatalf("%d masters: range %d is %v after %v", masters, i, r[i], r[i-1])
			}
		}
	}
}

func TestInterleaveByHost(t *testing.T) {
	a1, a2 := testNode("a1", "10.0.0.1", 7000), testNode("a2", "10.0.0.1", 7001)
	b1, b2 := testNode("b1", "10.0.0.2", 7000), testNode("b2", "10.0.0.2", 7001)
	c1 := testNode("c1", "10.0.0.3", 7000)
	got, byHost := interleaveByHost([]*cmNode{a1, a2, b1, b2, c1})
	if want := []*cmNode{a1, b1, c1, a2, b2}; !slices.Equal(got, want) {
		t.Errorf("interleaved %v", names(got))
	}
	if len(byHost) != 3 || len(byHost[0]) != 2 || len(byHost[2]) != 1 {
		t.Errorf("by host %v", byHost)
	}
}

// names returns the ports of nodes, for messages.
func names(nodes []*cmNode) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n.addr()
	}
	return out
}

func TestAssignReplicasOneHost(t *testing.T) {
	var nodes []*cmNode
	for i := range 6 {
		nodes = append(nodes, testNode(fmt.Sprint(i), "127.0.0.1", 30001+i))
	}
	m, out := testManager(nodes...)
	interleaved, _ := interleaveByHost(nodes)
	m.assignReplicas(interleaved[:3], interleaved[3:], 1)
	// redis-cli's well-known output for 30001..30006.
	want := "Adding replica 127.0.0.1:30005 to 127.0.0.1:30001\n" +
		"Adding replica 127.0.0.1:30006 to 127.0.0.1:30002\n" +
		"Adding replica 127.0.0.1:30004 to 127.0.0.1:30003\n"
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
	if nodes[4].replicate != nodes[0].name || !nodes[4].dirty {
		t.Errorf("30005 replicates %q", nodes[4].replicate)
	}
}

func TestAssignReplicasExtra(t *testing.T) {
	var nodes []*cmNode
	for i := range 7 {
		nodes = append(nodes, testNode(fmt.Sprint(i), "127.0.0.1", 7000+i))
	}
	m, out := testManager(nodes...)
	m.assignReplicas(nodes[:3], nodes[3:], 1)
	if !strings.Contains(out.String(), "Adding extra replicas...\n") {
		t.Errorf("no extra pass:\n%s", out)
	}
	for _, n := range nodes[3:] {
		if n.replicate == "" {
			t.Errorf("%s has no master", n.addr())
		}
	}
}

func TestAssignReplicasAcrossHosts(t *testing.T) {
	var nodes []*cmNode
	for h := range 3 {
		for p := range 2 {
			nodes = append(nodes, testNode(fmt.Sprintf("h%dp%d", h, p), fmt.Sprintf("10.0.0.%d", h+1), 7000+p))
		}
	}
	m, out := testManager(nodes...)
	interleaved, byHost := interleaveByHost(nodes)
	m.assignReplicas(interleaved[:3], interleaved[3:], 1)
	m.optimizeAntiAffinity(byHost)
	for _, r := range interleaved[3:] {
		master := m.nodeByName(r.replicate)
		if master == nil || master.ip == r.ip {
			t.Errorf("%s replicates %v on its own host", r.addr(), master)
		}
	}
	// A perfect first assignment prints no optimisation.
	if strings.Contains(out.String(), "anti-affinity") {
		t.Errorf("unexpected optimisation:\n%s", out)
	}
}

func TestAntiAffinityScore(t *testing.T) {
	a1, a2 := testNode("a1", "10.0.0.1", 1), testNode("a2", "10.0.0.1", 2)
	b1, b2 := testNode("b1", "10.0.0.2", 1), testNode("b2", "10.0.0.2", 2)
	a2.replicate, b2.replicate = a1.name, b1.name // each replica beside its master
	nodes := []*cmNode{a1, a2, b1, b2}
	_, byHost := interleaveByHost(nodes)
	score, offenders := antiAffinityScore(byHost, nodes)
	if score != 20000 || len(offenders) != 2 {
		t.Errorf("score %d, offenders %v", score, names(offenders))
	}
	// Two replicas of one master on another host: 2 points.
	a3 := testNode("a3", "10.0.0.1", 3)
	b2.replicate, a2.replicate, a3.replicate = a1.name, b1.name, b1.name
	nodes = []*cmNode{a1, a2, a3, b1, b2}
	_, byHost = interleaveByHost(nodes)
	if score, _ := antiAffinityScore(byHost, nodes); score != 2 {
		t.Errorf("same-master replicas: score %d", score)
	}
}

func TestOptimizeAntiAffinity(t *testing.T) {
	a1, a2 := testNode("a1", "10.0.0.1", 1), testNode("a2", "10.0.0.1", 2)
	b1, b2 := testNode("b1", "10.0.0.2", 1), testNode("b2", "10.0.0.2", 2)
	a2.replicate, b2.replicate = a1.name, b1.name
	m, out := testManager(a1, a2, b1, b2)
	_, byHost := interleaveByHost(m.nodes)
	m.optimizeAntiAffinity(byHost)
	want := ">>> Trying to optimize slaves allocation for anti-affinity\n[OK] Perfect anti-affinity obtained!\n"
	if out.String() != want {
		t.Errorf("got %q", out)
	}
	if a2.replicate != b1.name || b2.replicate != a1.name {
		t.Errorf("a2 -> %s, b2 -> %s", a2.replicate, b2.replicate)
	}

	// One host: nothing can help.
	var nodes []*cmNode
	for i := range 6 {
		nodes = append(nodes, testNode(fmt.Sprint(i), "127.0.0.1", 7000+i))
	}
	m, out = testManager(nodes...)
	interleaved, byHost := interleaveByHost(nodes)
	m.assignReplicas(interleaved[:3], interleaved[3:], 1)
	out.Reset()
	m.optimizeAntiAffinity(byHost)
	if !strings.HasSuffix(out.String(), "[WARNING] Some slaves are in the same host as their master\n") {
		t.Errorf("got %q", out)
	}
	// Swaps keep one replica per master.
	per := map[string]int{}
	for _, n := range nodes[3:] {
		per[n.replicate]++
	}
	if len(per) != 3 {
		t.Errorf("replicas per master %v", per)
	}
}

func TestSlotsString(t *testing.T) {
	n := testNode("x", "h", 1)
	if got := slotsString(&n.slots); got != "" {
		t.Errorf("empty: %q", got)
	}
	withSlots(n, 0, 5460)
	n.setSlot(7000, true)
	withSlots(n, 16380, 16383)
	if got := slotsString(&n.slots); got != "[0-5460],[7000],[16380-16383]" {
		t.Errorf("got %q", got)
	}
	if n.slotsCount != 5461+1+4 {
		t.Errorf("count %d", n.slotsCount)
	}
}

func TestNodeInfo(t *testing.T) {
	m := withSlots(testNode("m", "127.0.0.1", 7000), 0, 5460)
	m.flags = []string{"myself", "master"}
	m.replicasCount = 1
	want := "M: " + m.name + " 127.0.0.1:7000\n   slots:[0-5460] (5461 slots) master\n   1 additional replica(s)"
	if got := m.info(0); got != want {
		t.Errorf("master:\n%s\nwant\n%s", got, want)
	}
	r := testNode("r", "127.0.0.1", 7003)
	r.flags, r.replica, r.replicate = []string{"slave"}, true, m.name
	want = "    S: " + r.name + " 127.0.0.1:7003\n       slots: (0 slots) slave\n       replicates " + m.name
	if got := r.info(4); got != want {
		t.Errorf("replica:\n%s\nwant\n%s", got, want)
	}
	// A replica planned by create, not yet configured.
	r.replica, r.dirty = false, true
	want = "S: " + r.name + " 127.0.0.1:7003\n   replicates " + m.name
	if got := r.info(0); got != want {
		t.Errorf("planned replica:\n%s\nwant\n%s", got, want)
	}
}

func TestParseNodesLine(t *testing.T) {
	line := "07c37dfeb235213a872192d90877d0cd55635b91 127.0.0.1:30004@31004,host-a myself,master - 0 1426238317239 4 connected 0-100 200 [5->-67ed2db8d677e59ec4a4cefb06858cf2a1a89fa1] [7-<-292f8b365bb7edb5e285caf0b7e6ddc7265d2f4f]"
	l, ok := parseNodesLine(line)
	if !ok || l.ip != "127.0.0.1" || l.port != 30004 || l.busPort != 31004 || l.master != "" || len(l.flags) != 2 {
		t.Fatalf("%+v %v", l, ok)
	}
	n := newCMNode("127.0.0.1", 30004, 0)
	n.apply(l, true)
	if n.slotsCount != 102 || !n.slots[200] || n.slots[101] || n.busPort != 31004 {
		t.Errorf("slots %d", n.slotsCount)
	}
	if len(n.migrating) != 1 || n.migrating[0] != (openSlot{5, "67ed2db8d677e59ec4a4cefb06858cf2a1a89fa1"}) {
		t.Errorf("migrating %v", n.migrating)
	}
	if len(n.importing) != 1 || n.importing[0].slot != 7 {
		t.Errorf("importing %v", n.importing)
	}
	if n.flagString() != "master" {
		t.Errorf("flags %q", n.flagString())
	}

	l, _ = parseNodesLine("6ec23923021cf3ffec47632106199cb7f496ce01 127.0.0.1:30005@31005 slave,fail 07c37dfeb235213a872192d90877d0cd55635b91 0 1426238316232 5 disconnected")
	r := newCMNode(l.ip, l.port, l.busPort)
	r.apply(l, false)
	if !r.replica || !r.unusable || r.replicate != "07c37dfeb235213a872192d90877d0cd55635b91" || r.slotsCount != 0 {
		t.Errorf("replica %+v", r)
	}
	if _, ok := parseNodesLine("short line"); ok {
		t.Error("short line parsed")
	}
}

func TestConfigSignature(t *testing.T) {
	a := "bbb 127.0.0.1:2@3 master - 0 0 2 connected 5461-10922\n" +
		"aaa 127.0.0.1:1@2 myself,master - 0 0 1 connected 100-200 0-99 [5->-bbb]\n" +
		"ccc 127.0.0.1:3@4 slave aaa 0 0 1 connected\n"
	b := "aaa 127.0.0.1:1@2 master - 0 0 1 connected 0-99 100-200\n" +
		"ccc 127.0.0.1:3@4 myself,slave aaa 0 0 1 connected\n" +
		"bbb 127.0.0.1:2@3 master - 0 0 2 connected 5461-10922\n"
	want := "aaa:0-99,100-200|bbb:5461-10922"
	if got := configSignature(a); got != want {
		t.Errorf("a: %q", got)
	}
	if configSignature(b) != configSignature(a) {
		t.Errorf("b: %q", configSignature(b))
	}
	if got := configSignature("aaa 127.0.0.1:1@2 myself,master - 0 0 1 connected\n"); got != "" {
		t.Errorf("no slots: %q", got)
	}
}

func TestParseNodeAddress(t *testing.T) {
	tests := []struct {
		in        string
		ip        string
		port, bus int
		ok        bool
	}{
		{"127.0.0.1:7000", "127.0.0.1", 7000, 0, true},
		{"127.0.0.1:7000@17000", "127.0.0.1", 7000, 17000, true},
		{"[::1]:7000", "::1", 7000, 0, true},
		{"node-a.example:7000", "node-a.example", 7000, 0, true},
		{"nocolon", "", 0, 0, false},
	}
	for _, tt := range tests {
		ip, port, bus, ok := parseNodeAddress(tt.in)
		if ip != tt.ip || port != tt.port || bus != tt.bus || ok != tt.ok {
			t.Errorf("%q: %q %d %d %v", tt.in, ip, port, bus, ok)
		}
	}
	if ip, port, ok := hostFromArgs([]string{"10.0.0.1", "7001"}); !ok || ip != "10.0.0.1" || port != 7001 {
		t.Errorf("two words: %q %d %v", ip, port, ok)
	}
	if _, _, ok := hostFromArgs([]string{"10.0.0.1:x"}); ok {
		t.Error("bad port accepted")
	}
}

func TestComputeReshardTable(t *testing.T) {
	a := withSlots(testNode("a", "h", 1), 0, 5460)
	b := withSlots(testNode("b", "h", 2), 5461, 10922)
	c := withSlots(testNode("c", "h", 3), 10923, 16383) // 5461 slots too
	c.setSlot(5000, false)
	// a and b have 5461 slots, c 5460: a (first of the largest) rounds up.
	table := computeReshardTable([]*cmNode{c, a, b}, 100)
	if len(table) != 100 {
		t.Fatalf("%d items", len(table))
	}
	per := map[*cmNode][]int{}
	for _, it := range table {
		per[it.source] = append(per[it.source], it.slot)
	}
	if len(per[a]) != 34 || len(per[b]) != 33 || len(per[c]) != 33 {
		t.Errorf("a %d, b %d, c %d", len(per[a]), len(per[b]), len(per[c]))
	}
	if per[a][0] != 0 || per[a][33] != 33 || per[b][0] != 5461 || per[c][0] != 10923 {
		t.Errorf("lowest slots first: %v %v %v", per[a][:2], per[b][:2], per[c][:2])
	}
	// One source gives exactly the number asked for.
	if got := computeReshardTable([]*cmNode{a}, 5461); len(got) != 5461 {
		t.Errorf("whole node: %d", len(got))
	}
}

func TestRebalancePlan(t *testing.T) {
	a := withSlots(testNode("a", "h", 1), 0, 16383)
	b, c := testNode("b", "h", 2), testNode("c", "h", 3)
	moves, needed, total := rebalancePlan([]*cmNode{a, b, c}, 2)
	if !needed || total != 3 {
		t.Fatalf("needed %v total %v", needed, total)
	}
	want := []rebalanceMove{{a, b, 5462}, {a, c, 5461}}
	if !slices.Equal(moves, want) {
		t.Errorf("moves %+v", moves)
	}

	// Balanced within the threshold.
	a = withSlots(testNode("a", "h", 1), 0, 5460)
	b = withSlots(testNode("b", "h", 2), 5461, 10922)
	c = withSlots(testNode("c", "h", 3), 10923, 16383)
	if _, needed, _ := rebalancePlan([]*cmNode{a, b, c}, 2); needed {
		t.Error("balanced cluster needs a rebalance")
	}

	// Weights: a is to hold half.
	a.weight = 2
	moves, needed, _ = rebalancePlan([]*cmNode{a, b, c}, 2)
	if !needed {
		t.Fatal("weighted rebalance not needed")
	}
	got := 0
	for _, mv := range moves {
		if mv.dst != a {
			t.Errorf("move to %s", mv.dst.name)
		}
		got += mv.numSlots
	}
	// The balances sum to -1 after rounding, and redis-cli only corrects a
	// positive sum: a ends one slot short of its 8192.
	if got != 8192-5461-1 {
		t.Errorf("a gains %d slots", got)
	}
}

func TestParseClusterOptions(t *testing.T) {
	o := mustParse(t, false, "-a", "pw", "--cluster", "create", "127.0.0.1:7000", "127.0.0.1:7001", "127.0.0.1:7002",
		"--cluster-replicas", "1", "--cluster-yes")
	cm := o.ClusterManager
	if cm.Name != "create" || len(cm.Args) != 3 || cm.Replicas != 1 || !cm.Yes || o.Password != "pw" {
		t.Errorf("%+v", cm)
	}
	if cm.Timeout != 60000 || cm.Pipeline != 10 || cm.Threshold != 2 {
		t.Errorf("defaults %+v", cm)
	}
	o = mustParse(t, false, "--cluster-weight", "abc=2", "def=0.5", "--cluster", "rebalance", "h:1",
		"--cluster-use-empty-masters", "--cluster-simulate", "--cluster-threshold", "1.5")
	cm = o.ClusterManager
	if !slices.Equal(cm.Weights, []string{"abc=2", "def=0.5"}) || !cm.UseEmptyMasters || !cm.Simulate || cm.Threshold != 1.5 {
		t.Errorf("%+v", cm)
	}
	o = mustParse(t, false, "--cluster", "reshard", "h", "1", "--cluster-from", "a,b", "--cluster-to", "c",
		"--cluster-slots", "10", "--cluster-pipeline", "5", "--cluster-timeout", "1000", "--cluster-replace")
	cm = o.ClusterManager
	if cm.From != "a,b" || cm.To != "c" || cm.Slots != 10 || cm.Pipeline != 5 || cm.Timeout != 1000 || !cm.Replace || len(cm.Args) != 2 {
		t.Errorf("%+v", cm)
	}
	o = mustParse(t, false, "--cluster", "call", "h:1", "config", "get", "maxmemory", "--cluster-only-masters")
	if cm = o.ClusterManager; !slices.Equal(cm.Args, []string{"h:1", "config", "get", "maxmemory"}) || !cm.OnlyMasters {
		t.Errorf("%+v", cm)
	}
}

func TestClusterManagerHelp(t *testing.T) {
	r := runCLIEnv(t, Env{}, "--cluster", "help")
	if r.status != 1 {
		t.Errorf("status %d", r.status)
	}
	head := "Cluster Manager Commands:\n" +
		"  create         host1:port1 ... hostN:portN\n" +
		"                 --cluster-replicas <arg>\n" +
		"  check          <host:port> or <host> <port> - separated by either colon or space\n" +
		"                 --cluster-search-multiple-owners\n" +
		"  info           <host:port> or <host> <port> - separated by either colon or space\n"
	if !strings.HasPrefix(r.stdout, head) {
		t.Errorf("help:\n%s", r.stdout)
	}
	for _, s := range []string{
		"  set-timeout    host:port milliseconds\n",
		"  help           \n",
		"\nCluster Manager Options:\n  --cluster-yes  Automatic yes to cluster commands prompts\n\n",
	} {
		if !strings.Contains(r.stdout, s) {
			t.Errorf("help lacks %q", s)
		}
	}
}

func TestClusterManagerArguments(t *testing.T) {
	tests := []struct {
		args   []string
		stderr string
	}{
		{[]string{"--cluster", "nosuch"}, "Unknown --cluster subcommand\n"},
		{[]string{"--cluster", "create", "h:1"}, "[ERR] Wrong number of arguments for specified --cluster sub command\n"},
		{[]string{"--cluster", "del-node", "h:1"}, "[ERR] Wrong number of arguments for specified --cluster sub command\n"},
		{[]string{"--cluster", "check", "nocolon"}, invalidHostArg},
		{[]string{"--cluster", "set-timeout", "h:1", "50"}, "Setting a node timeout of less than 100 milliseconds is a bad idea.\n"},
	}
	for _, tt := range tests {
		r := runCLIEnv(t, Env{}, tt.args...)
		if r.status != 1 || r.stderr != tt.stderr {
			t.Errorf("%q: %+v", tt.args, r)
		}
	}
	r := runCLIEnv(t, Env{}, "--cluster", "import", "h:1", "--cluster-from", "x:2", "--cluster-copy")
	if r.status != 1 || !strings.Contains(r.stderr, "--cluster import is not supported by distcache-cli") {
		t.Errorf("import: %+v", r)
	}
}
