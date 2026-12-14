// --cluster reshard and rebalance, and the slot move both use: CLUSTER
// SETSLOT IMPORTING/MIGRATING, CLUSTER GETKEYSINSLOT and MIGRATE ... KEYS in
// batches of --cluster-pipeline keys, then CLUSTER SETSLOT NODE on the
// target, the source and the other masters, as redis-cli does.

package cli

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// Options of moveSlot.
const (
	// moveVerbose prints a dot per key moved.
	moveVerbose = 1 << iota
	// moveCold moves the keys only, leaving the slot state alone.
	moveCold
	// moveUpdate updates the manager's slot maps after the move.
	moveUpdate
	// moveQuiet prints nothing.
	moveQuiet
)

// reshardItem is one slot of a resharding plan.
type reshardItem struct {
	source *cmNode
	slot   int
}

// reshard moves slots from some masters to another, asking for what the
// --cluster-slots, --cluster-to and --cluster-from options leave open.
func (m *clusterManager) reshard(args []string) bool {
	ip, port, ok := hostFromArgs(args)
	if !ok {
		return m.invalidHost()
	}
	if !m.loadFromNode(newCMNode(ip, port, 0)) {
		return false
	}
	m.checkCluster(false)
	if len(m.errors) > 0 {
		_, _ = m.errw.Write([]byte("*** Please fix your cluster problems before resharding\n"))
		return false
	}
	slots := m.opts.Slots
	for slots <= 0 || slots > clusterSlots {
		m.printf("How many slots do you want to move (from 1 to %d)? ", clusterSlots)
		line, ok := m.readLine()
		if !ok {
			return false
		}
		slots, _ = strconv.Atoi(strings.TrimSpace(line))
	}
	to := m.opts.To
	for to == "" {
		m.printf("What is the receiving node ID? ")
		line, ok := m.readLine()
		if !ok {
			return false
		}
		to = line
	}
	target, _ := m.nodeForResharding(to, nil)
	if target == nil {
		return false
	}

	var sources []*cmNode
	all := false
	// add resolves one source ID; false means the command must stop.
	add := func(id string) bool {
		src, fatal := m.nodeForResharding(id, target)
		if src != nil {
			sources = append(sources, src)
		}
		return !fatal
	}
	if m.opts.From == "" {
		m.printf("Please enter all the source node IDs.\n")
		m.printf("  Type 'all' to use all the nodes as source nodes for the hash slots.\n")
		m.printf("  Type 'done' once you entered all the source nodes IDs.\n")
		for {
			m.printf("Source node #%d: ", len(sources)+1)
			line, ok := m.readLine()
			if !ok {
				return false
			}
			if line == "done" {
				break
			}
			if line == "all" {
				all = true
				break
			}
			if !add(line) {
				return false
			}
		}
	} else {
		for id := range strings.SplitSeq(m.opts.From, ",") {
			if id == "all" {
				all = true
				break
			}
			if id != "" && !add(id) {
				return false
			}
		}
	}
	if all {
		sources = sources[:0]
		for _, n := range m.nodes {
			if n.isMaster() && n.name != target.name {
				sources = append(sources, n)
			}
		}
	}
	if len(sources) == 0 {
		_, _ = m.errw.Write([]byte("*** No source nodes given, operation aborted.\n"))
		return false
	}

	m.printf("\nReady to move %d slots.\n", slots)
	m.printf("  Source nodes:\n")
	for _, src := range sources {
		m.printf("%s\n", src.info(4))
	}
	m.printf("  Destination node:\n")
	m.printf("%s\n", target.info(4))
	table := computeReshardTable(sources, slots)
	m.printf("  Resharding plan:\n")
	for _, item := range table {
		m.printf("    Moving slot %d from %s\n", item.slot, item.source.name)
	}
	if !m.opts.Yes {
		m.printf("Do you want to proceed with the proposed reshard plan (yes/no)? ")
		if line, _ := m.readLine(); !strings.HasPrefix(line, "yes") {
			return false
		}
	}
	for _, item := range table {
		var errMsg string
		if !m.moveSlot(item.source, target, item.slot, moveVerbose, &errMsg) {
			if errMsg != "" {
				m.log(cmErr, "clusterManagerMoveSlot failed: %s\n", errMsg)
			}
			return false
		}
	}
	return true
}

// nodeForResharding finds the master with ID id. It reports an unknown
// node or a replica as fatal; the target given as a source is only
// refused.
func (m *clusterManager) nodeForResharding(id string, target *cmNode) (n *cmNode, fatal bool) {
	n = m.nodeByName(id)
	if n == nil || n.replica {
		m.log(cmErr, "*** The specified node (%s) is not known or not a master, please retry.\n", id)
		return nil, true
	}
	if target != nil && n.name == target.name {
		m.log(cmErr, "*** It is not possible to use the target node as source node.\n")
		return nil, false
	}
	return n, false
}

// computeReshardTable picks numSlots slots from sources in proportion to
// the slots each has (the largest source rounds up, the others down),
// taking each source's lowest slots first.
func computeReshardTable(sources []*cmNode, numSlots int) []reshardItem {
	total := 0
	for _, n := range sources {
		total += n.slotsCount
	}
	sorted := slices.Clone(sources)
	slices.SortStableFunc(sorted, func(a, b *cmNode) int { return cmp.Compare(b.slotsCount, a.slotsCount) })
	var moved []reshardItem
	for i, n := range sorted {
		share := float64(float32(numSlots) / float32(total) * float32(n.slotsCount))
		if i == 0 {
			share = math.Ceil(share)
		} else {
			share = math.Floor(share)
		}
		limit, count := int(share), 0
		for slot := 0; slot < clusterSlots; slot++ {
			if !n.slots[slot] {
				continue
			}
			if count >= limit || len(moved) >= numSlots {
				break
			}
			moved = append(moved, reshardItem{n, slot})
			count++
		}
	}
	return moved
}

// moveSlot moves slot from source to target: it opens the slot on both
// (unless cold), migrates its keys, then assigns it to the target on the
// target, the source and every other master.
func (m *clusterManager) moveSlot(source, target *cmNode, slot int, opts int, errp *string) bool {
	if opts&moveQuiet == 0 {
		m.printf("Moving slot %d from %s:%d to %s:%d: ", slot, source.ip, source.port, target.ip, target.port)
	}
	if errp != nil {
		*errp = ""
	}
	cold := opts&moveCold != 0
	if !cold {
		if !m.setSlot(target, source, slot, "importing", errp) || !m.setSlot(source, target, slot, "migrating", errp) {
			return false
		}
	}
	ok := m.migrateKeysInSlot(source, target, slot, opts&moveVerbose != 0, errp)
	if opts&moveQuiet == 0 {
		m.printf("\n")
	}
	if !ok {
		return false
	}
	if !cold {
		// The target first: it then spreads the news, and a target that
		// dies before learning it cannot leave the slot without an owner.
		if !m.setSlot(target, target, slot, "node", errp) {
			return false
		}
		// A source that just lost its last slot may have become a replica
		// of the target already; that error is expected.
		var errMsg string
		if !m.setSlot(source, target, slot, "node", &errMsg) &&
			!strings.HasPrefix(errMsg, "ERR Please use SETSLOT only with masters.") {
			if errp != nil {
				*errp = errMsg
			} else {
				m.printReplyError(source, errMsg)
			}
			return false
		}
		// The other masters too, to avoid redirections while the news
		// travels.
		for _, n := range m.nodes {
			if n == target || n == source || n.replica {
				continue
			}
			if !m.setSlot(n, target, slot, "node", errp) {
				return false
			}
		}
	}
	if opts&moveUpdate != 0 {
		source.setSlot(slot, false)
		target.setSlot(slot, true)
	}
	return true
}

// migrateKeysInSlot moves every key of slot from source to target with
// MIGRATE ... KEYS, --cluster-pipeline keys at a time. A target key that
// exists already stops the move unless --cluster-replace was given or
// both nodes hold the same value (compared with DEBUG DIGEST-VALUE).
func (m *clusterManager) migrateKeysInSlot(source, target *cmNode, slot int, verbose bool, errp *string) bool {
	for {
		var errMsg string
		v, ok := m.command(source, &errMsg, "CLUSTER", "GETKEYSINSLOT", strconv.Itoa(slot), strconv.Itoa(m.opts.Pipeline))
		if !ok {
			if errp != nil {
				*errp = errMsg
			}
			m.printReplyError(source, errMsg)
			return false
		}
		if len(v.Elems) == 0 {
			return true
		}
		keys := make([]string, len(v.Elems))
		for i, e := range v.Elems {
			keys[i] = string(e.Str)
		}
		reply, ok := m.migrate(source, target, keys, false)
		if !ok {
			return false
		}
		if reply.Type == '-' {
			if !m.migrateRetry(source, target, slot, keys, string(reply.Str), errp) {
				return false
			}
		}
		if verbose {
			m.printf("%s", strings.Repeat(".", len(keys)))
		}
	}
}

// migrateRetry handles a failed MIGRATE: a slot nobody serves (fix gives
// it to the target) and target keys that exist already (BUSYKEY) are
// retried, with REPLACE for the latter when allowed; anything else fails.
func (m *clusterManager) migrateRetry(source, target *cmNode, slot int, keys []string, migrateErr string, errp *string) bool {
	busy := strings.Contains(migrateErr, "BUSYKEY Target key name already exists")
	notServed := false
	if !busy {
		var ownerErr string
		if m.nodeWithMostKeysInSlot(m.nodes, slot, &ownerErr) == nil {
			if ownerErr == "" {
				notServed = true
			} else {
				m.printReplyError(source, ownerErr)
			}
		}
	}
	if !busy && !notServed {
		return m.migrateFailed(source, migrateErr, errp)
	}
	if m.fix && notServed {
		m.log(cmWarn, "*** Slot was not served, setting owner to node %s:%d.\n", target.ip, target.port)
		m.setSlot(source, target, slot, "node", new(string))
	}
	if busy {
		m.log(cmWarn, "\n*** Target key exists\n")
		if !m.opts.Replace {
			m.log(cmWarn, "*** Checking key values on both nodes...\n")
			diffs, ok := m.compareKeyValues(source, target, keys)
			if !ok {
				m.log(cmErr, "*** Value check failed!\n")
				return false
			}
			if len(diffs) > 0 {
				m.log(cmErr, "*** Found %d key(s) in both source node and target node having different values.\n"+
					"    Source node: %s:%d\n    Target node: %s:%d\n    Keys(s):\n",
					len(diffs), source.ip, source.port, target.ip, target.port)
				for _, k := range diffs {
					m.log(cmErr, "    - %s\n", k)
				}
				m.log(cmErr, "Please fix the above key(s) manually and try again or relaunch the command \n"+
					"with --cluster-replace option to force key overriding.\n")
				return false
			}
		}
		m.log(cmWarn, "*** Replacing target keys...\n")
	}
	reply, ok := m.migrate(source, target, keys, busy)
	if !ok {
		return false
	}
	if reply.Type == '-' {
		return m.migrateFailed(source, string(reply.Str), errp)
	}
	return true
}

// migrateFailed reports a MIGRATE error.
func (m *clusterManager) migrateFailed(source *cmNode, msg string, errp *string) bool {
	if errp != nil {
		*errp = msg
	}
	m.printf("\n")
	m.printReplyError(source, msg)
	return false
}

// migrate sends source MIGRATE target-ip target-port "" 0 timeout
// [REPLACE] [AUTH pw | AUTH2 user pw] KEYS keys... and returns the reply,
// error replies included; ok is false after an I/O error.
func (m *clusterManager) migrate(source, target *cmNode, keys []string, replace bool) (reply resp.Value, ok bool) {
	args := []string{"MIGRATE", target.ip, strconv.Itoa(target.port), "", "0", strconv.Itoa(m.opts.Timeout)}
	if replace {
		args = append(args, "REPLACE")
	}
	if p := m.cli.opts; p.HasPassword {
		if p.User != "" {
			args = append(args, "AUTH2", p.User, p.Password)
		} else {
			args = append(args, "AUTH", p.Password)
		}
	}
	args = append(append(args, "KEYS"), keys...)
	v, err := source.conn.Do(args...)
	if err != nil {
		m.printReplyError(source, describeNetError(err))
		return v, false
	}
	return v, true
}

// zeroDigest is DEBUG DIGEST-VALUE's answer for a missing key.
const zeroDigest = "0000000000000000000000000000000000000000"

// compareKeyValues returns the keys whose values differ between n1 and
// n2, by DEBUG DIGEST-VALUE; keys missing on either side are skipped.
func (m *clusterManager) compareKeyValues(n1, n2 *cmNode, keys []string) ([]string, bool) {
	args := append([]string{"DEBUG", "DIGEST-VALUE"}, keys...)
	r1, ok1 := m.command(n1, nil, args...)
	r2, ok2 := m.command(n2, nil, args...)
	if !ok1 || !ok2 || len(r1.Elems) != len(keys) || len(r2.Elems) != len(keys) {
		return nil, false
	}
	var diffs []string
	for i, k := range keys {
		h1, h2 := string(r1.Elems[i].Str), string(r2.Elems[i].Str)
		if h1 == zeroDigest || h2 == zeroDigest {
			continue
		}
		if h1 != h2 {
			diffs = append(diffs, k)
		}
	}
	return diffs, true
}

// rebalanceMove is one step of a rebalance: numSlots slots from src to
// dst.
type rebalanceMove struct {
	src, dst *cmNode
	numSlots int
}

// rebalancePlan computes the moves that bring every master in involved to
// its weighted share of the slots. It returns nil when every master is
// within threshold percent of its share. Each node's balance field is set
// to the slots it should give (positive) or take (negative).
func rebalancePlan(involved []*cmNode, threshold float64) (moves []rebalanceMove, needed bool, totalWeight float64) {
	for _, n := range involved {
		totalWeight += n.weight
	}
	totalBalance := 0
	for _, n := range involved {
		expected := int(float32(clusterSlots) / float32(totalWeight) * float32(n.weight))
		n.balance = n.slotsCount - expected
		totalBalance += n.balance
		// The difference between expected and actual slots, in percent of
		// the actual ones, decides whether a rebalance is worth it.
		if threshold > 0 {
			if n.slotsCount > 0 {
				errPerc := math.Abs(100 - 100.0*float64(expected)/float64(n.slotsCount))
				if errPerc > threshold {
					needed = true
				}
			} else if expected > 1 {
				needed = true
			}
		}
	}
	if !needed {
		return nil, false, totalWeight
	}
	// Rounding can leave the balances summing above zero: take the excess
	// from nodes that do not give slots, so givers and takers match.
	for totalBalance > 0 {
		for _, n := range involved {
			if n.balance <= 0 && totalBalance > 0 {
				n.balance--
				totalBalance--
			}
		}
	}
	sorted := slices.Clone(involved)
	slices.SortStableFunc(sorted, func(a, b *cmNode) int { return cmp.Compare(a.balance, b.balance) })
	balance := make(map[*cmNode]int, len(sorted))
	for _, n := range sorted {
		balance[n] = n.balance
	}
	// Takers sit at the front, givers at the back: pair them from both
	// ends.
	for dstIdx, srcIdx := 0, len(sorted)-1; dstIdx < srcIdx; {
		dst, src := sorted[dstIdx], sorted[srcIdx]
		num := min(abs(balance[dst]), abs(balance[src]))
		if num > 0 {
			moves = append(moves, rebalanceMove{src, dst, num})
		}
		balance[dst] += num
		balance[src] -= num
		if balance[dst] == 0 {
			dstIdx++
		}
		if balance[src] == 0 {
			srcIdx--
		}
	}
	return moves, true, totalWeight
}

// abs returns the absolute value of x.
func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// rebalance moves slots between masters until each holds its weighted
// share (--cluster-weight), within --cluster-threshold percent.
func (m *clusterManager) rebalance(args []string) bool {
	ip, port, ok := hostFromArgs(args)
	if !ok {
		return m.invalidHost()
	}
	if !m.loadFromNode(newCMNode(ip, port, 0)) {
		return false
	}
	for _, w := range m.opts.Weights {
		name, value, ok := strings.Cut(w, "=")
		if !ok {
			m.log(cmErr, "*** invalid input %s\n", w)
			return false
		}
		n := m.nodeByAbbreviatedName(name)
		if n == nil {
			m.log(cmErr, "*** No such master node %s\n", name)
			return false
		}
		weight, _ := strconv.ParseFloat(value, 64)
		n.weight = weight
	}
	var involved []*cmNode
	for _, n := range m.nodes {
		if !n.isMaster() {
			continue
		}
		if !m.opts.UseEmptyMasters && n.slotsCount == 0 {
			n.weight = 0
			continue
		}
		involved = append(involved, n)
	}
	// Only go on with a sane cluster.
	m.checkCluster(true)
	if len(m.errors) > 0 {
		m.log(cmErr, "*** Please fix your cluster problems before rebalancing\n")
		return false
	}
	moves, needed, totalWeight := rebalancePlan(involved, m.opts.Threshold)
	if !needed {
		m.log(cmWarn, "*** No rebalancing needed! All nodes are within the %.2f%% threshold.\n", m.opts.Threshold)
		return true
	}
	m.log(cmInfo, ">>> Rebalancing across %d nodes. Total weight = %.2f\n", len(involved), totalWeight)
	if m.cli.opts.Verbose {
		sorted := slices.Clone(involved)
		slices.SortStableFunc(sorted, func(a, b *cmNode) int { return cmp.Compare(a.balance, b.balance) })
		for _, n := range sorted {
			m.printf("%s:%d balance is %d slots\n", n.ip, n.port, n.balance)
		}
	}
	for _, mv := range moves {
		m.printf("Moving %d slots from %s:%d to %s:%d\n", mv.numSlots, mv.src.ip, mv.src.port, mv.dst.ip, mv.dst.port)
		table := computeReshardTable([]*cmNode{mv.src}, mv.numSlots)
		if len(table) != mv.numSlots {
			m.log(cmErr, "*** Assertion failed: Reshard table != number of slots")
			return false
		}
		if m.opts.Simulate {
			m.printf("%s", strings.Repeat("#", len(table)))
		} else {
			for _, item := range table {
				var errMsg string
				if !m.moveSlot(item.source, mv.dst, item.slot, moveQuiet|moveUpdate, &errMsg) {
					m.log(cmErr, "*** clusterManagerMoveSlot: %s\n", errMsg)
					return false
				}
				m.printf("#")
			}
		}
		m.printf("\n")
	}
	return true
}
