# Web console, project 1: usable and visual — design

Date: 2026-12-02 · Status: reviewed by a builder; waiting for the user's approval

This builds on the web console design of 2026-11-10
([2026-11-10-web-console-design.md](2026-11-10-web-console-design.md), "the
November spec") and its phase A plan
([../plans/2026-11-10-web-console-phase-a.md](../plans/2026-11-10-web-console-phase-a.md),
"the November plan"). Tasks 1 to 7 of that plan are built and tested in
`src/internal/web`: login, sessions, CSRF, TLS, the command console with
samples and autocomplete, and the live dashboard with a shard heatmap. This
document covers what is left of phase A, plus the changes the user asked
for on 2026-12-02. Where the two disagree, this document wins.

## 1. Why

The console has two jobs, both wanted by the user:

- **Showcase.** Someone who has just downloaded DistCache, or watches a demo,
  should see what it does within a minute or two: data shown visually rather
  than as raw replies, and the multi-core design visible.
- **Working tool.** A team browses and watches real servers without
  dropping to `redis-cli`.

The console is the first of four projects agreed with the user:

1. **This project: usable and visual.** Start the console from the server;
   key browser with a view per type; keyspace overview; pub/sub page;
   README screenshots.
2. Showcase: an operation explorer with sample data per operation.
3. Team tool: editing keys and TTLs, server pages (config, clients, slow log,
   replication, MONITOR).
4. Public demo mode: a sandbox per visitor, a command allowlist, resets and
   rate limits.

Projects 2 to 4 get their own designs. This one must not block them: views
built here are reused by the explorer (2) and the editors (3).

## 2. Goals, non-goals, anti-goals

**Goals**
- `distcache-server` starts the console on its own, with no flags, at
  `http://127.0.0.1:7380`, and anyone on that machine can use it at once.
- Every data type has a view that shows its shape: a table, a ranked bar
  chart, a timeline or a map, not just a list of strings.
- A keyspace page shows what is in the database: keys and memory by type
  and by key prefix, and when keys expire.
- A pub/sub page publishes and shows live messages.
- The README shows screenshots of the console.

**Non-goals (later projects)**
- Editing keys, TTLs or config beyond the existing `maxmemory` control
  (project 3).
- The operation explorer (project 2) and the public sandbox (project 4).
- ACL users and roles (phase B of the November spec).
- Views across several nodes or a cluster.

**Anti-goals: failure even if it works**
- The console is reachable from another machine without a password.
- The console and Redis clients share a port, or the console stops
  DistCache from starting.
- A large key or a large keyspace makes a page slow, or loads a whole value
  into memory at once.
- Any outside script, font or tile server is needed: the console must work
  offline and keep its strict Content-Security-Policy.

## 3. Constraints

- Go standard library only. The one exception remains the pinned, embedded
  htmx (and its SSE extension), as in the November spec.
- Every chart is SVG rendered by the server in `html/template`. No chart
  library, no inline scripts; `script-src 'self'` stays.
- The console runs commands through the in-process `server.Session`, so
  they pass the normal dispatcher checks, show in MONITOR and the slow log,
  and take the normal shard locks.
- RESP behaviour on the Redis port does not change.
- Code lives under `src/` (the November plan's paths start with `internal/`
  and `cmd/`; read them as `src/internal/` and `src/cmd/`).

## 4. Approaches considered

1. **Finish the November design: htmx pages, SVG charts drawn by the
   server (chosen).** It is what tasks 1 to 7 already use (the dashboard's
   sparklines, meter and heatmap are server-drawn SVG), it keeps the binary
   self-contained and the CSP strict, and every view works without
   JavaScript beyond htmx.
2. **A JavaScript front end with a chart library**, served from the binary.
   Richer interaction for free, but it breaks the stdlib-only rule and the
   CSP, adds a build step, and throws away the seven tasks already built.
3. **A separate web app that talks RESP to the server.** Decoupled, but it
   is a second program to install, which defeats "nothing extra to install",
   and it loses the stats only the in-process API can see (per-shard
   counters for the heatmap).

**Console on by default: options put to the user.**
A. Off by default, as the November spec says: a port flag and a password
are needed. B. On at `127.0.0.1:7380`; without a password it answers only
browsers on the same machine, with no login; with a password, login is
required. C. On by default, but it stays off until a password is set.
**The user chose B** (2026-12-02).

## 5. Design

### 5.1 Starting the console, ports and access (changes the November spec)

- **Default port.** `web-port` defaults to **7380** (was 0). `web-port 0`
  turns the console off. `web-bind` stays `127.0.0.1`.
- **Ports must differ.** If `web-port` was set explicitly (file or flag) to
  the same value as `port`, the config is rejected at startup with a clear
  error, like any other invalid setting. If only the default 7380 collides
  (someone runs `--port 7380`), DistCache starts and the console is turned
  off with a warning saying so and how to pick another `web-port`. Both
  settings are static (CONFIG SET cannot change either), so the start-up
  check is enough.
  *Builder's call, settled here:* `config.Config` records which parameter
  names were set by the config file or a flag (a set of names filled in by
  `LoadFile`/`ParseArgs`), and a post-parse validation step, run once after
  all files and flags are read, compares `web-port` with `port`. Comparing
  against the default value is not enough: `--web-port 7380 --port 7380`
  must be the hard error.
- **Start-up and shutdown.** *Builder's call, settled here:*
  `src/cmd/distcache-server/main.go` waits for `srv.Ready()` and then starts
  the console. If the RESP server fails to start, `Ready` never fires and
  the console is never started. If the console cannot start (port in use,
  TLS error), it logs `web console disabled: <reason>` at warning level and
  DistCache carries on. It logs the URL it serves at info level, e.g.
  `web console at http://127.0.0.1:7380`. On SIGINT/SIGTERM the console is
  closed first, then `srv.Shutdown(save)` runs, so no browser command
  starts during the final save (Shutdown already waits for in-flight ones).
  Logs go where all server logs go (stderr unless `logfile` is set); the e2e
  test reads the process's stderr.
- **Access rule** (replaces the November spec's "refuses to start without
  requirepass"):

  | `requirepass` | Browser on the same machine | Browser elsewhere |
  |---|---|---|
  | set | login page, then the console | login page, then the console (TLS rules of the November spec apply) |
  | not set | the console, no login (a session for user `default` is created) | refused: 403 page explaining how to set a password |

  "Same machine" means the TCP peer is a loopback address **and** the
  request carries no `Forwarded` or `X-Forwarded-For` header. A reverse
  proxy on the same host would otherwise make every remote visitor look
  local. When `web-trusted-proxy` is set, the client address from the
  forwarded header is used instead, as for lockouts today, and must itself
  be loopback.

  There is no override: without a password the console is never served
  to another machine. (That follows the user's choice B.) `web-insecure`
  keeps its November meaning and nothing else: it allows plain HTTP on a
  non-loopback bind, which only matters once a password is set. So the
  existing code changes from "login unless `web-insecure`" to a per-request
  rule: password set → session or login page; no password and a local peer
  → automatic `default` session; no password and a remote peer → 403. The
  November start-up refusal (`ErrNoPassword`) goes away, and the auth tests
  that depend on it are rewritten to the table above.

  This is the rule protected mode applies to Redis clients, but it does not
  follow `protected-mode no`: the Docker image turns protected mode off, and
  that must not open the console. The rule is checked per request, so
  `CONFIG SET requirepass` takes effect at once: every passwordless session
  (all of them local) is ended when a password is set, and the next request
  gets the login page.
- **Start-up with a non-loopback bind and no password:** the console starts
  (the 403 rule protects it) and logs a warning that remote browsers are
  refused until a password is set.
- **Docker.** The image keeps its default: the console listens on loopback
  inside the container, which is unreachable from the host, and that is
  acceptable; the image does not need `--web-port 0`. The deployment guide and the
  console guide show `--web-bind 0.0.0.0 --requirepass …` with
  `-p 127.0.0.1:7380:7380`. The Compose file and the Kubernetes manifests
  get the console port commented out, ready to enable.
- **Tests and scripts.** Anything that starts several servers on one host
  passes `--web-port 0` (e2e process tests, `scripts/bench*.sh`,
  `scripts/bench-cluster.sh`, the functional and load suites if they start
  binaries). Separate containers do not collide on 7380, but host
  networking does, which is why `scripts/bench-cluster.sh` must pass it.
  Kubernetes probes use the RESP port and are unaffected.
  `testutil.StartServer` does not start the console (it never did; the
  console is started in `main`).

### 5.2 Key browser

As in the November plan's task 8 (routes `/keys` and `/key`, SCAN with
COUNT 200 and "load more", type filter, TYPE/TTL/MEMORY USAGE per row,
base64url key names in URLs, 100 elements per page, strings cut at 64 KiB,
geo detection, string as JSON/text/hex, and all of its tests). Added:

- **Visual views** (all server-drawn SVG, each beside a plain table):
  - **zset:** horizontal bar chart of the current page, longest bar for the
    highest score, with rank and score labels.
  - **list:** index strip showing position of the page within the list
    (`LLEN`), so a long list shows where page 3 of 400 sits.
  - **hash:** table with a bar per row for value length, so large fields
    stand out.
  - **set:** table, plus member count and a sample of members (`SRANDMEMBER
    20`) on page 1.
  - **stream:** timeline: one dot per entry on a time axis built from the
    entry IDs' millisecond part, entries of the page listed below; consumer
    groups from `XINFO GROUPS` with pending counts.
  - **geo:** scatter plot of longitude/latitude on a plain grid
    (equirectangular) for the members of the current page (100, via one
    `GEOPOS`), member names as labels on hover (`<title>`); no map tiles.
    The box fits the page's points with 5% padding, at least 0.01° wide,
    and is clamped to longitude ±180 and latitude ±85.05 (GEOADD's limits).
    *Builder's call, settled here.*
  - **HyperLogLog:** a card with the `PFCOUNT` estimate and the encoding.
  - **string:** JSON pretty-printed with collapsible levels (native
    `<details>`), text, or hex.
- **Header card** on every key page: type, encoding (`OBJECT ENCODING`),
  memory (`MEMORY USAGE`), TTL with a countdown bar when the key has one,
  and element count.

### 5.3 Keyspace overview (new page, `/keyspace`)

Shows what a database holds without reading everything:

- **Sampling.** Up to 10,000 keys or 500 ms of wall time, whichever comes
  first, via SCAN COUNT 500, with TYPE, MEMORY USAGE and PTTL for each key
  sampled (pipelined through the session, so each command takes only its own
  shard's lock). A key that disappears between SCAN and its follow-up
  commands is skipped and not counted. The page says "sampled N of DBSIZE
  keys" and scales counts and memory up by DBSIZE ÷ N when N < DBSIZE,
  marked as estimates. *Builder's call, settled here.*
- **Database.** The page samples the session's selected database, with a
  selector listing the databases that hold keys (from `INFO keyspace`);
  choosing one runs `SELECT` on the browser session, as the console does.
  Per-database key counts come straight from `INFO keyspace`, not from the
  sample.
- **Charts:**
  - keys by type and memory by type: two horizontal stacked bars, one
    colour per type, with a legend and the numbers;
  - top 15 key prefixes by memory: bar chart; a prefix is the key up to its
    first `:` (keys with no `:` are grouped as "(no prefix)");
  - expiry: bar chart of keys with no TTL, under 1 minute, under 1 hour,
    under 1 day and later;
  - per-database key counts from `INFO keyspace` when more than one
    database is used.
- Every bar links to the key browser filtered to that type or prefix.
- The sample is taken on page load and on a "Refresh" button; the page never
  re-samples on its own.

### 5.4 Pub/Sub page

As in the November plan's task 8a, unchanged, plus a message-rate sparkline
over the last 60 seconds of the live stream. The server counts messages per
second for each stream and sends the rate, already drawn, once a second, so
the page needs no new script: a separate SSE event (`event: rate`) carrying
the SVG fragment, swapped into its own target beside the message list.

### 5.5 Navigation and look

- Top navigation: Dashboard · Keys · Keyspace · Console · Pub/Sub.
- The November spec's look stays: black theme, cyan → violet accents. Type
  colours are fixed across all pages (one colour per data type), so the
  same type looks the same in the keyspace charts, key list and key pages.
- The dashboard links its "keys" tile to the keyspace page.

### 5.6 README screenshots

- Images in `docs/assets/screenshots/`: dashboard (live, with the shard
  heatmap busy), keyspace overview, a sorted-set page (bar chart), a stream
  page (timeline), a geo page (scatter plot), the console with the sample
  panel, and pub/sub with live messages. PNG, 1440 × 900, light enough to
  keep the repository small (target under 300 KB each).
- Taken with headless Chrome (`--headless=new --screenshot`, no Node or
  Playwright dependency) against a local server that has the console's
  sample data loaded and `distcache-bench` running, so the dashboard shows
  real activity. With no password the console needs no login, so plain
  URLs work. A script, `scripts/screenshots.sh`, reproduces them and lists
  Chrome as its prerequisite; it is not part of CI. The builder runs it and
  commits the PNGs. *Builder's call, settled here.*
- The README gets a "Web console" section with two or three of the images
  and a link to the rest in the console guide.
- Above the images, an animated demo (`demo.gif`, 12 to 20 s, under 5 MB):
  dashboard, console with sample data and two commands, key browser on a
  sorted set and a geo key, keyspace page. Added at the user's request.
  GIF because it plays inline everywhere a README is shown; a committed
  MP4 only shows as a link. Recorded by `scripts/demo-gif.sh` with a small
  stdlib-only tool, `src/cmd/democapture`, that drives headless Chrome over
  the DevTools protocol and saves frames, and `ffmpeg`, which makes the
  GIF. Still no Node or Playwright dependency.

### 5.7 Docs

As in the November plan's task 9 (README section, `docs/guides/02-web-console.md`,
CLAUDE.md and architecture updates), plus: the access rule table above, the
Docker instructions, and the `--web-port 0` advice for running several
servers on one host. `docs/features.md`, `deploy/distcache.conf` and
`docs/commands.md` (if config docs live there) are updated for the new
default.

## 6. Testing

- Everything in the November plan's tasks 8, 8a and 9.
- **Access rule:** loopback peer without password gets the console;
  non-loopback peer without password gets 403, with and without
  `web-insecure yes`; a loopback peer with an `X-Forwarded-For` header and no
  trusted proxy gets 403; with a trusted proxy, the forwarded address
  decides; with a password everyone gets the login page; setting a password
  ends every passwordless session.
- **Ports:** `--web-port 6379 --port 6379` fails to start with a clear error;
  `--port 7380` alone starts with the console off and a warning; a busy 7380 logs
  `web console disabled` and RESP still answers.
- **Default on:** the e2e suite starts the binary with no web flags and
  fetches `http://127.0.0.1:7380/` (on a free port chosen by the test via
  `--web-port`, since 7380 may be busy on CI) and sees the dashboard.
- **Views:** each new chart renders for a seeded key and contains the
  expected SVG marker (`data-chart="zset-bars"` and so on); hostile names
  and values stay escaped inside SVG text and `<title>`.
- **Keyspace:** with 50,000 keys the page answers within 1 s and says it
  sampled; with 100 keys it shows exact numbers; prefix grouping and TTL
  buckets are right for a seeded set.

## 7. Left to the builder

- Exact chart sizes, colours within the theme, and label placement.
- How the SVG helpers are organised (one file per chart or a shared
  package-internal helper).
- Whether the keyspace sample runs on the request goroutine or a short-lived
  helper, as long as the 500 ms budget holds.
- The order of work, within the plan's review gates.
