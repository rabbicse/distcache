//! A short tour of common Redis features against a DistCache server using the
//! redis-rs client on tokio. Prints "OK <step>" per check and exits non-zero
//! on the first failure.

use std::time::Duration;

use futures_util::StreamExt;
use redis::AsyncCommands;

type Res<T> = Result<T, Box<dyn std::error::Error>>;

/// Returns an error unless `got == want`.
fn expect<G: PartialEq<W> + std::fmt::Debug, W: std::fmt::Debug>(got: G, want: W) -> Res<()> {
    if got != want {
        return Err(format!("got {got:?}, want {want:?}").into());
    }
    Ok(())
}

/// Prints OK for a finished step, or FAIL with the reason and exits 1.
fn check(step: &str, result: Res<()>) {
    match result {
        Ok(()) => println!("OK {step}"),
        Err(e) => {
            eprintln!("FAIL {step}: {e}");
            std::process::exit(1);
        }
    }
}

/// Percent-encodes every byte outside the URL "unreserved" set (RFC 3986).
fn percent_encode(s: &str) -> String {
    s.bytes()
        .map(|b| match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'.' | b'_' | b'~' => (b as char).to_string(),
            _ => format!("%{b:02X}"),
        })
        .collect()
}

#[tokio::main]
async fn main() {
    let addr = std::env::var("DISTCACHE_ADDR")
        .ok()
        .filter(|a| !a.is_empty())
        .unwrap_or_else(|| "localhost:7390".to_string());
    // The password goes in the URL userinfo, percent-encoded so any character is safe.
    let url = match std::env::var("DISTCACHE_PASSWORD").ok().filter(|p| !p.is_empty()) {
        Some(pw) => format!("redis://:{}@{addr}", percent_encode(&pw)),
        None => format!("redis://{addr}"),
    };
    let client = match redis::Client::open(url) {
        Ok(c) => c,
        Err(e) => {
            eprintln!("FAIL ping: {e}");
            std::process::exit(1);
        }
    };
    // A multiplexed connection is cheap to clone and shared by concurrent tasks.
    let mut con = match client.get_multiplexed_async_connection().await {
        Ok(c) => c,
        Err(e) => {
            eprintln!("FAIL ping: {e}");
            std::process::exit(1);
        }
    };

    check("ping", ping(&mut con).await);

    let keys = ["ex:rs:str", "ex:rs:hash", "ex:rs:list", "ex:rs:set", "ex:rs:zset", "ex:rs:counter"];
    let _: Result<i64, _> = con.del(&keys[..]).await;

    check("string+ttl", string_ttl(&mut con).await);
    check("data types", data_types(&mut con).await);
    check("pipeline", pipeline(&mut con).await);
    check("multi/exec", multi_exec(&mut con).await);
    check("lua", lua(&mut con).await);
    check("pubsub", pubsub(&client, &mut con).await);

    let _: Result<i64, _> = con.del(&keys[..]).await;
}

async fn ping(con: &mut redis::aio::MultiplexedConnection) -> Res<()> {
    let pong: String = redis::cmd("PING").query_async(con).await?;
    expect(pong.as_str(), "PONG")?;
    let info: String = redis::cmd("INFO").arg("server").query_async(con).await?;
    if !info.contains("redis_version") {
        return Err("INFO server has no redis_version".into());
    }
    Ok(())
}

async fn string_ttl(con: &mut redis::aio::MultiplexedConnection) -> Res<()> {
    let _: () = con.set_ex("ex:rs:str", "hello", 10).await?;
    let v: String = con.get("ex:rs:str").await?;
    expect(v.as_str(), "hello")?;
    let ttl: i64 = con.ttl("ex:rs:str").await?;
    if ttl <= 0 {
        return Err("missing TTL".into());
    }
    Ok(())
}

async fn data_types(con: &mut redis::aio::MultiplexedConnection) -> Res<()> {
    let _: () = con.hset_multiple("ex:rs:hash", &[("name", "ann"), ("age", "30")]).await?;
    let _: () = con.rpush("ex:rs:list", &["a", "b", "c"]).await?;
    let _: () = con.sadd("ex:rs:set", &["x", "y", "x"]).await?;
    let _: () = con.zadd_multiple("ex:rs:zset", &[(2, "bob"), (1, "amy")]).await?;
    let name: String = con.hget("ex:rs:hash", "name").await?;
    expect(name.as_str(), "ann")?;
    let list: Vec<String> = con.lrange("ex:rs:list", 0, -1).await?;
    expect(list, vec!["a", "b", "c"])?;
    let card: i64 = con.scard("ex:rs:set").await?;
    expect(card, 2)?;
    let zs: Vec<String> = con.zrange("ex:rs:zset", 0, -1).await?;
    expect(zs, vec!["amy", "bob"])?;
    Ok(())
}

async fn pipeline(con: &mut redis::aio::MultiplexedConnection) -> Res<()> {
    // One round trip for all 100 commands.
    let mut pipe = redis::pipe();
    for _ in 0..100 {
        pipe.incr("ex:rs:counter", 1).ignore();
    }
    let _: () = pipe.query_async(con).await?;
    let v: String = con.get("ex:rs:counter").await?;
    expect(v.as_str(), "100")
}

async fn multi_exec(con: &mut redis::aio::MultiplexedConnection) -> Res<()> {
    // `.atomic()` wraps the pipeline in MULTI/EXEC.
    let (a, b): (i64, i64) = redis::pipe()
        .atomic()
        .incr("ex:rs:counter", 1)
        .incr("ex:rs:counter", 1)
        .query_async(con)
        .await?;
    expect(a, 101)?;
    expect(b, 102)
}

async fn lua(con: &mut redis::aio::MultiplexedConnection) -> Res<()> {
    let v: i64 = redis::cmd("EVAL")
        .arg("return redis.call('INCRBY', KEYS[1], ARGV[1])")
        .arg(1)
        .arg("ex:rs:counter")
        .arg(8)
        .query_async(con)
        .await?;
    expect(v, 110)
}

async fn pubsub(client: &redis::Client, con: &mut redis::aio::MultiplexedConnection) -> Res<()> {
    // A subscribed connection can do nothing else, so it gets its own.
    let mut sub = client.get_async_pubsub().await?;
    sub.subscribe("ex:rs:news").await?;
    let _: i64 = con.publish("ex:rs:news", "hi").await?;
    let mut stream = sub.on_message();
    let msg = tokio::time::timeout(Duration::from_secs(5), stream.next())
        .await?
        .ok_or("pub/sub stream closed")?;
    let payload: String = msg.get_payload()?;
    expect(payload.as_str(), "hi")
}
