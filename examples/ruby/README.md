# Ruby (redis-rb)

Runs the seven DistCache client checks (ping, string with TTL, data types,
pipeline, MULTI/EXEC, Lua, pub/sub) using the `redis` gem 6.1.1 and Bundler.

Pub/Sub uses a second client on its own thread, because a subscribed
connection cannot run other commands.

## Prerequisites

- Ruby 3.2 or newer and Bundler
- A running DistCache server: `make build && ./bin/distcache-server`

## Run

```sh
cd examples/ruby
bundle install
bundle exec ruby main.rb
# another address:
DISTCACHE_ADDR=127.0.0.1:6401 bundle exec ruby main.rb
```

Set `DISTCACHE_PASSWORD` if the server has a password.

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

The ping step also writes the server version to stderr. A failure prints
`FAIL <step>: <error>` and exits with code 1. Keys are prefixed `ex:rb:` and
deleted at the end.
