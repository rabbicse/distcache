# Java: the protobuf port with protobuf-java

Typed requests with classes that Maven generates from
`../../../proto/distcache.proto` at build time (protobuf-maven-plugin downloads
`protoc`), and the framing of `writeDelimitedTo` / `parseDelimitedFrom`.

## Run

Start a server with `--protobuf-port 6390` (see [../README.md](../README.md)), then:

```sh
cd examples/protobuf/java
mvn -q compile exec:java
```

With Docker, from the repository root (the server on the same host). The whole
repository is mounted because the schema is outside this folder:

```sh
docker run --rm --network host -v "$PWD":/src -w /src/examples/protobuf/java \
  maven:3-eclipse-temurin-21 mvn -q compile exec:java
```

## Set and get

```java
Request.newBuilder().setSet(Distcache.Set.newBuilder()
    .setKey(ByteString.copyFromUtf8("k")).setValue(ByteString.copyFromUtf8("v")).setTtlMs(60_000))
    .build().writeDelimitedTo(out);
out.flush();
Reply reply = Reply.parseDelimitedFrom(in);
```

The generated `Set` is `distcache.v1.Distcache.Set`; write it qualified, or it
clashes with `java.util.Set`.
