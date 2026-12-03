# Web console project 2: operation explorer

Status: approved by the user on 2026-12-03 ("go with your mix, dive in"). The
approach was the user's pick. Every other decision below marked *(my call)*
was made by Claude and can be revisited.

## 1. Why

Project 1 made the console usable and visual. This project is the
**showcase** from the four-project plan (spec 2026-12-02 §1): someone who has
just downloaded DistCache, or watches a demo, picks any operation, and *sees
what it does to data* within seconds, without reading docs or preparing keys.

Today the Console page has about 40 hand-picked examples and one shared
"Load sample data" button. Replies come back as text, and the visual views
(sorted-set bars, stream timeline, map, …) only exist on the key pages. The
server implements about 250 commands.

## 2. Goals, non-goals, anti-goals

**Goals**
- An **Explore** page lists every command the server implements, grouped by
  family, searchable by name or summary.
- **Data operations** (strings, bitmaps, hashes, lists, sets, sorted sets,
  streams, geo, HyperLogLog, generic key commands, transactions, scripting
  with keys) are *demos*: picking one loads that operation's own small
  sample data, shows the affected keys **before**, runs the command, and
  shows them **after** with the change highlighted, next to the reply.
- **Server, connection, cluster, pub/sub and admin commands** are *reference
  cards*: summary, syntax, examples; safe read-only ones run in place; the
  rest open in the Console (typed, not run) or point to the Pub/Sub page.
- Every operation has at least one example; operations with notable options
  (ZADD NX/GT/INCR, SET NX/GET/EX, LPOS RANK, …) have up to three.
- The example command can be edited before running.

**Non-goals**
- Server-side `COMMAND DOCS` argument lists (a separate server follow-up);
  the explorer keeps its own syntax lines.
- Editing arbitrary keys (project 3) and a public multi-visitor sandbox
  (project 4). The catalogue and runner must be reusable by project 4.
- Mirroring the Redis documentation; a summary, a syntax line and examples
  are enough.

**Anti-goals: failure even if it works**
- The explorer changes or deletes any key outside its own namespace. (Read
  commands such as SCAN or RANDOMKEY may show other key names, as the
  Console already can; the guard is about never altering real data.)
- Explorer keys pile up in a real database.
- A demo shows a result that is wrong, empty, or unchanged when the command
  is meant to change something.
- The explorer slows the server noticeably (fixtures are tiny).

## 3. Approaches considered

| | Approach | Trade-off |
|---|---|---|
| A | Card catalogue for everything: summary, example, a per-command "load sample data" button, run, text reply. | Fast to cover 250 commands; feels like richer docs. |
| B | Before/after for everything. | Best showcase, but before/after means nothing for INFO, CLIENT LIST, CONFIG GET. |
| **Mix (chosen by the user)** | **B for the ~190 data commands, A for server/connection/admin commands.** | Showcase where data changes; honest reference elsewhere. |

## 4. Design

### 4.1 Page and navigation
- New nav entry **Explore** between Keyspace and Console:
  Dashboard · Keys · Keyspace · Explore · Console · Pub/Sub.
- `GET /explore`: a two-column page. Left: the catalogue grouped by family,
  with a filter box (htmx `hx-get` with the query, server-side filtering).
  Right: the selected operation's panel.
- `GET /explore/op?name=<command>[&ex=<n>]` renders one operation's panel
  (fragment for htmx, full page when loaded directly) so every operation has
  a shareable link. Unknown names → 404 page with the filter prefilled.
- Families come from the server's command table via `COMMAND DOCS`
  (name, group). The server's summaries are only a redis.io link today, so
  the catalogue carries its own one-line summary, syntax line and examples
  *(my call)*.

### 4.2 Catalogue
A Go catalogue in `src/internal/web`, split by family into files
(`explore_catalog_<family>.go`) *(my call)*. Each entry:

- `Name`, `Summary` (one line), `Syntax` (one line, Redis notation), `Kind`: `demo`, `reference`,
  `console` (open in Console, not run here) or `pubsub` (points to the
  Pub/Sub page).
- `Examples` (1–3), each with a `Title`, `Setup` (commands that build the
  sample data), `Steps` (the command or commands demonstrated; the last
  step is the editable one), `Watch` (the keys shown before/after), and an
  optional `Expect` of `change` (default for write commands) or `same`
  (reads, and writes that deliberately do nothing, like ZADD NX on an
  existing member).
- Keys in examples are written with a `$` placeholder (`$scores`), replaced
  at run time by the session's namespace (§4.4).
- A step can be marked `other` to run on a second, temporary client — this
  is how WATCH is shown failing when "another client" writes the key.

**Coverage rule:** every command in the server's command table has an entry.
A unit test enforces it, so a command added to the server without an
explorer entry fails the build's tests.

### 4.3 Running a demo
`POST /explore/run` (CSRF-protected, same access rules as the console) with
the operation, the example index and the (possibly edited) last step:

1. **Reset**: delete the example's watched and setup keys in the namespace.
2. **Setup**: run `Setup` on the browser session's data session (project 1
   R16) in its selected database.
3. **Before**: snapshot every watched key (§4.5).
4. **Run** the steps; the last one is the user's edited line, parsed with
   the console's parser and checked with the console's deny rules.
   A blocking command whose timeout is 0 or over 1 s is refused with a
   message; fixtures use short timeouts and make them return at once.
5. **After**: snapshot again, diff, render reply + before/after.
6. **Expire**: every explorer key of the session gets a 15-minute TTL *(my call)*,
   set after the after-snapshot so TTL demos (PERSIST, EXPIRE) show truly.

The whole sequence runs under the data session's lock, so it is atomic with
respect to the user's other pages. Errors at any step are shown with the
step that failed.

### 4.4 Namespace and safety
- Explorer keys are `ex:<tag>:<name>`, where `<tag>` is 4 random hex
  characters per browser session *(my call: short enough to read and copy,
  enough to keep two people apart)*.
- Before running an edited step the runner asks the server for the step's
  keys (`COMMAND GETKEYS`); any key outside `ex:<tag>:` refuses the run
  with a clear message. Commands with no keys are allowed. *(my call)*
- Reference cards run only commands on an explicit safe list (read-only,
  no side effects: INFO, TIME, PING, ECHO, DBSIZE, ROLE, LASTSAVE, COMMAND
  COUNT/INFO/DOCS, CONFIG GET, CLIENT INFO/LIST/GETNAME/ID, SLOWLOG
  GET/LEN, LATENCY LATEST/HISTORY, MEMORY STATS/USAGE/DOCTOR, OBJECT
  ENCODING/FREQ/IDLETIME on explorer keys, PUBSUB CHANNELS/NUMSUB/NUMPAT,
  SCRIPT EXISTS, FUNCTION LIST, …). Everything that changes server state
  (FLUSHALL, FLUSHDB, SHUTDOWN, SAVE, BGSAVE, BGREWRITEAOF, DEBUG, CONFIG
  SET/REWRITE/RESETSTAT, REPLICAOF/SLAVEOF, SWAPDB, CLIENT KILL/PAUSE,
  SCRIPT/FUNCTION FLUSH, FUNCTION LOAD/DELETE, ACL changes, MONITOR, SYNC,
  PSYNC, REPLCONF, MODULE) is `console`: its card shows the syntax and an
  "Open in Console" link that pre-fills the line without running it.
- SUBSCRIBE-family commands are `pubsub` and link to the Pub/Sub page.
- The session remembers every explorer key it touched (database + name:
  setup keys, watched keys and the keys `COMMAND GETKEYS` reports for each
  step). A **Reset** button unlinks them all; when the browser session ends
  (logout, expiry, eviction) they are unlinked best-effort. No keyspace
  scan is needed. *(my call)*
- On a read-only replica, demos show "This server is a read-only replica;
  demos need writes" and reference cards still work.
- Explorer writes go through the normal command path, so they reach the AOF
  and replicas like any other write. The guide says so.

### 4.5 Snapshots, diffs and views
- A snapshot of a key holds its type, encoding, TTL and contents, capped at
  200 elements and 64 KiB per key (fixtures are far smaller; the caps only
  guard edited commands).
- Diffs are per type: string value (old → new; numbers show the delta),
  bitmap bits flipped, hash fields added/removed/changed, list elements
  added/removed by position, set members added/removed, sorted-set members
  added/removed and score changes (with old → new rank), stream entries
  added/removed and group/consumer changes, geo points added/removed/moved,
  HLL estimate change, plus key created/deleted, type change and TTL change.
- Views reuse project 1's components (hash table, list, set, zset bars,
  stream timeline, geo scatter, HLL card, string/JSON view) with diff
  marks as CSS classes: added, removed (struck through), changed (old →
  new). A small bitmap view (bit grid) is new.
- A one-line summary sits above the views, for example
  "alice: 3 → 13, rank 3 → 1" or "+2 members, −1 member".

### 4.6 Reference cards
Summary, syntax, examples. For safe commands a **Run** button shows the
reply in place (the console's reply rendering). For `console` commands an
**Open in Console** link. Pub/Sub commands link to the Pub/Sub page.

### 4.7 Docs and assets
- `docs/guides/02-web-console.md` gains an Explore section: what demos and
  cards are, the namespace, the 15-minute expiry, AOF/replica note.
- README "Web console" section gains one screenshot of a demo (sorted-set
  ZINCRBY before/after). `scripts/screenshots.sh` captures it; the demo GIF
  storyboard gains one explorer step.

## 5. Constraints
The project 1 global constraints carry over unchanged: stdlib only; htmx +
SSE extension are the only front-end dependencies; strict CSP (no inline
script or `style=`, no `hx-on`); every name and value through
`html/template`, binary as hex; data pages through the browser session's
data session; one fixed colour per type; doc comments on every Go file and
declaration touched; commits by Md Mehedi Hasan with no trailers; gofmt,
vet and lint clean.

## 6. Testing
- Coverage test: every server command has a catalogue entry; every entry's
  syntax names the command.
- Every demo example runs against an in-process server: setup succeeds, the
  run succeeds, and the before/after diff is non-empty for `change` and
  empty for `same`.
- Namespace guard: edited steps touching a non-explorer key are refused;
  reference Run refuses anything off the safe list.
- Diff unit tests per type; template tests for hostile key names/values.
- Cleanup: explorer keys carry a TTL after a run; Reset and session end
  delete them.

## 7. Left to the builder
Layout details within the existing look, the exact family order, the wording
of summaries where `COMMAND DOCS` has none, which examples each command gets
(within §4.2), and the snapshot/diff data structures.
