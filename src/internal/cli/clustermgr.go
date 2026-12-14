// The cluster manager (--cluster): redis-cli 8.4's tool for creating,
// checking, fixing and resharding a Redis Cluster, rebuilt on DistCache's
// CLUSTER commands. This file holds the subcommand table, the help, the
// node model loaded from CLUSTER NODES and the helpers every subcommand
// shares; the subcommands live in clustermgr_*.go. The messages are
// redis-cli's, word for word, so that scripts written against redis-cli
// --cluster keep working.

package cli

import (
	"bufio"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// clusterSlots is the number of hash slots of a cluster.
const clusterSlots = 16384

// clusterPortIncr is the default distance from a node's client port to its
// bus port.
const clusterPortIncr = 10000

// clusterJoinCheckAfter is how many seconds the join wait lasts before it
// starts reporting links that look broken.
const clusterJoinCheckAfter = 20

// invalidHostArg is printed when a subcommand's address argument is bad.
const invalidHostArg = "[ERR] Invalid arguments: you need to pass either a valid address (ie. 120.0.0.1:7000) or space separated IP and port (ie. 120.0.0.1 7000)\n"

// cmSleep waits between polls of the cluster state. Tests replace it to
// avoid the one-second waits redis-cli makes.
var cmSleep = time.Sleep

// cmCommand is one cluster manager subcommand, as in redis-cli's
// clusterManagerCommands table.
type cmCommand struct {
	name string
	run  func(m *clusterManager, args []string) bool
	// arity is the exact argument count, or minus the minimum.
	arity int
	// args and options are shown by --cluster help; options is a
	// comma-separated list of --cluster-* names.
	args    string
	options string
}

// hostPortArgs describes the address argument of most subcommands.
const hostPortArgs = "<host:port> or <host> <port> - separated by either colon or space"

// cmCommands is the subcommand table, in redis-cli's order. import and
// backup are left out: distcache-cli does not implement them.
var cmCommands = []cmCommand{
	{"create", (*clusterManager).create, -2, "host1:port1 ... hostN:portN", "replicas <arg>"},
	{"check", (*clusterManager).check, -1, hostPortArgs, "search-multiple-owners"},
	{"info", (*clusterManager).info, -1, hostPortArgs, ""},
	{"fix", (*clusterManager).fixCommand, -1, hostPortArgs, "search-multiple-owners,fix-with-unreachable-masters"},
	{"reshard", (*clusterManager).reshard, -1, hostPortArgs, "from <arg>,to <arg>,slots <arg>,yes,timeout <arg>,pipeline <arg>,replace"},
	{"rebalance", (*clusterManager).rebalance, -1, hostPortArgs, "weight <node1=w1...nodeN=wN>,use-empty-masters,timeout <arg>,simulate,pipeline <arg>,threshold <arg>,replace"},
	{"add-node", (*clusterManager).addNode, 2, "new_host:new_port existing_host:existing_port", "slave,master-id <arg>"},
	{"del-node", (*clusterManager).delNode, 2, "host:port node_id", ""},
	{"call", (*clusterManager).call, -2, "host:port command arg arg .. arg", "only-masters,only-replicas"},
	{"set-timeout", (*clusterManager).setTimeout, 2, "host:port milliseconds", ""},
	// help lists this table, so it is run by name rather than through it.
	{"help", nil, 0, "", ""},
}

// cmUnsupported are redis-cli subcommands distcache-cli refuses.
var cmUnsupported = map[string]string{
	"import": "it moves keys with MIGRATE from the source, and DistCache's DUMP format is not Redis's RDB",
	"backup": "a DistCache snapshot is not an RDB file; use --rdb on each master",
}

// cmNode is one cluster node as the manager sees it: its address, what its
// own CLUSTER NODES line says (name, flags, slots, open slots) and the
// manager's working state (replica assignment, weight, balance).
type cmNode struct {
	ip      string
	port    int
	busPort int
	name    string
	// flags are the node's flags as it reports them ("myself,master").
	flags []string
	// replica is set when any view of the node had the "slave" flag.
	replica bool
	// unusable is set when the referring node saw it as noaddr,
	// disconnected or failed.
	unusable bool
	// replicate is the master's ID for a replica, or the master create
	// assigned.
	replicate  string
	slots      [clusterSlots]bool
	slotsCount int
	// migrating and importing are the node's open slots.
	migrating, importing []openSlot
	// dirty marks configuration not yet sent to the node.
	dirty         bool
	replicasCount int
	weight        float64
	balance       int
	conn          *Conn
}

// openSlot is a slot in migrating or importing state and the node at the
// other end.
type openSlot struct {
	slot int
	peer string
}

// newCMNode returns a node with redis-cli's default weight.
func newCMNode(ip string, port, busPort int) *cmNode {
	return &cmNode{ip: ip, port: port, busPort: busPort, weight: 1}
}

// addr returns host:port.
func (n *cmNode) addr() string { return n.ip + ":" + strconv.Itoa(n.port) }

// isMaster reports whether the node serves slots (is not a replica).
func (n *cmNode) isMaster() bool { return !n.replica && n.replicate == "" }

// setSlot gives the node slot s (on) or takes it away, keeping the count.
func (n *cmNode) setSlot(s int, on bool) {
	if n.slots[s] == on {
		return
	}
	n.slots[s] = on
	if on {
		n.slotsCount++
	} else {
		n.slotsCount--
	}
}

// resetSlots forgets the node's slots and open slots.
func (n *cmNode) resetSlots() {
	n.slots = [clusterSlots]bool{}
	n.slotsCount = 0
	n.migrating, n.importing = nil, nil
}

// flagString returns the flags without "myself", comma-separated.
func (n *cmNode) flagString() string {
	out := make([]string, 0, len(n.flags))
	for _, f := range n.flags {
		if f != "myself" {
			out = append(out, f)
		}
	}
	return strings.Join(out, ",")
}

// info describes the node the way redis-cli lists it, indented by indent
// spaces:
//
//	M: <id> 127.0.0.1:7000
//	   slots:[0-5460] (5461 slots) master
//	   1 additional replica(s)
func (n *cmNode) info(indent int) string {
	sp := strings.Repeat(" ", indent)
	var b strings.Builder
	b.WriteString(sp)
	if n.dirty && n.replicate != "" {
		fmt.Fprintf(&b, "S: %s %s:%d", n.name, n.ip, n.port)
	} else {
		role := "M"
		if n.replica {
			role = "S"
		}
		fmt.Fprintf(&b, "%s: %s %s:%d\n%s   slots:%s (%d slots) %s",
			role, n.name, n.ip, n.port, sp, slotsString(&n.slots), n.slotsCount, n.flagString())
	}
	if n.replicate != "" {
		fmt.Fprintf(&b, "\n%s   replicates %s", sp, n.replicate)
	} else if n.replicasCount > 0 {
		fmt.Fprintf(&b, "\n%s   %d additional replica(s)", sp, n.replicasCount)
	}
	return b.String()
}

// slotsString renders a slot set as redis-cli does: "[0-5460],[7000]".
func slotsString(slots *[clusterSlots]bool) string {
	var b strings.Builder
	for s := 0; s < clusterSlots; s++ {
		if !slots[s] {
			continue
		}
		e := s
		for e+1 < clusterSlots && slots[e+1] {
			e++
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		if e == s {
			fmt.Fprintf(&b, "[%d]", s)
		} else {
			fmt.Fprintf(&b, "[%d-%d]", s, e)
		}
		s = e
	}
	return b.String()
}

// clusterManager runs one --cluster subcommand.
type clusterManager struct {
	cli  *CLI
	opts *ClusterManagerOptions
	out  io.Writer
	errw io.Writer
	in   *bufio.Reader
	// nodes are the cluster's reachable nodes; the first is the one the
	// command line named.
	nodes []*cmNode
	// errors collects the problems check found.
	errors             []string
	unreachableMasters int
	// fix is set by the fix subcommand: check then repairs what it finds.
	fix   bool
	color bool
	rng   *rand.Rand
}

// Log levels, which only change the colour.
const (
	cmInfo = iota
	cmWarn
	cmErr
	cmOK
)

// cmColors are redis-cli's ANSI colours per log level.
var cmColors = [...]string{cmInfo: "29;1m", cmWarn: "33;1m", cmErr: "31;1m", cmOK: "32;1m"}

// clusterManagerMode validates the subcommand and runs it, returning the
// exit status: 0 on success, 1 otherwise (as redis-cli, also for help).
func (c *CLI) clusterManagerMode() int {
	o := &c.opts.ClusterManager
	if why, ok := cmUnsupported[o.Name]; ok {
		_, _ = fmt.Fprintf(c.env.Stderr, "[ERR] --cluster %s is not supported by distcache-cli: %s.\n", o.Name, why)
		return 1
	}
	var cmd *cmCommand
	for i := range cmCommands {
		if cmCommands[i].name == o.Name {
			cmd = &cmCommands[i]
		}
	}
	if cmd == nil {
		_, _ = fmt.Fprintln(c.env.Stderr, "Unknown --cluster subcommand")
		return 1
	}
	if n := len(o.Args); (cmd.arity > 0 && n != cmd.arity) || (cmd.arity < 0 && n < -cmd.arity) {
		_, _ = fmt.Fprintln(c.env.Stderr, "[ERR] Wrong number of arguments for specified --cluster sub command")
		return 1
	}
	m := newClusterManager(c)
	defer m.closeAll()
	run := cmd.run
	if run == nil {
		run = (*clusterManager).help
	}
	if !run(m, o.Args) {
		return 1
	}
	return 0
}

// newClusterManager returns a manager writing to the CLI's stdout and
// reading answers from its stdin. Colours are used, like redis-cli, when
// TERM names an xterm, and only when stdout is a terminal.
func newClusterManager(c *CLI) *clusterManager {
	term := c.env.Getenv("TERM")
	stdin := c.env.Stdin
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	return &clusterManager{
		cli:   c,
		opts:  &c.opts.ClusterManager,
		out:   c.env.Stdout,
		errw:  c.env.Stderr,
		in:    bufio.NewReader(stdin),
		color: c.env.StdoutIsTerminal && strings.Contains(term, "xterm"),
		rng:   rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 0)),
	}
}

// closeAll closes every node connection.
func (m *clusterManager) closeAll() {
	for _, n := range m.nodes {
		if n.conn != nil {
			n.conn.Close()
		}
	}
}

// log prints a message in the level's colour.
func (m *clusterManager) log(level int, format string, a ...any) {
	if m.color {
		_, _ = fmt.Fprint(m.out, "\x1b["+cmColors[level])
	}
	_, _ = fmt.Fprintf(m.out, format, a...)
	if m.color {
		_, _ = fmt.Fprint(m.out, "\x1b[0m")
	}
}

// printf writes uncoloured output.
func (m *clusterManager) printf(format string, a ...any) {
	_, _ = fmt.Fprintf(m.out, format, a...)
}

// printReplyError reports an error reply of node n.
func (m *clusterManager) printReplyError(n *cmNode, msg string) {
	m.log(cmErr, "Node %s:%d replied with error:\n%s\n", n.ip, n.port, msg)
}

// onError records a check failure and prints it.
func (m *clusterManager) onError(msg string) {
	m.errors = append(m.errors, msg)
	m.log(cmErr, "%s\n", msg)
}

// help prints the subcommands and their options (--cluster help).
func (m *clusterManager) help([]string) bool {
	const padding = 15
	m.printf("Cluster Manager Commands:\n")
	for _, c := range cmCommands {
		m.printf("  %s%s%s\n", c.name, strings.Repeat(" ", max(padding-len(c.name), 0)), c.args)
		if c.options == "" {
			continue
		}
		for _, opt := range strings.Split(c.options, ",") {
			m.printf("%s  --cluster-%s\n", strings.Repeat(" ", padding), opt)
		}
	}
	m.printf("\nFor check, fix, reshard, del-node, set-timeout, info, rebalance, call " +
		"you can specify the host and port of any working node in the cluster.\n")
	m.printf("\nCluster Manager Options:\n")
	m.printf("  --cluster-yes%sAutomatic yes to cluster commands prompts\n", strings.Repeat(" ", padding-len("--cluster-yes")))
	m.printf("\n")
	return false // redis-cli exits with status 1 after the help
}

// parseNodeAddress splits "ip:port[@busport]".
func parseNodeAddress(addr string) (ip string, port, busPort int, ok bool) {
	if i := strings.LastIndexByte(addr, '@'); i >= 0 {
		busPort, _ = strconv.Atoi(addr[i+1:])
		addr = addr[:i]
	}
	i := strings.LastIndexByte(addr, ':')
	if i < 0 {
		return "", 0, 0, false
	}
	port, _ = strconv.Atoi(addr[i+1:])
	return strings.TrimSuffix(strings.TrimPrefix(addr[:i], "["), "]"), port, busPort, true
}

// hostFromArgs reads the node address of a subcommand: one "host:port"
// argument or two, "host" and "port".
func hostFromArgs(args []string) (string, int, bool) {
	var ip string
	var port int
	if len(args) == 1 {
		var ok bool
		if ip, port, _, ok = parseNodeAddress(args[0]); !ok {
			return "", 0, false
		}
	} else {
		ip = args[0]
		port, _ = strconv.Atoi(args[1])
	}
	return ip, port, ip != "" && port != 0
}

// invalidHost reports a bad address argument and fails.
func (m *clusterManager) invalidHost() bool {
	_, _ = fmt.Fprint(m.errw, invalidHostArg)
	return false
}

// connect opens a connection to n, authenticating with the CLI's
// credentials. Failures are reported and return false.
func (m *clusterManager) connect(n *cmNode) bool {
	if n.conn != nil {
		n.conn.Close()
		n.conn = nil
	}
	o := *m.cli.opts
	o.Host, o.Port, o.Socket = n.ip, n.port, ""
	o.DB, o.Protocol, o.HasPassword = 0, 2, false
	if m.opts.Timeout > 0 {
		o.ConnectTimeout = time.Duration(m.opts.Timeout) * time.Millisecond
	}
	conn := NewConn(&o, m.errw)
	if err := conn.Connect(); err != nil {
		_, _ = fmt.Fprintln(m.errw, err)
		return false
	}
	n.conn = conn
	if p := m.cli.opts; p.HasPassword {
		args := []string{"AUTH", p.Password}
		if p.User != "" {
			args = []string{"AUTH", p.User, p.Password}
		}
		if _, ok := m.command(n, nil, args...); !ok {
			conn.Close()
			n.conn = nil
			return false
		}
	}
	return true
}

// command sends args to n. On an error reply or an I/O error it returns
// false and either stores the message in *errp or, with a nil errp,
// prints it.
func (m *clusterManager) command(n *cmNode, errp *string, args ...string) (resp.Value, bool) {
	if errp != nil {
		*errp = ""
	}
	fail := func(msg string) (resp.Value, bool) {
		if errp != nil {
			*errp = msg
		} else {
			m.printReplyError(n, msg)
		}
		return resp.Value{}, false
	}
	if n.conn == nil {
		return fail("not connected")
	}
	v, err := n.conn.Do(args...)
	if err != nil {
		return fail(describeNetError(err))
	}
	if v.Type == '-' {
		fail(string(v.Str))
		return v, false
	}
	return v, true
}

// replyText returns the text of a bulk, simple or verbatim string reply.
func replyText(v resp.Value) string {
	if v.Type == '=' {
		return string(verbatimText(v.Str))
	}
	return string(v.Str)
}

// infoField returns field from INFO-style "name:value" text.
func infoField(text, field string) (string, bool) {
	for line := range strings.SplitSeq(text, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), field+":"); ok {
			return v, true
		}
	}
	return "", false
}

// isCluster reports whether n runs with cluster-enabled yes. errMsg is set
// when INFO failed.
func (m *clusterManager) isCluster(n *cmNode) (ok bool, errMsg string) {
	v, ok := m.command(n, &errMsg, "INFO", "cluster")
	if !ok {
		return false, errMsg
	}
	enabled, _ := infoField(replyText(v), "cluster_enabled")
	return enabled == "1", ""
}

// printNotClusterNode reports a node without cluster mode.
func (m *clusterManager) printNotClusterNode(n *cmNode, errMsg string) {
	if errMsg == "" {
		errMsg = "is not configured as a cluster node."
	}
	m.log(cmErr, "[ERR] Node %s:%d %s\n", n.ip, n.port, errMsg)
}

// isEmpty reports whether n holds no keys and knows no other node.
func (m *clusterManager) isEmpty(n *cmNode) (ok bool, errMsg string) {
	v, ok := m.command(n, &errMsg, "INFO", "keyspace")
	if !ok {
		return false, errMsg
	}
	if strings.Contains(replyText(v), "db0:") {
		return false, ""
	}
	if v, ok = m.command(n, &errMsg, "CLUSTER", "INFO"); !ok {
		return false, errMsg
	}
	known, _ := infoField(replyText(v), "cluster_known_nodes")
	return known == "1", ""
}

// printNotEmpty reports a node that cannot join a new cluster.
func (m *clusterManager) printNotEmpty(n *cmNode, errMsg string) {
	if errMsg == "" {
		errMsg = "is not empty. Either the node already knows other nodes (check with CLUSTER NODES) or contains some key in database 0."
	}
	m.log(cmErr, "[ERR] Node %s:%d %s\n", n.ip, n.port, errMsg)
}

// nodesLine is one parsed line of CLUSTER NODES.
type nodesLine struct {
	name          string
	ip            string
	port, busPort int
	flags         []string
	master        string
	link          string
	// slots are the slot fields: "0-5460", "7000", "[7->-<id>]".
	slots []string
}

// parseNodesLine parses "<id> <ip:port@bus[,hostname]> <flags> <master>
// <ping> <pong> <epoch> <link> <slot>...".
func parseNodesLine(line string) (nodesLine, bool) {
	f := strings.Fields(line)
	if len(f) < 8 {
		return nodesLine{}, false
	}
	l := nodesLine{name: f[0], master: f[3], link: f[7], slots: f[8:]}
	addr, _, _ := strings.Cut(f[1], ",")
	var ok bool
	if l.ip, l.port, l.busPort, ok = parseNodeAddress(addr); !ok {
		return nodesLine{}, false
	}
	if l.master == "-" {
		l.master = ""
	}
	l.flags = strings.Split(f[2], ",")
	return l, true
}

// hasFlag reports whether flags holds flag.
func hasFlag(flags []string, flag string) bool { return slices.Contains(flags, flag) }

// apply updates n from a line about it. For the node's own line (myself)
// it also takes the bus port and the slots, as redis-cli does: a node's
// slots are always read from the node itself.
func (n *cmNode) apply(l nodesLine, myself bool) {
	if myself {
		n.busPort = l.busPort
		n.resetSlots()
		for _, s := range l.slots {
			n.applySlotField(s)
		}
		n.dirty = false
	}
	n.name = l.name
	n.flags = l.flags
	for _, f := range l.flags {
		switch f {
		case "noaddr", "disconnected", "fail":
			n.unusable = true
		case "slave":
			n.replica = true
			if l.master != "" {
				n.replicate = l.master
			}
		}
	}
}

// applySlotField adds one slot field of the node's own CLUSTER NODES line.
func (n *cmNode) applySlotField(s string) {
	if body, ok := strings.CutPrefix(s, "["); ok {
		body = strings.TrimSuffix(body, "]")
		if num, peer, ok := strings.Cut(body, "->-"); ok {
			if slot, err := strconv.Atoi(num); err == nil {
				n.migrating = append(n.migrating, openSlot{slot, peer})
			}
		} else if num, peer, ok := strings.Cut(body, "-<-"); ok {
			if slot, err := strconv.Atoi(num); err == nil {
				n.importing = append(n.importing, openSlot{slot, peer})
			}
		}
		return
	}
	lo, hi, isRange := strings.Cut(s, "-")
	start, err := strconv.Atoi(lo)
	if err != nil {
		return
	}
	end := start
	if isRange {
		if end, err = strconv.Atoi(hi); err != nil {
			return
		}
	}
	for slot := max(start, 0); slot <= end && slot < clusterSlots; slot++ {
		n.setSlot(slot, true)
	}
}

// loadInfo reads CLUSTER NODES from n and updates n from its own line.
// With friends set it also returns a node for every other line.
func (m *clusterManager) loadInfo(n *cmNode, friends bool) (others []*cmNode, errMsg string, ok bool) {
	v, ok := m.command(n, &errMsg, "CLUSTER", "NODES")
	if !ok {
		return nil, errMsg, false
	}
	for line := range strings.SplitSeq(replyText(v), "\n") {
		l, ok := parseNodesLine(line)
		if !ok {
			continue
		}
		if hasFlag(l.flags, "myself") {
			n.apply(l, true)
			if !friends {
				break
			}
			continue
		}
		if !friends {
			continue
		}
		f := newCMNode(l.ip, l.port, l.busPort)
		f.apply(l, false)
		others = append(others, f)
	}
	return others, "", true
}

// loadFromNode loads the whole cluster through n: n's view names the
// other nodes, and each of those is asked about itself. Nodes that cannot
// be reached, or that n sees as failed, are left out.
func (m *clusterManager) loadFromNode(n *cmNode) bool {
	if n.conn == nil && !m.connect(n) {
		return false
	}
	if ok, errMsg := m.isCluster(n); !ok {
		m.printNotClusterNode(n, errMsg)
		return false
	}
	friends, errMsg, ok := m.loadInfo(n, true)
	if !ok {
		if errMsg != "" {
			m.printReplyError(n, errMsg)
		}
		return false
	}
	m.nodes = []*cmNode{n}
	for _, f := range friends {
		if f.ip != "" && f.port != 0 && m.connect(f) {
			if _, _, ok := m.loadInfo(f, false); ok {
				if !f.unusable {
					m.nodes = append(m.nodes, f)
					continue
				}
			} else {
				m.log(cmErr, "[ERR] Unable to load info for node %s:%d\n", f.ip, f.port)
			}
		}
		if !f.replica {
			m.unreachableMasters++
		}
		if f.conn != nil {
			f.conn.Close()
		}
	}
	for _, x := range m.nodes {
		x.replicasCount = 0
	}
	for _, x := range m.nodes {
		if x.replicate == "" {
			continue
		}
		if master := m.nodeByName(x.replicate); master != nil {
			master.replicasCount++
		} else {
			m.log(cmWarn, "*** WARNING: %s:%d claims to be slave of unknown node ID %s.\n", x.ip, x.port, x.replicate)
		}
	}
	return true
}

// nodeByName finds a node by its full ID, ignoring case.
func (m *clusterManager) nodeByName(name string) *cmNode {
	name = strings.ToLower(name)
	for _, n := range m.nodes {
		if n.name != "" && n.name == name {
			return n
		}
	}
	return nil
}

// nodeByAbbreviatedName finds the first node whose ID starts with prefix.
func (m *clusterManager) nodeByAbbreviatedName(prefix string) *cmNode {
	prefix = strings.ToLower(prefix)
	for _, n := range m.nodes {
		if n.name != "" && strings.HasPrefix(n.name, prefix) {
			return n
		}
	}
	return nil
}

// nodeWithLeastReplicas returns the master other than except with the
// fewest replicas.
func (m *clusterManager) nodeWithLeastReplicas(except *cmNode) *cmNode {
	var best *cmNode
	for _, n := range m.nodes {
		if n == except || n.replica || n.replicate != "" {
			continue
		}
		if best == nil || n.replicasCount < best.replicasCount {
			best = n
		}
	}
	return best
}

// randomMaster returns a random master.
func (m *clusterManager) randomMaster() *cmNode {
	var masters []*cmNode
	for _, n := range m.nodes {
		if !n.replica && n.replicate == "" {
			masters = append(masters, n)
		}
	}
	if len(masters) == 0 {
		return nil
	}
	return masters[m.rng.IntN(len(masters))]
}

// showNodes lists every node.
func (m *clusterManager) showNodes() {
	for _, n := range m.nodes {
		m.printf("%s\n", n.info(0))
	}
}

// configSignature condenses a CLUSTER NODES reply to what all nodes must
// agree on: for each node that serves slots, its ID and slot ranges, the
// whole sorted. It is empty when no node serves a slot.
func configSignature(nodes string) string {
	var cfgs []string
	for line := range strings.SplitSeq(nodes, "\n") {
		f := strings.Split(strings.TrimRight(line, "\r"), " ")
		if len(f) < 9 {
			continue
		}
		var slots []string
		for _, s := range f[8:] {
			if s != "" && s[0] != '[' {
				slots = append(slots, s)
			}
		}
		if len(slots) == 0 {
			continue
		}
		sort.Strings(slots)
		cfgs = append(cfgs, f[0]+":"+strings.Join(slots, ","))
	}
	sort.Strings(cfgs)
	return strings.Join(cfgs, "|")
}

// isConfigConsistent reports whether every node has the same slot map.
// A node that cannot answer, or that knows no slot at all, makes the
// cluster inconsistent.
func (m *clusterManager) isConfigConsistent() bool {
	if len(m.nodes) <= 1 {
		return true
	}
	first := ""
	for i, n := range m.nodes {
		v, ok := m.command(n, new(string), "CLUSTER", "NODES")
		if !ok {
			return false
		}
		sig := configSignature(replyText(v))
		if sig == "" {
			return false
		}
		if i == 0 {
			first = sig
		} else if sig != first {
			return false
		}
	}
	return true
}

// waitForClusterJoin polls until all nodes agree on the slot map, printing
// a dot a second and, now and then, the links that look broken.
func (m *clusterManager) waitForClusterJoin() {
	m.printf("Waiting for the cluster to join\n")
	counter := 0
	checkAfter := clusterJoinCheckAfter + int(float32(len(m.nodes))*0.15)
	for !m.isConfigConsistent() {
		m.printf(".")
		cmSleep(time.Second)
		if counter++; counter > checkAfter {
			m.reportBrokenLinks()
			counter = 0
		}
	}
	m.printf("\n")
}

// reportBrokenLinks prints the nodes some other node cannot talk to.
func (m *clusterManager) reportBrokenLinks() {
	var order []string
	from := map[string][]string{}
	for _, n := range m.nodes {
		v, ok := m.command(n, new(string), "CLUSTER", "NODES")
		if !ok {
			continue
		}
		for line := range strings.SplitSeq(replyText(v), "\n") {
			f := strings.Fields(line)
			if len(f) < 8 || strings.Contains(f[2], "myself") {
				continue
			}
			if !strings.Contains(f[2], "disconnected") && f[7] != "disconnected" && !strings.Contains(f[2], "handshake") {
				continue
			}
			if _, seen := from[f[1]]; !seen {
				order = append(order, f[1])
			}
			from[f[1]] = append(from[f[1]], n.addr())
		}
	}
	if len(order) == 0 {
		return
	}
	m.printf("\n")
	m.log(cmErr, "Warning: %d node(s) may be unreachable\n", len(order))
	for _, addr := range order {
		ip, _, bus, ok := parseNodeAddress(strings.SplitN(addr, ",", 2)[0])
		if ok && bus != 0 {
			m.log(cmErr, " - The port %d of node %s may be unreachable from:\n", bus, ip)
		} else {
			m.log(cmErr, " - Node %s may be unreachable from:\n", addr)
		}
		for _, src := range from[addr] {
			m.log(cmErr, "   %s\n", src)
		}
		m.log(cmErr, "Cluster bus ports must be reachable by every node.\nRemember that cluster bus ports are different from standard instance ports.\n")
	}
}

// confirm asks msg and reports whether the answer starts with "yes".
// --cluster-yes answers for the user unless ignoreYes is set.
func (m *clusterManager) confirm(msg string, ignoreYes bool) bool {
	if !ignoreYes && m.opts.Yes {
		return true
	}
	m.printf("%s (type 'yes' to accept): ", msg)
	line, _ := m.readLine()
	return strings.HasPrefix(line, "yes")
}

// readLine reads one answer from stdin, without the line end. At the end
// of the input it returns false.
func (m *clusterManager) readLine() (string, bool) {
	line, err := m.in.ReadString('\n')
	if err != nil && line == "" {
		return "", false
	}
	return strings.TrimRight(line, "\r\n"), true
}

// setSlot sends CLUSTER SETSLOT slot state peer.ID to n.
func (m *clusterManager) setSlot(n, peer *cmNode, slot int, state string, errp *string) bool {
	_, ok := m.command(n, errp, "CLUSTER", "SETSLOT", strconv.Itoa(slot), state, peer.name)
	return ok
}

// clearSlotStatus closes an open slot on n (CLUSTER SETSLOT slot STABLE).
func (m *clusterManager) clearSlotStatus(n *cmNode, slot int) bool {
	_, ok := m.command(n, nil, "CLUSTER", "SETSLOT", strconv.Itoa(slot), "STABLE")
	return ok
}

// countKeysInSlot returns CLUSTER COUNTKEYSINSLOT, or -1 on an error.
func (m *clusterManager) countKeysInSlot(n *cmNode, slot int) int {
	v, ok := m.command(n, nil, "CLUSTER", "COUNTKEYSINSLOT", strconv.Itoa(slot))
	if !ok {
		return -1
	}
	return int(v.Int)
}

// delSlot sends CLUSTER DELSLOTS slot to n. With ignoreUnassigned an error
// is ignored when n's slot map shows the slot already unassigned.
func (m *clusterManager) delSlot(n *cmNode, slot int, ignoreUnassigned bool) bool {
	var errMsg string
	if _, ok := m.command(n, &errMsg, "CLUSTER", "DELSLOTS", strconv.Itoa(slot)); ok {
		return true
	}
	if ignoreUnassigned {
		owned, ownerErr := m.slotHasOwner(n, slot)
		if ownerErr == "" && !owned {
			return true
		}
		if ownerErr != "" {
			m.printReplyError(n, ownerErr)
		}
	}
	m.printReplyError(n, errMsg)
	return false
}

// slotHasOwner reports, from n's CLUSTER SLOTS, whether any node serves
// slot.
func (m *clusterManager) slotHasOwner(n *cmNode, slot int) (bool, string) {
	var errMsg string
	v, ok := m.command(n, &errMsg, "CLUSTER", "SLOTS")
	if !ok {
		return false, errMsg
	}
	for _, r := range v.Elems {
		if len(r.Elems) >= 2 && int(r.Elems[0].Int) <= slot && slot <= int(r.Elems[1].Int) {
			return true, ""
		}
	}
	return false, ""
}

// setSlotOwner makes owner the only owner of slot in one transaction:
// DELSLOTS (whose error is ignored), ADDSLOTS, optionally SETSLOT STABLE,
// and BUMPEPOCH.
func (m *clusterManager) setSlotOwner(owner *cmNode, slot int, clear bool) bool {
	s := strconv.Itoa(slot)
	cmds := [][]string{{"CLUSTER", "DELSLOTS", s}, {"CLUSTER", "ADDSLOTS", s}}
	if clear {
		cmds = append(cmds, []string{"CLUSTER", "SETSLOT", s, "STABLE"})
	}
	cmds = append(cmds, []string{"CLUSTER", "BUMPEPOCH"})
	if _, ok := m.command(owner, nil, "MULTI"); !ok {
		return false
	}
	for _, c := range cmds {
		if _, ok := m.command(owner, nil, c...); !ok {
			_, _ = m.command(owner, new(string), "DISCARD")
			return false
		}
	}
	v, ok := m.command(owner, nil, "EXEC")
	if !ok {
		return false
	}
	if v.Type != '*' {
		return false
	}
	for i, r := range v.Elems {
		if r.Type == '-' && i != 0 { // a DELSLOTS of an unassigned slot is fine
			m.printReplyError(owner, string(r.Str))
			return false
		}
	}
	return true
}

// nodeWithMostKeysInSlot returns the master of nodes holding the most keys
// in slot (the first master when none has any), or nil after an error.
func (m *clusterManager) nodeWithMostKeysInSlot(nodes []*cmNode, slot int, errp *string) *cmNode {
	var best *cmNode
	most := 0
	for _, n := range nodes {
		if n.replica || n.replicate != "" {
			continue
		}
		v, ok := m.command(n, errp, "CLUSTER", "COUNTKEYSINSLOT", strconv.Itoa(slot))
		if !ok {
			if errp != nil && *errp != "" {
				m.printReplyError(n, *errp)
			}
			return nil
		}
		if best == nil || int(v.Int) > most {
			best, most = n, int(v.Int)
		}
	}
	return best
}
