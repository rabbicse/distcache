#!/usr/bin/env bash
# Generates the GitHub wiki from docs/, so the wiki stays in sync with the
# repository.
#
#   scripts/wiki.sh <outdir>          # or: make wiki [WIKI_OUT=dir]
#
# Writes one page per document listed in the PAGES table below, plus Home.md,
# _Sidebar.md and _Footer.md. Links between documents become wiki page links;
# links to other files in the repository become GitHub links, and images
# (docs/assets, diagrams) are loaded from raw.githubusercontent.com. Existing
# files in <outdir> with other names are left alone and listed at the end.
#
# To publish, clone https://github.com/rabbicse/distcache.wiki.git, run this
# script with the clone as <outdir>, review `git diff`, then commit and push.
#
# Fails when a Markdown file under docs/ (outside docs/superpowers) is missing
# from PAGES, or when a document links to a file that does not exist.
# Needs only bash (3.2 or newer), awk and the usual file tools.
set -euo pipefail

if [ $# -ne 1 ]; then
	echo "usage: $0 <outdir>" >&2
	exit 2
fi

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
OUT="$1"
mkdir -p "$OUT"
OUT="$(cd "$OUT" && pwd)"

REPO_URL="https://github.com/rabbicse/distcache"
RAW_URL="https://raw.githubusercontent.com/rabbicse/distcache/master"

# source | wiki page | sidebar group | audience | title | what it is for
# Groups: Start, Use, Lang, Framework, Operate, Reference, Internals (Lang and
# Framework are listed on one line each under Use). Audiences: users,
# operators, contributors. Keep page names that already exist on the wiki, so
# old links keep working.
PAGES='docs/getting-started/README.md|Quick-Start|Start|users|Getting started|From nothing to a running server, a first client and the web console
docs/why-distcache.md|Why-DistCache|Start|users|Why DistCache|When to choose DistCache over Redis, and when not to
docs/features.md|Features|Start|users|Features|Everything the server does, with its status
docs/release-notes.md|Release-Notes|Start|operators|Release notes|What changed in each release, and what to do on upgrade
examples/README.md|Client-Examples|Use|users|Client examples|Runnable client, framework, gateway and protobuf projects
docs/getting-started/go.md|Getting-Started-Go|Lang|users|Go|
docs/getting-started/python.md|Getting-Started-Python|Lang|users|Python|
docs/getting-started/node.md|Getting-Started-Node|Lang|users|Node.js|
docs/getting-started/java.md|Getting-Started-Java|Lang|users|Java|
docs/getting-started/kotlin.md|Getting-Started-Kotlin|Lang|users|Kotlin|
docs/getting-started/csharp.md|Getting-Started-CSharp|Lang|users|C#|
docs/getting-started/php.md|Getting-Started-PHP|Lang|users|PHP|
docs/getting-started/ruby.md|Getting-Started-Ruby|Lang|users|Ruby|
docs/getting-started/rust.md|Getting-Started-Rust|Lang|users|Rust|
docs/getting-started/spring-boot.md|Getting-Started-Spring-Boot|Framework|users|Spring Boot|
docs/getting-started/aspnet-core.md|Getting-Started-ASPNET-Core|Framework|users|ASP.NET Core|
docs/getting-started/laravel.md|Getting-Started-Laravel|Framework|users|Laravel|
docs/getting-started/rails.md|Getting-Started-Rails|Framework|users|Rails|
docs/getting-started/fullstack.md|Getting-Started-Fullstack|Framework|users|Fullstack demo|
docs/guides/01-manual-testing.md|Manual-Testing|Use|users|Manual testing|Trying each feature by hand: transactions, Lua, persistence, replication
docs/guides/02-web-console.md|Web-Console|Use|users|Web console|The built-in console: access rules, HTTPS, reverse proxies, every page
docs/guides/04-cli.md|distcache-cli|Use|users|distcache-cli|The redis-cli compatible command-line client
docs/guides/09-gateway.md|HTTP-Gateway|Use|users|HTTP gateway|A JSON API over HTTPS for browsers and mobile apps
docs/guides/06-protobuf.md|Protobuf|Use|users|Protobuf port|A second port that speaks protobuf instead of RESP
docs/configuration.md|Configuration|Operate|operators|Configuration|Config files, defaults and security defaults
docs/guides/03-deployment.md|Deployment|Operate|operators|Deployment|Linux, macOS, Windows, Docker, Kubernetes, systemd, and a production checklist
docs/guides/05-security.md|Security|Operate|operators|Security|Passwords, ACL users, output limits, AUTH pacing, hardening checklist
docs/threat-model.md|Threat-Model|Operate|operators|Threat model|Who the server defends against, and the audit findings
docs/guides/07-cluster.md|Cluster-Mode|Operate|operators|Cluster mode|Redis Cluster compatible sharding with replicas and failover
docs/guides/08-compression.md|Compression|Operate|operators|Value compression|Storing large values compressed, and compressed snapshots
docs/guides/10-benchmarking.md|Running-Benchmarks|Operate|operators|Running the benchmarks|Measuring DistCache against Redis on your own machine
docs/commands.md|Command-Reference|Reference|users|Command reference|All commands, generated from the command table
docs/redis-compatibility.md|Redis-Compatibility|Reference|users|Redis compatibility|What is the same as Redis 8.4, what differs, what is missing
docs/benchmarks.md|Benchmarks|Reference|operators|Benchmarks|Every measured run against Redis 8.4, with its method
docs/internals/lua-debugger.md|Lua-Debugger|Reference|users|Lua debugger|SCRIPT DEBUG and the redis-cli --ldb protocol
docs/architecture.md|Architecture|Internals|contributors|Architecture|How it works, from the socket to the disk and the replicas
docs/diagrams/README.md|Diagrams|Internals|contributors|Diagrams|C4, sequence, data-flow and state diagrams
docs/project-layout.md|Project-Layout|Internals|contributors|Project layout|Where the code lives, generated files, contributing, credits
docs/testing.md|Testing|Internals|contributors|Testing|The test suites and how to run them
docs/roadmap.md|Roadmap|Internals|contributors|Roadmap|The seven sub-projects and what is planned
docs/internals/vector-sets.md|Vector-Sets|Internals|contributors|Vector sets|How the vector set commands are implemented
docs/internals/module-types.md|Module-Types|Internals|contributors|Module data types|How Redis 8 module types are built into the server
docs/internals/module-families.md|Module-Families|Internals|contributors|Module family notes|Notes for implementing the remaining module families
docs/code-review-2026-11-23.md|Code-Review-2026-11-23|Internals|contributors|Code review 2026-11-23|The latest full code review and its open items'

MAP="$(mktemp "${TMPDIR:-/tmp}/wiki-map.XXXXXX")"
trap 'rm -f "$MAP"' EXIT
printf '%s\n' "$PAGES" >"$MAP"

status=0

# Every document must have a page, so a new doc cannot silently miss the wiki.
while IFS= read -r f; do
	if ! awk -F'|' -v f="$f" '$1 == f { found = 1 } END { exit !found }' "$MAP"; then
		echo "wiki.sh: $f has no wiki page; add it to PAGES in scripts/wiki.sh" >&2
		status=1
	fi
done < <(cd "$ROOT" && find docs -name '*.md' -not -path 'docs/superpowers/*' | sort)

# Rewrites the links of one document. Reads the document on stdin.
CONVERT='
function norm(p,   n, parts, i, k, out, stack) {
	n = split(p, parts, "/")
	k = 0
	for (i = 1; i <= n; i++) {
		if (parts[i] == "" || parts[i] == ".") continue
		if (parts[i] == "..") { if (k > 0) k--; continue }
		stack[++k] = parts[i]
	}
	out = ""
	for (i = 1; i <= k; i++) out = out (i > 1 ? "/" : "") stack[i]
	return out
}
function conv(t,   h, path, anchor, r) {
	if (t == "" || t ~ /^#/ || t ~ /^\// || t ~ /^[a-zA-Z][a-zA-Z0-9+.-]*:/) return t
	h = index(t, "#")
	if (h > 0) { path = substr(t, 1, h - 1); anchor = substr(t, h) } else { path = t; anchor = "" }
	r = norm(srcdir "/" path)
	if (r in page) return page[r] anchor
	if (system("test -d \"" root "/" r "\"") == 0) {
		if ((r "/README.md") in page) return page[r "/README.md"] anchor
		return repo "/tree/master/" r anchor
	}
	if (system("test -e \"" root "/" r "\"") != 0) {
		printf "wiki.sh: %s:%d: link to a missing file: %s\n", src, NR, t > "/dev/stderr"
		broken++
	}
	if (tolower(r) ~ /\.(svg|png|gif|jpg|jpeg|webp|mp4)$/) return raw "/" r anchor
	return repo "/blob/master/" r anchor
}
function rewrite(s, opn, cls,   out, p, q, rest, target, sp) {
	out = ""
	while ((p = index(s, opn)) > 0) {
		out = out substr(s, 1, p + length(opn) - 1)
		rest = substr(s, p + length(opn))
		q = index(rest, cls)
		if (q == 0) { s = rest; break }
		target = substr(rest, 1, q - 1)
		sp = index(target, " ")
		if (sp > 0) out = out conv(substr(target, 1, sp - 1)) substr(target, sp)
		else out = out conv(target)
		s = substr(rest, q)
	}
	return out s
}
BEGIN {
	while ((getline line < map) > 0) {
		split(line, f, "|")
		page[f[1]] = f[2]
	}
	srcdir = src
	if (sub(/\/[^\/]*$/, "", srcdir) == 0) srcdir = ""
}
/^[ \t]*(```|~~~)/ { fence = !fence; print; next }
fence { print; next }
{
	n = split($0, seg, "`")
	out = ""
	for (i = 1; i <= n; i++) {
		s = seg[i]
		if (i % 2 == 1) {
			s = rewrite(s, "](", ")")
			s = rewrite(s, "src=\"", "\"")
			s = rewrite(s, "href=\"", "\"")
		}
		out = out (i > 1 ? "`" : "") s
	}
	print out
}
END { exit (broken > 0) }
'

generated=""
while IFS='|' read -r src page group aud title desc; do
	if [ ! -f "$ROOT/$src" ]; then
		echo "wiki.sh: $src is listed in PAGES but does not exist" >&2
		status=1
		continue
	fi
	{
		awk -v src="$src" -v map="$MAP" -v root="$ROOT" -v repo="$REPO_URL" -v raw="$RAW_URL" \
			"$CONVERT" <"$ROOT/$src" || status=1
		printf '\n---\n<sub>Generated from [`%s`](%s/blob/master/%s) by `scripts/wiki.sh`. Edit the file in the repository; changes made on the wiki are overwritten.</sub>\n' \
			"$src" "$REPO_URL" "$src"
	} >"$OUT/$page.md"
	generated="$generated $page.md"
done <"$MAP"

# entries <field> <value>: prints "page|title|desc" for rows whose field
# (3 = group, 4 = audience) equals value, in table order.
entries() {
	awk -F'|' -v col="$1" -v want="$2" '$col == want { print $2 "|" $5 "|" $6 }' "$MAP"
}

# inline <group>: one line of links, "[Go](Getting-Started-Go) · ...".
inline() {
	entries 3 "$1" | awk -F'|' '{ printf "%s[%s](%s)", (NR > 1 ? " · " : ""), $2, $1 } END { print "" }'
}

{
	echo '**[Home](Home)**'
	for group in Start Use Operate Reference Internals; do
		echo
		echo "**$group**"
		entries 3 "$group" | awk -F'|' '{ printf "- [%s](%s)\n", $2, $1 }'
		if [ "$group" = Use ]; then
			echo "- Languages: $(inline Lang)"
			echo "- Frameworks: $(inline Framework)"
		fi
	done
} >"$OUT/_Sidebar.md"

cat >"$OUT/_Footer.md" <<EOF
DistCache is Apache 2.0 licensed. Source, issues and releases: [github.com/rabbicse/distcache]($REPO_URL). These pages are generated from \`docs/\` in the repository by \`scripts/wiki.sh\`; the repository copy wins if they differ.
EOF

{
	cat <<EOF
<p align="center"><img src="$RAW_URL/docs/assets/logo.svg" alt="DistCache" width="320"></p>

DistCache is a multi-threaded, Redis-compatible in-memory server written in
Go. Redis runs every command on one main thread; DistCache splits the data
into 256 shards with a lock each and runs commands on every CPU core at once.
It answers Redis 8.4 commands with Redis 8.4 replies, so any Redis client
works unchanged, and it does vector search for AI apps with Redis 8's vector
sets. The server is one Go binary with no dependencies.

<p align="center">
  <a href="https://youtu.be/jmfr4aAhiWw"><img src="$RAW_URL/docs/assets/video/distcache-tour-preview.gif" alt="Animated preview of the DistCache tour" width="720"></a>
  <br>
  <sub><b><a href="https://youtu.be/jmfr4aAhiWw">Watch the 7.5-minute tour on YouTube</a></b> · <a href="https://youtu.be/IoF1t57-K7w">the full 12-minute tour</a></sub>
</p>

## Where to start

- **New to DistCache:** [Getting started](Quick-Start) takes you from nothing
  to a running server and a first client in your language.
- **Deciding between DistCache and Redis:** [Why DistCache](Why-DistCache) and
  [Benchmarks](Benchmarks).
- **Running it for others:** [Configuration](Configuration),
  [Deployment](Deployment) and [Security](Security).
- **Changing the code:** [Architecture](Architecture) and [Testing](Testing).

## Pages
EOF
	for aud in users operators contributors; do
		case "$aud" in
		users) echo; echo '### For users' ;;
		operators) echo; echo '### For operators' ;;
		contributors) echo; echo '### For contributors' ;;
		esac
		echo
		entries 4 "$aud" | awk -F'|' '$3 != "" { printf "- [%s](%s): %s\n", $2, $1, $3 }'
		if [ "$aud" = users ]; then
			echo "- Getting started per language: $(inline Lang)"
			echo "- Getting started per framework: $(inline Framework)"
		fi
	done
	cat <<EOF

The source, issues and releases are at [github.com/rabbicse/distcache]($REPO_URL).
EOF
} >"$OUT/Home.md"
generated="$generated Home.md _Sidebar.md _Footer.md"

# Pages in <outdir> that this run did not write: old wiki pages to review.
for f in "$OUT"/*.md; do
	[ -e "$f" ] || continue
	name="$(basename "$f")"
	case " $generated " in
	*" $name "*) ;;
	*) echo "wiki.sh: $name was not generated by this run; remove it from the wiki if it is obsolete" >&2 ;;
	esac
done

count=$(($(wc -l <"$MAP") + 3))
echo "wiki.sh: wrote $count pages to $OUT"
exit "$status"
