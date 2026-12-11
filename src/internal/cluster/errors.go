// Error replies of the cluster operations.

package cluster

import (
	"errors"
	"fmt"
	"strconv"
)

// The fixed error replies of the operations. Each text is the complete
// Redis error reply without the leading "-".
var (
	// ErrInvalidSlot reports a slot number that is not in 0..16383.
	ErrInvalidSlot = errors.New("ERR Invalid or out of range slot")
	// ErrSetSlotReplica reports CLUSTER SETSLOT sent to a replica.
	ErrSetSlotReplica = errors.New("ERR Please use SETSLOT only with masters.")
	// ErrMigrateToMyself reports SETSLOT MIGRATING naming this node. Redis
	// 8.4 accepts that and then redirects the slot's clients to itself;
	// DistCache refuses it with Valkey's wording.
	ErrMigrateToMyself = errors.New("ERR Can't MIGRATE hash slot to myself")
	// ErrImportFromMyself reports SETSLOT IMPORTING naming this node (a
	// refusal Redis 8.4 lacks; the wording is Valkey's).
	ErrImportFromMyself = errors.New("ERR Can't IMPORT hash slot from myself")
	// ErrTargetNotPrimary reports a SETSLOT target that is a replica.
	ErrTargetNotPrimary = errors.New("ERR Target node is not a master")
	// ErrForgetMyself reports CLUSTER FORGET of this node.
	ErrForgetMyself = errors.New("ERR I tried hard but I can't forget myself...")
	// ErrForgetPrimary reports CLUSTER FORGET of this replica's primary.
	ErrForgetPrimary = errors.New("ERR Can't forget my master!")
	// ErrReplicateMyself reports CLUSTER REPLICATE of this node.
	ErrReplicateMyself = errors.New("ERR Can't replicate myself")
	// ErrReplicateReplica reports CLUSTER REPLICATE of a replica.
	ErrReplicateReplica = errors.New("ERR I can only replicate a master, not a replica.")
	// ErrReplicateNotEmpty reports CLUSTER REPLICATE on a primary that has
	// slots or keys.
	ErrReplicateNotEmpty = errors.New("ERR To set a master the node must be empty and without assigned slots.")
	// ErrResetWithKeys reports CLUSTER RESET on a primary holding keys.
	ErrResetWithKeys = errors.New("ERR CLUSTER RESET can't be called with master nodes containing keys")
	// ErrFlushSlotsWithKeys reports CLUSTER FLUSHSLOTS with keys present.
	ErrFlushSlotsWithKeys = errors.New("ERR DB must be empty to perform CLUSTER FLUSHSLOTS.")
	// ErrConfigEpochKnowsNodes reports SET-CONFIG-EPOCH on a node that has
	// met others.
	ErrConfigEpochKnowsNodes = errors.New("ERR The user can assign a config epoch only when the node does not know any other node.")
	// ErrConfigEpochSet reports SET-CONFIG-EPOCH on a node that already has
	// a config epoch.
	ErrConfigEpochSet = errors.New("ERR Node config epoch is already non-zero")
	// ErrFailoverOnPrimary reports CLUSTER FAILOVER sent to a primary.
	ErrFailoverOnPrimary = errors.New("ERR You should send CLUSTER FAILOVER to a replica")
	// ErrFailoverNoPrimary reports CLUSTER FAILOVER on a replica that does
	// not know its primary.
	ErrFailoverNoPrimary = errors.New("ERR I'm a replica but my master is unknown to me")
	// ErrFailoverPrimaryDown reports a plain CLUSTER FAILOVER while the
	// primary cannot be reached.
	ErrFailoverPrimaryDown = errors.New("ERR Master is down or failed, please use CLUSTER FAILOVER FORCE")
	// ErrNotPrimary reports CLUSTER REPLICAS of a replica.
	ErrNotPrimary = errors.New("ERR The specified node is not a master")
)

// unknownNode is the reply for a node ID that is not in the table.
func unknownNode(id string) error { return fmt.Errorf("ERR Unknown node %s", id) }

// dontKnowNode is the wording SETSLOT MIGRATING and IMPORTING use instead.
func dontKnowNode(id string) error { return fmt.Errorf("ERR I don't know about node %s", id) }

// ParseSlot parses a slot number argument, returning ErrInvalidSlot if s is
// not an integer in 0..16383.
func ParseSlot(s string) (int, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || n >= NumSlots {
		return 0, ErrInvalidSlot
	}
	return int(n), nil
}

// SlotRangeError returns the reply of ADDSLOTSRANGE and DELSLOTSRANGE for a
// range whose start is after its end.
func SlotRangeError(start, end int) error {
	return fmt.Errorf("ERR start slot number %d is greater than end slot number %d", start, end)
}
