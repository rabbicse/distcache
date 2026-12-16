# Rust example (redis-rs, tokio)

Runs a short tour of common Redis features against DistCache with the
[redis](https://crates.io/crates/redis) crate (1.8.3, pinned in `Cargo.lock`) on tokio, async.

The seven checks: ping and server info, string with TTL, hash/list/set/sorted set,
a pipeline of 100 INCRs in one round trip, MULTI/EXEC, a Lua EVAL, and a pub/sub round trip.
Keys use the `ex:rs:` prefix and are deleted at the end.

## Prerequisites

A running DistCache server (default `localhost:7390`). Set `DISTCACHE_ADDR=host:port` to use another, and `DISTCACHE_PASSWORD` if the server has a password.

## Run with Docker (no local Rust)

```sh
cd examples/rust
docker run --rm -v "$PWD":/app -w /app -e CARGO_TARGET_DIR=/tmp/target \
  -e DISTCACHE_ADDR=host.docker.internal:7390 rust:1 cargo run --locked
```

`host.docker.internal` reaches a server on the host (Docker Desktop). The server must accept
non-loopback clients: set a password, or for a local test only start it with `--protected-mode no`.
On Linux add `--add-host=host.docker.internal:host-gateway`.

## Run natively

Needs a stable Rust toolchain (the redis crate asks for a recent one; use current stable).

```sh
cd examples/rust
cargo run --locked
```

## Expected output

```
OK ping
OK string+ttl
OK data types
OK pipeline
OK multi/exec
OK lua
OK pubsub
```

On a failure it prints `FAIL <step>: <error>` to stderr and exits 1.
