# Roadmap

The work is split into seven sub-projects, described in
[the roadmap spec](superpowers/specs/2026-11-04-distcache-roadmap-and-test-harness-design.md):

1. Test harness, baseline and README: done.
2. Single-node throughput: first round done; next, the AOF's global mutex and allocations in the protocol reader.
3. Redis Cluster-compatible cluster mode: done (slots, redirects, replicas, automatic failover, resharding, console Cluster tab). See [guides/07-cluster.md](guides/07-cluster.md).
4. Hardening: protected mode, protected configs, the DEBUG gate and ACL users done; automatic AOF rewrite and TLS planned.
5. Client examples (written) and the HTTP gateway (done: HTTP/3, HTTP/2 and HTTP/1.1, scoped tokens, Server-Sent Events).
6. Numbered technical guides: 1 to 9 written.
7. Built-in web console (htmx, embedded in the server binary): dashboard, key browser, keyspace, command console, pub/sub, operation explorer, key editing, server pages, Monitor, Cluster tab, Playground, live Settings, Docs menu, console guide and demo recording done; public demo mode next.

## Throughput work

The spec's list for sub-project 2 was: no global propagator lock, sharded
counters, pooling, lock-free reads and a faster sorted set. What was tried,
kept and dropped, with the numbers, is in [benchmarks.md](benchmarks.md).

## Planned features

From the [features list](features.md): automatic AOF rewrite,
`min-replicas-to-write`, TLS, Prometheus metrics, and the Redis 8 JSON, Query
Engine and time series modules.
