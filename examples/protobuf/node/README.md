# Node.js: the protobuf port with protobufjs

Typed requests with [protobufjs](https://www.npmjs.com/package/protobufjs).
`main.ts` loads `proto/distcache.proto` at start-up, so there is no generated
code and no build step. `Type.encodeDelimited` writes the varint length in
front of a request; `main.ts` reads the varint of a reply itself, because
the reply comes from a stream.

## Run

Start a server with `--protobuf-port 6390` (see [../README.md](../README.md)), then:

```sh
cd examples/protobuf/node
npm install
npm start
```

With Docker, from the repository root (the server on the same host). The whole
repository is mounted because the schema is outside this folder:

```sh
docker run --rm --network host -v "$PWD":/src -w /src/examples/protobuf/node node:22 \
  sh -c 'npm install --no-audit --no-fund && npm start'
```

Set `DISTCACHE_PB_ADDR=host:port` to use another address. If the server has a password, set `DISTCACHE_PASSWORD`; the example sends `AUTH` first.

## Set and get

```ts
sock.write(Request.encodeDelimited(Request.fromObject({ set: { key: Buffer.from("k"), value: Buffer.from("v"), ttlMs: 60_000 } })).finish());
const size = await reader.varint();
const reply = Reply.toObject(Reply.decode(await reader.exact(size)), { oneofs: true, bytes: Buffer });
// reply.value === "simpleString", reply.simpleString is "OK"
```

protobufjs names fields in camel case (`ttlMs`, `incrBy`, `bulkString`). The
`oneofs: true` option adds `value`, the name of the field that is set.
