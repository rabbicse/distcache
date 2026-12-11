# Go: the protobuf port with google.golang.org/protobuf

Typed requests with the generated code in `distcachepb/` (checked in, as is
usual in Go) and the framing of `protodelim`.

## Run

Start a server with `--protobuf-port 6390` (see [../README.md](../README.md)), then:

```sh
cd examples/protobuf/go
go run .
```

With Docker, from the repository root (the server on the same host):

```sh
docker run --rm --network host -v "$PWD":/src -w /src/examples/protobuf/go golang:1.27 go run .
```

## Regenerate `distcachepb/`

After a change to `proto/distcache.proto`, with `protoc` on the PATH:

```sh
cd examples/protobuf/go
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
protoc -I ../../../proto --go_out=distcachepb --go_opt=paths=source_relative \
  --go_opt=Mdistcache.proto=github.com/rabbicse/distcache/examples/protobuf/go/distcachepb \
  distcache.proto
```

## Set and get

```go
req := &pb.Request{Op: &pb.Request_Set{Set: &pb.Set{Key: []byte("k"), Value: []byte("v"), TtlMs: 60_000}}}
protodelim.MarshalTo(conn, req)
reply := new(pb.Reply)
protodelim.UnmarshalOptions{MaxSize: -1}.UnmarshalFrom(br, reply) // br: a bufio.Reader on conn
```

`UnmarshalOptions.MaxSize` is 4 MiB by default; `-1` removes the limit, for
large values.
