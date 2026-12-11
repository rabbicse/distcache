// The interface through which the cluster reaches the server.

package cluster

import "time"

// Host is what the cluster needs from the server that embeds it.
//
// No lock of this package is held while any Host method runs, so an
// implementation may call back into the Cluster (Snapshot, the readers, the
// operations). It must not call Close from a Host method.
//
// The state-changing methods (FollowPrimary, BecomePrimary, PauseWrites,
// ResumeWrites, DropSlots) are delivered one at a time, in the order the
// cluster decided them, never concurrently with each other. The goroutine
// that runs them is whichever goroutine caused the change and found no other
// delivery in progress: the cluster's timer goroutine, a bus reader
// goroutine, or the caller of Start or of an operation (so an operation such
// as Replicate normally returns after the Host has been told). For that
// reason the caller of an operation or of Start must not hold a lock that a
// Host method needs.
//
// A call made by a Host method into the Cluster that causes a further
// state change does not recurse: the new call is queued and delivered after
// the current method returns.
//
// The query methods (ReplicationOffset, PrimaryLinkDownFor) and
// DeliverPublish may be called concurrently with each other and with the
// state-changing methods.
type Host interface {
	// ReplicationOffset returns this node's replication offset: the bytes it
	// has produced as a primary, or processed as a replica. Called often
	// (every timer tick and for every bus message) from the timer goroutine,
	// bus reader goroutines and callers of operations; it must be cheap.
	ReplicationOffset() int64

	// PrimaryLinkDownFor returns how long a replica has been without a
	// working replication link to its primary, or zero if the link is up or
	// the node is a primary. A replica whose data is too old does not start a
	// failover. Called from the timer goroutine.
	PrimaryLinkDownFor() time.Duration

	// FollowPrimary makes the server a replica of the node serving clients at
	// host:port, replacing any primary it follows. It should start the
	// replication link and return without waiting for the synchronization.
	// It may be called again for the same address.
	FollowPrimary(host string, port int)

	// BecomePrimary makes the server stop following its primary and accept
	// writes, keeping its data (REPLICAOF NO ONE). Until it returns, the
	// routing snapshot reports the cluster state as not ok, so no write is
	// routed to a server that still refuses it.
	BecomePrimary()

	// PauseWrites makes the server hold back client writes until ResumeWrites
	// or until the deadline, whichever comes first. When it returns, no write
	// still in progress may advance the replication offset, because the
	// offset read next is what the replica taking over waits for. A manual
	// failover calls it on the primary.
	PauseWrites(until time.Time)

	// ResumeWrites ends a pause started by PauseWrites. It is also called
	// when the pause deadline has already passed.
	ResumeWrites()

	// DeliverPublish delivers a message published on another node to this
	// node's subscribers: of shard channels if sharded, else of channels and
	// patterns. It must not publish it to the cluster again. Called from bus
	// reader goroutines; messages from one node arrive in order. The slices
	// are the callee's to keep.
	DeliverPublish(channel, message []byte, sharded bool)

	// DropSlots deletes every local key in the given slots, which this node
	// served as a primary and has lost to another node. It is not called
	// when the node becomes a replica of the new owner instead, since the
	// resynchronization replaces the data.
	DropSlots(slots []uint16)
}
