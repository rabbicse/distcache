# Ruby: the protobuf port with google-protobuf

Typed requests with a file generated from `proto/distcache.proto`. `main.rb`
generates `distcache_pb.rb` on first run with the `protoc` bundled in the
grpc-tools gem, so there is no separate step. The google-protobuf gem has no
length-prefix helpers, so `main.rb` writes and reads the varint itself.

## Run

Start a server with `--protobuf-port 6390` (see [../README.md](../README.md)), then:

```sh
cd examples/protobuf/ruby
bundle install
bundle exec ruby main.rb
```

With Docker, from the repository root (the server on the same host). The whole
repository is mounted because the schema is outside this folder:

```sh
docker run --rm --network host -v "$PWD":/src -w /src/examples/protobuf/ruby ruby:3.4 \
  sh -c 'bundle config set --local path /tmp/bundle && bundle install --quiet && bundle exec ruby main.rb'
```

To generate the file yourself instead:

```sh
bundle exec grpc_tools_ruby_protoc -I ../../../proto --ruby_out=. ../../../proto/distcache.proto
```

The messages are in the module `Distcache::V1` (package `distcache.v1`);
`Distcache::V1::Set` is the protobuf message, not Ruby's `Set`.

## Set and get

```ruby
sock.write(frame(PB::Request.new(set: PB::Set.new(key: "k".b, value: "v".b, ttl_ms: 60_000))))
reply = read_reply(sock)  # sock = TCPSocket.new("127.0.0.1", 6390)
```

The delete operation is the field `delete`:
`PB::Request.new(delete: PB::Del.new(keys: ["a".b, "b".b]))`.
