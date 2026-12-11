#!/usr/bin/env bash
# Checks the getting-started guides against a real DistCache server.
#
#   scripts/verify-getting-started/run.sh [lang...]
#
#   lang        go python node java kotlin csharp php ruby rust
#               (no argument = all nine languages)
#   cli         replay the entry page's distcache-cli transcript
#   frameworks  build (no run) spring-boot aspnet-core laravel rails fullstack
#               (each of these can also be named alone)
#   all         the nine languages, cli and frameworks
#
# It needs: a DistCache server already listening on 127.0.0.1:7390 with no
# password, and Docker. Every container is named distcache-gs-*, runs with
# --rm --network host, and nothing is ever removed except those containers.
# Toolchain caches live in volumes named distcache-gs-*.
#
# For each language the program and the expected output are cut out of the
# page itself (docs/getting-started/<lang>.md, sections 4 and 5), the project
# is created with the page's own install step, the program runs in the
# toolchain's official image, and stdout is compared with the page, ignoring
# trailing whitespace.
#
# Environment:
#   OUT               result directory (default ./gs-out)
#   DISTCACHE_ADDR    server address (default 127.0.0.1:7390)
#   GS_TIMEOUT        seconds allowed for one container (default 1800)
#   IMG_GO IMG_PYTHON IMG_NODE IMG_JAVA IMG_KOTLIN IMG_CSHARP IMG_PHP
#   IMG_RUBY IMG_RUST IMG_RAILS IMG_NODE_BUILD   override an image
set -u

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
REPO=$(cd "$HERE/../.." && pwd)
DOCS=$REPO/docs/getting-started
OUT=${OUT:-./gs-out}
mkdir -p "$OUT" || exit 2
OUT=$(cd "$OUT" && pwd)
ADDR=${DISTCACHE_ADDR:-127.0.0.1:7390}
GS_TIMEOUT=${GS_TIMEOUT:-1800}

LANGS=(go python node java kotlin csharp php ruby rust)
FRAMEWORKS=(spring-boot aspnet-core laravel rails fullstack)

IMG_GO=${IMG_GO:-golang:1.27}
IMG_PYTHON=${IMG_PYTHON:-python:3.13-slim}
IMG_NODE=${IMG_NODE:-node:22-slim}
IMG_JAVA=${IMG_JAVA:-maven:3-eclipse-temurin-21}
IMG_KOTLIN=${IMG_KOTLIN:-gradle:9-jdk21}
IMG_CSHARP=${IMG_CSHARP:-mcr.microsoft.com/dotnet/sdk:10.0}
IMG_PHP=${IMG_PHP:-php:8.4-cli}
IMG_RUBY=${IMG_RUBY:-ruby:3.4}
IMG_RUST=${IMG_RUST:-rust:1}
IMG_RAILS=${IMG_RAILS:-ruby:3.4}
IMG_NODE_BUILD=${IMG_NODE_BUILD:-node:22-slim}

failed=()
passed=()

# ---------------------------------------------------------------- helpers

# blk PAGE SECTION-REGEX LANG N: print fenced block N of a section.
blk() { awk -v sec="$2" -v lang="$3" -v n="$4" -f "$HERE/extract.awk" "$1"; }

# norm: drop trailing whitespace on every line and trailing blank lines.
norm() {
  sed -e 's/[[:space:]]*$//' | awk '{a[NR] = $0} END {n = NR; while (n > 0 && a[n] == "") n--; for (i = 1; i <= n; i++) print a[i]}'
}

# savepath PAGE DEFAULT: the file name in the page's "Save this as `...`".
savepath() {
  local p
  p=$(grep -o 'Save this as `[^`]*`' "$1" | head -n 1 | sed 's/^Save this as `//; s/`$//')
  echo "${p:-$2}"
}

need() {
  local f=$1
  if [ ! -s "$f" ]; then
    echo "could not extract $2 from the page ($f is empty)" >&2
    return 1
  fi
}

server_check() {
  local host=${ADDR%:*} port=${ADDR##*:} reply
  reply=$( { exec 3<>"/dev/tcp/$host/$port"; printf 'PING\r\n' >&3; read -r -t 3 line <&3; printf '%s' "$line"; } 2>/dev/null )
  case $reply in
    +PONG*) return 0 ;;
    "") echo "no server answered on $ADDR; start one with no password first" >&2; return 1 ;;
    *) echo "server on $ADDR did not answer PING with +PONG (got: $reply); it must have no password" >&2; return 1 ;;
  esac
}

# phase NAME IMAGE DIR: run DIR/in/{build,run}.sh in a container.
# Uses the globals VOLS and ENVS (both arrays, never empty).
phase() {
  local name=$1 image=$2 dir=$3
  mkdir -p "$dir/out"
  timeout "$GS_TIMEOUT" docker run --rm --name "distcache-gs-$name" --network host --user 0:0 \
    -e "DISTCACHE_ADDR=$ADDR" -e "HOST_UID=$(id -u)" -e "HOST_GID=$(id -g)" \
    "${ENVS[@]}" "${VOLS[@]}" \
    -v "$dir/in:/in:ro" -v "$dir/out:/out" -v "$HERE:/harness:ro" -v "$REPO:/repo:ro" \
    "$image" bash /harness/container-entry.sh >"$dir/docker.log" 2>&1
  local rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "docker run exited with status $rc (see $dir/docker.log)" >>"$dir/docker.log"
    echo docker >"$dir/out/failed"
  fi
  return 0
}

tail_logs() {
  local dir=$1
  for f in docker.log out/build.log out/run.err; do
    [ -s "$dir/$f" ] || continue
    echo "  --- last 40 lines of $f"
    tail -n 40 "$dir/$f" | sed 's/^/  | /'
  done
}

record() { # NAME OK
  if [ "$2" = yes ]; then passed+=("$1"); echo "PASS  $1"; else failed+=("$1"); echo "FAIL  $1"; fi
}

# ---------------------------------------------------------------- languages

# Each gen_* writes $1/in/{build.sh,run.sh,program,...}, and sets IMAGE, VOLS
# and ENVS. The install step is the page's own first "sh" block of section 2.

gen_go() {
  local d=$1/in p=$DOCS/go.md
  blk "$p" '^## 2[.]' sh 1 >"$d/install.sh"
  { cat "$d/install.sh"; echo "cp /in/program $(savepath "$p" main.go)"; echo 'go build ./...'; } >"$d/build.sh"
  echo 'go run .' >"$d/run.sh"
  IMAGE=$IMG_GO
  VOLS=(-v distcache-gs-gomod:/gomod -v distcache-gs-gocache:/gocache)
  ENVS=(-e GOMODCACHE=/gomod -e GOCACHE=/gocache -e GOFLAGS=-buildvcs=false)
}

gen_python() {
  local d=$1/in p=$DOCS/python.md
  { blk "$p" '^## 2[.]' sh 1; echo "cp /in/program $(savepath "$p" main.py)"; } >"$d/build.sh"
  echo '.venv/bin/python main.py' >"$d/run.sh"
  IMAGE=$IMG_PYTHON
  VOLS=(-v distcache-gs-pip:/pip)
  ENVS=(-e PIP_CACHE_DIR=/pip -e PIP_DISABLE_PIP_VERSION_CHECK=1)
}

gen_node() {
  local d=$1/in p=$DOCS/node.md
  { blk "$p" '^## 2[.]' sh 1; echo "cp /in/program $(savepath "$p" main.ts)"; } >"$d/build.sh"
  echo 'npx tsx main.ts' >"$d/run.sh"
  IMAGE=$IMG_NODE
  VOLS=(-v distcache-gs-npm:/root/.npm)
  ENVS=(-e NPM_CONFIG_UPDATE_NOTIFIER=false)
}

gen_java() {
  local d=$1/in p=$DOCS/java.md
  blk "$p" '^## 2[.]' xml 1 >"$d/pom.xml"
  need "$d/pom.xml" "the pom.xml" || return 1
  {
    blk "$p" '^## 2[.]' sh 1
    echo 'cp /in/pom.xml pom.xml'
    echo "cp /in/program $(savepath "$p" src/main/java/dev/distcache/started/Main.java)"
    echo 'mvn -q compile'
    echo 'mvn -q org.codehaus.mojo:exec-maven-plugin:3.5.0:help >/dev/null 2>&1 || true'
  } >"$d/build.sh"
  echo 'mvn -q exec:java' >"$d/run.sh"
  IMAGE=$IMG_JAVA
  VOLS=(-v distcache-gs-m2:/root/.m2)
  ENVS=(-e MAVEN_OPTS=-Djava.net.preferIPv4Stack=true)
}

gen_kotlin() {
  local d=$1/in p=$DOCS/kotlin.md
  blk "$p" '^## 2[.]' kotlin 1 >"$d/settings.gradle.kts"
  blk "$p" '^## 2[.]' kotlin 2 >"$d/build.gradle.kts"
  need "$d/settings.gradle.kts" "settings.gradle.kts" || return 1
  need "$d/build.gradle.kts" "build.gradle.kts" || return 1
  {
    blk "$p" '^## 2[.]' sh 1
    echo 'cp /in/settings.gradle.kts settings.gradle.kts'
    echo 'cp /in/build.gradle.kts build.gradle.kts'
    echo "cp /in/program $(savepath "$p" src/main/kotlin/Main.kt)"
    echo 'gradle --console=plain -q installDist'
  } >"$d/build.sh"
  echo 'gradle --console=plain -q run' >"$d/run.sh"
  IMAGE=$IMG_KOTLIN
  VOLS=(-v distcache-gs-gradle:/gradle)
  ENVS=(-e GRADLE_USER_HOME=/gradle)
}

gen_csharp() {
  local d=$1/in p=$DOCS/csharp.md
  { blk "$p" '^## 2[.]' sh 1; echo 'cp /in/program Program.cs'; echo 'dotnet build -v q --nologo'; } >"$d/build.sh"
  echo 'dotnet run --no-build' >"$d/run.sh"
  IMAGE=$IMG_CSHARP
  VOLS=(-v distcache-gs-nuget:/nuget)
  ENVS=(-e NUGET_PACKAGES=/nuget -e DOTNET_CLI_TELEMETRY_OPTOUT=1 -e DOTNET_NOLOGO=1 -e DOTNET_SKIP_FIRST_TIME_EXPERIENCE=1)
}

# composer_setup: the php image has neither composer, git nor unzip.
composer_setup() {
  cat <<'X'
apt-get update -qq
apt-get install -y -qq git unzip >/dev/null
php -r "copy('https://getcomposer.org/installer', '/tmp/composer-setup.php');"
php /tmp/composer-setup.php --quiet --install-dir=/usr/local/bin --filename=composer
X
}

gen_php() {
  local d=$1/in p=$DOCS/php.md
  { composer_setup; blk "$p" '^## 2[.]' sh 1; echo "cp /in/program $(savepath "$p" main.php)"; echo 'php -l main.php'; } >"$d/build.sh"
  echo 'php main.php' >"$d/run.sh"
  IMAGE=$IMG_PHP
  VOLS=(-v distcache-gs-composer:/composer)
  ENVS=(-e COMPOSER_HOME=/composer -e COMPOSER_ALLOW_SUPERUSER=1 -e COMPOSER_NO_INTERACTION=1)
}

gen_ruby() {
  local d=$1/in p=$DOCS/ruby.md
  blk "$p" '^## 2[.]' ruby 1 >"$d/Gemfile"
  need "$d/Gemfile" "the Gemfile" || return 1
  {
    blk "$p" '^## 2[.]' sh 1
    echo 'cp /in/Gemfile Gemfile'
    blk "$p" '^## 2[.]' sh 2
    echo "cp /in/program $(savepath "$p" main.rb)"
  } >"$d/build.sh"
  echo 'bundle exec ruby main.rb' >"$d/run.sh"
  IMAGE=$IMG_RUBY
  VOLS=(-v distcache-gs-gems:/bundle)
  ENVS=(-e BUNDLE_PATH=/bundle)
}

gen_rust() {
  local d=$1/in p=$DOCS/rust.md
  blk "$p" '^## 2[.]' toml 1 >"$d/deps.toml"
  need "$d/deps.toml" "the Cargo dependencies" || return 1
  {
    blk "$p" '^## 2[.]' sh 1
    echo "sed -i '/^\\[dependencies\\]/,\$d' Cargo.toml"
    echo 'cat /in/deps.toml >>Cargo.toml'
    echo "cp /in/program $(savepath "$p" src/main.rs)"
    echo 'cargo build -q'
  } >"$d/build.sh"
  echo 'cargo run -q' >"$d/run.sh"
  IMAGE=$IMG_RUST
  VOLS=(-v distcache-gs-cargo:/cargo)
  ENVS=(-e CARGO_HOME=/cargo)
}

run_lang() {
  local lang=$1 dir=$OUT/$1 page=$DOCS/$1.md
  rm -rf "${dir:?}/in" "${dir:?}/out" 2>/dev/null
  mkdir -p "$dir/in" "$dir/out"
  if [ ! -f "$page" ]; then record "$lang" no; echo "  missing page $page"; return; fi
  blk "$page" '^## 4[.]' '*' 1 >"$dir/in/program"
  blk "$page" '^## 5[.]' text 1 | norm >"$dir/expected.txt"
  if ! need "$dir/in/program" "the program (section 4)" || ! need "$dir/expected.txt" "the expected output (section 5)"; then
    record "$lang" no; return
  fi
  if ! "gen_$lang" "$dir"; then record "$lang" no; return; fi
  phase "$lang" "$IMAGE" "$dir"
  norm <"$dir/out/actual.raw" >"$dir/actual.txt" 2>/dev/null || : >"$dir/actual.txt"
  if [ -e "$dir/out/failed" ]; then
    record "$lang" no
    echo "  stage that failed: $(cat "$dir/out/failed")"
    tail_logs "$dir"
    return
  fi
  if diff -u "$dir/expected.txt" "$dir/actual.txt" >"$dir/diff.txt"; then
    record "$lang" yes
  else
    record "$lang" no
    echo "  run exit status: $(cat "$dir/out/run.rc" 2>/dev/null || echo unknown)"
    sed 's/^/  | /' "$dir/diff.txt"
    tail_logs "$dir"
  fi
}

# ---------------------------------------------------------------- cli

run_cli() {
  local dir=$OUT/cli page=$DOCS/README.md
  rm -rf "${dir:?}/in" "${dir:?}/out" 2>/dev/null
  mkdir -p "$dir/in" "$dir/out"
  blk "$page" '^## 3[.]' text 0 >"$dir/in/transcript.txt"
  if ! need "$dir/in/transcript.txt" "the transcript (section 3 of README.md)"; then record cli no; return; fi
  cat >"$dir/in/build.sh" <<'X'
cd /repo
CGO_ENABLED=0 go build -buildvcs=false -o /tmp/distcache-cli ./src/cmd/distcache-cli
cd /work
X
  # The check itself is the "run" phase, so its stdout lands in actual.raw.
  echo 'bash /harness/cli-check.sh /tmp/distcache-cli /in/transcript.txt' >"$dir/in/run.sh"
  VOLS=(-v distcache-gs-gocache:/gocache)
  ENVS=(-e GOCACHE=/gocache)
  phase cli "$IMG_GO" "$dir"
  cp "$dir/out/actual.raw" "$dir/cli.log" 2>/dev/null || : >"$dir/cli.log"
  if [ -e "$dir/out/failed" ]; then
    record cli no; tail_logs "$dir"; return
  fi
  cat "$dir/cli.log"
  if [ "$(cat "$dir/out/run.rc" 2>/dev/null)" = 0 ]; then record cli yes; else record cli no; tail_logs "$dir"; fi
}

# ---------------------------------------------------------------- frameworks
# Build only. The programs are not run.

# java_files PAGE SECTION DIR: write every java block as <Class>.java.
java_files() {
  local n=1 body cls
  mkdir -p "$3"
  while :; do
    body=$(blk "$1" "$2" java "$n")
    [ -n "$body" ] || break
    cls=$(printf '%s\n' "$body" | awk '/^public (final )?(class|record|interface) /{for(i=1;i<=NF;i++) if($i=="class"||$i=="record"||$i=="interface"){print $(i+1); exit}}')
    [ -n "$cls" ] || { echo "no public class in java block $n of $1" >&2; return 1; }
    printf '%s\n' "$body" >"$3/$cls.java"
    n=$((n + 1))
  done
}

gen_spring_boot() {
  local d=$1/in p=$DOCS/spring-boot.md
  blk "$p" '^## 3[.]' xml 1 >"$d/pom.xml"
  blk "$p" '^## 4[.]' properties 1 >"$d/application.properties"
  need "$d/pom.xml" "the pom.xml" && need "$d/application.properties" "application.properties" || return 1
  java_files "$p" '^## 5[.]' "$d/java" || return 1
  cat >"$d/build.sh" <<'X'
mkdir -p spring-boot/src/main/java/dev/distcache/example spring-boot/src/main/resources
cd spring-boot
cp /in/pom.xml pom.xml
cp /in/application.properties src/main/resources/application.properties
cp /in/java/*.java src/main/java/dev/distcache/example/
mvn -q -DskipTests compile
X
  IMAGE=$IMG_JAVA
  VOLS=(-v distcache-gs-m2:/root/.m2)
  ENVS=(-e MAVEN_OPTS=-Djava.net.preferIPv4Stack=true)
}

gen_aspnet_core() {
  local d=$1/in p=$DOCS/aspnet-core.md
  blk "$p" '^## 5[.]' csharp 1 >"$d/program"
  need "$d/program" "Program.cs" || return 1
  { blk "$p" '^## 3[.]' sh 1; echo 'cp /in/program Program.cs'; echo 'dotnet build -v q --nologo'; } >"$d/build.sh"
  IMAGE=$IMG_CSHARP
  VOLS=(-v distcache-gs-nuget:/nuget)
  ENVS=(-e NUGET_PACKAGES=/nuget -e DOTNET_CLI_TELEMETRY_OPTOUT=1 -e DOTNET_NOLOGO=1)
}

gen_laravel() {
  local d=$1/in p=$DOCS/laravel.md
  blk "$p" '^## 5[.]' php 1 >"$d/web.php"
  blk "$p" '^## 5[.]' php 2 >"$d/RecordVisit.php"
  need "$d/web.php" "routes/web.php" && need "$d/RecordVisit.php" "RecordVisit.php" || return 1
  {
    composer_setup
    blk "$p" '^## 3[.]' sh 1
    echo 'cp /in/web.php routes/web.php'
    echo 'mkdir -p app/Jobs'
    echo 'cp /in/RecordVisit.php app/Jobs/RecordVisit.php'
    echo 'php -l routes/web.php'
    echo 'php -l app/Jobs/RecordVisit.php'
    echo 'php artisan route:list'
  } >"$d/build.sh"
  IMAGE=$IMG_PHP
  VOLS=(-v distcache-gs-composer:/composer)
  ENVS=(-e COMPOSER_HOME=/composer -e COMPOSER_ALLOW_SUPERUSER=1 -e COMPOSER_NO_INTERACTION=1)
}

gen_rails() {
  local d=$1/in p=$DOCS/rails.md f
  blk "$p" '^## 4[.]' ruby 1 >"$d/app_config.rb"
  blk "$p" '^## 4[.]' ruby 2 >"$d/sidekiq.rb"
  blk "$p" '^## 4[.]' yaml 1 >"$d/cable.yml"
  blk "$p" '^## 5[.]' ruby 1 >"$d/routes.rb"
  blk "$p" '^## 5[.]' ruby 2 >"$d/demo_controller.rb"
  blk "$p" '^## 5[.]' ruby 3 >"$d/square_job.rb"
  for f in app_config.rb sidekiq.rb cable.yml routes.rb demo_controller.rb square_job.rb; do
    need "$d/$f" "$f" || return 1
  done
  # Insert the page's config lines inside "class Application < Rails::Application".
  cat >"$d/patch.rb" <<'X'
f = "config/application.rb"
s = File.read(f)
snippet = File.read("/in/app_config.rb").lines.map { |l| l.strip.empty? ? l : "    " + l }.join
s.sub!(/^(\s*class Application < Rails::Application\n)/) { $1 + snippet + "\n" } or abort("class Application not found")
File.write(f, s)
X
  {
    blk "$p" '^## 3[.]' sh 1
    cat <<'X'
ruby /in/patch.rb
cp /in/sidekiq.rb config/initializers/sidekiq.rb
cp /in/cable.yml config/cable.yml
cp /in/routes.rb config/routes.rb
cp /in/demo_controller.rb app/controllers/demo_controller.rb
mkdir -p app/sidekiq
cp /in/square_job.rb app/sidekiq/square_job.rb
for f in config/application.rb config/initializers/sidekiq.rb config/routes.rb app/controllers/demo_controller.rb app/sidekiq/square_job.rb; do ruby -c "$f"; done
bin/rails routes
X
  } >"$d/build.sh"
  IMAGE=$IMG_RAILS
  VOLS=(-v distcache-gs-gems:/bundle)
  ENVS=(-e BUNDLE_PATH=/bundle)
}

run_build_only() { # NAME GENFUNC
  local name=$1 gen=$2 dir=$OUT/$1
  rm -rf "${dir:?}/in" "${dir:?}/out" 2>/dev/null
  mkdir -p "$dir/in" "$dir/out"
  if ! "$gen" "$dir"; then record "$name (build)" no; return; fi
  phase "$name" "$IMAGE" "$dir"
  if [ -e "$dir/out/failed" ]; then record "$name (build)" no; tail_logs "$dir"; else record "$name (build)" yes; fi
}

run_fullstack() {
  local dir=$OUT/fullstack
  rm -rf "${dir:?}/in" "${dir:?}/out" 2>/dev/null
  mkdir -p "$dir/in" "$dir/out"
  cat >"$dir/in/build.sh" <<'X'
cp -r /repo/examples/fullstack /work/fullstack
(cd /work/fullstack/backend-go && go build ./... && go vet ./...)
(cd /work/fullstack/go-htmx && go build ./... && go vet ./...)
X
  VOLS=(-v distcache-gs-gomod:/gomod -v distcache-gs-gocache:/gocache)
  ENVS=(-e GOMODCACHE=/gomod -e GOCACHE=/gocache -e GOFLAGS=-buildvcs=false)
  phase fullstack-go "$IMG_GO" "$dir"
  local go_ok=yes
  [ -e "$dir/out/failed" ] && go_ok=no
  record "fullstack Go servers (build)" "$go_ok"
  [ "$go_ok" = yes ] || tail_logs "$dir"

  local rdir=$OUT/fullstack-react
  rm -rf "${rdir:?}/in" "${rdir:?}/out" 2>/dev/null
  mkdir -p "$rdir/in" "$rdir/out"
  cat >"$rdir/in/build.sh" <<'X'
cp -r /repo/examples/fullstack/frontend-react /work/frontend-react
cd /work/frontend-react
npm ci
npm run build
X
  VOLS=(-v distcache-gs-npm:/root/.npm)
  ENVS=(-e NPM_CONFIG_UPDATE_NOTIFIER=false)
  phase fullstack-react "$IMG_NODE_BUILD" "$rdir"
  if [ -e "$rdir/out/failed" ]; then record "fullstack React app (build)" no; tail_logs "$rdir"; else record "fullstack React app (build)" yes; fi
}

run_framework() {
  case $1 in
    spring-boot) run_build_only spring-boot gen_spring_boot ;;
    aspnet-core) run_build_only aspnet-core gen_aspnet_core ;;
    laravel) run_build_only laravel gen_laravel ;;
    rails) run_build_only rails gen_rails ;;
    fullstack) run_fullstack ;;
  esac
}

# ---------------------------------------------------------------- main

case ${1:-} in -h | --help) sed -n '2,/^set -u/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'; exit 0 ;; esac

command -v docker >/dev/null 2>&1 || { echo "docker is required" >&2; exit 2; }
server_check || exit 2

targets=("$@")
[ ${#targets[@]} -gt 0 ] || targets=("${LANGS[@]}")

echo "output: $OUT"
for t in "${targets[@]}"; do
  case $t in
    go | python | node | java | kotlin | csharp | php | ruby | rust) run_lang "$t" ;;
    cli) run_cli ;;
    frameworks) for f in "${FRAMEWORKS[@]}"; do run_framework "$f"; done ;;
    spring-boot | aspnet-core | laravel | rails | fullstack) run_framework "$t" ;;
    all)
      for l in "${LANGS[@]}"; do run_lang "$l"; done
      run_cli
      for f in "${FRAMEWORKS[@]}"; do run_framework "$f"; done
      ;;
    *) echo "unknown target: $t" >&2; failed+=("$t (unknown)") ;;
  esac
done

echo
echo "passed: ${#passed[@]}  failed: ${#failed[@]}"
for f in "${failed[@]+"${failed[@]}"}"; do echo "  FAILED: $f"; done
[ ${#failed[@]} -eq 0 ]
