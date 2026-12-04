# Web console project 3: team tool (editing and server pages)

Status: approved by the user on 2026-12-04 ("approved, write the plan"), after a builder read-through. The user chose: two users (a developer fixing
keys and someone debugging slowness), everyone who logs in can edit (option
a), editing approach A with B and C after it, live server pages, editing
first. Every other decision below marked *(my call)* was made by Claude and
can be revisited.

## 1. Why

Projects 1 and 2 made the console good for looking: live numbers, a key
browser, an operation explorer. This is the **team tool** from the
four-project plan (spec 2026-12-02 §1). Two people open it:

- **A developer fixing keys.** A bad value, a wrong TTL, a key that should
  not exist. Today they read the key in the browser, switch to the Console
  page and type the command by hand.
- **Someone debugging slowness.** Today the console shows ops/s and memory,
  but the slow log, the client list, config and replication are only
  reachable by typing commands, and MONITOR is refused outright.

The Console page already runs almost any command, so this project is not
about making changes *possible*. It is about making the common ones quick
and **safe**: you see what will run, you confirm it, you cannot silently
overwrite a teammate's change, and every change is in the audit log.

## 2. Goals, non-goals, anti-goals

**Goals: editing (part 1)**
- From a key's page: edit one element in place (a string value, a hash
  field, a list element by index, a set member, a sorted-set member's score
  or name, a stream entry deleted or a new one added, an HLL element
  added); change or remove the key's TTL; rename it; delete it.
- Create a new key of any of those types from the key browser.
- Every change shows the exact command(s) it will run and needs Confirm.
- A change is refused if what the user edited changed since they loaded it
  (see §5.2), with "changed since you opened it, reload".
- **B:** every edit form also has "Open in console", which opens the
  Console page with the command typed in, not run.
- **C:** small keys can be edited as a whole value in a text box (see §5.4).
- FLUSHDB and FLUSHALL buttons on the keyspace page, each needing the
  database name (`db3`) or `all` typed in.

**Goals: server pages (part 2)**
- A **Server** section with five pages: Slow log, Clients, Config,
  Replication, Monitor.
- Slow log, Clients and Replication update live. Monitor streams live.
- Actions: SLOWLOG RESET, CLIENT KILL, CONFIG SET, CONFIG REWRITE, each with
  a confirm step and an audit line.
- Dashboard tiles link to the matching page (clients tile → Clients,
  replication tile → Replication) *(my call)*.

**Non-goals**
- Per-person roles or read-only users. Everyone who logs in can edit
  (user's choice a). Real roles need ACL users in the server
  (`ACL SETUSER` is not implemented) and are a separate project.
- A whole-console read-only switch (option b) — not now.
- Editing stream entries in place (streams are append-only; delete and add
  instead), bitmaps bit by bit, or HLL registers.
- Undo.
- The public sandbox (project 4).

**Anti-goals: failure even if it works**
- An edit overwrites a change someone else made after the user loaded the
  value, without saying so.
- A click changes data without a confirm step that shows the command.
- An edit reads or sends more than the element it changes; or editing a
  large key loads the whole key into the browser.
- MONITOR puts secrets (values, passwords in `AUTH`/`CONFIG SET
  requirepass`) on screen by default, or keeps running after the user
  leaves.
- A server page slows a busy server noticeably.

## 3. Approaches considered

**Editing**

| | Approach | Trade-off |
|---|---|---|
| **A (chosen)** | Per-row edit forms on the key page; Save shows the exact command; Confirm runs it with a conflict check. | Fits large keys (one page at a time); most work. |
| **B (chosen, after A)** | "Open in console" with the command pre-typed. | Nearly free; no conflict check, so it is an escape hatch, not the main path. |
| **C (chosen, after A)** | Edit the whole value as text, save replaces the key. | Good for small bulk edits; breaks on large keys and replaces the key, so it is limited (§5.4). |

**Server pages**

| | Approach | Trade-off |
|---|---|---|
| **Live (chosen)** | Pages read data in-process; Clients, Slow log, Replication refresh over SSE; Monitor is an in-process MONITOR session streamed over SSE. | Same pattern as the dashboard and Pub/Sub pages. |
| Timer refresh | Each page reloads every few seconds. | Simpler, but wrong for Monitor and wasteful for Clients. |

## 4. Build order

Two parts, each its own plan, branch work, review and merge *(my call:
the user asked for editing first)*:

1. **Editing:** A first, then B and C, then FLUSHDB/FLUSHALL.
2. **Server pages:** Slow log, Clients, Config, Replication, Monitor.

Part 2 does not depend on part 1 except for the shared confirm component
(§5.1), which part 1 builds.

## 5. Editing (part 1)

### 5.1 The confirm step

Every change goes through one component *(my call)*:

1. The user fills a form (an inline row form, a TTL box, a rename box…).
2. Save posts the form. The server **builds the command list** from it
   (never from free text), and renders a confirm panel: the command(s),
   quoted the way the Console quotes them, plus Confirm, Cancel and Open in
   console.
3. Confirm posts back a signed token that names the planned commands and
   the conflict guard (§5.2). The server checks the token (bound to the
   session, single use, expires after 5 minutes *(my call)*), runs the
   commands, and re-renders the affected row or the whole key view.

Commands run on the browser session's data session (`session.do` /
`withData`, src/internal/web/keys.go), in the database the key browser has
selected. That is not the Console page's session (`runConsole`), so an edit
is never queued inside a `MULTI` the user left open in the Console. Like any
client command they hit every server check
(`READONLY` on a replica, OOM, protected configs) and their errors are
shown in the panel. Each Confirm writes one audit line like the Console's
(`web edit` with user, ip, command name, key count, never values).

### 5.2 Conflict guard

The guard is **per element**, not per key *(my call)*: a busy list or a
hash written by the app every second would otherwise never be editable.
When the form is rendered it carries the old value of exactly what is being
edited (a hash field's value, a list element at an index, a member's score,
the string value, the TTL state "persistent" / "has TTL", the key's type).
On Confirm the server runs, in the data session:

```
WATCH key
<read the element again>        # HGET / LINDEX / ZSCORE / GET / TYPE …
compare with the old value      # mismatch → refuse, UNWATCH
MULTI
<the planned commands>
EXEC                            # nil reply → someone wrote the key in between → refuse
```

A refusal re-renders the row with the current value and the message
"changed since you opened it, reload". String values longer than the
browser's view limit (the existing string view shows a prefix) are guarded
by a hash of the full value rather than the value itself *(my call)*.

For new keys the guard is "does not exist" (`SET … NX`-style: `EXISTS`
under WATCH). Rename uses `RENAMENX` unless the user ticks "replace an
existing key", which then shows a second warning in the confirm panel.

### 5.3 What each type can do

| Type | In-place edits (A) | Add | Remove |
|---|---|---|---|
| string | value (text; JSON strings keep the JSON view after save) | — | — |
| hash | field value; field rename (HSET new + HDEL old in one MULTI); field TTL (HEXPIRE / HPERSIST) | field | field |
| list | element at index (LSET) | push head / tail | element at index (LSET to a unique marker + LREM, in one MULTI) |
| set | member rename (SREM + SADD) | member | member |
| sorted set | score (ZADD XX); member rename (ZREM + ZADD) | member with score | member |
| stream | — | entry (XADD `*` with field/value rows) | entry (XDEL) |
| HyperLogLog | — | element (PFADD) | — |
| geo (sorted set) | position (GEOADD XX) | member with lon/lat | member |

Every type: TTL set (seconds, or an absolute date/time *(my call)*) or
remove (PERSIST); rename; delete (UNLINK). Removing the last element of a
collection deletes the key, as in Redis; the confirm panel says so.

Large keys: edits work on the row the user sees. Today's views differ by
size (src/internal/web/keys.go): lists page with `LRANGE`; hashes, sets and
sorted sets up to 10,000 elements are read with a full `HSCAN`/`SSCAN`/
`ZSCAN` and paged in the console; above 10,000 hashes and sets show a random
sample of 100 with no paging. So part 1 adds a **"find by name" box** on
hash, set and sorted-set pages *(my call)*: it looks up one field or member
directly (`HGET`, `SISMEMBER`, `ZSCORE`) at any size and shows it as an
editable row. Any element can be reached and edited, whatever the key's
size. The edit path itself reads only the element it changes; the 10,000
full-read limit of the existing views is unchanged by this project.

### 5.4 Whole-value editing (C)

Available only when the key is small *(my call)*: at most 1,000 elements
and 64 KB in total, checked when the editor opens and again on Confirm.

- Format: strings as text; hashes as a JSON object; lists and sets as a
  JSON array; sorted sets as a JSON object of member → score; streams and
  HLLs are not offered.
- Save replaces the key in one `MULTI`: `DEL`, rebuild, restore the TTL
  the key had. The guard is a hash of the whole value taken when the editor
  opened.
- Not offered for a hash with field TTLs (rebuilding would drop them); the
  page says why.
- The confirm panel shows a diff (added / changed / removed lines) instead
  of the full command list when the command list is long.

### 5.5 Create, flush

- **New key** button on the key browser: name, type, the first element(s),
  optional TTL. Guard: the key must not exist.
- **FLUSHDB** on the keyspace page for the selected database: the user
  types `db<N>`. **FLUSHALL**: the user types `all`. Both show the key
  counts that will be removed.

## 6. Server pages (part 2)

A **Server** link in the top bar opens a section with five tabs.

| Page | Shows | Live | Actions |
|---|---|---|---|
| Slow log | `SLOWLOG GET 128`: time, duration, command (arguments shortened as the server does), client address and name; `slowlog-log-slower-than` and `slowlog-max-len` with links to Config | new entries appear (SSE poll of `SLOWLOG LEN`/`GET`, every 2 s *(my call)*) | SLOWLOG RESET |
| Clients | `CLIENT LIST`: id, address, name, db, age, idle, last command, flags, memory; sortable; filter box. Below it, **Console sessions** from the web side (user, address, age, idle), since in-process sessions are not in `CLIENT LIST` (server/exec.go) and should not be *(my call)* | refresh every 2 s over SSE | CLIENT KILL ID on network clients |
| Config | `CONFIG GET *`, searchable, grouped by prefix; values the server cannot change at runtime shown read-only | — | CONFIG SET per row; CONFIG REWRITE ("save to the config file") |
| Replication | `INFO replication`: role, master link, connected replicas with offset and lag, backlog | every 2 s over SSE | none *(my call: REPLICAOF and FAILOVER stay in the Console)* |
| Monitor | the live MONITOR stream | stream | Start, Pause, Stop, Show values |

**Monitor details** *(my calls)*:
- Off until the user presses Start. Stops by itself after 5 minutes, when
  the page is closed, or when the session ends.
- **Values hidden by default**: the page shows the command and its key
  names (from the command table's key positions) and `…` for other
  arguments. "Show values" reveals them for that stream and writes an audit
  line. (`CONFIG` is an admin command, which MONITOR already skips.)
- **Server fix: MONITOR redacts `AUTH` and `HELLO … AUTH` the way Redis 8.4
  does.** Today `feedMonitorsRaw` (server/dispatch.go) quotes every
  argument, so any `redis-cli MONITOR` shows passwords. Part 2 fixes this in
  the server, checked against a real Redis 8.4.8 in a differential test
  *(my call: a Redis-compatibility bug, and the console page depends on
  it)*.
- **The console's own traffic is not shown** *(my call)*: the dashboard's
  `INFO` ticks, the server pages' polls and the key browser's reads run on
  in-process sessions, and MONITOR would otherwise be mostly the viewer's
  own polling. Part 2 adds a server-side flag on `server.Session` that
  keeps a session's commands out of MONITOR; the console sets it on its
  polling and key-browser sessions. Edits and commands the user types on
  the Console page stay visible, as they would from redis-cli.
- Filter by command name or key pattern, applied in the console process.
- At most 50 lines per second reach the browser; extra lines are counted
  and shown as "1,234 lines skipped". The server-side session uses the
  existing push limit, so a slow browser drops its own stream, not the
  server.
- A banner says MONITOR costs server throughput while it runs.
- Uses an in-process `server.Session` that runs `MONITOR`, the same way the
  Pub/Sub page subscribes.

## 7. Security

- Every action is a POST with the existing CSRF token, on top of the
  confirm token (§5.1).
- Every change and every Monitor start / reveal writes an audit line;
  arguments and values are never logged.
- The Console's deny-list still applies to what B pre-types (it only
  types; the Console checks on run).
- No new configuration settings *(my call)*.

## 8. Testing

The user asked for all six kinds of test (2026-12-04). Each part (§4)
ships with its own tests in every suite below; a part is not done until all
six pass. The repo has five suites today (docs/testing.md); **smoke is new**.

**Unit** (`_test.go` beside the code, `make test-unit`): pure functions with
no server.
- The command list built for every type and edit in §5.3, including
  forged form values (field names with spaces, newlines, binary bytes
  round-trip; an index out of range, a non-numeric score, an empty key
  name are refused).
- Confirm token: reuse, expiry, other session, tampered command list →
  refused.
- Guard comparison, including the hash used for long strings and for the
  whole-value editor.
- Whole-value editor: parsing and size limits (1,000 elements, 64 KB),
  diff rendering.
- Monitor line masking: key positions from the command table, `…` for
  other arguments; the 50-lines-per-second cap and the skipped counter.
- Server: `AUTH` and `HELLO … AUTH` redacted in MONITOR exactly as Redis
  8.4.8 does (differential test, `src/internal/server`); a session marked
  to skip MONITOR never appears in it.

**Integration** (`src/internal/web` against an in-process server over
`httptest`, `make test-integration`):
- Every edit form end to end through the handlers: render → Save → confirm
  panel shows the command → Confirm → data changed, audit line written,
  row re-rendered.
- Conflict: the element changed between load and Confirm, and a write
  landing between WATCH and EXEC (injected through a test hook) → refused,
  data untouched.
- Replies the server rejects (READONLY replica, OOM, protected config)
  appear in the panel.
- Large key: a 100,000-element list edits one element; the handler reads
  only one page (counted through a command-count hook).
- Server pages render with live data; Console sessions are listed;
  CLIENT KILL drops a network client; CONFIG SET and REWRITE work and are audited; Monitor
  stops after the time limit, when the SSE request ends, and when the
  session ends.
- **Where unit and integration tests live** *(my call)*: the new pure
  logic (command builders, confirm tokens, guard comparison, whole-value
  parsing, Monitor masking) goes in small subpackages under
  `src/internal/web/` with no server, and those are the unit tests. The
  `src/internal/web` package's own tests, which all start a server and go
  through HTTP handlers, move from `UNIT_PKGS` to `make test-integration`,
  like `src/internal/server`. docs/testing.md and CLAUDE.md follow.

**Functional** (`src/test/functional`, user scenarios, `make
test-functional`): two stories over the console's HTTP API on an
in-process server, with a RESP client playing the application.
- *Developer fixes a bad key*: the app writes a session hash with a wrong
  field and no TTL; the developer finds it in the browser, fixes the field,
  sets a TTL, renames a stray key, deletes another; the app reads the fixed
  values over RESP.
- *Two developers, one key*: both open the same field; the first saves;
  the second is refused and sees the new value after reload.
- *On-call finds the slow command*: the app runs a slow `SORT` and a
  blocked client; the slow log shows the `SORT` with its client, the
  Clients page shows the blocked client, killing it frees it, Monitor
  shows the app's commands with values hidden.

**End to end** (`src/test/e2e`, built binary, go-redis, `make test-e2e`):
- Edit, conflict and flush through the HTTP API of the built
  `distcache-server`, with go-redis writing the same keys concurrently.
- With `--appendonly yes`: edits survive a restart (they propagate like any
  write).
- On a replica: edits are refused with the replica's error; Replication
  pages on master and replica show each other.
- Monitor shows go-redis commands; CLIENT KILL drops a go-redis
  connection, which reconnects.
- The console with `requirepass` from a non-loopback address (served over
  the console's self-signed TLS, `web-tls auto`): edits need login and the
  CSRF token.

**Load** (`src/test/load`, `//go:build load`, `make test-load`; invariants,
not throughput):
- *No lost updates under contention*: N writers `HINCRBY` a field while the
  console edits the same field M times; every Confirm either applied or was
  refused, and the final value matches the applied changes exactly.
- *Monitor under load*: with `LOAD_CLIENTS` clients at full rate, an open
  Monitor stays within its line cap, the console's memory stays bounded,
  and the stream stops cleanly at the time limit.
- *Server pages under load*: Clients page with 1,000 connections renders
  and refreshes within `LOAD_P99_MAX`.
- The throughput cost of an open Monitor is measured with
  `scripts/bench-compare.sh` and written into the guide as measured, not
  asserted.

**Smoke** (new: `src/test/smoke`, `//go:build smoke`, `make test-smoke`):
a quick check, under 30 seconds, that a build or a deployment works at
all. Standard library only (it lives in the root module).
- By default it builds and starts `distcache-server` in a temp dir;
  with `SMOKE_ADDR` and `SMOKE_WEB_URL` (and `SMOKE_PASSWORD`) it runs
  against an already running server instead, e.g. a Docker container or a
  Kubernetes pod *(my call)*. A console reached on a non-loopback address
  serves self-signed TLS by default (src/internal/web/tls.go);
  `SMOKE_INSECURE_TLS=1` accepts that certificate.
- Checks: `PING`, `SET`/`GET`/`DEL` on a `smoke:` key; console reachable,
  login works; key page renders; one edit through confirm on a `smoke:`
  key; each Server page returns 200; Monitor starts and stops; all
  `smoke:` keys removed at the end.
- Wired into `make test-all`, documented in docs/testing.md and CLAUDE.md
  (five suites become six). CI's "Container image builds and answers" step
  (.github/workflows/ci.yml) runs it against the container instead of its
  single `PING`. The container is started with `--web-bind 0.0.0.0`, a
  `requirepass` and `-p 7380:7380` (the console answers only loopback
  browsers without a password, and serves self-signed TLS off loopback);
  the Dockerfile gains `EXPOSE 7380` *(my call)*.

**Docs:** guide 02 gets "Editing keys" and "Server pages" sections;
screenshots updated with `scripts/screenshots.sh`.

## 9. Left to the builder

- Template and handler layout, file names, the exact token format.
- How the per-type forms share code.
- The SSE plumbing for the three live pages (one stream with several event
  types, or one per page).
- Exact wording of messages, within the tone of the existing pages.
