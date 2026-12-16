# Guide 7 — Cluster mode

Cluster mode spreads the keyspace over several primaries, each with
replicas, and promotes a replica when its primary dies. To clients it is
Redis Cluster: the same 16384 hash slots, the same `MOVED` and `ASK`
redirections, the same `CLUSTER` commands. Cluster clients (go-redis
`ClusterClient`, Jedis `JedisCluster`, redis-py `RedisCluster`, ioredis
`Cluster`, `redis-cli -c`) and the `redis-cli --cluster` tools work
unchanged.

What is different from Redis:

- The node-to-node bus is DistCache's own. A cluster is all DistCache or all
  Redis; the two cannot be mixed.
- When `requirepass` is set, the bus is authenticated: both ends of every
  bus connection prove they know the password before anything else is read.
  Redis's bus has no authentication. Without a password, anyone who can
  reach the bus port can join, as in Redis: keep it on a private network.
- With `tls-cluster yes` the bus uses mutual TLS. Whatever `tls-cluster`
  says, as in Redis, a client connected over TLS gets the nodes' TLS ports
  in redirects and `CLUSTER` replies, and a client of the plain port their
  plain ports (`0` for a TLS-only node). See
  [05-security.md](05-security.md#74-replication-and-cluster).
- `nodes.conf` is DistCache's own format.

## 1. Settings

| Directive | Default | Meaning |
|---|---|---|
| `cluster-enabled` | `no` | Turn cluster mode on. Startup only. |
| `cluster-config-file` | `nodes.conf` | The node's record of the cluster, in `dir`. Written by the node, never by hand. Startup only. |
| `cluster-node-timeout` | `15000` | Milliseconds without an answer before a node is suspected. |
| `cluster-port` | `0` | Bus port; 0 means the client port + 10000. Startup only. |
| `cluster-announce-ip` | empty | Address told to the other nodes; empty means the address they see. |
| `cluster-announce-port`, `cluster-announce-bus-port` | `0` | Ports told to the other nodes, for NAT and containers. `cluster-announce-port` replaces only the plain client port. |
| `cluster-announce-tls-port` | `0` | The TLS client port told to the other nodes, with `tls-cluster` yes or no. |
| `cluster-require-full-coverage` | `yes` | Refuse key commands while any slot has no node. |
| `cluster-replica-no-failover` | `no` | This replica never promotes itself. |

All but the startup ones can be changed with `CONFIG SET`. Every node needs
its own `dir` (for `nodes.conf` and its data files), and both its client
port and its bus port must be reachable from the other nodes and, for the
client port, from the clients.

Cluster mode has one database, 0: `SELECT` of another, `MOVE`, `SWAPDB` and
`COPY ... DB` fail as in Redis. `REPLICAOF` and `FAILOVER` are refused; a
node becomes a replica with `CLUSTER REPLICATE`, and a replica takes over
with `CLUSTER FAILOVER`.

## 2. Six nodes on one host

Three primaries and three replicas, on ports 7000 to 7005 (buses on 17000 to
17005). `--web-port 0` turns the web console off, since six servers cannot
share its port.

```sh
for port in 7000 7001 7002 7003 7004 7005; do
  mkdir -p /tmp/dc-$port
  distcache-server --port $port --cluster-enabled yes --dir /tmp/dc-$port \
    --appendonly yes --web-port 0 &
done
```

Six servers on one host each size themselves to the whole machine by
default. On a host with fewer than a dozen or so cores add `--threads N`
with N = cores ÷ 6 (at least 1), or pin each node to its own cores with
`taskset`; see "Several servers on one host" in the
[deployment guide](03-deployment.md).

Each node starts alone, with no slots: key commands answer
`CLUSTERDOWN Hash slot not served` until the cluster is built.

## 3. Build the cluster with distcache-cli or redis-cli

`distcache-cli --cluster` is `redis-cli --cluster` (see the
[CLI guide](04-cli.md)), so either builds the cluster:

```sh
distcache-cli --cluster create \
  127.0.0.1:7000 127.0.0.1:7001 127.0.0.1:7002 \
  127.0.0.1:7003 127.0.0.1:7004 127.0.0.1:7005 \
  --cluster-replicas 1 --cluster-yes
```

The same with `redis-cli` from Redis 8.4 (any recent one works); without a
local Redis, the `redis:8.4.8` image has it:

```sh
docker run --rm --network host redis:8.4.8 redis-cli --cluster create \
  127.0.0.1:7000 127.0.0.1:7001 127.0.0.1:7002 \
  127.0.0.1:7003 127.0.0.1:7004 127.0.0.1:7005 \
  --cluster-replicas 1 --cluster-yes
```

It gives each of the first three nodes a third of the slots, makes the other
three their replicas, and introduces the nodes to each other. Then (the
`redis-cli` commands are the same):

```sh
distcache-cli --cluster check 127.0.0.1:7000
distcache-cli -c -p 7000 set user:1 alice      # -c follows MOVED and ASK
distcache-cli -c -p 7000 get user:1
distcache-cli -p 7000 cluster nodes
distcache-cli -p 7000 cluster info             # cluster_state:ok
```

## 4. Build it by hand

The same steps with plain commands, for three primaries:

```sh
redis-cli -p 7000 cluster addslotsrange 0 5460
redis-cli -p 7001 cluster addslotsrange 5461 10922
redis-cli -p 7002 cluster addslotsrange 10923 16383
redis-cli -p 7000 cluster meet 127.0.0.1 7001
redis-cli -p 7000 cluster meet 127.0.0.1 7002
```

`CLUSTER MEET ip port [bus-port]` needs to be sent to one node only: the
others learn of each other through it. A replica is an empty node told whom
to follow:

```sh
redis-cli -p 7000 cluster meet 127.0.0.1 7003
redis-cli -p 7003 cluster replicate $(redis-cli -p 7000 cluster myid)
```

## 5. Clients

Give a cluster client one or more nodes; it reads the slot map with
`CLUSTER SLOTS` or `CLUSTER SHARDS` and sends each command to the right
primary. In Go:

```go
rdb := redis.NewClusterClient(&redis.ClusterOptions{
    Addrs: []string{"127.0.0.1:7000", "127.0.0.1:7001", "127.0.0.1:7002"},
})
```

Keys of one command, one transaction or one script must be in one slot,
or the command fails with `CROSSSLOT`. Hash tags put related keys together:
only the text between the first `{` and the next `}` is hashed, so
`{user:1}:name` and `{user:1}:cart` share a slot.

Replicas answer reads for clients that send `READONLY` (go-redis:
`ReadOnly: true`); other clients are redirected to the primary.

`PUBLISH` reaches subscribers on every node. `SPUBLISH` and `SSUBSCRIBE`
use the shard of the channel's slot.

## 6. Failover

When a primary stops answering for `cluster-node-timeout`, the other
primaries mark it failed and one of its replicas is elected to replace it,
within about twice the timeout. The old primary becomes a replica of the new
one when it comes back.

On the test machine (3 primaries, 3 replicas, `cluster-node-timeout 2000`;
the default is 15000), writes to the dead primary's slots succeeded again
after about 3 seconds (six runs, 2.95 to 3.29 s), and moving slots while
clients wrote lost none of 2,613 acknowledged writes
([why-distcache.md](../why-distcache.md#cluster-mode-with-the-tools-you-know)).

`CLUSTER FAILOVER`, sent to a replica, swaps it with its primary without
losing writes: the primary pauses writes until the replica has caught up.
`CLUSTER FAILOVER FORCE` does not wait for the primary (use it when the
primary is down) and `CLUSTER FAILOVER TAKEOVER` does not wait for a vote
either.

A primary cut off from the majority of primaries stops accepting writes
after the node timeout (`CLUSTERDOWN The cluster is down`).

## 7. Adding nodes and moving slots

The `--cluster` tools of `distcache-cli` and `redis-cli` work as with Redis:

```sh
distcache-cli --cluster add-node 127.0.0.1:7006 127.0.0.1:7000             # new primary
distcache-cli --cluster add-node 127.0.0.1:7007 127.0.0.1:7000 --cluster-slave
distcache-cli --cluster reshard 127.0.0.1:7000                              # move slots
distcache-cli --cluster rebalance 127.0.0.1:7000 --cluster-use-empty-masters
distcache-cli --cluster del-node 127.0.0.1:7000 <node-id>                   # an empty node
```

To take a primary out, drain it first with
`--cluster rebalance 127.0.0.1:7000 --cluster-weight <node-id>=0`, then
`del-node` it.

Resharding moves a slot with `CLUSTER SETSLOT ... IMPORTING` and `MIGRATING`
and `MIGRATE ... KEYS`, which sends `RESTORE-ASKING`; clients asking for a key
that has already moved get `ASK` and follow it, so writes go on during the
move. `CLUSTER SETSLOT ... NODE` ends it.

## 8. Passwords

Set the same `requirepass` on every node, and `masterauth` to it so replicas
can sync:

```
cluster-enabled yes
requirepass s3cret
masterauth s3cret
```

The bus uses `requirepass` to authenticate the nodes to each other.
`distcache-cli --cluster`, `redis-cli --cluster` and cluster clients take
the password as usual (`-a s3cret` or `DISTCACHECLI_AUTH`, `Password:`).

## 9. Docker Compose

[deploy/docker/cluster/compose.yaml](../../deploy/docker/cluster/compose.yaml)
runs the six nodes of section 2 on the host's network (ports 7000 to 7005),
with the password from `deploy/docker/secrets/distcache_password`, and a
one-shot `distcache-cluster-init` service that waits for them and runs
`redis-cli --cluster create` from the `redis:8.4.8` image:

```sh
cd deploy/docker
mkdir -p secrets && openssl rand -hex 32 > secrets/distcache_password && chmod 444 secrets/distcache_password
docker compose -f cluster/compose.yaml up -d
docker compose -f cluster/compose.yaml logs distcache-cluster-init   # ends with the --cluster check report
```

The init service does nothing when the cluster already exists, so the file
can be brought up again after a restart. With host networking every node is
reachable at the address it reports. On a bridge network, give each node
`cluster-announce-ip` (its address as seen by the clients and the other
nodes) and publish both the client and the bus port.

## 10. Testing a cluster

`scripts/cluster-e2e.sh` (Linux, needs Docker for redis-cli) runs local
nodes through `redis-cli --cluster` create, check, reshard while a client
writes, add-node, rebalance, del-node, a `kill -9` failover and the killed
node's return, without and with a password. `--compare` also builds a Redis
8.4.8 cluster and compares the `CLUSTER` replies and error messages of the
two.

## 11. Not supported

- `CLUSTER SLOT-STATS`, `CLUSTER MIGRATION` (atomic slot migration) and
  `TRIMSLOTS`. `CLUSTER HELP` still lists the first two, word for word as
  Redis 8.4 does.
- `cluster-allow-reads-when-down`, `cluster-allow-replica-migration`,
  `cluster-migration-barrier`, `cluster-replica-validity-factor`,
  `cluster-announce-hostname`, `cluster-preferred-endpoint-type` and the
  other Redis cluster directives not in section 1 are accepted and ignored.
- Automatic replica migration between primaries. A replica whose primary
  has been emptied stays with it until `--cluster del-node` removes the
  emptied primary, which moves the replica to another one (or move it
  yourself with `CLUSTER REPLICATE`).
- `DEBUG DIGEST-VALUE`, which `--cluster reshard`, `rebalance` and `fix` use
  to compare a key that exists on both ends of a move: such a move stops
  with "Value check failed!" unless `--cluster-replace` is given.
- Shard-channel subscribers are not unsubscribed when their slot moves.
