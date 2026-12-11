#!/usr/bin/env bash
# Replays the distcache-cli transcript of the entry page against a server.
#
#   cli-check.sh <distcache-cli binary> <transcript>
#
# The transcript is every ```text block of section 3 of
# docs/getting-started/README.md, separated by "@@FENCE@@" lines. A line that
# starts with the prompt "127.0.0.1:7390> " is a command; the lines after it
# are the output the page shows. Each command is run on its own with
# --no-raw, which prints the same formatted view as the interactive mode.
set -u
set -f # no globbing while splitting commands
bin=$1
transcript=$2
prompt='127.0.0.1:7390> '
pass=0
fail=0
skipped=()

# Only the keys the page itself creates are removed before the run.
"$bin" DEL greeting visits tasks user:1 docs >/dev/null 2>&1

norm() { sed -e 's/[[:space:]]*$//'; }

cmd=""
outlines=()

flush() {
  if [ -z "$cmd" ]; then outlines=(); return; fi
  local first
  first=$(printf '%s' "$cmd" | awk '{print toupper($1)}')
  case $first in
    TTL) skipped+=("$cmd (the number counts down)") ;;
    KEYS) skipped+=("$cmd (output depends on other keys)") ;;
    AUTH) skipped+=("$cmd (needs a password; the test server has none)") ;;
    *)
      local expected actual
      expected=$(printf '%s\n' "${outlines[@]+"${outlines[@]}"}" | norm)
      eval "set -- $cmd"
      actual=$("$bin" --no-raw "$@" 2>&1 | norm)
      if [ "$expected" = "$actual" ]; then
        pass=$((pass + 1))
        echo "PASS  $cmd"
      else
        fail=$((fail + 1))
        echo "FAIL  $cmd"
        diff -u <(printf '%s\n' "$expected") <(printf '%s\n' "$actual") | sed 's/^/      /'
      fi
      ;;
  esac
  cmd=""
  outlines=()
}

while IFS= read -r line || [ -n "$line" ]; do
  case $line in
    "$prompt"*) flush; cmd=${line#"$prompt"} ;;
    "${prompt%' '}") flush ;;
    "@@FENCE@@") flush ;;
    *) if [ -n "$cmd" ]; then outlines+=("$line"); fi ;;
  esac
done <"$transcript"
flush

# The one-shot form shown after the interactive session.
if [ "$("$bin" PING 2>&1)" = "PONG" ]; then
  pass=$((pass + 1)); echo "PASS  distcache-cli PING (one-shot, expects PONG)"
else
  fail=$((fail + 1)); echo "FAIL  distcache-cli PING (one-shot, expects PONG)"
fi

echo
echo "cli steps: $pass passed, $fail failed, ${#skipped[@]} skipped"
for s in "${skipped[@]+"${skipped[@]}"}"; do echo "SKIPPED (non-deterministic): $s"; done
[ "$fail" -eq 0 ]
