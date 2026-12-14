// Scenario tests of --cluster against a fake cluster: small RESP servers
// (fakeNode, from cluster_test.go) sharing one in-memory cluster state that
// answers the CLUSTER subcommands, INFO, DBSIZE, MIGRATE, MULTI/EXEC and
// FUNCTION the way DistCache does, closely enough for the manager's logic.
// Each test drives Main and checks the output lines and the commands the
// nodes received.

package cli

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCluster is the shared state of a set of fake nodes.
type fakeCluster struct {
	mu    sync.Mutex
	nodes []*fakeCNode
}

// fakeKey is a key's slot and value.
type fakeKey struct {
	slot  int
	value string
}

// fakeCNode is one fake cluster node.
type fakeCNode struct {
	*fakeNode
	fc   *fakeCluster
	id   string
	port int
	// clusterOff makes INFO report cluster_enabled:0.
	clusterOff bool
	// joined nodes see each other in CLUSTER NODES.
	joined    bool
	slots     [clusterSlots]bool
	replicaOf string
	migrating map[int]string
	importing map[int]string
	keys      map[string]fakeKey
	// nodesOverride replaces the CLUSTER NODES reply when set.
	nodesOverride string
	// inMulti and queued implement MULTI/EXEC; commands run when queued.
	inMulti bool
	queued  []string
}

// startFakeCluster starts n empty, unjoined fake cluster nodes.
func startFakeCluster(t *testing.T, n int) *fakeCluster {
	t.Helper()
	old := cmSleep
	cmSleep = func(time.Duration) {}
	t.Cleanup(func() { cmSleep = old })
	fc := &fakeCluster{}
	for i := range n {
		cn := &fakeCNode{
			fc:        fc,
			id:        strings.Repeat(strconv.FormatInt(int64(10+i), 36), 40)[:40],
			migrating: map[int]string{},
			importing: map[int]string{},
			keys:      map[string]fakeKey{},
		}
		cn.fakeNode = startFakeNode(t, func(_ *fakeNode, args []string, _ bool) string {
			fc.mu.Lock()
			defer fc.mu.Unlock()
			return cn.handle(args)
		})
		_, p, _ := strings.Cut(cn.addr(), ":")
		cn.port, _ = strconv.Atoi(p)
		fc.nodes = append(fc.nodes, cn)
	}
	return fc
}

// build turns the first masters*(1+replicas) nodes into a joined cluster:
// masters with redis-cli's slot ranges, then the replicas of each master
// in turn.
func (fc *fakeCluster) build(masters, replicas int) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	for i, r := range allocateSlots(masters) {
		for s := r[0]; s <= r[1]; s++ {
			fc.nodes[i].slots[s] = true
		}
		fc.nodes[i].joined = true
	}
	for i := range masters * replicas {
		r := fc.nodes[masters+i]
		r.joined = true
		r.replicaOf = fc.nodes[i%masters].id
	}
}

// setKey stores key in slot on node i.
func (fc *fakeCluster) setKey(i int, key string, slot int, value string) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.nodes[i].keys[key] = fakeKey{slot, value}
}

// with runs f under the cluster lock, to change or read the state.
func (fc *fakeCluster) with(f func()) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	f()
}

// addrs returns the addresses of the first n nodes.
func (fc *fakeCluster) addrs(n int) []string {
	out := make([]string, n)
	for i := range n {
		out[i] = fc.nodes[i].addr()
	}
	return out
}

// byID and byPort find a node.
func (fc *fakeCluster) byID(id string) *fakeCNode {
	for _, n := range fc.nodes {
		if n.id == id {
			return n
		}
	}
	return nil
}

func (fc *fakeCluster) byPort(port int) *fakeCNode {
	for _, n := range fc.nodes {
		if n.port == port {
			return n
		}
	}
	return nil
}

// simple, errReply, integer and bulkReply encode RESP replies.
func simple(s string) string   { return "+" + s + "\r\n" }
func errReply(s string) string { return "-" + s + "\r\n" }
func integer(n int) string     { return ":" + strconv.Itoa(n) + "\r\n" }
func bulkReply(s string) string {
	return "$" + strconv.Itoa(len(s)) + "\r\n" + s + "\r\n"
}

// arrayReply encodes already-encoded elements as an array.
func arrayReply(elems []string) string {
	return "*" + strconv.Itoa(len(elems)) + "\r\n" + strings.Join(elems, "")
}

// handle answers one command; the cluster lock is held.
func (n *fakeCNode) handle(args []string) string {
	name := strings.ToUpper(args[0])
	if n.inMulti && name != "EXEC" && name != "DISCARD" {
		n.queued = append(n.queued, n.exec(name, args))
		return simple("QUEUED")
	}
	switch name {
	case "MULTI":
		n.inMulti, n.queued = true, nil
		return simple("OK")
	case "EXEC":
		n.inMulti = false
		return arrayReply(n.queued)
	case "DISCARD":
		n.inMulti = false
		return simple("OK")
	}
	return n.exec(name, args)
}

// exec runs one command.
func (n *fakeCNode) exec(name string, args []string) string {
	fc := n.fc
	switch name {
	case "AUTH", "CONFIG":
		return simple("OK")
	case "INFO":
		enabled := "1"
		if n.clusterOff {
			enabled = "0"
		}
		text := "# Cluster\r\ncluster_enabled:" + enabled + "\r\n\r\n# Keyspace\r\n"
		if len(n.keys) > 0 {
			text += fmt.Sprintf("db0:keys=%d,expires=0,avg_ttl=0\r\n", len(n.keys))
		}
		return bulkReply(text)
	case "DBSIZE":
		return integer(len(n.keys))
	case "DEBUG":
		return errReply("ERR unknown subcommand '" + args[1] + "'. Try DEBUG HELP.")
	case "FUNCTION":
		switch strings.ToUpper(args[1]) {
		case "DUMP":
			return bulkReply("function-dump")
		case "LIST":
			return arrayReply(nil)
		}
		return simple("OK")
	case "MIGRATE":
		return n.migrate(args)
	case "CLUSTER":
	default:
		return errReply("ERR unknown command '" + args[0] + "'")
	}

	sub := strings.ToUpper(args[1])
	slotArg := func(i int) int { s, _ := strconv.Atoi(args[i]); return s }
	switch sub {
	case "INFO":
		known := 1
		if n.joined {
			known = 0
			for _, x := range fc.nodes {
				if x.joined {
					known++
				}
			}
		}
		return bulkReply(fmt.Sprintf("cluster_state:ok\r\ncluster_known_nodes:%d\r\n", known))
	case "NODES":
		return bulkReply(fc.nodesText(n))
	case "MEET":
		port, _ := strconv.Atoi(args[3])
		other := fc.byPort(port)
		if other == nil {
			return errReply("ERR Invalid node address specified: " + args[2] + ":" + args[3])
		}
		n.joined, other.joined = true, true
		return simple("OK")
	case "ADDSLOTSRANGE":
		for i := 2; i+1 < len(args); i += 2 {
			for s := slotArg(i); s <= slotArg(i+1); s++ {
				n.slots[s] = true
			}
		}
		return simple("OK")
	case "ADDSLOTS":
		for i := 2; i < len(args); i++ {
			n.slots[slotArg(i)] = true
		}
		return simple("OK")
	case "DELSLOTS":
		s := slotArg(2)
		if !n.slots[s] {
			return errReply(fmt.Sprintf("ERR Slot %d is already unassigned", s))
		}
		n.slots[s] = false
		return simple("OK")
	case "REPLICATE":
		if !n.joined || fc.byID(args[2]) == nil {
			return errReply("ERR Unknown node " + args[2])
		}
		n.replicaOf = args[2]
		return simple("OK")
	case "SETSLOT":
		s := slotArg(2)
		switch strings.ToUpper(args[3]) {
		case "IMPORTING":
			n.importing[s] = args[4]
		case "MIGRATING":
			n.migrating[s] = args[4]
		case "STABLE":
			delete(n.importing, s)
			delete(n.migrating, s)
		case "NODE":
			if n.replicaOf != "" {
				return errReply("ERR Please use SETSLOT only with masters.")
			}
			owner := fc.byID(args[4])
			if owner == nil {
				return errReply("ERR Unknown node " + args[4])
			}
			for _, x := range fc.nodes {
				x.slots[s] = false
			}
			owner.slots[s] = true
			delete(n.importing, s)
			delete(n.migrating, s)
		}
		return simple("OK")
	case "GETKEYSINSLOT":
		s, count := slotArg(2), slotArg(3)
		var keys []string
		for k, v := range n.keys {
			if v.slot == s {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		var elems []string
		for _, k := range keys[:min(count, len(keys))] {
			elems = append(elems, bulkReply(k))
		}
		return arrayReply(elems)
	case "COUNTKEYSINSLOT":
		s, count := slotArg(2), 0
		for _, v := range n.keys {
			if v.slot == s {
				count++
			}
		}
		return integer(count)
	case "SLOTS":
		var ranges []string
		for _, x := range fc.nodes {
			for s := 0; s < clusterSlots; s++ {
				if !x.slots[s] {
					continue
				}
				e := s
				for e+1 < clusterSlots && x.slots[e+1] {
					e++
				}
				ranges = append(ranges, arrayReply([]string{integer(s), integer(e),
					arrayReply([]string{bulkReply("127.0.0.1"), integer(x.port), bulkReply(x.id)})}))
				s = e
			}
		}
		return arrayReply(ranges)
	case "BUMPEPOCH":
		return simple("BUMPED 2")
	case "SET-CONFIG-EPOCH", "FORGET", "RESET":
		return simple("OK")
	}
	return errReply("ERR unknown subcommand '" + args[1] + "'. Try CLUSTER HELP.")
}

// migrate is MIGRATE host port "" 0 timeout [REPLACE] [AUTH pw | AUTH2 user
// pw] KEYS key...
func (n *fakeCNode) migrate(args []string) string {
	port, _ := strconv.Atoi(args[2])
	target := n.fc.byPort(port)
	if target == nil {
		return errReply("IOERR error or timeout connecting to the client")
	}
	replace := false
	i := 6
	for ; i < len(args) && !strings.EqualFold(args[i], "KEYS"); i++ {
		if strings.EqualFold(args[i], "REPLACE") {
			replace = true
		}
	}
	keys := args[i+1:]
	for _, k := range keys {
		if _, exists := target.keys[k]; exists && !replace {
			return errReply("BUSYKEY Target key name already exists.")
		}
	}
	for _, k := range keys {
		if v, ok := n.keys[k]; ok {
			target.keys[k] = v
			delete(n.keys, k)
		}
	}
	return simple("OK")
}

// nodesText renders CLUSTER NODES as node self sees the cluster: every
// joined node if it has joined, itself alone otherwise.
func (fc *fakeCluster) nodesText(self *fakeCNode) string {
	if self.nodesOverride != "" {
		return self.nodesOverride
	}
	var b strings.Builder
	for _, x := range fc.nodes {
		if x != self && !(self.joined && x.joined) {
			continue
		}
		flags, master := "master", "-"
		if x.replicaOf != "" {
			flags, master = "slave", x.replicaOf
		}
		if x == self {
			flags = "myself," + flags
		}
		fmt.Fprintf(&b, "%s 127.0.0.1:%d@%d %s %s 0 0 1 connected", x.id, x.port, x.port+clusterPortIncr, flags, master)
		for s := 0; s < clusterSlots; s++ {
			if !x.slots[s] {
				continue
			}
			e := s
			for e+1 < clusterSlots && x.slots[e+1] {
				e++
			}
			if e == s {
				fmt.Fprintf(&b, " %d", s)
			} else {
				fmt.Fprintf(&b, " %d-%d", s, e)
			}
			s = e
		}
		if x == self {
			for _, s := range sortedKeys(boolKeys(x.migrating)) {
				fmt.Fprintf(&b, " [%d->-%s]", s, x.migrating[s])
			}
			for _, s := range sortedKeys(boolKeys(x.importing)) {
				fmt.Fprintf(&b, " [%d-<-%s]", s, x.importing[s])
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}

// boolKeys returns the key set of m.
func boolKeys(m map[int]string) map[int]bool {
	out := make(map[int]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

// runCM runs distcache-cli with args and stdin.
func runCM(t *testing.T, stdin string, args ...string) result {
	t.Helper()
	return runCLIEnv(t, Env{Stdin: strings.NewReader(stdin)}, args...)
}

// wantInOrder fails unless every line appears in out, in this order.
func wantInOrder(t *testing.T, out string, lines ...string) {
	t.Helper()
	rest := out
	for _, l := range lines {
		i := strings.Index(rest, l)
		if i < 0 {
			t.Errorf("missing (or out of order) %q in:\n%s", l, out)
			return
		}
		rest = rest[i+len(l):]
	}
}

// sawCommand reports whether node n received cmd.
func sawCommand(n *fakeCNode, cmd string) bool {
	return slices.Contains(n.commands(), cmd)
}

// commandsWithPrefix returns the commands n received that start with p.
func commandsWithPrefix(n *fakeCNode, p string) []string {
	var out []string
	for _, c := range n.commands() {
		if strings.HasPrefix(c, p) {
			out = append(out, c)
		}
	}
	return out
}

func TestClusterCreate(t *testing.T) {
	fc := startFakeCluster(t, 6)
	addrs := fc.addrs(6)
	r := runCM(t, "", append(append([]string{"--cluster", "create"}, addrs...), "--cluster-replicas", "1", "--cluster-yes")...)
	if r.status != 0 {
		t.Fatalf("status %d\nstdout:\n%s\nstderr:\n%s", r.status, r.stdout, r.stderr)
	}
	n := fc.nodes
	wantInOrder(t, r.stdout,
		">>> Performing hash slots allocation on 6 nodes...\n",
		"Master[0] -> Slots 0 - 5460\n",
		"Master[1] -> Slots 5461 - 10922\n",
		"Master[2] -> Slots 10923 - 16383\n",
		"Adding replica "+addrs[4]+" to "+addrs[0]+"\n",
		"Adding replica "+addrs[5]+" to "+addrs[1]+"\n",
		"Adding replica "+addrs[3]+" to "+addrs[2]+"\n",
		">>> Trying to optimize slaves allocation for anti-affinity\n",
		"[WARNING] Some slaves are in the same host as their master\n",
		"M: "+n[0].id+" "+addrs[0]+"\n   slots:[0-5460] (5461 slots) master\n",
		"S: "+n[3].id+" "+addrs[3]+"\n   replicates ",
		">>> Nodes configuration updated\n",
		">>> Assign a different config epoch to each node\n",
		">>> Sending CLUSTER MEET messages to join the cluster\n",
		"Waiting for the cluster to join\n",
		">>> Performing Cluster Check (using node "+addrs[0]+")\n",
		"M: "+n[0].id+" "+addrs[0]+"\n   slots:[0-5460] (5461 slots) master\n   1 additional replica(s)\n",
		"   slots: (0 slots) slave\n   replicates ",
		"[OK] All nodes agree about slots configuration.\n",
		">>> Check for open slots...\n",
		">>> Check slots coverage...\n",
		"[OK] All 16384 slots covered.\n",
	)
	if strings.Contains(r.stdout, "Can I set") {
		t.Error("--cluster-yes still prompted")
	}
	fc.with(func() {
		masters := map[string]int{}
		for i, x := range n {
			if !x.joined {
				t.Errorf("node %d did not join", i)
			}
			if i < 3 && x.replicaOf != "" || i >= 3 && x.replicaOf == "" {
				t.Errorf("node %d replicates %q", i, x.replicaOf)
			}
			masters[x.replicaOf]++
		}
		for i := range 3 {
			if masters[n[i].id] != 1 {
				t.Errorf("master %d has %d replicas", i, masters[n[i].id])
			}
		}
	})
	if !sawCommand(n[0], "CLUSTER ADDSLOTSRANGE 0 5460") || !sawCommand(n[2], "CLUSTER ADDSLOTSRANGE 10923 16383") {
		t.Errorf("node 0 saw %q", n[0].commands())
	}
	for i := 1; i < 6; i++ {
		if !sawCommand(n[i], fmt.Sprintf("CLUSTER MEET 127.0.0.1 %d", n[0].port)) {
			t.Errorf("node %d: no MEET in %q", i, n[i].commands())
		}
		if !sawCommand(n[i], fmt.Sprintf("CLUSTER SET-CONFIG-EPOCH %d", i+1)) {
			t.Errorf("node %d: no epoch", i)
		}
	}
	// The replicas could not follow before the join, and did after it.
	if got := commandsWithPrefix(n[3], "CLUSTER REPLICATE "); len(got) != 2 {
		t.Errorf("node 3 REPLICATE calls %q", got)
	}
}

func TestClusterCreatePrompt(t *testing.T) {
	fc := startFakeCluster(t, 3)
	args := append([]string{"--cluster", "create"}, fc.addrs(3)...)
	r := runCM(t, "no\n", args...)
	if r.status != 0 || !strings.Contains(r.stdout, "Can I set the above configuration? (type 'yes' to accept): ") {
		t.Errorf("declined: %+v", r)
	}
	if len(commandsWithPrefix(fc.nodes[0], "CLUSTER ADDSLOTSRANGE")) != 0 {
		t.Error("slots assigned after no")
	}
	r = runCM(t, "yes\n", args...)
	if r.status != 0 || !strings.Contains(r.stdout, "[OK] All 16384 slots covered.") {
		t.Errorf("accepted: %+v", r)
	}
}

func TestClusterCreateRefusals(t *testing.T) {
	fc := startFakeCluster(t, 3)
	addrs := fc.addrs(3)

	r := runCM(t, "", append([]string{"--cluster", "create", "--cluster-replicas", "1"}, addrs...)...)
	// Options before the addresses end the argument list: create has none.
	if r.status != 1 || !strings.Contains(r.stderr, "Wrong number of arguments") {
		t.Errorf("options first: %+v", r)
	}
	r = runCM(t, "", append(append([]string{"--cluster", "create"}, addrs...), "--cluster-replicas", "1")...)
	want := "*** ERROR: Invalid configuration for cluster creation.\n" +
		"*** DistCache Cluster requires at least 3 master nodes.\n" +
		"*** This is not possible with 3 nodes and 1 replicas per node.\n" +
		"*** At least 6 nodes are required.\n"
	if r.status != 1 || r.stdout != want {
		t.Errorf("too few masters: %q", r.stdout)
	}

	fc.setKey(1, "k", 1, "v")
	r = runCM(t, "", append([]string{"--cluster", "create"}, addrs...)...)
	if r.status != 1 || r.stdout != "[ERR] Node "+addrs[1]+" is not empty. Either the node already knows other nodes (check with CLUSTER NODES) or contains some key in database 0.\n" {
		t.Errorf("not empty: %q", r.stdout)
	}

	fc.with(func() { fc.nodes[2].clusterOff = true })
	r = runCM(t, "", "--cluster", "create", addrs[2], addrs[0], addrs[0])
	if r.status != 1 || r.stdout != "[ERR] Node "+addrs[2]+" is not configured as a cluster node.\n" {
		t.Errorf("not a cluster node: %q", r.stdout)
	}

	r = runCM(t, "", "--cluster", "create", "nocolon", addrs[0], addrs[1])
	if r.status != 1 || r.stderr != "Invalid address format: nocolon\n" {
		t.Errorf("bad address: %+v", r)
	}
}

func TestClusterInfoAndCheck(t *testing.T) {
	fc := startFakeCluster(t, 6)
	fc.build(3, 1)
	fc.setKey(0, "a", 1, "1")
	fc.setKey(0, "b", 2, "2")
	fc.setKey(1, "c", 6000, "3")
	n, addrs := fc.nodes, fc.addrs(6)

	r := runCM(t, "", "--cluster", "info", addrs[0])
	want := addrs[0] + " (" + n[0].id[:8] + "...) -> 2 keys | 5461 slots | 1 slaves.\n" +
		addrs[1] + " (" + n[1].id[:8] + "...) -> 1 keys | 5462 slots | 1 slaves.\n" +
		addrs[2] + " (" + n[2].id[:8] + "...) -> 0 keys | 5461 slots | 1 slaves.\n" +
		"[OK] 3 keys in 3 masters.\n" +
		"0.00 keys per slot on average.\n"
	if r.status != 0 || r.stdout != want {
		t.Errorf("info:\n%s\nwant\n%s", r.stdout, want)
	}

	// Any node, given as "host port", works as the entry point.
	host, port, _ := strings.Cut(addrs[4], ":")
	r = runCM(t, "", "--cluster", "check", host, port)
	if r.status != 0 {
		t.Fatalf("check: %+v", r)
	}
	wantInOrder(t, r.stdout,
		"[OK] 3 keys in 3 masters.\n",
		">>> Performing Cluster Check (using node "+addrs[4]+")\n",
		"S: "+n[4].id+" "+addrs[4]+"\n   slots: (0 slots) slave\n   replicates "+n[1].id+"\n",
		"[OK] All nodes agree about slots configuration.\n",
		">>> Check for open slots...\n",
		">>> Check slots coverage...\n",
		"[OK] All 16384 slots covered.\n")
}

func TestClusterCheckProblems(t *testing.T) {
	fc := startFakeCluster(t, 6)
	fc.build(3, 1)
	n, addrs := fc.nodes, fc.addrs(6)

	// An open slot.
	fc.with(func() {
		n[0].migrating[5] = n[1].id
		n[1].importing[5] = n[0].id
	})
	r := runCM(t, "", "--cluster", "check", addrs[0])
	if r.status != 1 {
		t.Errorf("open slot: status %d", r.status)
	}
	wantInOrder(t, r.stdout,
		">>> Check for open slots...\n",
		"[WARNING] Node "+addrs[0]+" has slots in migrating state 5.\n",
		"[WARNING] Node "+addrs[1]+" has slots in importing state 5.\n",
		"[WARNING] The following slots are open: 5.\n",
		"[OK] All 16384 slots covered.\n")
	fc.with(func() {
		delete(n[0].migrating, 5)
		delete(n[1].importing, 5)
	})

	// An uncovered slot.
	fc.with(func() { n[0].slots[100] = false })
	r = runCM(t, "", "--cluster", "check", addrs[0])
	if r.status != 1 || !strings.Contains(r.stdout, "[ERR] Not all 16384 slots are covered by nodes.\n\n") {
		t.Errorf("uncovered: %+v", r)
	}
	fc.with(func() { n[0].slots[100] = true })

	// A node with another view.
	fc.with(func() {
		n[2].nodesOverride = n[2].id + " 127.0.0.1:" + strconv.Itoa(n[2].port) + "@1 myself,master - 0 0 1 connected 0-16383\n"
	})
	r = runCM(t, "", "--cluster", "check", addrs[0])
	if r.status != 1 || !strings.Contains(r.stdout, "[ERR] Nodes don't agree about configuration!\n") {
		t.Errorf("disagreement: %+v", r)
	}
	fc.with(func() { n[2].nodesOverride = "" })

	// Keys of a slot on a node that does not own it.
	fc.setKey(1, "stray", 7, "v")
	r = runCM(t, "", "--cluster", "check", addrs[0], "--cluster-search-multiple-owners")
	if r.status != 1 {
		t.Errorf("multiple owners: status %d", r.status)
	}
	wantInOrder(t, r.stdout, ">>> Check for multiple slot owners...\n",
		"[WARNING] Slot 7 has 2 owners:\n    "+addrs[0]+"\n    "+addrs[1]+"\n")
}

func TestClusterFixOpenSlot(t *testing.T) {
	fc := startFakeCluster(t, 6)
	fc.build(3, 1)
	n, addrs := fc.nodes, fc.addrs(6)
	fc.setKey(0, "k1", 5, "v1")
	fc.setKey(0, "k2", 5, "v2")
	fc.with(func() {
		n[0].migrating[5] = n[1].id
		n[1].importing[5] = n[0].id
	})
	r := runCM(t, "", "--cluster", "fix", addrs[0])
	if r.status != 0 {
		t.Fatalf("fix: %+v", r)
	}
	wantInOrder(t, r.stdout,
		"[WARNING] The following slots are open: 5.\n",
		">>> Fixing open slot 5\n",
		"Set as migrating in: "+addrs[0]+"\n",
		"Set as importing in: "+addrs[1]+"\n",
		">>> Case 1: Moving slot 5 from "+addrs[0]+" to "+addrs[1]+"\n",
		"Moving slot 5 from "+addrs[0]+" to "+addrs[1]+": ..\n",
		"[OK] All 16384 slots covered.\n")
	fc.with(func() {
		if n[0].slots[5] || !n[1].slots[5] || len(n[1].keys) != 2 || len(n[0].keys) != 0 {
			t.Errorf("slot 5 not moved: owner0 %v owner1 %v keys %d/%d", n[0].slots[5], n[1].slots[5], len(n[0].keys), len(n[1].keys))
		}
		if len(n[0].migrating)+len(n[1].importing) != 0 {
			t.Errorf("slot still open: %v %v", n[0].migrating, n[1].importing)
		}
	})
}

func TestClusterFixCoverage(t *testing.T) {
	fc := startFakeCluster(t, 3)
	fc.build(3, 0)
	n, addrs := fc.nodes, fc.addrs(3)
	fc.with(func() {
		n[0].slots[100] = false
		n[1].slots[6000] = false
	})
	fc.setKey(2, "k", 6000, "v")
	r := runCM(t, "yes\nyes\n", "--cluster", "fix", addrs[0])
	if r.status != 0 {
		t.Fatalf("fix: %+v", r)
	}
	wantInOrder(t, r.stdout,
		"[ERR] Not all 16384 slots are covered by nodes.\n",
		">>> Fixing slots coverage...\n",
		"The following uncovered slots have no keys across the cluster:\n[100]\n",
		"Fix these slots by covering with a random node? (type 'yes' to accept): ",
		">>> Covering slot 100 with ",
		"The following uncovered slots have keys in just one node:\n[6000]\n",
		"Fix these slots by covering with those nodes? (type 'yes' to accept): ",
		">>> Covering slot 6000 with "+addrs[2]+"\n")
	fc.with(func() {
		if !n[2].slots[6000] {
			t.Error("slot 6000 not given to the node with its key")
		}
		if !n[0].slots[100] && !n[1].slots[100] && !n[2].slots[100] {
			t.Error("slot 100 still uncovered")
		}
	})
	if len(commandsWithPrefix(n[2], "MULTI")) == 0 || !sawCommand(n[2], "CLUSTER ADDSLOTS 6000") || !sawCommand(n[2], "CLUSTER BUMPEPOCH") {
		t.Errorf("no transaction on node 2: %q", n[2].commands())
	}
}

func TestClusterReshard(t *testing.T) {
	fc := startFakeCluster(t, 6)
	fc.build(3, 1)
	n, addrs := fc.nodes, fc.addrs(6)
	fc.setKey(0, "a", 0, "1")
	fc.setKey(0, "b", 0, "2")
	fc.setKey(0, "c", 2, "3")
	r := runCM(t, "", "--cluster", "reshard", addrs[0], "--cluster-from", n[0].id, "--cluster-to", n[1].id,
		"--cluster-slots", "3", "--cluster-yes", "--cluster-pipeline", "1")
	if r.status != 0 {
		t.Fatalf("reshard: %+v", r)
	}
	wantInOrder(t, r.stdout,
		"[OK] All 16384 slots covered.\n",
		"\nReady to move 3 slots.\n",
		"  Source nodes:\n",
		"    M: "+n[0].id+" "+addrs[0]+"\n       slots:[0-5460] (5461 slots) master\n       1 additional replica(s)\n",
		"  Destination node:\n",
		"    M: "+n[1].id+" "+addrs[1]+"\n",
		"  Resharding plan:\n",
		"    Moving slot 0 from "+n[0].id+"\n",
		"    Moving slot 1 from "+n[0].id+"\n",
		"    Moving slot 2 from "+n[0].id+"\n",
		"Moving slot 0 from "+addrs[0]+" to "+addrs[1]+": ..\n",
		"Moving slot 1 from "+addrs[0]+" to "+addrs[1]+": \n",
		"Moving slot 2 from "+addrs[0]+" to "+addrs[1]+": .\n")
	fc.with(func() {
		for s := range 3 {
			if n[0].slots[s] || !n[1].slots[s] {
				t.Errorf("slot %d not moved", s)
			}
		}
		if len(n[1].keys) != 3 {
			t.Errorf("node 1 keys %v", n[1].keys)
		}
	})
	port1 := strconv.Itoa(n[1].port)
	// The SETSLOT states are sent in lower case, as redis-cli does.
	for _, want := range []string{
		"CLUSTER SETSLOT 0 migrating " + n[1].id,
		"CLUSTER GETKEYSINSLOT 0 1",
		"MIGRATE 127.0.0.1 " + port1 + "  0 60000 KEYS a",
		"MIGRATE 127.0.0.1 " + port1 + "  0 60000 KEYS b",
		"CLUSTER SETSLOT 0 node " + n[1].id,
	} {
		if !sawCommand(n[0], want) {
			t.Errorf("node 0 did not see %q", want)
		}
	}
	if !sawCommand(n[1], "CLUSTER SETSLOT 0 importing "+n[0].id) || !sawCommand(n[2], "CLUSTER SETSLOT 0 node "+n[1].id) {
		t.Errorf("node 1 or 2 missed a SETSLOT")
	}
}

func TestClusterReshardInteractive(t *testing.T) {
	fc := startFakeCluster(t, 3)
	fc.build(3, 0)
	n, addrs := fc.nodes, fc.addrs(3)
	stdin := "0\n2\n" + n[2].id + "\n" + "nosuch\n"
	r := runCM(t, stdin, "--cluster", "reshard", addrs[0])
	// An unknown source ends the command.
	if r.status != 1 || !strings.Contains(r.stdout, "*** The specified node (nosuch) is not known or not a master, please retry.\n") {
		t.Errorf("unknown source: %+v", r)
	}
	stdin = "2\n" + n[2].id + "\n" + n[2].id + "\nall\nyes\n"
	r = runCM(t, stdin, "--cluster", "reshard", addrs[0])
	if r.status != 0 {
		t.Fatalf("reshard: %+v", r)
	}
	wantInOrder(t, r.stdout,
		"How many slots do you want to move (from 1 to 16384)? ",
		"What is the receiving node ID? ",
		"Please enter all the source node IDs.\n",
		"  Type 'all' to use all the nodes as source nodes for the hash slots.\n",
		"  Type 'done' once you entered all the source nodes IDs.\n",
		"Source node #1: ",
		"*** It is not possible to use the target node as source node.\n",
		"Source node #1: ",
		"Ready to move 2 slots.\n",
		// Node 1 has the most slots (5462): its share, 1.0001, rounds up
		// to 2 and node 0's, 0.9999, down to 0.
		"    Moving slot 5461 from "+n[1].id+"\n",
		"    Moving slot 5462 from "+n[1].id+"\n",
		"Do you want to proceed with the proposed reshard plan (yes/no)? ",
		"Moving slot 5461 from "+addrs[1]+" to "+addrs[2]+": \n",
		"Moving slot 5462 from "+addrs[1]+" to "+addrs[2]+": \n")
}

func TestClusterReshardBusyKey(t *testing.T) {
	fc := startFakeCluster(t, 3)
	fc.build(3, 0)
	n, addrs := fc.nodes, fc.addrs(3)
	fc.setKey(0, "dup", 0, "source")
	fc.setKey(1, "dup", 0, "target")
	args := []string{"--cluster", "reshard", addrs[0], "--cluster-from", n[0].id, "--cluster-to", n[1].id, "--cluster-slots", "1", "--cluster-yes"}
	r := runCM(t, "", args...)
	// DistCache has no DEBUG DIGEST-VALUE, so the values cannot be compared.
	if r.status != 1 {
		t.Errorf("busy key: status %d", r.status)
	}
	wantInOrder(t, r.stdout,
		"\n*** Target key exists\n",
		"*** Checking key values on both nodes...\n",
		"Node "+addrs[0]+" replied with error:\nERR unknown subcommand 'DIGEST-VALUE'. Try DEBUG HELP.\n",
		"*** Value check failed!\n")

	fc.with(func() {
		n[0].migrating, n[1].importing = map[int]string{}, map[int]string{}
	})
	r = runCM(t, "", append(args, "--cluster-replace")...)
	if r.status != 0 {
		t.Fatalf("replace: %+v", r)
	}
	wantInOrder(t, r.stdout, "\n*** Target key exists\n", "*** Replacing target keys...\n")
	if !sawCommand(n[0], "MIGRATE 127.0.0.1 "+strconv.Itoa(n[1].port)+"  0 60000 REPLACE KEYS dup") {
		t.Errorf("no MIGRATE REPLACE in %q", n[0].commands())
	}
	fc.with(func() {
		if n[1].keys["dup"].value != "source" {
			t.Errorf("target value %q", n[1].keys["dup"].value)
		}
	})
}

func TestClusterReshardAuth(t *testing.T) {
	fc := startFakeCluster(t, 3)
	fc.build(3, 0)
	n, addrs := fc.nodes, fc.addrs(3)
	fc.setKey(0, "k", 0, "v")
	r := runCM(t, "", "--user", "bob", "-a", "s3cret", "--cluster", "reshard", addrs[0], "--cluster-from", n[0].id,
		"--cluster-to", n[1].id, "--cluster-slots", "1", "--cluster-yes")
	if r.status != 0 || !strings.Contains(r.stderr, authWarning) {
		t.Fatalf("reshard: %+v", r)
	}
	for _, x := range n {
		if got := x.commands(); len(got) == 0 || got[0] != "AUTH bob s3cret" {
			t.Errorf("node %s first saw %q", x.addr(), got)
		}
	}
	if !sawCommand(n[0], "MIGRATE 127.0.0.1 "+strconv.Itoa(n[1].port)+"  0 60000 AUTH2 bob s3cret KEYS k") {
		t.Errorf("MIGRATE without AUTH2: %q", n[0].commands())
	}
}

func TestClusterRebalance(t *testing.T) {
	fc := startFakeCluster(t, 3)
	fc.build(3, 0)
	n, addrs := fc.nodes, fc.addrs(3)

	r := runCM(t, "", "--cluster", "rebalance", addrs[0])
	if r.status != 0 || !strings.Contains(r.stdout, "*** No rebalancing needed! All nodes are within the 2.00% threshold.\n") {
		t.Errorf("balanced: %+v", r)
	}

	// Everything on node 0: a simulation moves nothing.
	fc.with(func() {
		for s := range clusterSlots {
			n[0].slots[s], n[1].slots[s], n[2].slots[s] = true, false, false
		}
	})
	r = runCM(t, "", "--cluster", "rebalance", addrs[0], "--cluster-use-empty-masters", "--cluster-simulate")
	if r.status != 0 {
		t.Fatalf("simulate: %+v", r)
	}
	wantInOrder(t, r.stdout,
		">>> Performing Cluster Check (using node "+addrs[0]+")\n",
		">>> Rebalancing across 3 nodes. Total weight = 3.00\n",
		"Moving 5462 slots from "+addrs[0]+" to "+addrs[1]+"\n"+strings.Repeat("#", 5462)+"\n",
		"Moving 5461 slots from "+addrs[0]+" to "+addrs[2]+"\n"+strings.Repeat("#", 5461)+"\n")
	if strings.Contains(r.stdout, "M: ") {
		t.Error("rebalance's check listed the nodes")
	}
	if len(commandsWithPrefix(n[0], "CLUSTER SETSLOT")) != 0 {
		t.Error("simulation moved slots")
	}
	// Without --cluster-use-empty-masters the empty masters are left out.
	r = runCM(t, "", "--cluster", "rebalance", addrs[0])
	if r.status != 0 || !strings.Contains(r.stdout, "*** No rebalancing needed!") {
		t.Errorf("empty masters left out: %+v", r)
	}

	// A small real move, under a tighter threshold.
	fc.with(func() {
		for s := range clusterSlots {
			n[0].slots[s], n[1].slots[s], n[2].slots[s] = s <= 5500, s > 5500 && s <= 10922, s > 10922
		}
	})
	r = runCM(t, "", "--cluster", "rebalance", addrs[0], "--cluster-threshold", "0.5")
	if r.status != 0 {
		t.Fatalf("rebalance: %+v", r)
	}
	wantInOrder(t, r.stdout, "Moving 40 slots from "+addrs[0]+" to "+addrs[1]+"\n"+strings.Repeat("#", 40)+"\n")
	fc.with(func() {
		if n[0].slots[39] || !n[1].slots[39] || !n[0].slots[40] {
			t.Error("slots 0-39 not moved to node 1")
		}
	})

	r = runCM(t, "", "--cluster", "rebalance", addrs[0], "--cluster-weight", "zzzz=2")
	if r.status != 1 || !strings.Contains(r.stdout, "*** No such master node zzzz\n") {
		t.Errorf("bad weight: %+v", r)
	}
}

func TestClusterAddNode(t *testing.T) {
	fc := startFakeCluster(t, 6)
	fc.build(3, 0)
	n, addrs := fc.nodes, fc.addrs(6)

	r := runCM(t, "", "--cluster", "add-node", addrs[3], addrs[0])
	if r.status != 0 {
		t.Fatalf("add-node: %+v", r)
	}
	wantInOrder(t, r.stdout,
		">>> Adding node "+addrs[3]+" to cluster "+addrs[0]+"\n",
		"[OK] All 16384 slots covered.\n",
		">>> Getting functions from cluster\n",
		">>> Send FUNCTION LIST to "+addrs[3]+" to verify there is no functions in it\n",
		">>> Send FUNCTION RESTORE to "+addrs[3]+"\n",
		">>> Send CLUSTER MEET to node "+addrs[3]+" to make it join the cluster.\n",
		"[OK] New node added correctly.\n")
	if !sawCommand(n[3], "FUNCTION RESTORE function-dump") || !sawCommand(n[3], "CLUSTER MEET 127.0.0.1 "+strconv.Itoa(n[0].port)) {
		t.Errorf("node 3 saw %q", n[3].commands())
	}

	r = runCM(t, "", "--cluster", "add-node", addrs[4], addrs[0], "--cluster-slave")
	if r.status != 0 {
		t.Fatalf("add-node --cluster-slave: %+v", r)
	}
	wantInOrder(t, r.stdout,
		"Automatically selected master "+addrs[0]+"\n",
		">>> Send CLUSTER MEET to node "+addrs[4]+" to make it join the cluster.\n",
		"Waiting for the cluster to join\n",
		">>> Configure node as replica of "+addrs[0]+".\n",
		"[OK] New node added correctly.\n")
	if strings.Contains(r.stdout, "Getting functions") || !sawCommand(n[4], "CLUSTER REPLICATE "+n[0].id) {
		t.Errorf("replica: %q", n[4].commands())
	}

	r = runCM(t, "", "--cluster", "add-node", addrs[5], addrs[0], "--cluster-slave", "--cluster-master-id", n[1].id)
	if r.status != 0 || !sawCommand(n[5], "CLUSTER REPLICATE "+n[1].id) {
		t.Errorf("master id: %+v", r)
	}

	r = runCM(t, "", "--cluster", "add-node", addrs[5], addrs[0], "--cluster-slave", "--cluster-master-id", "nosuch")
	if r.status != 1 || !strings.Contains(r.stdout, "[ERR] No such master ID nosuch\n") {
		t.Errorf("unknown master: %+v", r)
	}
	// The node is part of the cluster now, so it is not empty.
	r = runCM(t, "", "--cluster", "add-node", addrs[5], addrs[0])
	if r.status != 1 || !strings.Contains(r.stdout, "[ERR] Node "+addrs[5]+" is not empty.") {
		t.Errorf("joined node: %+v", r)
	}
}

func TestClusterDelNode(t *testing.T) {
	fc := startFakeCluster(t, 8)
	fc.build(3, 1)
	n, addrs := fc.nodes, fc.addrs(8)
	fc.with(func() {
		n[6].joined, n[7].joined = true, true
		n[7].replicaOf = n[6].id
	})

	r := runCM(t, "", "--cluster", "del-node", addrs[0], n[1].id)
	if r.status != 1 || !strings.Contains(r.stdout, "[ERR] Node "+addrs[1]+" is not empty! Reshard data away and try again.\n") {
		t.Errorf("not empty: %+v", r)
	}
	r = runCM(t, "", "--cluster", "del-node", addrs[0], "nosuch")
	if r.status != 1 || !strings.Contains(r.stdout, "[ERR] No such node ID nosuch\n") {
		t.Errorf("unknown: %+v", r)
	}

	r = runCM(t, "", "--cluster", "del-node", addrs[0], n[6].id)
	if r.status != 0 {
		t.Fatalf("del-node: %+v", r)
	}
	wantInOrder(t, r.stdout,
		">>> Removing node "+n[6].id+" from cluster "+addrs[0]+"\n",
		">>> Sending CLUSTER FORGET messages to the cluster...\n",
		">>> "+addrs[7]+" as replica of "+addrs[0]+"\n",
		">>> Sending CLUSTER RESET SOFT to the deleted node.\n")
	for i, x := range n {
		if i == 6 {
			if !sawCommand(x, "CLUSTER RESET SOFT") || sawCommand(x, "CLUSTER FORGET "+n[6].id) {
				t.Errorf("deleted node saw %q", x.commands())
			}
			continue
		}
		if !sawCommand(x, "CLUSTER FORGET "+n[6].id) {
			t.Errorf("node %d did not forget", i)
		}
	}
	if !sawCommand(n[7], "CLUSTER REPLICATE "+n[0].id) {
		t.Errorf("orphan replica saw %q", n[7].commands())
	}
}

func TestClusterCall(t *testing.T) {
	fc := startFakeCluster(t, 6)
	fc.build(3, 1)
	addrs := fc.addrs(6)
	fc.setKey(1, "k", 6000, "v")
	r := runCM(t, "", "--cluster", "call", addrs[0], "DBSIZE")
	want := ">>> Calling DBSIZE\n" +
		addrs[0] + ": 0\n" + addrs[1] + ": 1\n" + addrs[2] + ": 0\n" +
		addrs[3] + ": 0\n" + addrs[4] + ": 0\n" + addrs[5] + ": 0\n"
	if r.status != 0 || r.stdout != want {
		t.Errorf("call:\n%s\nwant\n%s", r.stdout, want)
	}
	r = runCM(t, "", "--cluster", "call", addrs[0], "cluster", "getkeysinslot", "6000", "10", "--cluster-only-masters")
	want = ">>> Calling cluster getkeysinslot 6000 10\n" + addrs[0] + ": \n" + addrs[1] + ": k\n" + addrs[2] + ": \n"
	if r.status != 0 || r.stdout != want {
		t.Errorf("only masters:\n%s", r.stdout)
	}
	r = runCM(t, "", "--cluster", "call", addrs[0], "NOSUCH", "--cluster-only-replicas")
	want = ">>> Calling NOSUCH\n" +
		addrs[3] + ": ERR unknown command 'NOSUCH'\n\n" +
		addrs[4] + ": ERR unknown command 'NOSUCH'\n\n" +
		addrs[5] + ": ERR unknown command 'NOSUCH'\n\n"
	if r.status != 0 || r.stdout != want {
		t.Errorf("only replicas:\n%q", r.stdout)
	}
}

func TestClusterSetTimeout(t *testing.T) {
	fc := startFakeCluster(t, 3)
	fc.build(3, 0)
	addrs := fc.addrs(3)
	r := runCM(t, "", "--cluster", "set-timeout", addrs[0], "5000")
	want := ">>> Reconfiguring node timeout in every cluster node...\n" +
		"*** New timeout set for " + addrs[0] + "\n" +
		"*** New timeout set for " + addrs[1] + "\n" +
		"*** New timeout set for " + addrs[2] + "\n" +
		">>> New node timeout set. 3 OK, 0 ERR.\n"
	if r.status != 0 || r.stdout != want {
		t.Errorf("set-timeout:\n%s", r.stdout)
	}
	if !sawCommand(fc.nodes[1], "CONFIG SET cluster-node-timeout 5000") || !sawCommand(fc.nodes[1], "CONFIG REWRITE") {
		t.Errorf("node 1 saw %q", fc.nodes[1].commands())
	}
}

func TestClusterManagerUnreachable(t *testing.T) {
	fc := startFakeCluster(t, 1)
	addr := fc.nodes[0].addr()
	_ = fc.nodes[0].ln.Close() // nothing listens there now
	r := runCM(t, "", "--cluster", "check", addr)
	if r.status != 1 || !strings.HasPrefix(r.stderr, "Could not connect to DistCache at "+addr+": ") {
		t.Errorf("unreachable: %+v", r)
	}
}
