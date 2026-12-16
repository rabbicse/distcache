# PHP: the protobuf port with google/protobuf

Typed requests with classes generated from `proto/distcache.proto`. `main.php`
generates them into `gen/` on first run by calling `protoc`, so `protoc` must be
installed (`apt-get install protobuf-compiler`, `brew install protobuf`). The
google/protobuf package has no length-prefix helpers, so `main.php` writes and
reads the varint itself.

## Run

Start a server with `--protobuf-port 6390` (see [../README.md](../README.md)), then:

```sh
cd examples/protobuf/php
composer install
php main.php
```

With Docker, from the repository root (the server on the same host). The whole
repository is mounted because the schema is outside this folder; the `composer`
image is Alpine, so `protoc` comes from `apk`:

```sh
docker run --rm --network host -v "$PWD":/src -w /src/examples/protobuf/php composer:2 \
  sh -c 'apk add -q --no-cache protobuf && composer install -q && php main.php'
```

On a Debian image such as `php:8.4-cli`, install `protobuf-compiler`, `git` and
`unzip` with `apt-get`, and Composer itself, before the same two commands.

To generate the classes yourself instead, with any `protoc`:

```sh
protoc -I ../../../proto --php_out=gen ../../../proto/distcache.proto
```

The classes are in the namespace `Distcache\V1` (package `distcache.v1`).

## Set and get

```php
fwrite($sock, frame((new Request())->setSet((new Set())->setKey('k')->setValue('v')->setTtlMs(60000))));
$reply = readReply($sock);  // $sock = stream_socket_client('tcp://127.0.0.1:6390')
```

The delete operation is the field `delete`, so the setter is `setDelete`:
`(new Request())->setDelete((new Del())->setKeys(['a', 'b']))`.
