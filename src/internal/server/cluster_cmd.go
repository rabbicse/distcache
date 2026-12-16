// The CLUSTER command, with the replies of Redis 8.4 in RESP2 and RESP3.

package server

import (
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/cluster"
	"github.com/rabbicse/distcache/src/internal/resp"
)

// clusterSubArity is the arity of each CLUSTER subcommand, as in Redis's
// command table: the whole argument count, negative for a minimum.
var clusterSubArity = map[string]int{
	"addslots": -3, "addslotsrange": -4, "bumpepoch": 2, "count-failure-reports": 3,
	"countkeysinslot": 3, "delslots": -3, "delslotsrange": -4, "failover": -2,
	"flushslots": 2, "forget": 3, "getkeysinslot": 4, "help": 2, "info": 2,
	"keyslot": 3, "links": 2, "meet": -4, "myid": 2, "myshardid": 2, "nodes": 2,
	"replicas": 3, "replicate": 3, "reset": -2, "saveconfig": 2,
	"set-config-epoch": 3, "setslot": -4, "shards": 2, "slaves": 3, "slots": 2,
}

// clusterHelp is the reply of CLUSTER HELP between its header and the
// closing HELP entry: Redis 8.4's clusterCommandHelp followed by its
// extended help, word for word. It lists SLOT-STATS and MIGRATION, which
// DistCache does not implement, so the reply matches Redis's.
var clusterHelp = []string{
	"COUNTKEYSINSLOT <slot>",
	"    Return the number of keys in <slot>.",
	"GETKEYSINSLOT <slot> <count>",
	"    Return key names stored by current node in a slot.",
	"INFO",
	"    Return information about the cluster.",
	"KEYSLOT <key>",
	"    Return the hash slot for <key>.",
	"MYID",
	"    Return the node id.",
	"MYSHARDID",
	"    Return the node's shard id.",
	"NODES",
	"    Return cluster configuration seen by node. Output format:",
	"    <id> <ip:port@bus-port[,hostname]> <flags> <master> <pings> <pongs> <epoch> <link> <slot> ...",
	"REPLICAS <node-id>",
	"    Return <node-id> replicas.",
	"SLOTS",
	"    Return information about slots range mappings. Each range is made of:",
	"    start, end, master and replicas IP addresses, ports and ids",
	"SLOT-STATS",
	"    Return an array of slot usage statistics for slots assigned to the current node.",
	"SHARDS",
	"    Return information about slot range mappings and the nodes associated with them.",
	"ADDSLOTS <slot> [<slot> ...]",
	"    Assign slots to current node.",
	"ADDSLOTSRANGE <start slot> <end slot> [<start slot> <end slot> ...]",
	"    Assign slots which are between <start-slot> and <end-slot> to current node.",
	"BUMPEPOCH",
	"    Advance the cluster config epoch.",
	"COUNT-FAILURE-REPORTS <node-id>",
	"    Return number of failure reports for <node-id>.",
	"DELSLOTS <slot> [<slot> ...]",
	"    Delete slots information from current node.",
	"DELSLOTSRANGE <start slot> <end slot> [<start slot> <end slot> ...]",
	"    Delete slots information which are between <start-slot> and <end-slot> from current node.",
	"FAILOVER [FORCE|TAKEOVER]",
	"    Promote current replica node to being a master.",
	"FORGET <node-id>",
	"    Remove a node from the cluster.",
	"FLUSHSLOTS",
	"    Delete current node own slots information.",
	"MEET <ip> <port> [<bus-port>]",
	"    Connect nodes into a working cluster.",
	"REPLICATE <node-id>",
	"    Configure current node as replica to <node-id>.",
	"RESET [HARD|SOFT]",
	"    Reset current node (default: soft).",
	"SET-CONFIG-EPOCH <epoch>",
	"    Set config epoch of current node.",
	"SETSLOT <slot> (IMPORTING <node-id>|MIGRATING <node-id>|STABLE|NODE <node-id>)",
	"    Set slot state.",
	"SAVECONFIG",
	"    Force saving cluster configuration on disk.",
	"LINKS",
	"    Return information about all network links between this node and its peers.",
	"    Output format is an array where each array element is a map containing attributes of a link",
	"MIGRATION IMPORT <start-slot end-slot [start-slot end-slot ...]> |",
	"          STATUS [ID <task-id> | ALL] | CANCEL [ID <task-id> | ALL]",
	"    Start, monitor and cancel slot migration.",
}

// cmdCluster is CLUSTER <subcommand>. With cluster mode off every
// subcommand fails, as in Redis.
func cmdCluster(c *Ctx) {
	cl := c.server.cluster
	if cl == nil {
		c.Err(errClusterOff)
		return
	}
	sub := strings.ToLower(c.Arg(1))
	arity, ok := clusterSubArity[sub]
	if !ok {
		c.UnknownSub()
		return
	}
	if n := len(c.Args); (arity > 0 && n != arity) || (arity < 0 && n < -arity) {
		c.WrongSubArgs()
		return
	}
	s := c.server
	switch sub {
	case "help":
		c.writeHelp("CLUSTER", clusterHelp)
	case "info":
		c.W.WriteVerbatim(cl.InfoText(), "txt")
	case "nodes":
		c.W.WriteVerbatim(cl.NodesText(c.overTLS()), "txt")
	case "myid":
		c.W.WriteBulkString(cl.MyID())
	case "myshardid":
		c.W.WriteBulkString(cl.MyShardID())
	case "keyslot":
		c.W.WriteInt(int64(cluster.SlotBytes(c.Args[2])))
	case "countkeysinslot":
		slot, ok := parseInt(c.Args[2])
		if !ok {
			c.Err(errNotInt)
			return
		}
		if slot < 0 || slot >= cluster.NumSlots {
			c.Err("ERR Invalid slot")
			return
		}
		c.W.WriteInt(int64(s.countKeysInSlot(int(slot))))
	case "getkeysinslot":
		slot, ok := parseInt(c.Args[2])
		if !ok {
			c.Err(errNotInt)
			return
		}
		count, ok := parseInt(c.Args[3])
		if !ok {
			c.Err(errNotInt)
			return
		}
		if slot < 0 || slot >= cluster.NumSlots || count < 0 {
			c.Err("ERR Invalid slot or number of keys")
			return
		}
		c.W.WriteStrings(s.keysInSlot(int(slot), count))
	case "slots":
		writeClusterSlots(c.W, cl.Slots(c.overTLS()))
	case "shards":
		writeClusterShards(c.W, cl.Shards())
	case "links":
		writeClusterLinks(c.W, cl.Links())
	case "replicas", "slaves":
		lines, err := cl.Replicas(c.Arg(2), c.overTLS())
		if err != nil {
			c.Err(err.Error())
			return
		}
		c.W.WriteStrings(lines)
	case "count-failure-reports":
		n, err := cl.CountFailureReports(c.Arg(2))
		if err != nil {
			c.Err(err.Error())
			return
		}
		c.W.WriteInt(int64(n))
	case "meet":
		clusterMeet(c, cl)
	case "addslots", "delslots":
		slots := make([]int, 0, len(c.Args)-2)
		for i := 2; i < len(c.Args); i++ {
			slot, err := cluster.ParseSlot(c.Arg(i))
			if err != nil {
				c.Err(err.Error())
				return
			}
			slots = append(slots, slot)
		}
		clusterReply(c, clusterSlotsOp(cl, sub == "delslots", slots))
	case "addslotsrange", "delslotsrange":
		if len(c.Args)%2 == 1 {
			c.WrongSubArgs()
			return
		}
		var slots []int
		for i := 2; i < len(c.Args); i += 2 {
			start, err := cluster.ParseSlot(c.Arg(i))
			if err != nil {
				c.Err(err.Error())
				return
			}
			end, err := cluster.ParseSlot(c.Arg(i + 1))
			if err != nil {
				c.Err(err.Error())
				return
			}
			if start > end {
				c.Err(cluster.SlotRangeError(start, end).Error())
				return
			}
			for slot := start; slot <= end; slot++ {
				slots = append(slots, slot)
			}
		}
		clusterReply(c, clusterSlotsOp(cl, sub == "delslotsrange", slots))
	case "flushslots":
		clusterReply(c, cl.FlushSlots(s.clusterHasKeys()))
	case "setslot":
		clusterSetSlot(c, cl)
	case "forget":
		clusterReply(c, cl.Forget(c.Arg(2)))
	case "replicate":
		clusterReply(c, cl.Replicate(c.Arg(2), s.clusterHasKeys()))
	case "reset":
		hard := false
		if len(c.Args) > 3 {
			c.WrongSubArgs()
			return
		}
		if len(c.Args) == 3 {
			switch {
			case c.Is(2, "hard"):
				hard = true
			case c.Is(2, "soft"):
			default:
				c.SyntaxErr()
				return
			}
		}
		flush, err := cl.Reset(hard, s.clusterHasKeys())
		if err == nil && flush {
			s.flushForClusterReset()
		}
		clusterReply(c, err)
	case "failover":
		mode := cluster.FailoverDefault
		if len(c.Args) > 3 {
			c.WrongSubArgs()
			return
		}
		if len(c.Args) == 3 {
			switch {
			case c.Is(2, "force"):
				mode = cluster.FailoverForce
			case c.Is(2, "takeover"):
				mode = cluster.FailoverTakeover
			default:
				c.SyntaxErr()
				return
			}
		}
		clusterReply(c, cl.Failover(mode))
	case "set-config-epoch":
		epoch, ok := parseInt(c.Args[2])
		if !ok {
			c.Err(errNotInt)
			return
		}
		clusterReply(c, cl.SetConfigEpoch(epoch))
	case "bumpepoch":
		bumped, epoch := cl.BumpEpoch()
		word := "STILL "
		if bumped {
			word = "BUMPED "
		}
		c.W.WriteSimple(word + strconv.FormatUint(epoch, 10))
	case "saveconfig":
		clusterReply(c, cl.SaveConfig())
	}
}

// clusterReply answers OK, or the error of a cluster operation.
func clusterReply(c *Ctx, err error) {
	if err != nil {
		c.Err(err.Error())
		return
	}
	c.W.WriteOK()
}

// clusterSlotsOp is ADDSLOTS (del false) or DELSLOTS of slots.
func clusterSlotsOp(cl *cluster.Cluster, del bool, slots []int) error {
	if del {
		return cl.DelSlots(slots)
	}
	return cl.AddSlots(slots)
}

// clusterMeet is CLUSTER MEET ip port [bus-port].
func clusterMeet(c *Ctx, cl *cluster.Cluster) {
	if len(c.Args) > 5 {
		c.Err("ERR unknown subcommand or wrong number of arguments for '" + truncate(c.Arg(1), 128) + "'. Try CLUSTER HELP.")
		return
	}
	port, ok := parseInt(c.Args[3])
	if !ok {
		c.Err("ERR Invalid base port specified: " + c.Arg(3))
		return
	}
	bus := int64(0) // port + 10000
	if len(c.Args) == 5 {
		if bus, ok = parseInt(c.Args[4]); !ok {
			c.Err("ERR Invalid bus port specified: " + c.Arg(4))
			return
		}
	}
	invalid := port <= 0 || port > 65535 || bus > 65535 || (len(c.Args) == 5 && bus <= 0)
	if invalid || cl.Meet(c.Arg(2), int(port), int(bus)) != nil {
		c.Err("ERR Invalid node address specified: " + c.Arg(2) + ":" + c.Arg(3))
		return
	}
	c.W.WriteOK()
}

// clusterSetSlot is CLUSTER SETSLOT slot IMPORTING|MIGRATING|NODE node-id
// and CLUSTER SETSLOT slot STABLE.
func clusterSetSlot(c *Ctx, cl *cluster.Cluster) {
	if cl.Snapshot().IsReplica() {
		c.Err(cluster.ErrSetSlotReplica.Error())
		return
	}
	slot, err := cluster.ParseSlot(c.Arg(2))
	if err != nil {
		c.Err(err.Error())
		return
	}
	n := len(c.Args)
	switch {
	case c.Is(3, "migrating") && n == 5:
		clusterReply(c, cl.SetSlotMigrating(slot, c.Arg(4)))
	case c.Is(3, "importing") && n == 5:
		clusterReply(c, cl.SetSlotImporting(slot, c.Arg(4)))
	case c.Is(3, "stable") && n == 4:
		clusterReply(c, cl.SetSlotStable(slot))
	case c.Is(3, "node") && n == 5:
		clusterReply(c, cl.SetSlotNode(slot, c.Arg(4), c.server.countKeysInSlot(slot)))
	default:
		c.Err("ERR Invalid CLUSTER SETSLOT action or number of arguments. Try CLUSTER HELP")
	}
}

// writeClusterSlotNode writes one node of a CLUSTER SLOTS range: its IP,
// port, ID and a map of further endpoints, empty here as in Redis when
// cluster-preferred-endpoint-type is ip and no hostname is set.
func writeClusterSlotNode(w *resp.Writer, n cluster.SlotNode) {
	w.WriteArrayLen(4)
	w.WriteBulkString(n.IP)
	w.WriteInt(int64(n.Port))
	w.WriteBulkString(n.ID)
	w.WriteMapLen(0)
}

// writeClusterSlots writes the CLUSTER SLOTS reply.
func writeClusterSlots(w *resp.Writer, ranges []cluster.SlotRangeInfo) {
	w.WriteArrayLen(len(ranges))
	for _, r := range ranges {
		w.WriteArrayLen(3 + len(r.Replicas))
		w.WriteInt(int64(r.Start))
		w.WriteInt(int64(r.End))
		writeClusterSlotNode(w, r.Primary)
		for _, rep := range r.Replicas {
			writeClusterSlotNode(w, rep)
		}
	}
}

// writeClusterShards writes the CLUSTER SHARDS reply.
func writeClusterShards(w *resp.Writer, shards []cluster.ShardInfo) {
	w.WriteArrayLen(len(shards))
	for _, sh := range shards {
		w.WriteMapLen(2)
		w.WriteBulkString("slots")
		w.WriteArrayLen(2 * len(sh.Slots))
		for _, r := range sh.Slots {
			w.WriteInt(int64(r.Start))
			w.WriteInt(int64(r.End))
		}
		w.WriteBulkString("nodes")
		w.WriteArrayLen(len(sh.Nodes))
		for _, n := range sh.Nodes {
			// As in Redis, port and tls-port appear only for a port the
			// node has.
			fields := 6
			if n.Port != 0 {
				fields++
			}
			if n.TLSPort != 0 {
				fields++
			}
			w.WriteMapLen(fields)
			w.WriteBulkString("id")
			w.WriteBulkString(n.ID)
			if n.Port != 0 {
				w.WriteBulkString("port")
				w.WriteInt(int64(n.Port))
			}
			if n.TLSPort != 0 {
				w.WriteBulkString("tls-port")
				w.WriteInt(int64(n.TLSPort))
			}
			w.WriteBulkString("ip")
			w.WriteBulkString(n.IP)
			w.WriteBulkString("endpoint")
			w.WriteBulkString(n.Endpoint)
			w.WriteBulkString("role")
			w.WriteBulkString(n.Role)
			w.WriteBulkString("replication-offset")
			w.WriteInt(n.ReplOffset)
			w.WriteBulkString("health")
			w.WriteBulkString(n.Health)
		}
	}
}

// writeClusterLinks writes the CLUSTER LINKS reply.
func writeClusterLinks(w *resp.Writer, links []cluster.LinkInfo) {
	w.WriteArrayLen(len(links))
	for _, l := range links {
		w.WriteMapLen(6)
		w.WriteBulkString("direction")
		w.WriteBulkString(l.Direction)
		w.WriteBulkString("node")
		w.WriteBulkString(l.Node)
		w.WriteBulkString("create-time")
		w.WriteInt(l.CreateTime)
		w.WriteBulkString("events")
		w.WriteBulkString(l.Events)
		w.WriteBulkString("send-buffer-allocated")
		w.WriteInt(int64(l.SendBufferAllocated))
		w.WriteBulkString("send-buffer-used")
		w.WriteInt(int64(l.SendBufferUsed))
	}
}
