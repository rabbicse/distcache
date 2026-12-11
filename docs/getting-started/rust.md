# Getting started with Rust

This page connects a Rust program to DistCache with the
[redis](https://crates.io/crates/redis) crate (redis-rs) on tokio, and walks
through the basic data types. Read the [main getting-started page](README.md)
first if you have no server running yet.

## 1. Prerequisites

- A current stable Rust toolchain (`rustc --version`, `cargo --version`). The
  redis crate asks for a recent one; install it with [rustup](https://rustup.rs).
- A running DistCache server on port 7390 ([start it](README.md#2-start-the-server)).
- The server password, if it has one ([passwords](README.md#5-passwords)).

## 2. Install the client library

```sh
cargo new distcache-rust
cd distcache-rust
```

Replace the `[dependencies]` part of `Cargo.toml` with the dependencies of
`examples/rust` (redis 1.x, which `examples/rust/Cargo.lock` pins at 1.8.3):

```toml
[dependencies]
redis = { version = "1", features = ["tokio-comp", "aio"] }
tokio = { version = "1", features = ["rt-multi-thread", "macros", "time"] }
futures-util = "0.3"
```

## 3. Connect

Three settings: the host, the port (7390) and the password. Read them from
environment variables so no password is written in code. redis-rs takes them
as a URL:

```rust
// redis://[:password@]host:port
let url = match std::env::var("DISTCACHE_PASSWORD") {
    Ok(pw) if !pw.is_empty() => format!("redis://:{pw}@localhost:7390"),
    _ => "redis://localhost:7390".to_string(),
};
let client = redis::Client::open(url)?;
let mut con = client.get_multiplexed_async_connection().await?;
```

A password with characters such as `@`, `/` or `:` must be percent-encoded in
the URL. A generated password is hex and needs nothing. `DISTCACHE_ADDR`
(default `localhost:7390`) and `DISTCACHE_PASSWORD` are the names used by all
the example projects.

## 4. The program

Save this as `src/main.rs`:

```rust
use std::time::Duration;

use futures_util::StreamExt;
use redis::AsyncCommands;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let addr = std::env::var("DISTCACHE_ADDR")
        .ok()
        .filter(|a| !a.is_empty())
        .unwrap_or_else(|| "localhost:7390".to_string());
    let url = match std::env::var("DISTCACHE_PASSWORD") {
        Ok(pw) if !pw.is_empty() => format!("redis://:{pw}@{addr}"),
        _ => format!("redis://{addr}"),
    };
    let client = redis::Client::open(url)?;
    // A multiplexed connection is cheap to clone and shared by concurrent tasks.
    let mut con = client.get_multiplexed_async_connection().await?;

    let pong: String = redis::cmd("PING").query_async(&mut con).await?;
    println!("ping: {pong}");

    // Start clean so the program can run again.
    let _: i64 = con
        .del(&["gs:greeting", "gs:visits", "gs:user", "gs:jobs", "gs:scores", "gs:docs"][..])
        .await?;

    // 1. A string that expires after 30 seconds.
    let _: () = con.set_ex("gs:greeting", "hello", 30).await?;
    let greeting: String = con.get("gs:greeting").await?;
    let ttl: i64 = con.ttl("gs:greeting").await?;
    println!("greeting: {greeting} (expiry set: {})", ttl > 0);

    // 2. A counter.
    let mut visits: i64 = 0;
    for _ in 0..3 {
        visits = con.incr("gs:visits", 1).await?;
    }
    println!("visits: {visits}");

    // 3. A hash.
    let _: () = con
        .hset_multiple("gs:user", &[("name", "ann"), ("age", "30")])
        .await?;
    let name: String = con.hget("gs:user", "name").await?;
    let age: String = con.hget("gs:user", "age").await?;
    println!("user: name={name} age={age}");

    // 4. A list used as a queue: push at the end, pop from the front.
    let _: () = con
        .rpush("gs:jobs", &["resize-image", "send-email", "build-report"])
        .await?;
    loop {
        let job: Option<String> = con.lpop("gs:jobs", None).await?;
        match job {
            Some(job) => println!("job: {job}"),
            None => break,
        }
    }

    // 5. A sorted set as a leaderboard (score first, then member).
    let _: () = con
        .zadd_multiple("gs:scores", &[(120, "amy"), (95, "bob"), (150, "cai")])
        .await?;
    let top: Vec<(String, f64)> = con.zrevrange_withscores("gs:scores", 0, 2).await?;
    for (i, (member, score)) in top.iter().enumerate() {
        println!("{}. {} {}", i + 1, member, *score as i64);
    }

    // 6. Pub/sub: a subscribed connection can do nothing else, so it gets its own.
    let mut sub = client.get_async_pubsub().await?;
    sub.subscribe("gs:news").await?;
    let _: i64 = con.publish("gs:news", "hello subscribers").await?;
    let mut stream = sub.on_message();
    let message = tokio::time::timeout(Duration::from_secs(5), stream.next())
        .await?
        .ok_or("pub/sub stream closed")?;
    let payload: String = message.get_payload()?;
    println!("received: {payload}");
    drop(stream);

    // 7. Vector search. redis-rs has no vector-set methods, so send the
    // commands directly with redis::cmd.
    let docs = [
        ("reset-password", ["0.9", "0.1", "0.0"]),
        ("shipping-times", ["0.1", "0.9", "0.2"]),
        ("forgot-login", ["0.8", "0.3", "0.1"]),
    ];
    for (name, vec) in docs {
        let _: i64 = redis::cmd("VADD")
            .arg("gs:docs")
            .arg("VALUES")
            .arg(3)
            .arg(vec[0])
            .arg(vec[1])
            .arg(vec[2])
            .arg(name)
            .query_async(&mut con)
            .await?;
    }
    let near: Vec<String> = redis::cmd("VSIM")
        .arg("gs:docs")
        .arg("VALUES")
        .arg(3)
        .arg("0.85")
        .arg("0.2")
        .arg("0.0")
        .arg("COUNT")
        .arg(2)
        .query_async(&mut con)
        .await?;
    println!("nearest: {}", near.join(", "));

    Ok(())
}
```

## 5. Run it

```sh
export DISTCACHE_PASSWORD='your password'   # skip if the server has none
cargo run
```

The first build downloads and compiles the crates, which takes a minute. You
should then see:

```text
ping: PONG
greeting: hello (expiry set: true)
visits: 3
user: name=ann age=30
job: resize-image
job: send-email
job: build-report
1. cai 150
2. amy 120
3. bob 95
received: hello subscribers
nearest: reset-password, forgot-login
```

## 6. What each step does

1. **String with expiry.** `set_ex` stores a value that expires after 30
   seconds. `ttl` returns the seconds left.
2. **Counter.** `incr` adds 1 and returns the new value. It is atomic, so many
   programs can count into the same key.
3. **Hash.** `hset_multiple` stores fields under one key. `hget` reads one
   field.
4. **List as a queue.** `rpush` adds to the end, `lpop` removes from the
   front. Asking for an `Option<String>` gives `None` when the list is empty.
5. **Sorted set.** Each member has a score. `zrevrange_withscores 0 2` returns
   the top three, highest first.
6. **Pub/sub.** A subscriber gets messages published while it is subscribed.
   Messages are not stored. The program waits for `subscribe` to finish before
   it publishes.
7. **Vector search.** `VADD` adds a named vector to a vector set. `VSIM`
   returns the names closest to the query vector. Real embeddings have
   hundreds of dimensions; send them as binary with `FP32` instead of
   `VALUES`. See [the vector set notes](../internals/vector-sets.md).

## 7. Errors and connection pooling

**Errors.** Every call returns `Result<_, redis::RedisError>`. Use `?`, or
match on it. Useful methods:

- `e.is_connection_refusal()` and `e.is_connection_dropped()`: the server is
  not reachable, or the connection ended.
- `e.is_timeout()`: no reply in time.
- `e.kind()` returns an `ErrorKind`. A server error reply such as
  `NOAUTH Authentication required.` or `WRONGPASS ...` shows up with its code
  in the message, and as `ErrorKind::AuthenticationFailed` for a refused
  password at connect time.

A wrong type for the reply (for example asking for `i64` when the server sent
text) is a `TypeError`, not a server fault. Missing keys come back as `None`
when you ask for an `Option`.

**Pooling.** A `MultiplexedConnection` sends many commands at once over a
single connection. Clone it (it is cheap) and give a clone to each task. You do
not need a pool for that. Use a separate connection for pub/sub, as the program
does, and for blocking commands such as `BLPOP`. For automatic reconnects, use
`ConnectionManager` (`client.get_connection_manager().await?`, with the
`connection-manager` feature of the crate). For synchronous code, the crate's
`r2d2` feature gives a classic pool.

## 8. The matching example project

`examples/rust` runs seven checks (ping, string with TTL, data types,
pipeline, MULTI/EXEC, Lua, pub/sub) with redis-rs 1.8.3 on tokio.

```sh
cd examples/rust
cargo run --locked
```

It prints:

```text
OK ping
OK string+ttl
OK data types
OK pipeline
OK multi/exec
OK lua
OK pubsub
```

It exits with code 1 on the first failure. Use another server with
`DISTCACHE_ADDR=host:port`. This example does not send a password; use it
against a server on the same machine without one, or put the password in the
URL as shown above. Its README shows how to run it with Docker.
