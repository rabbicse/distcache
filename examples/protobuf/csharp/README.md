# C#: the protobuf port with Google.Protobuf

Typed requests with classes generated from `proto/distcache.proto` at build
time by Grpc.Tools (`<Protobuf ... GrpcServices="None" />` in the project
file), so there is no separate step. The classes are in the namespace
`Distcache.V1`. `WriteDelimitedTo` and `MergeDelimitedFrom` from
`Google.Protobuf.MessageExtensions` write and read the varint length prefix on
a `NetworkStream`.

## Run

Start a server with `--protobuf-port 6390` (see [../README.md](../README.md)), then:

```sh
cd examples/protobuf/csharp
dotnet run
# another address:
DISTCACHE_PB_ADDR=127.0.0.1:6391 dotnet run
```

If the server has a password, set `DISTCACHE_PASSWORD`; the example sends `AUTH` first.

With Docker, from the repository root (the server on the same host). The whole
repository is mounted because the schema is outside this folder:

```sh
docker run --rm --network host -v "$PWD":/src -w /src/examples/protobuf/csharp mcr.microsoft.com/dotnet/sdk:9.0 \
  dotnet run
```

## Set and get

```csharp
new Pb.Request { Set = new Pb.Set { Key = key, Value = value, TtlMs = 60_000 } }
    .WriteDelimitedTo(stream);
var reply = new Pb.Reply();
reply.MergeDelimitedFrom(stream);  // stream = tcp.GetStream()
```

The delete operation is the field `Delete` of type `Del`. `Request.Set` and
`Reply.Set` are properties named like the `Set` message; write `Pb.Set` for the
type (`using Pb = Distcache.V1;`).
