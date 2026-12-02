# Web console project 1 (usable and visual) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `distcache-server` starts the web console by itself at `127.0.0.1:7380`, with a visual key browser, a keyspace overview, a pub/sub page and README screenshots.

**Architecture:** The existing `src/internal/web` package (htmx pages, `html/template`, in-process `server.Session` per browser session) gains new routes and server-drawn SVG charts. Access control becomes a per-request rule (password → login; no password → same machine only). `main` starts the console after the RESP listener is ready.

**Tech Stack:** Go 1.27 standard library, `html/template`, embedded htmx 2 + SSE extension (already vendored), headless Chrome for screenshots.

**Spec:** [docs/superpowers/specs/2026-12-02-web-console-project-1-design.md](../specs/2026-12-02-web-console-project-1-design.md). It builds on [docs/superpowers/specs/2026-11-10-web-console-design.md](../specs/2026-11-10-web-console-design.md) and the November plan [docs/superpowers/plans/2026-11-10-web-console-phase-a.md](2026-11-10-web-console-phase-a.md) (tasks 8, 8a, 9 are absorbed here; read their paths as `src/internal/...`, `src/cmd/...`, `src/test/...`).

## Global Constraints

- Go standard library only in the root module; the only non-Go asset dependency stays the embedded htmx + htmx SSE extension.
- Every chart is SVG produced by `html/template` on the server. No chart library, no inline `<script>` or `style=` attributes that need `'unsafe-inline'`; the Content-Security-Policy in `middleware.go` does not change.
- Every key name and value reaches HTML only through `html/template` (including SVG `<text>` and `<title>`); binary values render as hex.
- Key names in URLs are base64url (no padding) in the `k` query parameter.
- Pages that read data go through the browser session's `server.Session`, never through the keyspace directly.
- Console port default `7380`; RESP default `6379`; `web-bind` default `127.0.0.1`.
- Each type has one fixed colour, used everywhere (`typeColor` in Task 4).
- Every Go file touched keeps or gains a file-level doc comment and doc comments on its declarations; idiomatic Go names.
- Commits: author Md Mehedi Hasan (git config already set), no `Co-Authored-By` or "Generated with" trailers.
- `gofmt`, `go vet ./...` and `golangci-lint run ./...` stay clean.

## Review Focus

1. Hostile or binary key names and members inside SVG `<text>`, `<title>` and bar links: rendered escaped, links still open the right key — pinned in Task 4 (`TestCharts_HostileLabelsEscaped`) and Task 6 (`TestKeyViews_HostileMembersInCharts`).
2. Degenerate data: an empty zset page, a stream with one entry, a geo key whose members share one point, a keyspace sample of zero keys — charts render without `NaN`/`Inf` in SVG attributes — pinned in Task 4 (`TestCharts_DegenerateInputsStayFinite`).
3. Sorted-set scores of `-inf`, `+inf` and negatives in the bar chart: bars stay inside the chart and the label shows the score — pinned in Task 6 (`TestKeyViews_ZsetInfiniteAndNegativeScores`).
4. Local-peer detection: `::1` and `::ffff:127.0.0.1` count as local; an RFC 7239 `Forwarded` header counts as proxied like `X-Forwarded-For` — pinned in Task 2 (`TestAccess_LoopbackForms`).
5. A key that disappears or changes type between the list and its page, or mid-sample on the keyspace page: 404 page for the key, skipped in the sample — pinned in Task 5 (`TestKeys_MissingKey404`) and Task 7 (`TestKeyspace_VanishingKeysSkipped`).

---

### Task 1: Config — console on by default, explicit-setting tracking, port check

**Files:**
- Modify: `src/internal/config/config.go` (Default, `Set`, `registerWebParams`)
- Test: `src/internal/config/config_test.go`

**Interfaces:**
- Produces:
  - `const DefaultWebPort = 7380`
  - `func (c *Config) IsSet(name string) bool` — true when `name` (lower-cased, canonical name of an alias) was set by a config file or a command-line flag (`Set` with `startup == true`), false for defaults and for `CONFIG SET`.
  - `var ErrWebPortConflict = errors.New("web-port and port must differ")`
  - `func (c *Config) Validate() error` — post-parse cross-field checks; returns an error wrapping `ErrWebPortConflict` with the text `web-port <n> is the same as port <n>; pick another web-port, or 0 to turn the console off` when `WebPort != 0 && WebPort == Port && c.IsSet("web-port")`.
  - `func (c *Config) WebPortCollides() bool` — true when `WebPort != 0 && WebPort == Port && !c.IsSet("web-port")` (the soft case).

- [ ] **Step 1: Write failing tests**
  - `TestConfig_WebPortDefault`: `Default().WebPort == 7380`; `CONFIG GET web-port` value `"7380"`.
  - `TestConfig_IsSet`: after `ParseArgs([]string{"--port","6400"})`, `IsSet("port")` true, `IsSet("web-port")` false; after a file containing `web-port 7390`, `IsSet("web-port")` true; `SetFromClient("maxmemory","1mb",true)` leaves `IsSet("maxmemory")` false.
  - `TestConfig_ValidateWebPort`: `--port 7380 --web-port 7380` → `Validate()` error `errors.Is(err, ErrWebPortConflict)` and message contains `web-port 7380 is the same as port 7380`; `--port 7380` alone → `Validate()` nil and `WebPortCollides()` true; `--web-port 0 --port 7380` → nil and false; defaults → nil and false.
- [ ] **Step 2: Run** `go test ./src/internal/config -run 'WebPort|IsSet' -v` — expect FAIL.
- [ ] **Step 3: Implement.** A `set map[string]bool` on `Config`, filled in `Set` when `startup` is true (under `c.mu`). `Validate` and `WebPortCollides` read it under `c.mu.RLock`.
- [ ] **Step 4: Run** `go test -race ./src/internal/config` — expect PASS.
- [ ] **Step 5: Commit** `feat(config): web console on port 7380 by default; reject web-port equal to port`.

### Task 2: Access rule — no password means same machine only

**Files:**
- Modify: `src/internal/web/auth.go` (`requireAuth`, `loginRequired`, `ErrNoPassword` removed, `session` gains a field), `src/internal/web/server.go` (`New` no longer refuses; `Start` warns), `src/internal/web/templates/error.html` only if the 403 text needs a slot
- Test: `src/internal/web/auth_test.go` (replace `TestAuth_NoPasswordRefusesStart`), new `src/internal/web/access_test.go`

**Interfaces:**
- Produces:
  - `func (c *Console) isLocal(r *http.Request) bool` — true when the peer (or, if the peer is a `web-trusted-proxy`, the address from `clientIP`) is loopback (`netip.Addr.IsLoopback` after `Unmap`), and, when the peer is not a trusted proxy, the request has neither `Forwarded` nor `X-Forwarded-For`.
  - `session.passwordless bool` — set on sessions created without login.
  - The no-password refusal page: status 403, message exactly `This console only answers browsers on the same machine until a password is set. Set requirepass (for example --requirepass <password>) and log in.`
- Rule in `requireAuth`, per request: password set → existing session/login flow, and a session with `passwordless == true` is deleted and treated as absent; no password and `isLocal` → reuse or create a `passwordless` session for user `default`; no password and not local → the 403 page (for `/login` too; `/static/` stays open). `web-insecure` no longer affects login.
- `New` never returns an error for a missing password. `Start` logs at warn `web console answers only this machine until requirepass is set` when the bind is not loopback and no password is set.

- [ ] **Step 1: Write failing tests** (requests built with `httptest.NewRequest`, `RemoteAddr` set explicitly — its default `192.0.2.1:1234` is remote):
  - `TestAccess_LocalWithoutPasswordGetsConsole`: no requirepass, `RemoteAddr 127.0.0.1:5000`, GET `/` → 200 and a session cookie.
  - `TestAccess_RemoteWithoutPasswordForbidden`: same with `192.0.2.1:5000` → 403 with the message above; also with `cfg.WebInsecure = true` → 403; GET `/login` → 403.
  - `TestAccess_ForwardedHeaderIsRemote`: local peer plus `X-Forwarded-For: 127.0.0.1` → 403; local peer plus `Forwarded: for=127.0.0.1` → 403.
  - `TestAccess_TrustedProxyUsesForwardedAddress`: `web-trusted-proxy 10.0.0.1`, peer `10.0.0.1`, `X-Forwarded-For: 127.0.0.1` → 200; `X-Forwarded-For: 192.0.2.9` → 403.
  - `TestAccess_LoopbackForms`: peers `[::1]:5000` and `[::ffff:127.0.0.1]:5000` → 200.
  - `TestAccess_PasswordSetEndsPasswordlessSessions`: get a passwordless session; `cfg.Set("requirepass","pw",true)`; the same cookie on GET `/` → 303 to `/login`, and the session is gone from `c.sessions`.
  - `TestAccess_PasswordRequiresLoginEverywhere`: with requirepass, local and remote peers without a cookie → 303 `/login`.
  - Replace `TestAuth_NoPasswordRefusesStart` with `TestAuth_NewWithoutPasswordSucceeds`.
- [ ] **Step 2: Run** `go test ./src/internal/web -run 'Access|Auth' -v` — expect FAIL.
- [ ] **Step 3: Implement** the rule and `isLocal` in `auth.go`; delete `ErrNoPassword` and its uses.
- [ ] **Step 4: Run** `go test -race ./src/internal/web` — expect PASS (all existing tests too).
- [ ] **Step 5: Commit** `feat(web): without a password, serve only browsers on the same machine`.

### Task 3: Start the console from distcache-server

**Files:**
- Modify: `src/cmd/distcache-server/main.go`; `src/test/e2e/resilience_test.go` (`startProcConf` adds `--web-port 0` unless the caller passes `--web-port`); `scripts/bench.sh`, `scripts/bench-compare.sh` (inner script), `scripts/bench-slow-command.sh`, `scripts/bench-cluster.sh` (DistCache nodes only) add `--web-port 0`; `deploy/distcache.conf` (document `web-port 7380`, `web-bind`), `deploy/docker/` Compose file and `deploy/kubernetes/` manifests (console port lines commented out, with a one-line note that a password is required)
- Create: `src/test/e2e/web_test.go`

**Interfaces:**
- Consumes: `config.(*Config).Validate`, `WebPortCollides`, `DefaultWebPort` (Task 1); `web.New`, `(*Console).Start`, `Addr`, `Close` (existing).
- `main` flow: `ParseArgs` → `Validate` (on error: `*** FATAL CONFIG ERROR ***` and the error, exit 1, as for other config errors) → start RESP in a goroutine as today → wait for `srv.Ready()` → if `WebPort == 0` nothing; if `WebPortCollides()` log warn `web console disabled: port <n> is also the Redis port; set --web-port to another port`; otherwise `web.New` + `Start`, logging info `web console at <scheme>://<Addr>` or warn `web console disabled: <err>`. On SIGINT/SIGTERM: `console.Close()` first, then `srv.Shutdown(save)`.

- [ ] **Step 1: Write failing e2e tests** in `src/test/e2e/web_test.go` (binary started with `startProcConf`, web port from a free-port helper):
  - `TestWebConsole_OnWithoutFlagsLocal`: no requirepass, `--web-port <free>` → GET `http://127.0.0.1:<free>/` returns 200 containing `ops/s`; stderr contains `web console at http://127.0.0.1:<free>`.
  - `TestWebConsole_LoginDashboardKey`: November task 9's test, with `--requirepass pw`.
  - `TestWebConsole_BindFailureDoesNotStopServer`: occupy the web port first; RESP answers PING; stderr contains `web console disabled`.
  - `TestWebConsole_ExplicitPortConflictFails`: `--port <p> --web-port <p>` exits non-zero within 5 s and stderr contains `web-port <p> is the same as port <p>`.
  - `TestWebConsole_DefaultPortCollisionIsSoft`: `--port 7380` (skip the test if 7380 is busy) → RESP answers PING and stderr contains `web console disabled: port 7380 is also the Redis port`.
- [ ] **Step 2: Run** `cd src/test/e2e && go test -run WebConsole -v ./...` — expect FAIL.
- [ ] **Step 3: Implement** the `main` flow and the script/deploy edits.
- [ ] **Step 4: Run** `make test-all` — expect PASS; then `scripts/bench.sh` starts and stops without a port-in-use message.
- [ ] **Step 5: Commit** `feat(server): start the web console with the server; scripts and tests opt out`.

### Task 4: SVG chart building blocks and type colours

**Files:**
- Create: `src/internal/web/charts.go`, `src/internal/web/templates/charts.html` (`{{define}}` blocks), `src/internal/web/charts_test.go`
- Modify: `src/internal/web/static/app.css` (chart and type-colour classes)

**Interfaces:**
- Produces (all view structs hold only numbers and strings; templates draw them):
  - `func typeColor(typ string) string` — CSS class `t-string`, `t-hash`, `t-list`, `t-set`, `t-zset`, `t-stream`, `t-geo`, `t-hll`, `t-other`; colours set once in `app.css` within the existing theme.
  - `type barItem struct { Label, Text, Href, Class string; Value float64 }`
  - `type barsView struct { Chart string; W, H int; Bars []barRow }` and `func hbars(chart string, items []barItem, w int) barsView` — horizontal bars scaled to the largest finite value; negative values drawn left of a zero line; `±Inf` clamped to the chart edge with the label kept.
  - `type stackedView struct { Chart string; W int; Parts []stackPart }` and `func stacked(chart string, items []barItem, w int) stackedView`.
  - `type timePoint struct { At time.Time; Label, Href string }`, `type timelineView struct {...}` and `func timeline(chart string, pts []timePoint, w int) timelineView`.
  - `type geoPoint struct { Lon, Lat float64; Label string }`, `type scatterView struct {...}` and `func scatter(chart string, pts []geoPoint, w, h int) scatterView` — box fitted with 5% padding, at least 0.01° wide/high, clamped to lon ±180, lat ±85.05113.
  - Templates `hbars`, `stacked`, `timeline`, `scatter`, each emitting `<svg ... data-chart="{{.Chart}}" role="img">` with `<title>` per mark.
- [ ] **Step 1: Write failing tests**
  - `TestCharts_BarsScale`: values 10, 5, 0 at `w=200` → bar widths 200 (minus label gutter), half, 0; order preserved.
  - `TestCharts_DegenerateInputsStayFinite`: empty inputs, one timeline point, all scatter points equal, all bar values 0, values `NaN`/`±Inf` → rendered HTML contains none of `NaN`, `Inf`, `-Inf` inside attributes, and `data-chart` is present.
  - `TestCharts_ScatterClamp`: points at lon 179.9 / lat 85 and lon -179.9 / lat -85 → box within limits.
  - `TestCharts_HostileLabelsEscaped`: label `<script>alert(1)</script>` and `"><img onerror=x>` → rendered output contains `&lt;script&gt;` and no `<img`.
  - `TestCharts_TypeColorsStable`: each known type maps to its class; unknown → `t-other`.
- [ ] **Step 2: Run** `go test ./src/internal/web -run Charts -v` — expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test -race ./src/internal/web` — expect PASS.
- [ ] **Step 5: Commit** `feat(web): server-drawn SVG charts and fixed type colours`.

### Task 5: Key browser — list, key page header, string/hash/list/set views

**Files:**
- Create: `src/internal/web/keys.go`, `src/internal/web/templates/keys.html`, `src/internal/web/templates/key.html`, `src/internal/web/keys_test.go`
- Modify: `src/internal/web/server.go` (routes `GET /keys`, `GET /key`; `page` gains `Keys *keysView`, `Key *keyView`)

**Interfaces:**
- Consumes: `hbars`, `typeColor` (Task 4); `session`, `sessionOf`, `viewOf` (existing).
- Produces:
  - `func (s *session) do(args ...string) (resp.Value, error)` — locks `s.mu`, runs `s.db.Exec`; used by every later task.
  - `func encodeKey(k string) string` / `func decodeKey(s string) (string, error)` — base64url without padding.
  - `type keyHeader struct { Key, Type, Encoding, Memory string; TTLms int64; TTLBar int; Count int64 }` and `func loadHeader(s *session, key string) (keyHeader, bool, error)` (false when the key no longer exists).
  - `const pageSize = 100`, `const stringCap = 64 << 10`.
- Behaviour: November task 8 for the list (`SCAN cursor MATCH pattern COUNT 200 [TYPE t]`, "load more", columns key/type/TTL/memory, type badge coloured by `typeColor`) and for string (JSON pretty-printed with nested `<details>`, text, hex; 64 KiB cap with "showing 64 KiB of N"), hash (HSCAN page as a table with a value-length bar per row via `hbars`), list (LRANGE page, index strip showing the page's position in `LLEN`), set (SSCAN page table; page 1 adds `SRANDMEMBER key 20`). Header card: type, `OBJECT ENCODING`, `MEMORY USAGE`, TTL as remaining time plus a bar whose length `TTLBar` is the remaining time as a percentage of 24 h, capped at 100 (the original TTL is not stored, so the bar cannot be relative to it), element count. Viewer marker `data-viewer="<type>"`.
- [ ] **Step 1: Write failing tests:** November task 8's `TestKeys_ScanPagesThroughThousandKeys`, `TestKeys_TypeFilter`, `TestKeys_LargeValuesArePaged`, `TestKeys_OddKeyNamesRoundTrip`, `TestKeys_HostileValuesEscaped`, `TestKeys_MissingKey404`, and `TestKeys_EachTypeRenders` limited to string (text, JSON, binary), hash, list and set; plus `TestKeys_HeaderCard` (a hash with TTL 3600 s → header shows `hash`, its encoding, a memory figure and a TTL under 1 h).
- [ ] **Step 2: Run** `go test ./src/internal/web -run Keys -v` — expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test -race ./src/internal/web` — expect PASS.
- [ ] **Step 5: Commit** `feat(web): key browser with header card and string, hash, list and set views`.

### Task 6: Key views — sorted set, stream, geo, HyperLogLog

**Files:**
- Modify: `src/internal/web/keys.go`, `src/internal/web/templates/key.html`
- Test: `src/internal/web/keys_views_test.go`

**Interfaces:**
- Consumes: `hbars`, `timeline`, `scatter` (Task 4); `session.do`, `loadHeader`, `pageSize` (Task 5).
- Behaviour: zset — `ZRANGE key start stop REV WITHSCORES` page, bar chart (`data-chart="zset-bars"`) highest score first, rank and score labels, plus table; stream — `XRANGE` page, timeline from each ID's millisecond part (`data-chart="stream-timeline"`), entry table, `XINFO GROUPS` table with pending counts; geo — November task 8 detection, then `GEOPOS` for the page's members and `scatter` (`data-chart="geo-scatter"`) on a "Map" tab beside the table; HLL (string whose first bytes are `HYLL`) — card with `PFCOUNT` and encoding.
- [ ] **Step 1: Write failing tests**
  - `TestKeyViews_ZsetBars`: 3 members with scores 1, 2, 3 → `data-chart="zset-bars"`, first bar labelled with the score-3 member.
  - `TestKeyViews_ZsetInfiniteAndNegativeScores`: scores `-inf`, `-5`, `0`, `+inf` → renders 200, no `NaN`/`Inf` inside attributes, labels show `-inf` and `inf`.
  - `TestKeyViews_StreamTimeline`: 5 entries and one group with 2 pending → `data-chart="stream-timeline"`, 5 marks, group row with `2`.
  - `TestKeyViews_GeoScatter`: 3 cities via GEOADD → Map tab with `data-chart="geo-scatter"` and 3 marks; a plain zset → no Map tab.
  - `TestKeyViews_HLLCard`: `PFADD` 1,000 items → page shows `PFCOUNT` within 2% of 1,000 and `data-viewer="hll"`.
  - `TestKeyViews_HostileMembersInCharts`: zset and geo members named `<script>x</script>` → escaped in `<text>` and `<title>`.
- [ ] **Step 2: Run** `go test ./src/internal/web -run KeyViews -v` — expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test -race ./src/internal/web` — expect PASS.
- [ ] **Step 5: Commit** `feat(web): sorted-set bars, stream timeline, geo scatter and HyperLogLog card`.

### Task 7: Keyspace overview page

**Files:**
- Create: `src/internal/web/keyspace.go`, `src/internal/web/templates/keyspace.html`, `src/internal/web/keyspace_test.go`
- Modify: `src/internal/web/server.go` (route `GET /keyspace`, `POST /keyspace/db`; `page` gains `Keyspace *keyspaceView`); `src/internal/web/templates/tiles.html` (keys tile links to `/keyspace`)

**Interfaces:**
- Consumes: `session.do` (Task 5); `hbars`, `stacked`, `typeColor` (Task 4).
- Produces: `type keyspaceSample struct { Sampled, DBSize int64; Estimated bool; ByType map[string]typeTotals; Prefixes []prefixTotal; Expiry [5]int64 }` and `func sampleKeyspace(s *session, maxKeys int, budget time.Duration, now func() time.Time) (keyspaceSample, error)` with `maxKeys = 10000`, `budget = 500 * time.Millisecond`, `SCAN COUNT 500`, then `TYPE`, `MEMORY USAGE`, `PTTL` per key; a key whose `TYPE` is `none` or whose follow-ups fail is skipped. Prefix = text before the first `:`, else `(no prefix)`; top 15 by memory. Expiry buckets in this order: no TTL, < 1 min, < 1 h, < 1 day, later. Scaling by `DBSize ÷ Sampled` when `Sampled < DBSize`.
- Page: stacked bars for keys by type and memory by type (`data-chart="keyspace-types"`, `"keyspace-memory"`), `hbars` for prefixes (`"keyspace-prefixes"`) and expiry (`"keyspace-expiry"`); every bar links to `/keys?type=` or `/keys?pattern=<prefix>:*`; a database selector built from `INFO keyspace` posting to `/keyspace/db` (runs `SELECT n` on the session, CSRF required); when more than one database holds keys, an `hbars` chart of key counts per database from `INFO keyspace` (`data-chart="keyspace-dbs"`); "sampled N of M keys" note and "estimate" marks when scaled; a Refresh button (GET again). No automatic re-sampling.
- [ ] **Step 1: Write failing tests**
  - `TestKeyspace_ExactForSmallDB`: seed 40 strings `user:*`, 30 hashes `session:*` (20 with 30 s TTL), 10 zsets with no `:` → counts 40/30/10, prefixes `user`, `session`, `(no prefix)`, expiry bucket "< 1 min" = 20, no estimate mark.
  - `TestKeyspace_SamplesLargeDB`: 50,000 keys → page answers in under 1 s, says `sampled` with N ≤ 10,000, shows estimate marks.
  - `TestKeyspace_VanishingKeysSkipped`: `sampleKeyspace` with a hook that deletes every 10th key after SCAN → `Sampled` counts only keys that still existed and no error.
  - `TestKeyspace_DatabaseSelector`: keys only in db 3 → db 0 view says the database is empty and the selector lists db 3; POST `/keyspace/db` with `db=3` then GET shows them.
  - `TestKeyspace_PerDatabaseCounts`: keys in db 0 and db 2 → `data-chart="keyspace-dbs"` with two bars; keys only in db 0 → no such chart.
  - `TestKeyspace_BarsLinkToBrowser`: the `user` prefix bar links to `/keys?pattern=user%3A%2A`.
- [ ] **Step 2: Run** `go test ./src/internal/web -run Keyspace -v` — expect FAIL.
- [ ] **Step 3: Implement.** (A test hook `afterScan func([]string)` on the sampler is fine for the vanishing-keys test.)
- [ ] **Step 4: Run** `go test -race ./src/internal/web` — expect PASS.
- [ ] **Step 5: Commit** `feat(web): keyspace overview with sampled type, memory, prefix and expiry charts`.

### Task 8: Pub/Sub page with message-rate sparkline

**Files:**
- Create: `src/internal/web/pubsub.go`, `src/internal/web/templates/pubsub.html`, `src/internal/web/pubsub_test.go`
- Modify: `src/internal/web/server.go` (routes from November task 8a; the placeholder `GET /pubsub` page handler is replaced)

**Interfaces:**
- Consumes: `session.do` (Task 5); `server.(*Server).NewSession`, `Session.ReadPush` (existing); the dashboard's sparkline template and `sparkView` (existing, `dashboard.go`).
- Behaviour: November task 8a in full (routes, limits 20 channels/patterns per stream and 4 streams per browser session, 4 KiB payload cut, 500-message view, keepalive every 15 s, dedicated `server.Session` per stream closed on disconnect). Added: the stream goroutine counts messages per second and, once a second, sends `event: rate` whose data is the rendered sparkline (60 one-second buckets, `data-chart="pubsub-rate"`); the page has a separate `sse-swap="rate"` target.
- [ ] **Step 1: Write failing tests:** November task 8a's seven tests, plus `TestPubSub_RateEvent`: publish 10 messages within one second → within 2.5 s the stream yields an `event: rate` frame containing `data-chart="pubsub-rate"`.
- [ ] **Step 2: Run** `go test ./src/internal/web -run PubSub -v` — expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test -race ./src/internal/web` — expect PASS.
- [ ] **Step 5: Commit** `feat(web): pub/sub page with live subscribe, publish and message rate`.

### Task 9: Navigation, guide and docs

**Files:**
- Modify: `src/internal/web/templates/layout.html` (nav: Dashboard · Keys · Keyspace · Console · Pub/Sub), `CLAUDE.md` (console started by `main` on 7380; `--web-port 0` for several servers on one host), `docs/architecture.md` (console in the big picture and code map), `docs/features.md` (console row: on by default), `docs/guides/03-deployment.md` (Docker: `--web-bind 0.0.0.0 --requirepass …` and `-p 127.0.0.1:7380:7380`), `src/internal/web/server_test.go` (`TestServer_PagesRenderNav` covers the five entries)
- Create: `docs/guides/02-web-console.md`

**Interfaces:**
- Guide contents: what the console is; the access table from spec §5.1; ports and `--web-port 0`; each TLS mode with a sample command; reverse proxy (one nginx snippet with `web-trusted-proxy`); a tour of each page (images added in Task 10).
- [ ] **Step 1: Write failing test:** extend `TestServer_PagesRenderNav` to require links to `/`, `/keys`, `/keyspace`, `/console`, `/pubsub`.
- [ ] **Step 2: Run** `go test ./src/internal/web -run PagesRenderNav -v` — expect FAIL.
- [ ] **Step 3: Implement** the nav and write the docs.
- [ ] **Step 4: Run** `go test -race ./src/internal/web` — expect PASS; `make docs-commands` leaves `docs/commands.md` unchanged.
- [ ] **Step 5: Commit** `docs(web): console guide, navigation and architecture updates`.

### Task 10: Screenshots and README

**Files:**
- Create: `scripts/screenshots.sh`, `docs/assets/screenshots/{dashboard,keyspace,zset,stream,geo,console,pubsub}.png`
- Modify: `README.md` (a "Web console" section with the dashboard, keyspace and zset images and a link to the guide), `docs/guides/02-web-console.md` (all seven images in the page tour)

**Interfaces:**
- `scripts/screenshots.sh`: builds the server and `distcache-bench`; starts the server with `--port 6390 --web-port 7390 --dir <tmp>` and no password; loads the console's sample data (POST `/console/seed` with the session's CSRF token, via `curl` with a cookie jar) and adds a geo key (10 cities) and a stream with 50 entries with further `curl` POSTs to `/console/exec`; runs `distcache-bench -p 6390 -c 50 -P 16 -n 5000000 -t set,get -r 100000` in the background; captures each page with `"$CHROME" --headless=new --hide-scrollbars --window-size=1440,900 --virtual-time-budget=4000 --screenshot=<file> <url>` (`CHROME` defaults to Google Chrome's path on macOS and `google-chrome` elsewhere); stops everything on exit. Prerequisite noted at the top: Chrome or Chromium.
- [ ] **Step 1: Write the script** and run it: `scripts/screenshots.sh` — expect seven PNGs, each under 300 KB (`ls -l docs/assets/screenshots`).
- [ ] **Step 2: Inspect** each PNG (open it) — the dashboard shows non-zero ops/s and a lit heatmap; zset, stream and geo pages show their charts.
- [ ] **Step 3: Add** the README section and the guide images.
- [ ] **Step 4: Run** `make test` — expect PASS (no code change, sanity only).
- [ ] **Step 5: Commit** `docs: web console screenshots in the README and guide`.

**Demo clip (added 2026-12-02 at the user's request):** an animated GIF at the top of the README's "Web console" section, recorded by a script so it can be redone when the UI changes.

**Files:**
- Create: `src/cmd/democapture/main.go` (dev tool, like `gencommands`; stdlib only), `scripts/demo-gif.sh`, `docs/assets/screenshots/demo.gif`
- Modify: `README.md` (the GIF above the still images), `Makefile` (`make demo-gif`)

**Interfaces:**
- `democapture -chrome <path> -url <base> -out <dir> -fps 8 -width 1280 -height 800`: starts Chrome with `--headless=new --remote-debugging-port=0 --user-data-dir=<tmp>`, reads the DevTools websocket URL from Chrome's stderr, and drives it over the DevTools protocol with a minimal stdlib websocket client (client handshake plus text frames, no extensions). It runs a fixed storyboard and saves numbered PNG frames (`Page.captureScreenshot`) at `-fps` while it runs:
  1. Dashboard, 4 s (live ops/s, heatmap).
  2. Console: click "Load sample data", then type and run `ZRANGE sample:zset 0 -1 WITHSCORES` and `GEODIST sample:geo Dhaka Chittagong km`, one character every 60 ms, 1.5 s after each reply.
  3. Keys page: filter `sample:*`, open the zset key (score bars), 2.5 s; open the geo key (scatter), 2.5 s.
  4. Keyspace page, 3 s.
  Clicks and typing go through `Runtime.evaluate` on elements found by CSS selector; a missing selector fails the run with its name. Chrome and its profile directory are removed on exit, also on failure.
- `scripts/demo-gif.sh`: same server, sample data and background load as `scripts/screenshots.sh` (share the setup, don't copy it); runs `democapture`; then `ffmpeg` with a two-pass palette (`palettegen` / `paletteuse`, `fps=8`, `scale=1000:-1`) writes `docs/assets/screenshots/demo.gif`. Prerequisites at the top: Chrome or Chromium, and ffmpeg.
- [ ] **Step 6: Write** `democapture` with a unit test of the websocket framing (`TestFrameRoundTrip`: masked client frame of 0, 125, 126 and 70 000 bytes encodes and decodes to the same payload) and the script; run `scripts/demo-gif.sh` — expect `demo.gif` under 5 MB, 12 to 20 s long.
- [ ] **Step 7: Inspect** the GIF (open it): each storyboard step is visible and readable, no blank or half-loaded frames.
- [ ] **Step 8: Add** it to the README (`![DistCache web console demo](docs/assets/screenshots/demo.gif)` above the still images), run `go vet ./...` and `make test`, and commit `docs: animated web console demo in the README`.
