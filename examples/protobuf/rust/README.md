# Rust: the protobuf port with prost

Typed requests with messages generated from `proto/distcache.proto` by prost.
`build.rs` compiles the schema at build time with the `protoc` bundled in the
`protoc-bin-vendored` crate, so there is no separate step and no system
`protoc` is needed. Nothing generated is checked in. `main.rs` uses prost's
`encode_length_delimited_to_vec` to send; it reads the reply's varint length
itself, because the reply comes from a stream.

## Run

Start a server with `--protobuf-port 6390` (see [../README.md](../README.md)), then:

```sh
cd examples/protobuf/rust
cargo run
```

Set `DISTCACHE_PB_ADDR=host:port` for another address. If the server has a password, set `DISTCACHE_PASSWORD`; the example sends `AUTH` first.

With Docker, from the repository root (the server on the same host). The whole
repository is mounted because the schema is outside this folder:

```sh
docker run --rm --network host -v "$PWD":/src -w /src/examples/protobuf/rust rust:1 cargo run
```

## Set and get

```rust
let req = pb::Request {
    args: vec![],
    op: Some(pb::request::Op::Set(pb::Set {
        key: b"k".to_vec(),
        value: b"v".to_vec(),
        ttl_ms: 60_000,
        ..Default::default()
    })),
};
sock.write_all(&req.encode_length_delimited_to_vec())?;
let reply = read_reply(&mut reader)?; // reader = BufReader over the socket
```

The delete operation is `Op::Delete(pb::Del { keys })`, and a Reply's value is
`reply.value`, an `Option<pb::reply::Value>`.
