// Cluster mode routing: which commands this node serves, and the MOVED, ASK,
// TRYAGAIN, CROSSSLOT and CLUSTERDOWN replies for the others, as Redis 8.4's
// getNodeByQuery and clusterRedirectClient decide them.

package server

import (
	"bytes"
	"slices"
	"strconv"

	"github.com/rabbicse/distcache/src/internal/cluster"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// The fixed cluster redirection replies (without the leading "-").
const (
	errCrossSlot      = "CROSSSLOT Keys in request don't hash to the same slot"
	errTryAgain       = "TRYAGAIN Multiple keys request during rehashing of slot"
	errClusterDown    = "CLUSTERDOWN The cluster is down"
	errSlotUnbound    = "CLUSTERDOWN Hash slot not served"
	errClusterOff     = "ERR This instance has cluster support disabled"
	errSelectCluster  = "ERR SELECT is not allowed in cluster mode"
	errMoveCluster    = "ERR MOVE is not allowed in cluster mode"
	errSwapDBCluster  = "ERR SWAPDB is not allowed in cluster mode"
	errCopyDBCluster  = "ERR Copying to another database is not allowed in cluster mode"
	errReplicaOfClust = "ERR REPLICAOF not allowed in cluster mode."
	errFailoverClust  = "ERR FAILOVER not allowed in cluster mode. Use CLUSTER FAILOVER command instead."
	errNoClusterFlag  = "ERR Can not run script on cluster, 'no-cluster' flag is set."
	errScriptNonLocal = "ERR Script attempted to access a non local key in a cluster node"
	errScriptDown     = "ERR Script attempted to execute a command while the cluster is down"
	errScriptUnbound  = "ERR Script attempted to access a slot not served"
	errScriptCrossDec = "ERR Script attempted to access keys that do not hash to the same slot"
)

// redirect is the outcome of routing a command.
type redirect uint8

// The routing outcomes, as Redis's CLUSTER_REDIR_* codes.
const (
	redirNone redirect = iota
	redirCrossSlot
	redirUnbound
	redirDown
	redirTryAgain
	redirAsk
	redirMoved
)

// slotQuery collects the slot of a command's keys (or of all the commands of
// a transaction) and what routing needs to know about it. It lives on the
// caller's stack: routing a command does not allocate.
type slotQuery struct {
	s    *Server
	snap *cluster.Snapshot
	// locked says the caller already holds the shard locks (a script), so
	// key lookups must not lock again.
	locked bool
	// slot is the slot of the keys, -1 until the first key.
	slot  int
	route cluster.Route
	first []byte
	// multiple says the keys are not all the same key.
	multiple bool
	// migrating and importing say the slot is moving out of or into this
	// node; then missing and existing count the keys absent and present.
	migrating, importing bool
	missing, existing    int
	// channels says a shard channel command is involved: its channels are
	// routed like keys, but are not looked up and do not need the cluster
	// to be ok.
	channels bool
	code     redirect
	// tlsClient says the client is connected over TLS, which picks the
	// port a redirect names.
	tlsClient bool
}

// add routes one key, reporting false once the query has failed.
func (q *slotQuery) add(key []byte) bool {
	slot := int(cluster.SlotBytes(key))
	switch {
	case q.slot < 0:
		q.slot, q.first = slot, key
		q.route = q.snap.Route(uint16(slot))
		if q.route.Owner == cluster.OwnerNone {
			q.code = redirUnbound
			return false
		}
		if q.route.Owner == cluster.OwnerSelf && q.route.Migrating {
			q.migrating = true
		} else if q.route.Importing {
			q.importing = true
		}
	case slot != q.slot:
		q.code = redirCrossSlot
		return false
	case !q.multiple && !bytes.Equal(key, q.first):
		q.multiple = true
	}
	if (q.migrating || q.importing) && !q.channels {
		if q.exists(key) {
			q.existing++
		} else {
			q.missing++
		}
	}
	return true
}

// exists reports whether key is a live key of database 0.
func (q *slotQuery) exists(key []byte) bool {
	ks := q.s.keyspace
	db := storage.DB{KS: ks, Now: q.s.Now().UnixMilli()}
	if q.locked {
		return db.Exists(string(key))
	}
	i := ks.ShardOfBytes(key)
	ks.LockShard(i, false)
	ok := db.Exists(string(key))
	ks.UnlockShard(i, false)
	return ok
}

// addCommand routes the keys (or shard channels) of one command.
func (q *slotQuery) addCommand(cmd *Command, args [][]byte) bool {
	if cmd.shardChannels {
		q.channels = true
		last := len(args) - 1
		if cmd.Name == "spublish" {
			last = 1
		}
		for i := 1; i <= last; i++ {
			if !q.add(args[i]) {
				return false
			}
		}
		return true
	}
	if cmd.Keys == nil && cmd.LockKeys == nil {
		if cmd.First <= 0 {
			return true
		}
		last, step := cmd.Last, max(cmd.Step, 1)
		if last < 0 {
			last += len(args)
		}
		for i := cmd.First; i <= last && i < len(args); i += step {
			if !q.add(args[i]) {
				return false
			}
		}
		return true
	}
	pos, _ := cmd.KeyPositions(args)
	if cmd.LockKeys != nil {
		extra, _ := cmd.LockKeys(args)
		pos = append(slices.Clip(pos), extra...)
	}
	for _, p := range pos {
		if p < len(args) && !q.add(args[p]) {
			return false
		}
	}
	return true
}

// decide turns the collected facts into the routing outcome. readonly and
// asking are the client's READONLY and ASKING flags, write says the command
// (or a command of the transaction) writes, and migrate that it is MIGRATE.
func (q *slotQuery) decide(readonly, asking, write, migrate bool) redirect {
	if q.code != redirNone {
		return q.code
	}
	if q.slot < 0 {
		return redirNone // no keys: served anywhere
	}
	if !q.snap.OK() && !q.channels {
		return redirDown
	}
	if migrate && (q.migrating || q.importing) {
		return redirNone // MIGRATE moves keys of an open slot freely
	}
	if q.migrating && q.missing > 0 {
		if q.existing > 0 {
			return redirTryAgain
		}
		return redirAsk
	}
	if q.importing && asking {
		if q.multiple && q.missing > 0 {
			return redirTryAgain
		}
		return redirNone
	}
	if (readonly || q.channels) && !write && q.snap.IsReplica() && q.route.ReplicaOfOwner {
		return redirNone
	}
	if q.route.Owner != cluster.OwnerSelf {
		return redirMoved
	}
	return redirNone
}

// message is the error reply of a failed query.
func (q *slotQuery) message(code redirect) string {
	switch code {
	case redirCrossSlot:
		return errCrossSlot
	case redirUnbound:
		return errSlotUnbound
	case redirDown:
		return errClusterDown
	case redirTryAgain:
		return errTryAgain
	case redirAsk:
		return "ASK " + strconv.Itoa(q.slot) + " " + q.route.Target.AddrFor(q.tlsClient)
	case redirMoved:
		return "MOVED " + strconv.Itoa(q.slot) + " " + q.route.Node.AddrFor(q.tlsClient)
	}
	return ""
}

// clusterRedirect is the cluster check of processCommand, made for every
// command of a client other than the master link while cluster mode is on.
// It updates the client's ASKING state and returns the error reply that
// refuses the command, or "" when this node serves it.
func (s *Server) clusterRedirect(c *Client, cmd *Command, args [][]byte) string {
	exec := cmd.Name == "exec"
	c.askingCmd = c.asking
	if c.multi == nil || exec {
		// ASKING lasts one command, or until the transaction ends; the
		// ASKING command sets it again when it runs.
		c.asking = false
	}
	return s.clusterRoute(c, cmd, args)
}

// clusterRoute routes cmd for c with the ASKING state of the current command.
func (s *Server) clusterRoute(c *Client, cmd *Command, args [][]byte) string {
	q := slotQuery{s: s, snap: s.cluster.Snapshot(), slot: -1, tlsClient: c.overTLS}
	write := cmd.Has(FlagWrite)
	if cmd.Name == "exec" {
		if c.multi == nil {
			return ""
		}
		for _, qc := range c.multi.cmds {
			if !q.addCommand(qc.cmd, qc.args) {
				break
			}
			if qc.cmd.Has(FlagWrite) {
				write = true
			}
		}
	} else {
		q.addCommand(cmd, args)
	}
	code := q.decide(c.readonly, c.askingCmd || cmd.Has(FlagAsking), write, cmd.Name == "migrate")
	if code == redirNone {
		return ""
	}
	return q.message(code)
}

// clusterRejected sends the routing refusal msg for cmd and, inside a
// transaction, fails it: EXEC discards it, any other command makes EXEC
// abort.
func (s *Server) clusterRejected(c *Client, cmd *Command, msg string) {
	s.stats.errorReplies.Add(1)
	cmd.Rejected.Add(1)
	if c.multi == nil {
		return
	}
	if cmd.Name == "exec" {
		c.multi = nil
		c.multiLen.Store(-1)
		s.watches.unwatchAll(c)
		return
	}
	c.multi.dirty = true
}

// clusterBatchable reports whether a pipeline batch of commands on key may
// skip routing: the slot is this node's, ok and not moving.
func (s *Server) clusterBatchable(key []byte) bool {
	snap := s.cluster.Snapshot()
	if !snap.OK() {
		return false
	}
	r := snap.Route(cluster.SlotBytes(key))
	return r.Owner == cluster.OwnerSelf && !r.Migrating && !r.Importing
}

// clusterScriptCheck is the cluster check of a command a script calls
// (Redis's scriptVerifyClusterState). The script holds every shard lock. It
// returns the error the call fails with, or "". vm.run.slot records the slot
// the script uses, so a script without the allow-cross-slot-keys flag stays
// in one slot.
func (s *Server) clusterScriptCheck(vm *luaVM, cmd *Command, args [][]byte) string {
	if s.cluster == nil || vm.sc.isMaster {
		return ""
	}
	var readonly, asking bool
	if cl := vm.ctx.client; cl != nil {
		if cl.isMaster {
			return ""
		}
		readonly, asking = cl.readonly, cl.askingCmd
	}
	q := slotQuery{s: s, snap: s.cluster.Snapshot(), slot: -1, locked: true}
	q.addCommand(cmd, args)
	switch q.decide(readonly, asking || cmd.Has(FlagAsking), cmd.Has(FlagWrite), cmd.Name == "migrate") {
	case redirNone:
	case redirDown:
		return errScriptDown
	case redirCrossSlot:
		return "ERR Command '" + cmd.Name + "' in script attempted to access keys that don't hash to the same slot"
	case redirTryAgain:
		return "ERR Unable to execute command '" + cmd.Name + "' in script because undeclared keys were accessed during rehashing of the slot"
	case redirUnbound:
		return errScriptUnbound
	default:
		return errScriptNonLocal
	}
	run := vm.run
	if q.slot >= 0 && !run.crossSlot {
		if run.slot < 0 {
			run.slot = q.slot
		} else if run.slot != q.slot {
			return errScriptCrossDec
		}
	}
	return ""
}

// cmdAsking is ASKING: the next command may use a slot this node is
// importing.
func cmdAsking(c *Ctx) {
	if c.server.cluster == nil {
		c.Err(errClusterOff)
		return
	}
	if c.client != nil {
		c.client.asking = true
	}
	c.W.WriteOK()
}

// cmdReadonly is READONLY: a replica serves this client's reads of its
// primary's slots.
func cmdReadonly(c *Ctx) {
	if c.server.cluster == nil {
		c.Err(errClusterOff)
		return
	}
	if c.client != nil {
		c.client.readonly = true
	}
	c.W.WriteOK()
}

// cmdReadwrite is READWRITE: it ends READONLY.
func cmdReadwrite(c *Ctx) {
	if c.server.cluster == nil {
		c.Err(errClusterOff)
		return
	}
	if c.client != nil {
		c.client.readonly = false
	}
	c.W.WriteOK()
}
