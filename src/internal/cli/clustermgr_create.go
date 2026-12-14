// --cluster create: split the 16384 slots among the first nodes, make the
// rest their replicas (keeping a replica off its master's host where
// possible), introduce the nodes with CLUSTER MEET and wait until they all
// agree, as redis-cli does.

package cli

import (
	"context"
	"net"
	"slices"
	"strconv"
	"time"
)

// create builds a new cluster from empty nodes.
func (m *clusterManager) create(args []string) bool {
	for _, a := range args {
		ip, port, _, ok := parseNodeAddress(a)
		if !ok {
			_, _ = m.errw.Write([]byte("Invalid address format: " + a + "\n"))
			return false
		}
		n := newCMNode(ip, port, 0)
		if !m.connect(n) {
			return false
		}
		m.nodes = append(m.nodes, n)
		if ok, errMsg := m.isCluster(n); !ok {
			m.printNotClusterNode(n, errMsg)
			return false
		}
		if _, errMsg, ok := m.loadInfo(n, false); !ok {
			if errMsg != "" {
				m.printReplyError(n, errMsg)
			}
			return false
		}
		if ok, errMsg := m.isEmpty(n); !ok {
			m.printNotEmpty(n, errMsg)
			return false
		}
	}
	replicas := max(m.opts.Replicas, 0)
	mastersCount := len(m.nodes) / (replicas + 1)
	if mastersCount < 3 {
		m.log(cmErr, "*** ERROR: Invalid configuration for cluster creation.\n"+
			"*** DistCache Cluster requires at least 3 master nodes.\n"+
			"*** This is not possible with %d nodes and %d replicas per node.", len(m.nodes), replicas)
		m.log(cmErr, "\n*** At least %d nodes are required.\n", 3*(replicas+1))
		return false
	}
	m.log(cmInfo, ">>> Performing hash slots allocation on %d nodes...\n", len(m.nodes))
	interleaved, byHost := interleaveByHost(m.nodes)
	masters := interleaved[:mastersCount]
	for i, r := range allocateSlots(mastersCount) {
		m.printf("Master[%d] -> Slots %d - %d\n", i, r[0], r[1])
		for s := r[0]; s <= r[1]; s++ {
			masters[i].setSlot(s, true)
		}
		masters[i].dirty = true
	}
	m.assignReplicas(masters, interleaved[mastersCount:], replicas)
	m.optimizeAntiAffinity(byHost)
	m.showNodes()
	if !m.confirm("Can I set the above configuration?", false) {
		return true
	}
	for _, n := range m.nodes {
		if ok, errMsg := m.flushNodeConfig(n); !ok && n.dirty && n.replicate == "" {
			if errMsg != "" {
				m.printReplyError(n, errMsg)
			}
			return false
		}
	}
	m.log(cmInfo, ">>> Nodes configuration updated\n")
	m.log(cmInfo, ">>> Assign a different config epoch to each node\n")
	for i, n := range m.nodes {
		_, _ = m.command(n, new(string), "CLUSTER", "SET-CONFIG-EPOCH", strconv.Itoa(i+1))
	}
	m.log(cmInfo, ">>> Sending CLUSTER MEET messages to join the cluster\n")
	first := m.nodes[0]
	firstIP, ok := m.resolve(first.ip)
	if !ok {
		_, _ = m.errw.Write([]byte("Invalid IP address or hostname specified: " + first.ip + "\n"))
		return false
	}
	for _, n := range m.nodes[1:] {
		if !m.meet(n, first, firstIP) {
			return false
		}
	}
	// Give the join a second to start, so that the wait does not find all
	// the nodes agreeing because they are all still alone.
	cmSleep(time.Second)
	m.waitForClusterJoin()
	// Replicas could not follow masters they did not know yet: retry now.
	for _, n := range m.nodes {
		if !n.dirty {
			continue
		}
		if ok, errMsg := m.flushNodeConfig(n); !ok && n.replicate == "" {
			if errMsg != "" {
				m.printReplyError(n, errMsg)
			}
			return false
		}
	}
	for _, n := range m.nodes[1:] {
		n.conn.Close()
		n.conn = nil
	}
	m.nodes = nil
	if !m.loadFromNode(first) {
		return false
	}
	m.checkCluster(false)
	return true
}

// interleaveByHost groups nodes by IP and orders them round-robin across
// the hosts (first node of each host, then the second, ...), so that the
// masters taken from the front land on different hosts.
func interleaveByHost(nodes []*cmNode) (interleaved []*cmNode, byHost [][]*cmNode) {
	index := map[string]int{}
	for _, n := range nodes {
		i, ok := index[n.ip]
		if !ok {
			i = len(byHost)
			index[n.ip] = i
			byHost = append(byHost, nil)
		}
		byHost[i] = append(byHost[i], n)
	}
	next := make([]int, len(byHost))
	for len(interleaved) < len(nodes) {
		for i, host := range byHost {
			if next[i] < len(host) {
				interleaved = append(interleaved, host[next[i]])
				next[i]++
			}
		}
	}
	return interleaved, byHost
}

// allocateSlots splits the slots into masters contiguous ranges with
// redis-cli's arithmetic (single-precision steps, rounded ends; the last
// range ends at 16383).
func allocateSlots(masters int) [][2]int {
	perNode := float32(clusterSlots) / float32(masters)
	out := make([][2]int, 0, masters)
	first, cursor := 0, float32(0)
	for i := range masters {
		last := int(roundHalfAway(float64(cursor + perNode - 1)))
		if last > clusterSlots || i == masters-1 {
			last = clusterSlots - 1
		}
		last = max(last, first)
		out = append(out, [2]int{first, last})
		first = last + 1
		cursor += perNode
	}
	return out
}

// roundHalfAway rounds halves away from zero, like C's lround.
func roundHalfAway(f float64) float64 {
	if f < 0 {
		return -float64(int64(-f + 0.5))
	}
	return float64(int64(f + 0.5))
}

// assignReplicas gives each master up to replicas replicas from pool,
// preferring a node on another host, then hands out any nodes left one
// per master ("Adding extra replicas...").
func (m *clusterManager) assignReplicas(masters, pool []*cmNode, replicas int) {
	pool = slices.Clone(pool)
	// Rotating the list sometimes helps to get better initial anti-affinity
	// before the optimizer runs.
	if len(pool) > 1 {
		pool = append(pool[1:], pool[0])
	}
	available := len(pool)
	for extra := false; ; extra = true {
		for _, master := range masters {
			for assigned := 0; assigned < replicas && available > 0; {
				var replica *cmNode
				firstSameHost := -1
				for j, n := range pool {
					if n == nil {
						continue
					}
					if n.ip != master.ip {
						replica = n
						pool[j] = nil
						break
					}
					if firstSameHost < 0 {
						firstSameHost = j
					}
				}
				if replica == nil && firstSameHost >= 0 {
					replica = pool[firstSameHost]
					pool = pool[firstSameHost+1:]
				}
				if replica == nil {
					break
				}
				assigned++
				available--
				replica.replicate = master.name
				replica.dirty = true
				m.printf("Adding replica %s:%d to %s:%d\n", replica.ip, replica.port, master.ip, master.port)
				if extra {
					break
				}
			}
		}
		if extra || available == 0 {
			return
		}
		m.printf("Adding extra replicas...\n")
	}
}

// antiAffinityScore scores how badly replicas share hosts: 10000 for each
// replica on its master's host, 1 per node of a group of replicas of one
// master sharing a host. offenders lists one replica of each bad group.
func antiAffinityScore(byHost [][]*cmNode, nodes []*cmNode) (score int, offenders []*cmNode) {
	for _, host := range byHost {
		if len(host) == 0 {
			continue
		}
		ip := host[0].ip
		var order []string
		types := map[string]string{} // master ID -> "m" then one "s" per replica
		for _, n := range host {
			key := n.name
			if n.replicate != "" {
				key = n.replicate
			}
			t, seen := types[key]
			if !seen {
				order = append(order, key)
			}
			if n.replicate != "" {
				t += "s"
			} else {
				t = "m" + t
			}
			types[key] = t
		}
		for _, key := range order {
			t := types[key]
			if len(t) < 2 {
				continue
			}
			if t[0] == 'm' {
				score += 10000 * (len(t) - 1)
			} else {
				score += len(t)
			}
			for _, n := range nodes {
				if n.replicate == key && n.ip == ip {
					offenders = append(offenders, n)
					break
				}
			}
		}
	}
	return score, offenders
}

// optimizeAntiAffinity swaps the masters of random replica pairs, keeping
// swaps that do not make the score worse, to move replicas off their
// masters' hosts; then it reports how well that went.
func (m *clusterManager) optimizeAntiAffinity(byHost [][]*cmNode) {
	if score, _ := antiAffinityScore(byHost, m.nodes); score == 0 {
		return
	}
	m.log(cmInfo, ">>> Trying to optimize slaves allocation for anti-affinity\n")
	for iter := 500 * len(m.nodes); iter > 0; iter-- {
		score, offenders := antiAffinityScore(byHost, m.nodes)
		if score == 0 || len(offenders) == 0 {
			break
		}
		first := offenders[m.rng.IntN(len(offenders))]
		var others []*cmNode
		for _, n := range m.nodes {
			if n != first && n.replicate != "" {
				others = append(others, n)
			}
		}
		if len(others) == 0 {
			break
		}
		second := others[m.rng.IntN(len(others))]
		firstMaster, secondMaster := first.replicate, second.replicate
		first.replicate, first.dirty = secondMaster, true
		second.replicate, second.dirty = firstMaster, true
		if newScore, _ := antiAffinityScore(byHost, m.nodes); newScore > score {
			first.replicate, second.replicate = firstMaster, secondMaster
		}
	}
	switch score, _ := antiAffinityScore(byHost, m.nodes); {
	case score == 0:
		m.log(cmOK, "[OK] Perfect anti-affinity obtained!\n")
	case score >= 10000:
		m.log(cmWarn, "[WARNING] Some slaves are in the same host as their master\n")
	default:
		m.log(cmWarn, "[WARNING] Some slaves of the same master are in the same host\n")
	}
}

// flushNodeConfig sends n the configuration create planned for it: its
// slots, or the master to follow. An error leaves the node dirty: a
// replica is retried once the cluster has joined, a master fails create.
// (redis-cli clears a master's dirty flag even when ADDSLOTS fails and
// then goes on; failing here is a deliberate difference.)
func (m *clusterManager) flushNodeConfig(n *cmNode) (bool, string) {
	if !n.dirty {
		return false, ""
	}
	var errMsg string
	if n.replicate != "" {
		if _, ok := m.command(n, &errMsg, "CLUSTER", "REPLICATE", n.replicate); !ok {
			return false, errMsg
		}
	} else if !m.addSlots(n, &errMsg) {
		return false, errMsg
	}
	n.dirty = false
	return true, ""
}

// addSlots assigns n's planned slots with CLUSTER ADDSLOTSRANGE.
func (m *clusterManager) addSlots(n *cmNode, errp *string) bool {
	args := []string{"CLUSTER", "ADDSLOTSRANGE"}
	for s := 0; s < clusterSlots; s++ {
		if !n.slots[s] {
			continue
		}
		e := s
		for e+1 < clusterSlots && n.slots[e+1] {
			e++
		}
		args = append(args, strconv.Itoa(s), strconv.Itoa(e))
		s = e
	}
	if len(args) == 2 {
		return true
	}
	_, ok := m.command(n, errp, args...)
	return ok
}

// resolve returns host as an IP address: CLUSTER MEET takes no names.
func (m *clusterManager) resolve(host string) (string, bool) {
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), true
	}
	network := "ip"
	switch m.cli.opts.Network {
	case "tcp4":
		network = "ip4"
	case "tcp6":
		network = "ip6"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIP(ctx, network, host)
	if err != nil || len(ips) == 0 {
		return "", false
	}
	return ips[0].String(), true
}

// meet sends n CLUSTER MEET for first, with the bus port only when it is
// not the default client port + 10000.
func (m *clusterManager) meet(n, first *cmNode, firstIP string) bool {
	args := []string{"CLUSTER", "MEET", firstIP, strconv.Itoa(first.port)}
	if first.busPort != 0 && first.busPort != first.port+clusterPortIncr {
		args = append(args, strconv.Itoa(first.busPort))
	}
	_, ok := m.command(n, nil, args...)
	return ok
}
