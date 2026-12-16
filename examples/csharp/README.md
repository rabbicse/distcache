# C# / .NET 10 (StackExchange.Redis)

Runs the seven DistCache client checks (ping, string with TTL, data types,
pipeline, MULTI/EXEC, Lua, pub/sub) using StackExchange.Redis 3.5.0.

How the client maps to each check:

- Pipeline: `CreateBatch()` queues commands and `Execute()` sends them together.
- MULTI/EXEC: `CreateTransaction()` and `ExecuteAsync()`.
- Pub/Sub: `GetSubscriber()`.
- `AllowAdmin` is on because StackExchange.Redis refuses INFO (used to print the server version) without it.

## Prerequisites

- .NET 10 SDK
- A running DistCache server: `make build && ./bin/distcache-server`

## Run

```sh
cd examples/csharp
dotnet run
# another address:
DISTCACHE_ADDR=127.0.0.1:6401 dotnet run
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

The ping step also writes the round-trip time and server version to stderr.
A failure prints `FAIL <step>: <error>` and exits with code 1. Keys are
prefixed `ex:cs:` and deleted at the end.
