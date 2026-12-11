# Cluster mode: design

Date: 2026-12-11. Roadmap sub-project 3.

## Intent

DistCache has one primary and read replicas. Add cluster mode so the keyspace
spreads over several primaries and a replica takes over when its primary dies.
Applications must need no change: the contract is the Redis 8.4 Cluster
**client** protocol.

## Done means

1. `redis-cli --cluster create` (from the redis:8.4.8 image) builds a cluster
   of 3 primaries and 3 replicas from DistCache nodes, and
   `redis-cli --cluster check` reports no problems.
2. go-redis `ClusterClient` and `redis-cli -c` read and write across slots.
3. Killing a primary promotes its replica and writes to its slots succeed
   again within about twice `cluster-node-timeout`, with no operator action.
4. `redis-cli --cluster reshard` moves slots with data while clients write,
   losing nothing. `add-node` and `del-node` work.
5. With `cluster-enabled no` (the default) behaviour and throughput are
   unchanged. The whole cost on the command path is one nil check.

## Non-goals

Mixing DistCache and Redis nodes in one cluster (the node-to-node protocol is
our own), TLS on the bus, automatic replica migration between primaries,
atomic slot migration (Redis 8.4 `CLUSTER MIGRATION`).

## Approaches considered

1. **Redis Cluster client protocol with our own bus** (chosen). Every cluster
   client library and redis-cli tool works. The bus is ours because Redis's is
   undocumented.
2. A proxy in front of independent servers. Simpler server, but no failover,
   no redirects, and an extra hop.
3. Consensus (Raft) for the slot map. Stronger guarantees than Redis, more
   code, and replica promotion would behave differently from what operators
   expect.

## Settings

| Directive | Default | Meaning |
|---|---|---|
| `cluster-enabled` | `no` | Turn cluster mode on. Not changeable at runtime. |
| `cluster-config-file` | `nodes.conf` | Node's own record of the cluster, in `dir`. Written atomically, 0600. |
| `cluster-node-timeout` | `15000` | ms without a reply before a node is suspected. Changeable. |
| `cluster-port` | `0` | Bus port; 0 means data port + 10000. |
| `cluster-announce-ip` | empty | Address told to others; empty means the address the peer sees. |
| `cluster-announce-port`, `cluster-announce-bus-port` | `0` | For NAT and containers. |
| `cluster-require-full-coverage` | `yes` | Refuse all key commands while any slot is unserved. |
| `cluster-replica-no-failover` | `no` | A replica never promotes itself. |

## Keys and slots

`slot = CRC16-XMODEM(tag) mod 16384`, where `tag` is the text between the
first `{` and the next `}` if that text is not empty, else the whole key.

In cluster mode the keyspace places a key by slot:
`shard = slot & (shards-1)`. So one slot lives in exactly one shard, and
`CLUSTER COUNTKEYSINSLOT` / `GETKEYSINSLOT` scan one shard only. With cluster
mode off, placement stays as it is (maphash).

## Routing

For every command with keys, before it runs (and when it is queued in MULTI):

- keys in different slots → `-CROSSSLOT Keys in request don't hash to the same slot`
- slot unassigned → `-CLUSTERDOWN Hash slot not served`
- cluster state fail → `-CLUSTERDOWN The cluster is down`
- slot served by another node → `-MOVED <slot> <ip>:<port>`, unless this node
  is a replica of that owner, the client sent `READONLY` and the command is
  read-only
- slot `MIGRATING` here and a key is absent → `-ASK <slot> <ip>:<port>`
  (some keys present and some absent → `-TRYAGAIN`)
- slot `IMPORTING` here and the client just sent `ASKING` → serve

The master link and AOF loading bypass routing. A transaction whose commands
span slots fails with `CROSSSLOT`. A script's declared keys must share a slot,
and `redis.call` on a key of a slot this node does not serve is an error
(honouring the `allow-cross-slot-keys` flag as Redis does).

Cluster mode has database 0 only: `SELECT` of another, `MOVE`, `SWAPDB` and
`COPY ... DB` fail with Redis's messages.

`SSUBSCRIBE`/`SPUBLISH` route by the channel's slot. `PUBLISH` is delivered on
every node, carried over the bus.

## Commands

`CLUSTER` `ADDSLOTS`, `ADDSLOTSRANGE`, `BUMPEPOCH`, `COUNT-FAILURE-REPORTS`,
`COUNTKEYSINSLOT`, `DELSLOTS`, `DELSLOTSRANGE`, `FAILOVER [FORCE|TAKEOVER]`,
`FLUSHSLOTS`, `FORGET`, `GETKEYSINSLOT`, `HELP`, `INFO`, `KEYSLOT`, `LINKS`,
`MEET`, `MYID`, `MYSHARDID`, `NODES`, `REPLICAS`, `SLAVES`, `REPLICATE`,
`RESET [HARD|SOFT]`, `SAVECONFIG`, `SET-CONFIG-EPOCH`, `SETSLOT
IMPORTING|MIGRATING|NODE|STABLE`, `SHARDS`, `SLOTS`; and `ASKING`, `READONLY`,
`READWRITE`, `RESTORE-ASKING`. `INFO cluster` and `HELLO` report
`mode:cluster`. `MIGRATE` sends `RESTORE-ASKING` in cluster mode. Replies
match Redis 8.4 byte for byte where they do not depend on node identity.
`REPLICAOF` is refused in cluster mode. With cluster mode off every reply stays
as today.

## Cluster bus

TCP on the bus port. Each node keeps one outgoing connection to every other
node and sends `PING` on it; the peer answers `PONG`. `MEET` introduces a new
node. Each heartbeat carries the sender's id, addresses, flags, current epoch,
config epoch, slot bitmap, primary id, replication offset, and gossip about a
few other nodes. `FAIL`, `UPDATE`, `PUBLISH`, `FAILOVER_AUTH_REQUEST`,
`FAILOVER_AUTH_ACK` and `MFSTART` are the other messages. Frames are length
prefixed, with a magic number, version and a hard size limit; a bad frame
closes the connection.

When `requirepass` is set, both ends of a new bus connection prove knowledge of
it with an HMAC-SHA256 challenge before any other frame is read, and later
frames carry an HMAC. (Redis's bus has no authentication.) Without a password
the bus accepts anyone who can reach it, like Redis; the docs say so.

## Failure detection and failover

As Redis: a node unanswered for `cluster-node-timeout` is `PFAIL`; when a
majority of primaries serving slots report it within a window of twice the
timeout it becomes `FAIL`, announced to all. A replica of a failed primary
waits `500 ms + random(500 ms) + rank × 1000 ms` (rank by replication offset),
increments the current epoch and asks the primaries for votes. A primary votes
once per epoch, only for a replica of a primary it sees as failed. With a
majority the replica takes the slots under the new config epoch, promotes
itself and announces it. Conflicting slot claims resolve by higher config
epoch. Equal config epochs are broken by node id. A primary that lost its slots
becomes a replica of the new owner when it returns. A primary cut off from the
majority stops accepting writes after the node timeout.

`CLUSTER FAILOVER` (manual) pauses the primary's writes until the replica has
caught up; `FORCE` skips that; `TAKEOVER` skips the vote.

## Code layout

- `src/internal/cluster`: slots, node table, `nodes.conf`, bus, failure
  detector, election. Knows nothing of the server; it reaches it through a
  small `Host` interface (replication offset, follow a primary, become a
  primary, pause writes, deliver a published message, delete the keys of a
  slot lost to another node).
- `src/internal/server/cluster*.go`: the `Host` implementation, routing,
  `CLUSTER` commands.

Routing reads an immutable snapshot of the slot table through an atomic
pointer, so it takes no lock.

## Testing

Unit tests for slots (against known values), `nodes.conf` round trips, frame
parsing (and a fuzz target), election rules. Integration tests for routing and
every `CLUSTER` reply, compared with a real cluster-enabled Redis where
possible. Process-level tests for the five points under "Done means". All run
on the Linux test host.

## Docs

A guide (`docs/guides/07-cluster.md`) with a three-node walkthrough, a Compose
file, and the feature, compatibility, why-DistCache and README pages updated.
