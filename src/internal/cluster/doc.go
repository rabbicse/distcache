// Package cluster implements cluster mode for DistCache: hash slots, the node
// table, nodes.conf, the node-to-node bus, failure detection and failover.
//
// The client-visible behaviour follows Redis 8.4 Cluster; the bus protocol is
// DistCache's own (wire.go). The package knows nothing of the server: it
// reaches it through the Host interface, and the server reaches it through a
// *Cluster:
//
//   - New loads (or creates) nodes.conf and binds the bus listeners; Start
//     begins talking to other nodes; Close stops everything.
//   - Snapshot returns the routing table of the moment. It is immutable, read
//     through an atomic pointer, and costs no lock and no allocation, so the
//     server calls it for every command.
//   - The operations in ops.go back the CLUSTER subcommands. Their errors
//     carry the exact text of the Redis 8.4 error reply.
//   - The readers in info.go back CLUSTER INFO, NODES, SLOTS, SHARDS, LINKS
//     and REPLICAS.
//
// # Locking
//
// All mutable state is guarded by one mutex, Cluster.mu. It is held only for
// in-memory work: sending to a peer appends to a queue (link.mu, taken after
// Cluster.mu and never the other way round), and nodes.conf is written after
// Cluster.mu is released (saveMu, taken before Cluster.mu). Host methods are
// never called with any lock of this package held.
package cluster
