# Getting started with Ruby

This page connects a Ruby program to DistCache with
[redis-rb](https://github.com/redis/redis-rb) and walks through the basic data
types. Read the [main getting-started page](README.md) first if you have no
server running yet. For a Rails app see [rails.md](rails.md).

## 1. Prerequisites

- Ruby 3.2 or newer and Bundler (`ruby --version`, `bundle --version`). The
  example project asks for 3.2 or newer.
- A running DistCache server on port 7390 ([start it](README.md#2-start-the-server)).
- The server password, if it has one ([passwords](README.md#5-passwords)).

## 2. Install the client library

```sh
mkdir distcache-ruby && cd distcache-ruby
```

Create a `Gemfile`:

```ruby
source "https://rubygems.org"

ruby ">= 3.2"

gem "redis", "6.1.1"
```

Then:

```sh
bundle install
```

`6.1.1` is the version `examples/ruby` uses.

## 3. Connect

Three settings: the host, the port (7390) and the password. Read them from
environment variables so no password is written in code.

```ruby
redis = Redis.new(host: "localhost", port: 7390, password: ENV["DISTCACHE_PASSWORD"])
```

`DISTCACHE_ADDR` (default `localhost:7390`) and `DISTCACHE_PASSWORD` are the
names used by all the example projects. A `nil` password means none.

## 4. The program

Save this as `main.rb`:

```ruby
require "redis"

addr = ENV.fetch("DISTCACHE_ADDR", "")
addr = "localhost:7390" if addr.empty?
host, port = addr.split(":", 2)

options = { host: host, port: Integer(port || 7390), password: ENV["DISTCACHE_PASSWORD"] }
redis = Redis.new(**options)

puts "ping: #{redis.ping}"

# Start clean so the program can run again.
redis.del("gs:greeting", "gs:visits", "gs:user", "gs:jobs", "gs:scores", "gs:docs")

# 1. A string that expires after 30 seconds.
redis.set("gs:greeting", "hello", ex: 30)
puts "greeting: #{redis.get("gs:greeting")} (expiry set: #{redis.ttl("gs:greeting").positive?})"

# 2. A counter.
visits = 0
3.times { visits = redis.incr("gs:visits") }
puts "visits: #{visits}"

# 3. A hash.
redis.hset("gs:user", "name", "ann", "age", "30")
puts "user: name=#{redis.hget("gs:user", "name")} age=#{redis.hget("gs:user", "age")}"

# 4. A list used as a queue: push at the end, pop from the front.
redis.rpush("gs:jobs", %w[resize-image send-email build-report])
while (job = redis.lpop("gs:jobs"))
  puts "job: #{job}"
end

# 5. A sorted set as a leaderboard.
redis.zadd("gs:scores", [[120, "amy"], [95, "bob"], [150, "cai"]])
redis.zrevrange("gs:scores", 0, 2, with_scores: true).each_with_index do |(member, score), i|
  puts "#{i + 1}. #{member} #{score.to_i}"
end

# 6. Pub/sub: a subscribed connection can only run pub/sub commands,
# so it gets its own client and thread.
ready = Queue.new
got = Queue.new
subscriber = Redis.new(**options)
thread = Thread.new do
  subscriber.subscribe("gs:news") do |on|
    on.subscribe { |_channel, _count| ready << true }
    on.message do |_channel, message|
      got << message
      subscriber.unsubscribe
    end
  end
end
raise "subscribe timed out" unless ready.pop(timeout: 5)

redis.publish("gs:news", "hello subscribers")
message = got.pop(timeout: 5)
raise "no message received" if message.nil?

puts "received: #{message}"
thread.join(5)
subscriber.close

# 7. Vector search. redis-rb has no vector-set methods, so send the
# commands directly with call.
docs = {
  "reset-password" => %w[0.9 0.1 0.0],
  "shipping-times" => %w[0.1 0.9 0.2],
  "forgot-login" => %w[0.8 0.3 0.1]
}
docs.each do |name, vec|
  redis.call("VADD", "gs:docs", "VALUES", "3", *vec, name)
end
near = redis.call("VSIM", "gs:docs", "VALUES", "3", "0.85", "0.2", "0.0", "COUNT", "2")
puts "nearest: #{near.join(", ")}"

redis.close
```

## 5. Run it

```sh
export DISTCACHE_PASSWORD='your password'   # skip if the server has none
bundle exec ruby main.rb
```

You should see:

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

1. **String with expiry.** `ex: 30` makes the key expire after 30 seconds.
   `ttl` returns the seconds left.
2. **Counter.** `incr` adds 1 and returns the new value. It is atomic, so many
   processes can count into the same key.
3. **Hash.** `hset` stores fields under one key. `hget` reads one field.
   `hgetall` returns a Hash.
4. **List as a queue.** `rpush` adds to the end, `lpop` removes from the
   front and returns `nil` when the list is empty. To wait for work, use
   `blpop` with a timeout.
5. **Sorted set.** Each member has a score. `zrevrange 0 2` with
   `with_scores: true` returns the top three, highest first, as
   `[member, score]` pairs.
6. **Pub/sub.** A subscriber gets messages published while it is subscribed.
   Messages are not stored. The program waits for the subscribe callback
   before it publishes.
7. **Vector search.** `VADD` adds a named vector to a vector set. `VSIM`
   returns the names closest to the query vector. Real embeddings have
   hundreds of dimensions; send them as binary with `FP32` instead of
   `VALUES`. See [the vector set notes](../internals/vector-sets.md).

## 7. Errors and connection pooling

**Errors.** redis-rb raises exceptions under `Redis::BaseError`:

- `Redis::CannotConnectError`: the server is not reachable.
- `Redis::TimeoutError`: no reply in time (set `connect_timeout` and
  `read_timeout`, in seconds, on `Redis.new`).
- `Redis::CommandError`: the server refused a command. The message is the
  server's reply, for example `NOAUTH Authentication required.`
  (`Redis::PermissionError` is the subclass for permission errors).

```ruby
begin
  redis.ping
rescue Redis::CannotConnectError => e
  abort "cannot reach DistCache: #{e.message}"
end
```

**Pooling.** A `Redis` object has one connection and guards it with a lock,
so threads take turns. For a multi-threaded program (Puma, Sidekiq) give each
thread a connection from the `connection_pool` gem, which redis-rb depends on:

```ruby
require "connection_pool"
POOL = ConnectionPool.new(size: 5, timeout: 5) { Redis.new(**options) }
POOL.with { |r| r.incr("gs:visits") }
```

A subscribed connection is busy until it unsubscribes, so do not put it in the
pool. Rails and Sidekiq manage their own connections; see [rails.md](rails.md).

## 8. The matching example project

`examples/ruby` runs seven checks (ping, string with TTL, data types,
pipeline, MULTI/EXEC, Lua, pub/sub) with redis-rb 6.1.1.

```sh
cd examples/ruby
bundle install
bundle exec ruby main.rb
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

The ping step also writes the server version to standard error. It exits with
code 1 on the first failure. Use another server with
`DISTCACHE_ADDR=host:port`. This example does not send a password; use it
against a server on the same machine without one, or add `password:
ENV["DISTCACHE_PASSWORD"]` to its `Redis.new` calls.
