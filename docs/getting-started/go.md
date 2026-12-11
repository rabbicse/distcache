# Getting started with Go

This page connects a Go program to DistCache with
[go-redis](https://github.com/redis/go-redis) v9 and walks through the basic
data types. Read the [main getting-started page](README.md) first if you have
no server running yet.

## 1. Prerequisites

- Go 1.27 or newer (`go version`).
- A running DistCache server on port 7390 ([start it](README.md#2-start-the-server)).
- The server password, if it has one ([passwords](README.md#5-passwords)).

## 2. Install the client library

```sh
mkdir distcache-go && cd distcache-go
go mod init example.com/distcache-go
go get github.com/redis/go-redis/v9@v9.23.0
```

`v9.23.0` is the version the project in `examples/go` uses. Any v9 works.

## 3. Connect

Three settings: the address, the port (7390) and the password. Read them from
environment variables so no password is written in code.

```go
rdb := redis.NewClient(&redis.Options{
	Addr:     addr,                       // "localhost:7390"
	Password: os.Getenv("DISTCACHE_PASSWORD"), // "" means no password
})
```

`DISTCACHE_ADDR` (default `localhost:7390`) and `DISTCACHE_PASSWORD` are the
names used by all the example projects.

## 4. The program

Save this as `main.go`:

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/redis/go-redis/v9"
)

func main() {
	ctx := context.Background()

	addr := os.Getenv("DISTCACHE_ADDR")
	if addr == "" {
		addr = "localhost:7390"
	}
	rdb := redis.NewClient(&redis.Options{
		Addr:     addr,
		Password: os.Getenv("DISTCACHE_PASSWORD"),
	})
	defer rdb.Close()

	must := func(err error) {
		if err != nil {
			log.Fatal(err)
		}
	}

	pong, err := rdb.Ping(ctx).Result()
	must(err)
	fmt.Println("ping:", pong)

	// Start clean so the program can run again.
	must(rdb.Del(ctx, "gs:greeting", "gs:visits", "gs:user", "gs:jobs", "gs:scores", "gs:docs").Err())

	// 1. A string that expires after 30 seconds.
	must(rdb.Set(ctx, "gs:greeting", "hello", 30*time.Second).Err())
	greeting, err := rdb.Get(ctx, "gs:greeting").Result()
	must(err)
	ttl, err := rdb.TTL(ctx, "gs:greeting").Result()
	must(err)
	fmt.Printf("greeting: %s (expiry set: %t)\n", greeting, ttl > 0)

	// 2. A counter.
	var visits int64
	for range 3 {
		visits, err = rdb.Incr(ctx, "gs:visits").Result()
		must(err)
	}
	fmt.Println("visits:", visits)

	// 3. A hash.
	must(rdb.HSet(ctx, "gs:user", "name", "ann", "age", "30").Err())
	name, err := rdb.HGet(ctx, "gs:user", "name").Result()
	must(err)
	age, err := rdb.HGet(ctx, "gs:user", "age").Result()
	must(err)
	fmt.Printf("user: name=%s age=%s\n", name, age)

	// 4. A list used as a queue: push at the end, pop from the front.
	must(rdb.RPush(ctx, "gs:jobs", "resize-image", "send-email", "build-report").Err())
	for {
		job, err := rdb.LPop(ctx, "gs:jobs").Result()
		if err == redis.Nil { // the queue is empty
			break
		}
		must(err)
		fmt.Println("job:", job)
	}

	// 5. A sorted set as a leaderboard.
	must(rdb.ZAdd(ctx, "gs:scores",
		redis.Z{Score: 120, Member: "amy"},
		redis.Z{Score: 95, Member: "bob"},
		redis.Z{Score: 150, Member: "cai"},
	).Err())
	top, err := rdb.ZRevRangeWithScores(ctx, "gs:scores", 0, 2).Result()
	must(err)
	for i, z := range top {
		fmt.Printf("%d. %s %d\n", i+1, z.Member, int(z.Score))
	}

	// 6. Pub/sub: subscribe, then publish.
	sub := rdb.Subscribe(ctx, "gs:news")
	defer sub.Close()
	_, err = sub.Receive(ctx) // waits for the subscribe confirmation
	must(err)
	must(rdb.Publish(ctx, "gs:news", "hello subscribers").Err())
	msg, err := sub.ReceiveMessage(ctx)
	must(err)
	fmt.Println("received:", msg.Payload)

	// 7. Vector search. go-redis has no vector-set methods, so send the
	// commands directly with Do.
	docs := []struct {
		name string
		vec  [3]float64
	}{
		{"reset-password", [3]float64{0.9, 0.1, 0.0}},
		{"shipping-times", [3]float64{0.1, 0.9, 0.2}},
		{"forgot-login", [3]float64{0.8, 0.3, 0.1}},
	}
	for _, d := range docs {
		must(rdb.Do(ctx, "VADD", "gs:docs", "VALUES", 3, d.vec[0], d.vec[1], d.vec[2], d.name).Err())
	}
	near, err := rdb.Do(ctx, "VSIM", "gs:docs", "VALUES", 3, 0.85, 0.2, 0.0, "COUNT", 2).StringSlice()
	must(err)
	fmt.Println("nearest:", near[0]+", "+near[1])
}
```

## 5. Run it

```sh
export DISTCACHE_PASSWORD='your password'   # skip if the server has none
go run .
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

1. **String with expiry.** `Set` with a duration sends `SET key value PX ...`.
   The key vanishes after 30 seconds. `TTL` returns the time left.
2. **Counter.** `Incr` adds 1 and returns the new value. It is atomic, so
   many programs can count into the same key.
3. **Hash.** `HSet` stores fields under one key. `HGet` reads one field.
4. **List as a queue.** `RPush` adds to the end, `LPop` removes from the
   front. An empty list gives `redis.Nil`, which is not a failure. For a queue
   that waits for work, use `BLPop` with a timeout.
5. **Sorted set.** Each member has a score; the set is kept sorted by score.
   `ZRevRangeWithScores 0 2` returns the top three, highest first.
6. **Pub/sub.** A subscriber gets every message published to a channel while
   it is subscribed. Messages are not stored: a subscriber that is not
   connected misses them. Wait for the subscribe confirmation before you
   publish, as the program does.
7. **Vector search.** `VADD` adds a named vector to a vector set. `VSIM`
   returns the names closest to the query vector. Real embeddings have
   hundreds of dimensions; send them as binary with `FP32` instead of
   `VALUES`. See [the vector set notes](../internals/vector-sets.md).

## 7. Errors and connection pooling

**Errors.** Every call returns an error. Check it. Two cases to know:

- `redis.Nil` means "no such key" (or an empty list). Test it with
  `errors.Is(err, redis.Nil)`.
- Server error replies come back as errors whose text starts with the error
  code. `NOAUTH Authentication required.` means you did not send the password.
  `WRONGPASS ...` means it was wrong.

Failing to connect gives an error such as
`dial tcp 127.0.0.1:7390: connect: connection refused`. See the
[common problems](README.md#7-common-problems).

**Pooling.** `redis.Client` is safe for use from many goroutines and keeps a
pool of connections. Create one at startup and share it. Do not create one per
request. The pool size is `Options.PoolSize` (default 10 per CPU). Set
`DialTimeout`, `ReadTimeout` and `WriteTimeout` so a stuck network does not
block forever. A subscription (`Subscribe`) takes its own connection.
Pass a `context.Context` with a deadline to each call to limit how long it
may wait.

## 8. The matching example project

`examples/go` is a small program that runs seven checks (ping, string with
TTL, data types, pipeline, MULTI/EXEC, Lua, pub/sub). It uses go-redis v9.23.0.

```sh
cd examples/go
go run .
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

It exits with a non-zero code on the first failure. Use another server with
`DISTCACHE_ADDR=host:port`. This example does not send a password; use it
against a server on the same machine without one, or add `Password:
os.Getenv("DISTCACHE_PASSWORD")` to its `redis.Options`.
