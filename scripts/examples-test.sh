#!/usr/bin/env bash
# examples-test.sh [name...]
#
# Runs the client examples in examples/ (the language tours, the protobuf-port
# programs and the framework apps with their tests), each in its language's
# Docker image against a DistCache container of its own built from this
# checkout. With no names it runs them all; `examples-test.sh list` prints the
# names. Needs Docker and bash on Linux.
#
#   NOPW=1   the server has no password and the clients send none (default:
#            a random password in DISTCACHE_PASSWORD on both sides)
#   PAR=n    examples run at once (default 4)
#   OUT=dir  logs: <name>.log per example and summary.txt (default a new
#            temporary directory)
#
# The examples are copied to $OUT/src first, so their build output (written
# by root in the containers) stays out of the checkout. Package caches live
# in Docker volumes named distcache-ex-<cache>-<example>. Exits non-zero if
# any example fails, after printing the tail of its log.
set -u
ROOT=$(cd "$(dirname "$0")/.." && pwd)

# name|image|dir under examples/|command
LIST=$(cat <<'EOF'
go|golang:1.27|go|go run .
python|python:3.13|python|python -m venv /tmp/v && /tmp/v/bin/pip install -q -r requirements.txt && /tmp/v/bin/python main.py
node|node:22|node|npm install --no-audit --no-fund -s && npm start -s
java|maven:3-eclipse-temurin-21|java|mvn -q -B compile exec:java
kotlin|gradle:jdk21|kotlin|./gradlew -q --no-daemon run
csharp|mcr.microsoft.com/dotnet/sdk:10.0|csharp|dotnet run
ruby|ruby:3.4|ruby|bundle install -j4 --quiet && bundle exec ruby main.rb
php|composer:2|php|composer install -q && php main.php
rust|rust:1|rust|cargo run --locked -q
pb-go|golang:1.27|protobuf/go|go run .
pb-java|maven:3-eclipse-temurin-21|protobuf/java|mvn -q -B compile exec:java
pb-python|python:3.13|protobuf/python|python -m venv /tmp/v && /tmp/v/bin/pip install -q -r requirements.txt && /tmp/v/bin/python main.py
pb-node|node:22|protobuf/node|npm install --no-audit --no-fund -s && npm start -s
pb-rust|rust:1|protobuf/rust|cargo run -q
pb-csharp|mcr.microsoft.com/dotnet/sdk:9.0|protobuf/csharp|dotnet run
pb-php|composer:2|protobuf/php|apk add -q --no-cache protobuf && composer install -q && php main.php
pb-ruby|ruby:3.4|protobuf/ruby|bundle install -j4 --quiet && bundle exec ruby main.rb
pb-kotlin|gradle:jdk21|protobuf/kotlin|./gradlew -q --no-daemon run
spring-boot|maven:3-eclipse-temurin-21|spring-boot|mvn -q -B test
aspnet-core|mcr.microsoft.com/dotnet/sdk:10.0|aspnet-core|dotnet test
rails|ruby:3.4|rails|bundle install -j4 --quiet && bin/rails test
laravel|composer:2|laravel|cp -n .env.example .env; composer install -q && php artisan key:generate -q && php artisan test
EOF
)
if [ "${1:-}" = list ]; then echo "$LIST" | cut -d'|' -f1; exit 0; fi
if [ $# -gt 0 ]; then
  for n in "$@"; do
    echo "$LIST" | grep -q "^$n|" || { echo "unknown example: $n (see: $0 list)" >&2; exit 2; }
  done
  LIST=$(echo "$LIST" | grep -E "^($(IFS='|'; echo "$*"))\|")
fi

OUT=${OUT:-$(mktemp -d "${TMPDIR:-/tmp}/distcache-examples.XXXXXX")}
mkdir -p "$OUT/src"
OUT=$(cd "$OUT" && pwd)
SRC=$OUT/src
cp -R "$ROOT/examples" "$ROOT/proto" "$SRC/"
ENVF=$OUT/password.env
(umask 077; echo "DISTCACHE_PASSWORD=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')" > "$ENVF")
PAR=${PAR:-4}
NOPW=${NOPW:-}

# caches prints the -v flags for an example's package caches: one Docker
# volume per example and cache, so examples running at once never write the
# same volume (a cold volume shared by two containers races on Docker's
# first-mount copy and on unpacking packages).
caches() {
  local name=$1 image=$2 spec
  case $image in
    golang*) spec="gomod:/go/pkg/mod gobuild:/root/.cache/go-build" ;;
    maven*) spec="m2:/root/.m2" ;;
    gradle*) spec="gradle:/root/.gradle" ;;
    node*) spec="npm:/root/.npm" ;;
    python*) spec="pip:/root/.cache/pip" ;;
    rust*) spec="cargo:/usr/local/cargo/registry" ;;
    *dotnet*) spec="nuget:/root/.nuget" ;;
    ruby*) spec="bundle:/usr/local/bundle" ;;
    composer*) spec="composer:/tmp/cache" ;;
  esac
  for c in $spec; do printf -- '-v distcache-ex-%s-%s:%s ' "${c%%:*}" "$name" "${c#*:}"; done
}

# one runs a single "name|image|dir|command" line.
one() {
  IFS='|' read -r name image dir cmd <<<"$1"
  net=distcache-ex-net-$name srv=distcache-ex-srv-$name log=$OUT/$name.log
  docker rm -f "$srv" "distcache-ex-$name" >/dev/null 2>&1
  docker network rm "$net" >/dev/null 2>&1
  docker network create "$net" >/dev/null
  if [ -n "$NOPW" ]; then
    senv=(-e DISTCACHE_ALLOW_NO_AUTH=yes); cenv=()
  else
    senv=(--env-file "$ENVF"); cenv=(--env-file "$ENVF")
  fi
  docker run -d --name "$srv" --network "$net" --network-alias distcache "${senv[@]}" \
    --tmpfs /data:uid=65532,gid=65532 distcache:ex \
    --dir /data --protected-mode no --protobuf-port 6390 --web-port 0 >/dev/null
  start=$(date +%s)
  # Java prefers IPv4: Docker networks without IPv6 otherwise fail the Gradle
  # wrapper download with "Network is unreachable".
  docker run --rm --name "distcache-ex-$name" --network "$net" "${cenv[@]}" \
    -e DISTCACHE_ADDR=distcache:7390 -e DISTCACHE_PB_ADDR=distcache:6390 \
    -e GOFLAGS=-buildvcs=false -e JAVA_TOOL_OPTIONS=-Djava.net.preferIPv4Stack=true \
    -e DOTNET_CLI_TELEMETRY_OPTOUT=1 -e DOTNET_NOLOGO=1 \
    $(caches "$name" "$image") -v "$SRC":/src -w "/src/examples/$dir" "$image" sh -c "$cmd" >"$log" 2>&1
  rc=$?
  secs=$(( $(date +%s) - start ))
  if [ $rc -eq 0 ]; then res=PASS; else res="FAIL($rc)"; fi
  printf '%-12s %-9s %4ss\n' "$name" "$res" "$secs" | tee -a "$OUT/summary.txt"
  docker rm -f "$srv" >/dev/null 2>&1
  docker network rm "$net" >/dev/null 2>&1
}
export -f one caches
export OUT ENVF SRC NOPW

echo "== building the server image (distcache:ex)"
docker build -q -t distcache:ex -f "$ROOT/deploy/docker/Dockerfile" "$ROOT" >/dev/null || { echo "server image build failed" >&2; exit 1; }
echo "== running $(echo "$LIST" | wc -l | tr -d ' ') examples $([ -n "$NOPW" ] && echo without || echo with) a password, logs in $OUT"
: > "$OUT/summary.txt"
echo "$LIST" | tr '\n' '\0' | xargs -0 -P "$PAR" -I{} bash -c 'one "$@"' _ {}
echo "== summary"; sort "$OUT/summary.txt"
failed=$(grep -c FAIL "$OUT/summary.txt")
for n in $(grep FAIL "$OUT/summary.txt" | cut -d' ' -f1); do
  echo "== $n (last 40 lines of $OUT/$n.log)"; tail -n 40 "$OUT/$n.log"
done
[ "$failed" -eq 0 ]
