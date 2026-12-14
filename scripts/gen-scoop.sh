#!/usr/bin/env bash
# Writes Scoop manifests for a release from its SHA256SUMS:
#
#   scripts/gen-scoop.sh 2.1.0 dist/SHA256SUMS
#
# dist/scoop/distcache.json installs distcache-server, distcache-cli and
# distcache-bench from the windows amd64 and arm64 release zips;
# dist/scoop/distcache-cli.json installs only the client, from the
# distcache-cli-* zips. Their checkver and autoupdate sections follow the
# GitHub releases, so a bucket's update job (Scoop's checkver.ps1 -Update)
# can move them to a new version by itself. OUT_DIR overrides the output
# directory.
#
# Scoop installs from a manifest URL or a bucket repository; see
# docs/guides/03-deployment.md.
set -euo pipefail

if [ $# -ne 2 ]; then
  echo "usage: $0 <version> <SHA256SUMS>" >&2
  exit 2
fi
VERSION="${1#v}"
SUMS="$2"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
OUT_DIR="${OUT_DIR:-$ROOT/dist/scoop}"
REPO_URL="https://github.com/rabbicse/distcache"

if ! printf '%s' "$VERSION" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+([-.+][0-9A-Za-z.-]+)?$'; then
  echo "version $VERSION is not x.y.z" >&2
  exit 2
fi
if [ ! -r "$SUMS" ]; then
  echo "cannot read $SUMS" >&2
  exit 2
fi

# sum FILE prints FILE's checksum from SHA256SUMS, or fails.
sum() {
  local s
  s="$(awk -v f="$1" '{ n = $2; sub(/^\*/, "", n); if (n == f) { print $1; exit } }' "$SUMS")"
  if ! printf '%s' "$s" | grep -Eq '^[0-9a-f]{64}$'; then
    echo "no SHA-256 for $1 in $SUMS" >&2
    exit 1
  fi
  printf '%s' "$s"
}

# manifest PREFIX DESCRIPTION BINS EXTRA prints the manifest for the zips
# PREFIX-<version>-windows-<arch>.zip. BINS is the JSON array of executables;
# EXTRA is inserted after "bin" (empty, or lines ending in a comma).
manifest() {
  local prefix="$1" description="$2" bins="$3" extra="$4" amd64 arm64
  amd64="$(sum "$prefix-$VERSION-windows-amd64.zip")" || return 1
  arm64="$(sum "$prefix-$VERSION-windows-arm64.zip")" || return 1
  cat <<EOF
{
    "version": "$VERSION",
    "description": "$description",
    "homepage": "$REPO_URL",
    "license": "Apache-2.0",
    "architecture": {
        "64bit": {
            "url": "$REPO_URL/releases/download/v$VERSION/$prefix-$VERSION-windows-amd64.zip",
            "hash": "$amd64",
            "extract_dir": "$prefix-$VERSION-windows-amd64"
        },
        "arm64": {
            "url": "$REPO_URL/releases/download/v$VERSION/$prefix-$VERSION-windows-arm64.zip",
            "hash": "$arm64",
            "extract_dir": "$prefix-$VERSION-windows-arm64"
        }
    },
    "bin": $bins,
$extra    "checkver": {
        "github": "$REPO_URL"
    },
    "autoupdate": {
        "architecture": {
            "64bit": {
                "url": "$REPO_URL/releases/download/v\$version/$prefix-\$version-windows-amd64.zip",
                "extract_dir": "$prefix-\$version-windows-amd64"
            },
            "arm64": {
                "url": "$REPO_URL/releases/download/v\$version/$prefix-\$version-windows-arm64.zip",
                "extract_dir": "$prefix-\$version-windows-arm64"
            }
        },
        "hash": {
            "url": "\$baseurl/SHA256SUMS"
        }
    }
}
EOF
}

# The sample config keeps data in the working directory, which Scoop replaces
# on every update; persisting the config keeps edits, and the note points the
# data at a folder of its own.
server_extra='    "persist": "distcache.conf",
    "notes": [
        "Start the server with a data folder outside the app directory (create it first):",
        "  distcache-server \"$dir\\distcache.conf\" --dir C:\\distcache-data",
        "It listens on port 7390; the web console is http://localhost:7380."
    ],
'

server="$(manifest distcache \
  "Redis-compatible in-memory server that runs commands on every CPU core" \
  '["distcache-server.exe", "distcache-cli.exe", "distcache-bench.exe"]' \
  "$server_extra")" || exit 1
cli="$(manifest distcache-cli \
  "Command-line client for DistCache, compatible with redis-cli 8.4" \
  '["distcache-cli.exe"]' \
  "")" || exit 1

mkdir -p "$OUT_DIR"
printf '%s\n' "$server" >"$OUT_DIR/distcache.json"
printf '%s\n' "$cli" >"$OUT_DIR/distcache-cli.json"
echo "wrote $OUT_DIR/distcache.json and $OUT_DIR/distcache-cli.json" >&2
