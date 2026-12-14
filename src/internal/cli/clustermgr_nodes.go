// --cluster add-node, del-node, call and set-timeout: joining a new node
// (as a master, or as a replica with --cluster-slave), removing an empty
// one, running a command on every node, and changing cluster-node-timeout
// everywhere.

package cli

import (
	"strconv"
	"time"
)

// addNode joins the empty node args[0] to the cluster of args[1].
func (m *clusterManager) addNode(args []string) bool {
	refIP, refPort, ok := hostFromArgs(args[1:])
	if !ok {
		return m.invalidHost()
	}
	ip, port, ok := hostFromArgs(args[:1])
	if !ok {
		return m.invalidHost()
	}
	m.log(cmInfo, ">>> Adding node %s:%d to cluster %s:%d\n", ip, port, refIP, refPort)
	ref := newCMNode(refIP, refPort, 0)
	if !m.loadFromNode(ref) || !m.checkCluster(false) {
		return false
	}

	// Resolve the master first, to stop before touching the new node.
	var master *cmNode
	if m.opts.Slave {
		if id := m.opts.MasterID; id != "" {
			if master = m.nodeByName(id); master == nil {
				m.log(cmErr, "[ERR] No such master ID %s\n", id)
				return false
			}
		} else {
			if master = m.nodeWithLeastReplicas(nil); master == nil {
				m.log(cmErr, "[ERR] No master to replicate\n")
				return false
			}
			m.printf("Automatically selected master %s:%d\n", master.ip, master.port)
		}
	}

	n := newCMNode(ip, port, 0)
	if !m.connect(n) {
		m.log(cmErr, "[ERR] Sorry, can't connect to node %s:%d\n", ip, port)
		return false
	}
	first := m.nodes[0]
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

	// A new master gets the cluster's functions.
	if master == nil && !m.copyFunctions(ref, n) {
		return false
	}

	m.log(cmInfo, ">>> Send CLUSTER MEET to node %s:%d to make it join the cluster.\n", ip, port)
	firstIP, ok := m.resolve(first.ip)
	if !ok {
		_, _ = m.errw.Write([]byte("Invalid IP address or hostname specified: " + first.ip + "\n"))
		return false
	}
	if !m.meet(n, first, firstIP) {
		return false
	}
	if master != nil {
		cmSleep(time.Second)
		m.waitForClusterJoin()
		m.log(cmInfo, ">>> Configure node as replica of %s:%d.\n", master.ip, master.port)
		if _, ok := m.command(n, nil, "CLUSTER", "REPLICATE", master.name); !ok {
			return false
		}
	}
	m.log(cmOK, "[OK] New node added correctly.\n")
	return true
}

// copyFunctions loads the functions of ref into the new node n with
// FUNCTION DUMP and FUNCTION RESTORE. A ref that cannot dump is skipped; a
// new node that has functions already is refused.
func (m *clusterManager) copyFunctions(ref, n *cmNode) bool {
	m.log(cmInfo, ">>> Getting functions from cluster\n")
	var errMsg string
	dump, ok := m.command(ref, &errMsg, "FUNCTION", "DUMP")
	if !ok {
		m.log(cmInfo, ">>> Failed retrieving Functions from the cluster, skip this step as the server version does not support function command (error = '%s')\n", errMsg)
		return true
	}
	m.log(cmInfo, ">>> Send FUNCTION LIST to %s:%d to verify there is no functions in it\n", n.ip, n.port)
	list, ok := m.command(n, &errMsg, "FUNCTION", "LIST")
	if !ok {
		m.log(cmErr, ">>> Failed on CLUSTER LIST (error = '%s')\r\n", errMsg)
		return false
	}
	if len(list.Elems) > 0 {
		m.log(cmErr, ">>> New node already contains functions and can not be added to the cluster. Use FUNCTION FLUSH and try again.\r\n")
		return false
	}
	m.log(cmInfo, ">>> Send FUNCTION RESTORE to %s:%d\n", n.ip, n.port)
	if _, ok := m.command(n, &errMsg, "FUNCTION", "RESTORE", string(dump.Str)); !ok {
		m.log(cmErr, ">>> Failed loading functions to the new node (error = '%s')\r\n", errMsg)
		return false
	}
	return true
}

// delNode removes the empty node args[1] from the cluster of args[0]:
// its replicas move to the master with the fewest, every other node
// forgets it, and it is reset.
func (m *clusterManager) delNode(args []string) bool {
	ip, port, ok := hostFromArgs(args[:1])
	if !ok {
		return m.invalidHost()
	}
	id := args[1]
	m.log(cmInfo, ">>> Removing node %s from cluster %s:%d\n", id, ip, port)
	if !m.loadFromNode(newCMNode(ip, port, 0)) {
		return false
	}
	node := m.nodeByName(id)
	if node == nil {
		m.log(cmErr, "[ERR] No such node ID %s\n", id)
		return false
	}
	if node.slotsCount != 0 {
		m.log(cmErr, "[ERR] Node %s:%d is not empty! Reshard data away and try again.\n", node.ip, node.port)
		return false
	}
	m.log(cmInfo, ">>> Sending CLUSTER FORGET messages to the cluster...\n")
	for _, n := range m.nodes {
		if n == node {
			continue
		}
		if n.replicate != "" && n.replicate == node.name {
			// Give the replica of the leaving node another master.
			master := m.nodeWithLeastReplicas(node)
			if master == nil {
				m.log(cmErr, "[ERR] No master to move %s:%d to\n", n.ip, n.port)
				return false
			}
			m.log(cmInfo, ">>> %s:%d as replica of %s:%d\n", n.ip, n.port, master.ip, master.port)
			if _, ok := m.command(n, nil, "CLUSTER", "REPLICATE", master.name); !ok {
				return false
			}
		}
		if _, ok := m.command(n, nil, "CLUSTER", "FORGET", node.name); !ok {
			return false
		}
	}
	m.log(cmInfo, ">>> Sending CLUSTER RESET SOFT to the deleted node.\n")
	_, ok = m.command(node, nil, "CLUSTER", "RESET", "SOFT")
	return ok
}

// call runs a command on every node (or only masters or replicas) and
// prints each reply raw, after the node's address.
func (m *clusterManager) call(args []string) bool {
	ip, port, ok := hostFromArgs(args[:1])
	if !ok {
		return m.invalidHost()
	}
	if !m.loadFromNode(newCMNode(ip, port, 0)) {
		return false
	}
	cmd := args[1:]
	m.log(cmInfo, ">>> Calling")
	for _, a := range cmd {
		m.printf(" %s", a)
	}
	m.printf("\n")
	raw := NewFormatter(OutputRaw)
	raw.BulkDelimiter = m.cli.format.BulkDelimiter
	for _, n := range m.nodes {
		if (m.opts.OnlyMasters && n.replicate != "") || (m.opts.OnlyReplicas && n.replicate == "") {
			continue
		}
		if n.conn == nil && !m.connect(n) {
			continue
		}
		v, err := n.conn.Do(cmd...)
		if err != nil {
			m.printf("%s:%d: Failed!\n", n.ip, n.port)
			continue
		}
		m.printf("%s:%d: %s\n", n.ip, n.port, raw.formatRaw(v))
	}
	return true
}

// setTimeout sets cluster-node-timeout on every node and saves it with
// CONFIG REWRITE.
func (m *clusterManager) setTimeout(args []string) bool {
	ip, port, ok := hostFromArgs(args[:1])
	if !ok {
		return m.invalidHost()
	}
	timeout, _ := strconv.Atoi(args[1])
	if timeout < 100 {
		_, _ = m.errw.Write([]byte("Setting a node timeout of less than 100 milliseconds is a bad idea.\n"))
		return false
	}
	if !m.loadFromNode(newCMNode(ip, port, 0)) {
		return false
	}
	okCount, errCount := 0, 0
	m.log(cmInfo, ">>> Reconfiguring node timeout in every cluster node...\n")
	for _, n := range m.nodes {
		var errMsg string
		_, ok := m.command(n, &errMsg, "CONFIG", "SET", "cluster-node-timeout", strconv.Itoa(timeout))
		if ok {
			_, ok = m.command(n, &errMsg, "CONFIG", "REWRITE")
		}
		if !ok {
			m.log(cmErr, "ERR setting node-timeout for %s:%d: %s\n", n.ip, n.port, errMsg)
			errCount++
			continue
		}
		m.log(cmWarn, "*** New timeout set for %s:%d\n", n.ip, n.port)
		okCount++
	}
	m.log(cmInfo, ">>> New node timeout set. %d OK, %d ERR.\n", okCount, errCount)
	return true
}
