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
# the client (the same binary), LICENSE, NOTICE and a short README. Windows
# archives are zip files, the rest tar.gz. dist/SHA256SUMS lists a checksum per
# archive; scripts/gen-homebrew.sh and scripts/gen-scoop.sh read it.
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
done

cd "$DIST"
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum distcache-* >SHA256SUMS
else
  shasum -a 256 distcache-* >SHA256SUMS
fi
echo "wrote $(ls distcache-* | wc -l | tr -d ' ') archives and SHA256SUMS to $DIST" >&2
