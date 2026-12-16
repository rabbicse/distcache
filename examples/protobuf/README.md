# Protobuf-port examples

Each folder is a small program that talks to DistCache's
[protobuf port](../../docs/guides/06-protobuf.md) with the official protobuf
library of its language and the typed requests of
[proto/distcache.proto](../../proto/distcache.proto): Set with a time to live,
Get, Ttl, Incr, MGet, Delete, and one command sent as `args`.

| Language | Library | Code generation | Guide |
|---|---|---|---|
| Go | google.golang.org/protobuf (protodelim) | checked in (`distcachepb/`) | [go/README.md](go/README.md) |
| Java | protobuf-java | at build time (protobuf-maven-plugin) | [java/README.md](java/README.md) |
| Python | protobuf | on first run (grpcio-tools' protoc) | [python/README.md](python/README.md) |
| Node.js | protobufjs | none (reads the .proto at start-up) | [node/README.md](node/README.md) |
| Rust | prost | at build time (build.rs, vendored protoc) | [rust/README.md](rust/README.md) |
| C# | Google.Protobuf | at build time (Grpc.Tools) | [csharp/README.md](csharp/README.md) |
| PHP | google/protobuf | on first run (protoc) | [php/README.md](php/README.md) |
| Ruby | google-protobuf | on first run (grpc-tools' protoc) | [ruby/README.md](ruby/README.md) |
| Kotlin | protobuf-java | at build time (Gradle protobuf plugin) | [kotlin/README.md](kotlin/README.md) |

Start a server with the protobuf port on, from the repository root:

```sh
go run ./src/cmd/distcache-server --protobuf-port 6390
```

Every example connects to `127.0.0.1:6390`; set `DISTCACHE_PB_ADDR=host:port`
to change it. If the server has a password, set `DISTCACHE_PASSWORD`; each example sends
`AUTH` first. Each prints:

```
Set greeting (60 s)            OK
Get greeting                   "hello"
Ttl greeting                   59999
Incr visits                    1
MGet greeting visits missing   ["hello", "1", (nil)]
Delete greeting visits         2
args: PING                     PONG
```

(the Ttl figure is a few milliseconds under 60000; the Python example prints
strings with single quotes).
