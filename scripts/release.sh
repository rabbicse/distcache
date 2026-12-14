#!/usr/bin/env bash
# Builds the release archives for every supported platform into dist/.
#
#   scripts/release.sh            # version taken from src/internal/server/server.go
#   VERSION=1.2.0 scripts/release.sh
#   TARGETS="linux/amd64 windows/amd64" scripts/release.sh
#
# Each archive holds distcache-server, distcache-bench, distcache-cli, a sample
# distcache.conf, the LICENSE, NOTICE and README. Linux archives also carry a
# systemd unit. Next to each one, distcache-cli-<version>-<os>-<arch> holds only
# the client (the same binary), LICENSE, NOTICE and a short README, and
# distcache-gateway-<version>-<os>-<arch> holds the HTTP gateway (its own Go
# module in gateway/, see docs/guides/09-gateway.md) with an example token
# file. GATEWAY=0 skips the gateway, whose build downloads its one dependency
# (quic-go) on first use. Windows archives are zip files, the rest tar.gz.
# dist/SHA256SUMS lists a checksum per archive; scripts/gen-homebrew.sh,
# scripts/gen-scoop.sh, scripts/gen-winget.sh and scripts/gen-packages.sh
# read it or the archives.
#
# The binaries are static (CGO_ENABLED=0) and built with -trimpath, so the
# same source and Go toolchain give the same bytes on any build machine.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

SOURCE_VERSION="$(sed -n 's/^var Version = "\(.*\)"$/\1/p' src/internal/server/server.go | head -n 1)"
VERSION="${VERSION:-$SOURCE_VERSION}"
VERSION="${VERSION#v}"
if [ -z "$VERSION" ]; then
  echo "cannot determine the version; set VERSION=x.y.z" >&2
  exit 1
fi
TARGETS="${TARGETS:-linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64}"
GATEWAY="${GATEWAY:-1}"
DIST="$ROOT/dist"
LDFLAGS="-s -w -X github.com/rabbicse/distcache/src/internal/server.Version=$VERSION -X github.com/rabbicse/distcache/src/internal/cli.Version=$VERSION"

# write_cli_readme FILE BINARY writes the README of a CLI-only archive.
write_cli_readme() {
  cat >"$1" <<EOF
# distcache-cli $VERSION

The command-line client of DistCache on its own. It takes the same options as
redis-cli 8.4, prints replies the same way and needs nothing else installed.

    ./$2                          # interactive, connects to 127.0.0.1:7390
    ./$2 -h host -p 7390 PING     # one command
    ./$2 --help

Guide: https://github.com/rabbicse/distcache/blob/v$VERSION/docs/guides/04-cli.md
Server and the full release: https://github.com/rabbicse/distcache/releases/tag/v$VERSION

Licensed under the Apache License 2.0 (LICENSE); see NOTICE.
EOF
}

# write_gateway_readme FILE BINARY writes the README of a gateway archive.
write_gateway_readme() {
  cat >"$1" <<EOF
# distcache-gateway $VERSION

An HTTPS JSON API (HTTP/1.1, HTTP/2 and HTTP/3) in front of DistCache for
browsers and mobile apps: per-user bearer tokens, key prefixes and a fixed set
of operations, never raw commands.

    ./$2 gen-token                       # a token and its hash for tokens.json
    ./$2 --tokens tokens.json --dev-self-signed --upstream 127.0.0.1:7390
    ./$2 --help

tokens.example.json is a token file to start from. TLS is required: give
--tls-cert and --tls-key (--dev-self-signed is for local testing only).

Guide: https://github.com/rabbicse/distcache/blob/v$VERSION/docs/guides/09-gateway.md

Licensed under the Apache License 2.0 (LICENSE); see NOTICE.
EOF
}

# pack DIR packs dist/DIR as a zip on Windows, else a tar.gz, and removes DIR.
pack() {
  if [ "$os" = windows ]; then
    (cd "$DIST" && zip -q -r "$1.zip" "$1")
  else
    tar -C "$DIST" -czf "$DIST/$1.tar.gz" "$1"
  fi
  rm -rf "${DIST:?}/$1"
}

rm -rf "$DIST"
mkdir -p "$DIST"

for target in $TARGETS; do
  os="${target%/*}"
  arch="${target#*/}"
  name="distcache-$VERSION-$os-$arch"
  stage="$DIST/$name"
  cli_name="distcache-cli-$VERSION-$os-$arch"
  cli_stage="$DIST/$cli_name"
  ext=""
  if [ "$os" = windows ]; then ext=".exe"; fi
  echo "== $name" >&2
  mkdir -p "$stage"
  for bin in distcache-server distcache-bench distcache-cli; do
    CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
      go build -trimpath -ldflags "$LDFLAGS" -o "$stage/$bin$ext" "./src/cmd/$bin"
  done
  cp LICENSE NOTICE README.md deploy/distcache.conf "$stage/"
  if [ "$os" = linux ]; then
    cp deploy/systemd/distcache.service "$stage/"
  fi

  echo "== $cli_name" >&2
  mkdir -p "$cli_stage"
  cp "$stage/distcache-cli$ext" LICENSE NOTICE "$cli_stage/"
  write_cli_readme "$cli_stage/README.md" "distcache-cli$ext"

  pack "$name"
  pack "$cli_name"

  if [ "$GATEWAY" != 0 ]; then
    gw_name="distcache-gateway-$VERSION-$os-$arch"
    gw_stage="$DIST/$gw_name"
    echo "== $gw_name" >&2
    mkdir -p "$gw_stage"
    (cd gateway && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
      go build -trimpath -ldflags "-s -w -X main.Version=$VERSION" \
      -o "$gw_stage/distcache-gateway$ext" ./cmd/distcache-gateway)
    cp LICENSE NOTICE deploy/docker/gateway/tokens.example.json "$gw_stage/"
    write_gateway_readme "$gw_stage/README.md" "distcache-gateway$ext"
    pack "$gw_name"
  fi
done

cd "$DIST"
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum distcache-* >SHA256SUMS
else
  shasum -a 256 distcache-* >SHA256SUMS
fi
echo "wrote $(ls distcache-* | wc -l | tr -d ' ') archives and SHA256SUMS to $DIST" >&2
