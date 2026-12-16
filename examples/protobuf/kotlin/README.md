# Kotlin: the protobuf port with protobuf-java

Typed requests with classes that Gradle generates from
`../../../proto/distcache.proto` at build time (the `com.google.protobuf`
plugin downloads `protoc`; no generated code is checked in), and the framing of
`writeDelimitedTo` / `parseDelimitedFrom`. This is the Kotlin twin of
[../java](../java/README.md).

## Run

Start a server with `--protobuf-port 6390` (see [../README.md](../README.md)), then:

```sh
cd examples/protobuf/kotlin
./gradlew -q run
```

With Docker, from the repository root (the server on the same host). The whole
repository is mounted because the schema is outside this folder:

```sh
docker run --rm --network host -v "$PWD":/src -w /src/examples/protobuf/kotlin gradle:jdk21 \
  gradle -q run
```

Set `DISTCACHE_PB_ADDR=host:port` to use another address (default
`127.0.0.1:6390`). If the server has a password, set `DISTCACHE_PASSWORD`; the example sends `AUTH` first.

## Set and get

```kotlin
Request.newBuilder()
    .setSet(PbSet.newBuilder().setKey(b("k")).setValue(b("v")).setTtlMs(60_000))
    .build().writeDelimitedTo(out)
out.flush()
val reply = Reply.parseDelimitedFrom(input)  // null when the connection closed
```

The generated `Set` is `distcache.v1.Distcache.Set`; import it with an alias
(`import distcache.v1.Distcache.Set as PbSet`), or it clashes with Kotlin's
`Set`. The delete operation is the field `delete` (`setDelete`) holding a
`Del`.

## On Android

The same classes work on Android: replace `protobuf-java` with
`protobuf-javalite` and generate with the `lite` option (`builtins { id("java") { option("lite") } }`
in the `protobuf { generateProtoTasks }` block). The socket code is unchanged;
run it off the main thread.
