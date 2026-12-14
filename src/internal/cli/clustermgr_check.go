// --cluster info, check and fix: the per-master key and slot summary, the
// consistency, open-slot, coverage and multiple-owner checks, and the
// repairs fix makes for open slots, uncovered slots and slots with more
// than one owner, following redis-cli's cases.

package cli

import (
	"slices"
	"strconv"
	"strings"
)

// info prints the key and slot summary of every master.
func (m *clusterManager) info(args []string) bool {
	ip, port, ok := hostFromArgs(args)
	if !ok {
		return m.invalidHost()
	}
	if !m.loadFromNode(newCMNode(ip, port, 0)) {
		return false
	}
	m.showClusterInfo()
	return true
}

// check prints the summary and checks the cluster; it fails when any
// check does.
func (m *clusterManager) check(args []string) bool {
	ip, port, ok := hostFromArgs(args)
	if !ok {
		return m.invalidHost()
	}
	if !m.loadFromNode(newCMNode(ip, port, 0)) {
		return false
	}
	m.showClusterInfo()
	return m.checkCluster(false)
}

// fixCommand is check that also repairs what it finds.
func (m *clusterManager) fixCommand(args []string) bool {
	m.fix = true
	return m.check(args)
}

// showClusterInfo prints, per master, its keys (DBSIZE), slots and
// replicas, then the totals.
func (m *clusterManager) showClusterInfo() {
	masters, keys := 0, int64(0)
	for _, n := range m.nodes {
		if n.replica || n.name == "" {
			continue
		}
		replicas := 0
		for _, r := range m.nodes {
			if r != n && r.replica && r.replicate == n.name {
				replicas++
			}
		}
		var errMsg string
		v, ok := m.command(n, &errMsg, "DBSIZE")
		if !ok || v.Type != ':' {
			m.printReplyError(n, errMsg)
			return
		}
		m.printf("%s:%d (%.8s...) -> %d keys | %d slots | %d slaves.\n", n.ip, n.port, n.name, v.Int, n.slotsCount, replicas)
		masters++
		keys += v.Int
	}
	m.log(cmOK, "[OK] %d keys in %d masters.\n", keys, masters)
	m.printf("%.2f keys per slot on average.\n", float32(keys)/float32(clusterSlots))
}

// checkCluster runs the checks over the loaded nodes: slot map agreement,
// open slots, coverage and, with --cluster-search-multiple-owners,
// multiple owners. In fix mode it repairs what it can. quiet leaves out
// the node list.
func (m *clusterManager) checkCluster(quiet bool) bool {
	if len(m.nodes) == 0 {
		return false
	}
	m.log(cmInfo, ">>> Performing Cluster Check (using node %s:%d)\n", m.nodes[0].ip, m.nodes[0].port)
	result := true
	if !quiet {
		m.showNodes()
	}
	if m.isConfigConsistent() {
		m.log(cmOK, "[OK] All nodes agree about slots configuration.\n")
	} else {
		m.onError("[ERR] Nodes don't agree about configuration!")
		result = false
	}

	m.log(cmInfo, ">>> Check for open slots...\n")
	open := map[int]bool{}
	for _, n := range m.nodes {
		for _, kind := range []struct {
			state string
			slots []openSlot
		}{{"migrating", n.migrating}, {"importing", n.importing}} {
			if len(kind.slots) == 0 {
				continue
			}
			list := make([]string, len(kind.slots))
			for i, o := range kind.slots {
				list[i] = strconv.Itoa(o.slot)
				open[o.slot] = true
			}
			m.onError("[WARNING] Node " + n.addr() + " has slots in " + kind.state + " state " + strings.Join(list, ",") + ".")
		}
	}
	if len(open) > 0 {
		result = false
		slots := sortedKeys(open)
		list := make([]string, len(slots))
		for i, s := range slots {
			list[i] = strconv.Itoa(s)
		}
		m.log(cmErr, "[WARNING] The following slots are open: %s.\n", strings.Join(list, ","))
		if m.fix {
			for _, s := range slots {
				if result = m.fixOpenSlot(s); !result {
					break
				}
			}
		}
	}

	m.log(cmInfo, ">>> Check slots coverage...\n")
	covered := m.coveredSlots()
	if covered.count == clusterSlots {
		m.log(cmOK, "[OK] All %d slots covered.\n", clusterSlots)
	} else {
		m.onError("[ERR] Not all " + strconv.Itoa(clusterSlots) + " slots are covered by nodes.\n")
		result = false
		if m.fix {
			if m.fixSlotsCoverage(&covered.slots) > 0 {
				result = true
			}
		}
	}

	if m.opts.SearchMultipleOwners {
		m.log(cmInfo, ">>> Check for multiple slot owners...\n")
		withMany := 0
		for slot := 0; slot < clusterSlots; slot++ {
			var owners []*cmNode
			for _, n := range m.nodes {
				if n.replica {
					continue
				}
				// Nodes holding keys of the slot count as owners too.
				if n.slots[slot] || m.countKeysInSlot(n, slot) > 0 {
					owners = append(owners, n)
				}
			}
			if len(owners) <= 1 {
				continue
			}
			result = false
			m.log(cmErr, "[WARNING] Slot %d has %d owners:\n", slot, len(owners))
			for _, n := range owners {
				m.log(cmErr, "    %s:%d\n", n.ip, n.port)
			}
			withMany++
			if m.fix {
				if result = m.fixMultipleSlotOwners(slot, owners); !result {
					m.log(cmErr, "Failed to fix multiple owners for slot %d\n", slot)
					break
				}
				withMany--
			}
		}
		if withMany == 0 {
			m.log(cmOK, "[OK] No multiple owners found.\n")
		}
	}
	return result
}

// slotSet is a set of slots and its size.
type slotSet struct {
	slots [clusterSlots]bool
	count int
}

// coveredSlots returns the slots some loaded node serves.
func (m *clusterManager) coveredSlots() slotSet {
	var s slotSet
	for _, n := range m.nodes {
		for i, has := range n.slots {
			if has && !s.slots[i] {
				s.slots[i] = true
				s.count++
			}
		}
	}
	return s
}

// sortedKeys returns the keys of set in ascending order.
func sortedKeys(set map[int]bool) []int {
	out := make([]int, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// unreachableWarning stops fix when masters could not be reached, unless
// --cluster-fix-with-unreachable-masters was given.
func (m *clusterManager) unreachableWarning(what string) bool {
	if m.unreachableMasters == 0 || m.opts.FixWithUnreachableMasters {
		return false
	}
	m.log(cmWarn, "*** Fixing %s with %d unreachable masters is dangerous: distcache-cli will assume that slots about masters that are not reachable are not covered, and will try to reassign them to the reachable nodes. This can cause data loss and is rarely what you want to do. If you really want to proceed use the --cluster-fix-with-unreachable-masters option.\n", what, m.unreachableMasters)
	return true
}

// printSlotsList prints slots in the "[0-10],[20]" form.
func (m *clusterManager) printSlotsList(slots []int) {
	var set [clusterSlots]bool
	for _, s := range slots {
		set[s] = true
	}
	m.printf("%s\n", slotsString(&set))
}

// fixSlotsCoverage gives every uncovered slot an owner: a random master
// when no node has keys in it, the node with its keys when one has, and
// the node with the most keys (moving the others' keys to it) when
// several have. It returns the number of slots fixed, or -1 on an error.
func (m *clusterManager) fixSlotsCoverage(covered *[clusterSlots]bool) int {
	if m.unreachableWarning("slots coverage") {
		return -1
	}
	m.log(cmInfo, ">>> Fixing slots coverage...\n")
	holders := map[int][]*cmNode{}
	var none, single, multi []int
	for slot := 0; slot < clusterSlots; slot++ {
		if covered[slot] {
			continue
		}
		var withKeys []*cmNode
		for _, n := range m.nodes {
			if n.replica || n.replicate != "" {
				continue
			}
			v, ok := m.command(n, nil, "CLUSTER", "GETKEYSINSLOT", strconv.Itoa(slot), "1")
			if !ok {
				return -1
			}
			if len(v.Elems) > 0 {
				withKeys = append(withKeys, n)
			}
		}
		holders[slot] = withKeys
		switch len(withKeys) {
		case 0:
			none = append(none, slot)
		case 1:
			single = append(single, slot)
		default:
			multi = append(multi, slot)
		}
	}

	// Like redis-cli, every fix of coverage asks, even with --cluster-yes.
	fixed := 0
	if len(none) > 0 {
		m.printf("The following uncovered slots have no keys across the cluster:\n")
		m.printSlotsList(none)
		if m.confirm("Fix these slots by covering with a random node?", true) {
			for _, s := range none {
				n := m.randomMaster()
				if n == nil {
					return -1
				}
				m.log(cmInfo, ">>> Covering slot %d with %s:%d\n", s, n.ip, n.port)
				if !m.setSlotOwner(n, s, false) {
					return -1
				}
				n.setSlot(s, true)
				fixed++
			}
		}
	}
	if len(single) > 0 {
		m.printf("The following uncovered slots have keys in just one node:\n")
		m.printSlotsList(single)
		if m.confirm("Fix these slots by covering with those nodes?", true) {
			for _, s := range single {
				n := holders[s][0]
				m.log(cmInfo, ">>> Covering slot %d with %s:%d\n", s, n.ip, n.port)
				if !m.setSlotOwner(n, s, false) {
					return -1
				}
				n.setSlot(s, true)
				fixed++
			}
		}
	}
	if len(multi) > 0 {
		m.printf("The following uncovered slots have keys in multiple nodes:\n")
		m.printSlotsList(multi)
		if m.confirm("Fix these slots by moving keys into a single node?", true) {
			for _, s := range multi {
				target := m.nodeWithMostKeysInSlot(holders[s], s, nil)
				if target == nil {
					return -1
				}
				m.log(cmInfo, ">>> Covering slot %d moving keys to %s:%d\n", s, target.ip, target.port)
				if !m.setSlotOwner(target, s, true) {
					return -1
				}
				target.setSlot(s, true)
				for _, src := range holders[s] {
					if src == target {
						continue
					}
					// Assign the slot to the target in the source, and set
					// it importing there (though keys leave it) so that
					// MIGRATE gets no redirection.
					if !m.setSlot(src, target, s, "NODE", nil) || !m.setSlot(src, target, s, "IMPORTING", nil) {
						return -1
					}
					if !m.moveSlot(src, target, s, moveVerbose|moveCold, nil) {
						return -1
					}
					if !m.clearSlotStatus(src, s) {
						return -1
					}
				}
				fixed++
			}
		}
	}
	return fixed
}

// fixOpenSlot closes an open (migrating or importing) slot, handling the
// cases redis-cli does: a single migrating and importing pair, keys spread
// over importing nodes, one migrating node with several importing ones,
// and a migrating node whose keys are gone.
func (m *clusterManager) fixOpenSlot(slot int) bool {
	if m.unreachableWarning("open slots") {
		return false
	}
	m.log(cmInfo, ">>> Fixing open slot %d\n", slot)
	// Nodes claiming the slot, or holding keys in it.
	var owners []*cmNode
	for _, n := range m.nodes {
		if n.replica {
			continue
		}
		if n.slots[slot] {
			owners = append(owners, n)
			continue
		}
		count := m.countKeysInSlot(n, slot)
		if count < 0 {
			return false
		}
		if count > 0 {
			m.log(cmWarn, "*** Found keys about slot %d in non-owner node %s:%d!\n", slot, n.ip, n.port)
			owners = append(owners, n)
		}
	}
	var owner *cmNode
	if len(owners) == 1 {
		owner = owners[0]
	}

	var migrating, importing []*cmNode
	var migratingStr, importingStr []string
	for _, n := range m.nodes {
		if n.replica {
			continue
		}
		isMigrating := slices.ContainsFunc(n.migrating, func(o openSlot) bool { return o.slot == slot })
		isImporting := !isMigrating && slices.ContainsFunc(n.importing, func(o openSlot) bool { return o.slot == slot })
		switch {
		case isMigrating:
			migrating = append(migrating, n)
			migratingStr = append(migratingStr, n.addr())
		case isImporting:
			importing = append(importing, n)
			importingStr = append(importingStr, n.addr())
		case n != owner:
			// A node neither migrating nor importing but holding keys is
			// treated as importing.
			count := m.countKeysInSlot(n, slot)
			if count < 0 {
				return false
			}
			if count > 0 {
				m.log(cmWarn, "*** Found keys about slot %d in node %s:%d!\n", slot, n.ip, n.port)
				importing = append(importing, n)
				importingStr = append(importingStr, n.addr())
			}
		}
	}
	if len(migratingStr) > 0 {
		m.printf("Set as migrating in: %s\n", strings.Join(migratingStr, ","))
	}
	if len(importingStr) > 0 {
		m.printf("Set as importing in: %s\n", strings.Join(importingStr, ","))
	}

	// Without a single owner, pick the node with the most keys.
	if owner == nil {
		m.log(cmInfo, ">>> No single clear owner for the slot, selecting an owner by # of keys...\n")
		if owner = m.nodeWithMostKeysInSlot(m.nodes, slot, nil); owner == nil {
			m.log(cmErr, "[ERR] Can't select a slot owner. Impossible to fix.\n")
			return false
		}
		m.log(cmWarn, "*** Configuring %s:%d as the slot owner\n", owner.ip, owner.port)
		if !m.clearSlotStatus(owner, slot) || !m.setSlotOwner(owner, slot, false) {
			return false
		}
		owner.setSlot(slot, true)
		migrating = removeNode(migrating, owner)
		importing = removeNode(importing, owner)
	}

	// With several owners, keep one and make the others importing, which
	// the cases below then handle.
	if len(owners) > 1 {
		for _, n := range owners {
			if n == owner {
				continue
			}
			if !m.delSlot(n, slot, true) {
				return false
			}
			n.setSlot(slot, false)
			if !m.setSlot(n, owner, slot, "node", nil) || !m.setSlot(n, owner, slot, "importing", nil) {
				return false
			}
			importing = append(removeNode(importing, n), n)
			migrating = removeNode(migrating, n)
		}
	}

	switch {
	case len(migrating) == 1 && len(importing) == 1:
		// Case 1: one migrating and one importing node: finish the move.
		src, dst := migrating[0], importing[0]
		m.log(cmInfo, ">>> Case 1: Moving slot %d from %s:%d to %s:%d\n", slot, src.ip, src.port, dst.ip, dst.port)
		return m.moveSlot(src, dst, slot, moveVerbose|moveUpdate, nil)

	case len(migrating) == 0 && len(importing) > 0:
		// Case 2: nodes importing the slot after a restart, say: move all
		// their keys to the owner.
		m.log(cmInfo, ">>> Case 2: Moving all the %d slot keys to its owner %s:%d\n", slot, owner.ip, owner.port)
		for _, n := range importing {
			if n == owner {
				continue
			}
			if !m.moveSlot(n, owner, slot, moveVerbose|moveCold, nil) {
				return false
			}
			m.log(cmInfo, ">>> Setting %d as STABLE in %s:%d\n", slot, n.ip, n.port)
			if !m.clearSlotStatus(n, slot) {
				return false
			}
		}
		// A cold move changes no slot map: tell every master the owner.
		for _, n := range m.nodes {
			if n == owner || n.replica {
				continue
			}
			if !m.setSlot(n, owner, slot, "NODE", nil) {
				return false
			}
		}
		return true

	case len(migrating) == 1 && len(importing) > 1:
		// Case 3: one migrating node, several importing ones without keys.
		src := migrating[0]
		var targetID string
		for _, o := range src.migrating {
			if o.slot == slot {
				targetID = o.peer
				break
			}
		}
		var dst *cmNode
		for _, n := range importing {
			if m.countKeysInSlot(n, slot) > 0 {
				return m.unhandledOpenSlot(migratingStr, importingStr, owner)
			}
			if n.name == targetID {
				dst = n
			}
		}
		if dst != nil {
			m.log(cmInfo, ">>> Case 3: Moving slot %d from %s:%d to %s:%d and closing it on all the other importing nodes.\n",
				slot, src.ip, src.port, dst.ip, dst.port)
			if !m.moveSlot(src, dst, slot, moveVerbose, nil) {
				return false
			}
			for _, n := range importing {
				if n != dst && !m.clearSlotStatus(n, slot) {
					return false
				}
			}
			return true
		}
		m.log(cmInfo, ">>> Case 3: Closing slot %d on both migrating and importing nodes.\n", slot)
		if !m.clearSlotStatus(src, slot) {
			return false
		}
		for _, n := range importing {
			if !m.clearSlotStatus(n, slot) {
				return false
			}
		}
		return true
	}

	// Case 4: a migrating node and no importing one; close the slot if the
	// node owns it or has no keys left in it (an interrupted reshard).
	closeIt := len(importing) == 0 && len(migrating) == 1
	if closeIt && owner != migrating[0] {
		v, ok := m.command(migrating[0], nil, "CLUSTER", "GETKEYSINSLOT", strconv.Itoa(slot), "10")
		if !ok {
			return false
		}
		closeIt = len(v.Elems) == 0
	}
	if !closeIt {
		return m.unhandledOpenSlot(migratingStr, importingStr, owner)
	}
	n := migrating[0]
	m.log(cmInfo, ">>> Case 4: Closing slot %d on %s:%d\n", slot, n.ip, n.port)
	return m.clearSlotStatus(n, slot)
}

// unhandledOpenSlot reports an open slot fix cannot close.
func (m *clusterManager) unhandledOpenSlot(migrating, importing []string, owner *cmNode) bool {
	m.log(cmErr, "[ERR] Sorry, distcache-cli can't fix this slot yet (work in progress). Slot is set as migrating in %s, as importing in %s, owner is %s:%d\n",
		strings.Join(migrating, ","), strings.Join(importing, ","), owner.ip, owner.port)
	return false
}

// removeNode returns list without n.
func removeNode(list []*cmNode, n *cmNode) []*cmNode {
	return slices.DeleteFunc(list, func(x *cmNode) bool { return x == n })
}

// fixMultipleSlotOwners keeps the owner with the most keys and moves the
// slot, and any keys, from the other masters to it.
func (m *clusterManager) fixMultipleSlotOwners(slot int, owners []*cmNode) bool {
	m.log(cmInfo, ">>> Fixing multiple owners for slot %d...\n", slot)
	owner := m.nodeWithMostKeysInSlot(owners, slot, nil)
	if owner == nil {
		owner = owners[0]
	}
	m.log(cmInfo, ">>> Setting slot %d owner: %s:%d\n", slot, owner.ip, owner.port)
	if !m.setSlotOwner(owner, slot, false) {
		return false
	}
	for _, n := range m.nodes {
		if n == owner || n.replica {
			continue
		}
		count := m.countKeysInSlot(n, slot)
		if count < 0 {
			return false
		}
		m.delSlot(n, slot, true)
		if !m.setSlot(n, owner, slot, "node", nil) {
			return false
		}
		if count > 0 && !m.moveSlot(n, owner, slot, moveVerbose|moveCold, nil) {
			return false
		}
	}
	return true
}
