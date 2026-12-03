# Web Console Project 2: Operation Explorer Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An Explore page in the built-in web console that lists every server command; data commands run as before/after demos on their own sample keys, the rest show as reference cards.

**Architecture:** A static Go catalogue (`opEntry` per command, split by family) drives everything. A runner executes one example on the browser session's data session inside a per-session key namespace `ex:<tag>:`, snapshots the watched keys before and after, and diffs them; htmx templates render the reply and the two snapshots with diff marks using project 1's chart components. Reference cards run only an explicit safe list.

**Tech Stack:** Go 1.27 stdlib, `html/template`, embedded htmx + SSE extension, in-process `server.Session`.

**Spec:** `docs/superpowers/specs/2026-12-03-web-console-project-2-design.md`

## Global Constraints

- Go standard library only in the root module; htmx + the htmx SSE extension stay the only front-end dependencies.
- Strict CSP: no inline `<script>`, no `style=` attributes, no `hx-on`; `middleware.go`'s Content-Security-Policy does not change.
- Every key name and value reaches HTML only through `html/template` (including SVG `<text>`/`<title>`); binary values render as hex.
- Pages that read or write data go through the browser session's data session (`session.withData` / `session.do`), never the keyspace directly.
- Explorer keys are `ex:<tag>:<name>`; `<tag>` is 4 lowercase hex characters, random per browser session.
- Explorer keys get a TTL of 900000 ms (15 minutes) after every run.
- Snapshots cap each key at 200 elements and 65536 bytes of value data.
- A blocking command whose timeout is 0 or more than 1 second is refused by the runner.
- Each type has one fixed colour (`typeColor`); diff marks are the CSS classes `diff-added`, `diff-removed`, `diff-changed`.
- Every Go file touched keeps or gains a file-level doc comment (separated from `package` by a blank line) and doc comments on its declarations; idiomatic Go names.
- Commits: author Md Mehedi Hasan (git config already set), no `Co-Authored-By` or "Generated with" trailers.
- `gofmt`, `go vet ./...` stay clean; `DISTCACHE_SKIP_REDIS=1 go test -race ./...` and `make test-e2e` pass before each commit that touches Go.
- Docs never mention interview preparation.

## Review Focus

1. An edited step that would change a real key (`DEL user:1`, `RENAME ex:<tag>:a user:1`, `SORT ex:<tag>:l STORE user:1`, `COPY ex:<tag>:a user:1`) is refused and nothing outside the namespace changes — Task 1 guard test, Task 3 runner test.
2. Two browser sessions running the same demo at the same time each see only their own keys — Task 3.
3. A demo run while the console holds an open MULTI or a blocking command works unaffected and leaves the console's transaction untouched — Task 3.
4. Hostile or binary values typed into an edited step (`SET ex:<tag>:s "\xff\x00<script>"`) render escaped / as hex in both snapshots and the reply — Task 4.
5. A read-only replica, a server at maxmemory with `noeviction`, and an unknown or misspelled command give a clear message, never a 500 — Tasks 3 and 4.

---

### Task 1: Catalogue model, namespace and key guard

**Files:**
- Create: `src/internal/web/explore_catalog.go`, `src/internal/web/explore_ns.go`
- Modify: `src/internal/web/auth.go` (session gains `exTag string`, set when the session is created)
- Test: `src/internal/web/explore_ns_test.go`

**Interfaces:**
- Produces:
  - `type opKind string` with constants `kindDemo = "demo"`, `kindReference = "reference"`, `kindConsole = "console"`, `kindPubSub = "pubsub"`.
  - `type opStep struct { Line string; Other bool }` — `Line` uses console syntax (parsed by `parseCommandLine`); `Other` runs it on a second, temporary client.
  - `type opExample struct { Title string; Setup []string; Steps []opStep; Watch []string; View string; Changes bool }` — `Setup` lines and `Watch` names use `$name` placeholders; `View` is `""`, `"bits"` or `"geo"`; `Changes` is true when the run is meant to change a watched key.
  - `type opEntry struct { Name, Family, Summary, Syntax string; Kind opKind; Examples []opExample }` — `Name` upper case; `Family` one of the family keys below.
  - `var opFamilies = []opFamily{...}` with `type opFamily struct{ Key, Title string }` in this order: `string` Strings, `bitmap` Bitmaps, `hash` Hashes, `list` Lists, `set` Sets, `sortedset` Sorted sets, `stream` Streams, `geo` Geo, `hyperloglog` HyperLogLog, `keyspace` Keys, `transaction` Transactions, `scripting` Scripting, `pubsub` Pub/Sub, `connection` Connection, `server` Server, `cluster` Cluster. (These keys equal the server command table's group names.)
  - `func registerOps(entries ...opEntry)` (called from `init` in each catalogue file; panics on a duplicate name or an unknown family), `func lookupOp(name string) (*opEntry, bool)` (case-insensitive), `func opsByFamily() map[string][]*opEntry` (each slice sorted by name).
  - `func newExploreTag() string` (4 lowercase hex chars from `crypto/rand`), `func exploreKey(tag, name string) string` → `"ex:" + tag + ":" + name`, `func exploreArgs(args []string, tag string) []string` — replaces every whole argument matching `^\$[a-z][a-z0-9_]*$` with `exploreKey(tag, name)`; other arguments unchanged.
  - `func checkKeys(db *server.Session, args []string, tag string) ([]string, error)` — calls `COMMAND GETKEYS args...`; the reply "The command has no key arguments" → `(nil, nil)`; any other error reply → error with that text; any returned key without the prefix `ex:<tag>:` → `errOutsideNamespace` (message: "The explorer only changes its own keys (ex:<tag>:…). Use the Console for other keys."); otherwise the keys.
  - `func lockedStep(name string) bool` — true for EVAL, EVAL_RO, EVALSHA, EVALSHA_RO, FCALL, FCALL_RO.

- [ ] **Step 1: Write failing tests** in `explore_ns_test.go`:
  - `TestExploreArgs`: tag `"3f9a"`: `["ZADD","$scores","1","alice","$x1"]` → `["ZADD","ex:3f9a:scores","1","alice","ex:3f9a:x1"]`; `"$"`, `"$1"`, `"a$b"`, `"$Upper"` stay unchanged.
  - `TestNewExploreTag`: 4 chars, all in `0-9a-f`, two calls differ at least once in 20 tries.
  - `TestCheckKeys` against a `server.Session` from `testutil.StartServer` / `srv.NewSession()`: `SET ex:3f9a:a 1` → keys `[ex:3f9a:a]`; `PING` → nil, nil; `DEL user:1` → `errOutsideNamespace`; `RENAME ex:3f9a:a user:1` → `errOutsideNamespace`; `SORT ex:3f9a:l STORE user:1` → `errOutsideNamespace`; `COPY ex:3f9a:a user:1` → `errOutsideNamespace`; `GET` (wrong arity) → error.
  - `TestRegisterOps`: a duplicate name panics; an unknown family panics; `lookupOp("zadd")` finds `ZADD` after registering it (use a test-local registry reset helper `resetOps()` that restores the previous registry with `t.Cleanup`).
- [ ] **Step 2: Run** `go test ./src/internal/web -run 'TestExploreArgs|TestNewExploreTag|TestCheckKeys|TestRegisterOps' -v` — expect FAIL (undefined).
- [ ] **Step 3: Implement** the types and functions above; set `exTag: newExploreTag()` wherever a `session` is created in `auth.go`. If `SORT … STORE` key extraction in `COMMAND GETKEYS` does not report the STORE key, fix the server's key spec for SORT (`src/internal/server/commands.go`) so it does, and add a `cmd_server_test.go` case for it.
- [ ] **Step 4: Run** the same tests — expect PASS; then `go test -race ./src/internal/web ./src/internal/server`.
- [ ] **Step 5: Commit** `feat(web): explorer catalogue model, key namespace and guard`.

### Task 2: Key snapshots and diffs

**Files:**
- Create: `src/internal/web/explore_snap.go`
- Test: `src/internal/web/explore_snap_test.go`

**Interfaces:**
- Consumes: `checkKeys`-free; uses `server.Session.Exec`, `isGeo`-style decoding from `keys_views.go` where useful.
- Produces:
  - `type keySnap struct` with at least: `Key string; Exists bool; Type, Encoding string; TTL int64` (ms, −1 = no TTL); `Str []byte`; `Fields []snapPair` (hash, sorted by field); `Elems []string` (list, in order); `Members []string` (set, sorted); `Scored []snapScored` (zset, by score then member); `Entries []snapEntry` (stream id + field/value pairs, in id order); `Groups []snapGroup` (name, last id, pending count, consumer names); `Count int64` (HLL estimate); `Geo []snapGeo` (member, lon, lat — filled when the view is `"geo"`); `Truncated bool`.
  - `func snapshotKey(db *server.Session, key, view string) (keySnap, error)` — caps from Global Constraints; a missing key → `Exists: false`, no error.
  - `type diffItem struct { Label, Old, New, Mark string }` — `Mark` is `diff-added`, `diff-removed`, `diff-changed` or `""`.
  - `type keyDiff struct { Key string; Created, Deleted, TypeChanged, TTLChanged bool; Items []diffItem; Summary string }` with `func (d keyDiff) Empty() bool`.
  - `func diffSnap(before, after keySnap) keyDiff` — `Items` holds only changed elements; a TTL counts as changed only when presence differs or the values differ by more than 1000 ms; numeric strings show the delta in `Summary` (for example `"10 → 13 (+3)"`); sorted sets report rank moves (`"alice: 3 → 13, rank 3 → 1"`); collections summarise counts (`"+2 members, −1 member"`).

- [ ] **Step 1: Write failing tests** `TestSnapshotTypes` (one subtest per type: string, hash, list, set, zset, stream with a group, HLL, geo with view `"geo"`, missing key, key with TTL, a 300-element list → 200 elements and `Truncated`) and `TestDiffSnap` (table: string `10`→`13` summary `"10 → 13 (+3)"`; hash field added/changed/removed marks; list push/pop; set add/remove; zset score change with summary `"alice: 3 → 13, rank 3 → 1"`; stream entry added; HLL `3`→`5`; key created; key deleted; type changed; TTL 60000→59990 is not a change; TTL −1→60000 is a change; identical snapshots → `Empty()`).
- [ ] **Step 2: Run** `go test ./src/internal/web -run 'TestSnapshotTypes|TestDiffSnap' -v` — expect FAIL.
- [ ] **Step 3: Implement** `snapshotKey` and `diffSnap`.
- [ ] **Step 4: Run** the same tests — expect PASS.
- [ ] **Step 5: Commit** `feat(web): explorer key snapshots and diffs`.

### Task 3: Runner, key tracking and cleanup

**Files:**
- Create: `src/internal/web/explore_run.go`
- Modify: `src/internal/web/auth.go` (session gains `exKeys map[exKeyRef]struct{}` guarded by `dataMu`; `closeSession` unlinks them before closing the data session)
- Test: `src/internal/web/explore_run_test.go`

**Interfaces:**
- Consumes: Task 1 (`opEntry`, `exploreArgs`, `checkKeys`, `lockedStep`), Task 2 (`snapshotKey`, `diffSnap`), `parseCommandLine`, `denyReason`, `blockSecs` (console.go), `viewOf` (render.go), `session.withData`.
- Produces:
  - `type exKeyRef struct { DB int; Key string }`.
  - `type stepResult struct { Line string; Other bool; Reply replyView }`.
  - `type runResult struct { Steps []stepResult; Before, After []keySnap; Diffs []keyDiff; Failed string }` — `Failed` names the failing phase and step ("setup step 2: …", "step 1: …").
  - `func (c *Console) runExample(s *session, op *opEntry, ex int, edited string) (runResult, error)` — `edited` replaces the last step's expanded line when non-empty; returns an error only for refusals (namespace, locked step changed, blocking timeout, read-only replica, deny list), which the page shows as a message.
  - `func (c *Console) resetExplorer(s *session) (int, error)` — unlinks every tracked key (grouped by DB, restoring the data session's DB afterwards), clears the set, returns how many keys were removed.
  - `var errReadOnlyReplica`, `var errBlockingTimeout`, `var errLockedStep`.
- Behaviour, in order, all inside one `withData` call: refuse on a replica (`ROLE` first element `slave`); expand setup, watch and steps with `exploreArgs`; if `edited` is set, parse it, refuse a changed locked step, refuse a blocking command (per `blockSecs`) with timeout 0 or > 1 s, apply `denyReason`; run `checkKeys` on every setup line and step and track every returned key with the current DB; `UNLINK` the watched and setup keys; run setup (stop on an error reply); snapshot watched keys; run steps (`Other` steps on a fresh `c.srv.NewSession()` that is closed afterwards, selected to the same DB); snapshot again; diff; `PEXPIRE` every tracked key in the current DB with 900000.

- [ ] **Step 1: Write failing tests** in `explore_run_test.go` using a test-local catalogue entry (`resetOps`):
  - `TestRun_ZincrbyChanges`: setup `ZADD $scores 1 alice 2 bob 3 carol`, step `ZINCRBY $scores 10 alice`, watch `$scores` → reply `"11"`, one diff, not empty, summary mentions `alice`; every tracked key has a TTL in (0, 900000] ms.
  - `TestRun_EditedOutsideNamespaceRefused`: edited `DEL user:1` with a pre-existing `user:1` → `errOutsideNamespace`, `user:1` still exists.
  - `TestRun_LockedStep`: EVAL example; edited line differing from the original → `errLockedStep`; identical edited line runs.
  - `TestRun_BlockingTimeout`: edited `BLPOP $q 0` → `errBlockingTimeout`; `BLPOP $q 0.5` with setup `RPUSH $q a` runs and returns at once.
  - `TestRun_OtherClientWatch`: steps `WATCH $k`, `SET $k 2` (Other), `MULTI`, `SET $k 3`, `EXEC` → the last reply is nil (aborted) and `$k` is `2`.
  - `TestRun_TwoSessionsIsolated`: two sessions run the same example concurrently (`-race`) → each sees only its own `ex:<tag>:` keys and both diffs are correct.
  - `TestRun_ConsoleMultiUnaffected`: console session runs `MULTI`; a demo runs; the console's `EXEC` returns an empty array.
  - `TestRun_ReadOnlyReplica`: a server configured as a replica of an unreachable master (or `replica-read-only yes` + `REPLICAOF`) → `errReadOnlyReplica`.
  - `TestRun_OOM`: `maxmemory 1` + `maxmemory-policy noeviction` → `Failed` starts with `"setup step 1:"` and mentions OOM; no panic.
  - `TestResetExplorer` and `TestCloseSessionUnlinksExplorerKeys`: tracked keys are gone afterwards; a non-explorer key survives.
- [ ] **Step 2: Run** `go test ./src/internal/web -run 'TestRun_|TestResetExplorer|TestCloseSessionUnlinks' -v` — expect FAIL.
- [ ] **Step 3: Implement** the runner, tracking and cleanup.
- [ ] **Step 4: Run** the same tests with `-race` — expect PASS.
- [ ] **Step 5: Commit** `feat(web): explorer runner with key tracking and cleanup`.

### Task 4: Explore page and demo rendering

**Files:**
- Create: `src/internal/web/explore.go` (handlers), `src/internal/web/templates/explore.html`
- Modify: `src/internal/web/server.go` (routes, `page` fields), `src/internal/web/templates/layout.html` (nav: Dashboard · Keys · Keyspace · Explore · Console · Pub/Sub), `src/internal/web/static/app.css` (explore layout, diff classes, bit grid), `src/internal/web/console.go` + `templates/console.html` (`GET /console?line=` pre-fills the input, never runs it)
- Test: `src/internal/web/explore_test.go`

**Interfaces:**
- Consumes: Tasks 1–3; `hbars`, `timeline`, `scatter`, `typeColor` (charts.go); `viewOf`/`reply` template.
- Produces: routes `GET /explore` (page; `q` filters by name or summary, case-insensitive), `GET /explore/list?q=` (catalogue fragment for the filter box, `hx-trigger="input changed delay:200ms"`), `GET /explore/op?name=&ex=` (panel; fragment when `HX-Request`, full page otherwise; unknown name → 404 page with the filter prefilled; `ex` out of range → first example), `POST /explore/run` (form: `name`, `ex`, `line`; CSRF; renders the result fragment), `POST /explore/reset` (CSRF; fragment "Removed N explorer keys").
- Panel: summary, syntax (monospace), example tabs, the editable last-step input (read-only for locked steps), setup lines shown collapsed, Run and Reset buttons. Result: each step's line and reply; then per watched key a before/after pair with the diff summary above it. Views per type built from snapshots: string (text or JSON as in project 1; `"bits"` view → bit grid of the first 64 bytes, changed bits marked), hash table, list, set, sorted-set bars (`hbars`), stream timeline (`timeline`) plus a group table, geo (`scatter`) plus a table, HLL count card. Added/removed/changed elements carry the diff classes; removed elements appear in the after view struck through. A missing key shows "(no key)". Refusals and `Failed` render as a message box, never a 500.
- Families with no registered entries yet are hidden; demos in families registered later appear automatically.

- [ ] **Step 1: Write failing tests** in `explore_test.go` with a server-backed console env (`newConsoleEnv`) and test-local entries:
  - `TestExplore_PageListsFamilies`: `/explore` has the nav link `href="/explore"` marked active, family titles in `opFamilies` order for registered entries, and each entry links to `/explore/op?name=…`.
  - `TestExplore_Filter`: `/explore/list?q=incr` lists INCR-like test entries only; matching is case-insensitive and also matches summaries.
  - `TestExplore_OpPanel`: fragment vs full page by `HX-Request`; unknown name → 404 with the filter value; the setup lines and the expanded step (with `ex:<tag>:`) are shown.
  - `TestExplore_RunRendersBeforeAfter`: run the ZINCRBY entry → both views contain `alice`, the after view has `diff-changed`, the summary text, and the reply `11`; CSRF missing → 403.
  - `TestExplore_HostileValues`: edited `SET $s "<script>x</script>"` (expanded) and a binary value `"\xff\x00"` → no raw `<script>`, binary shown as hex, in both reply and views.
  - `TestExplore_Refusals`: outside-namespace edit and blocking-0 edit render the message text with status 200 (fragment), not 500.
  - `TestExplore_Reset`: after a run, POST `/explore/reset` → "Removed" message and the keys are gone.
  - `TestConsole_PrefillLine`: `/console?line=FLUSHDB` renders the input with `value="FLUSHDB"` and runs nothing (DBSIZE unchanged).
  - Extend `TestServer_PagesRenderNav` to require `/explore`.
- [ ] **Step 2: Run** `go test ./src/internal/web -run 'TestExplore_|TestConsole_PrefillLine|TestServer_PagesRenderNav' -v` — expect FAIL.
- [ ] **Step 3: Implement** handlers, templates, CSS and nav.
- [ ] **Step 4: Run** the tests — expect PASS; `go test -race ./src/internal/web`. Then start the server (`go run ./src/cmd/distcache-server --port 6391 --web-port 7391`), open `/explore` in Chrome headless or the Playwright tools, and check the page renders without CSP errors; stop the server by its captured pid.
- [ ] **Step 5: Commit** `feat(web): Explore page with before/after demos`.

### Task 5: Reference cards and the non-data catalogue

**Files:**
- Create: `src/internal/web/explore_catalog_server.go` (families `server`, `connection`, `cluster`, `pubsub`; scripting admin commands SCRIPT and FUNCTION)
- Modify: `src/internal/web/explore.go`, `templates/explore.html` (reference card rendering, Run-in-place, Open in Console, Pub/Sub link)
- Test: `src/internal/web/explore_reference_test.go`

**Interfaces:**
- Produces: `func safeReference(args []string) bool` — true only for this list (command, plus subcommand where given): INFO, TIME, PING, ECHO, DBSIZE, ROLE, LASTSAVE, LOLWUT, COMMAND (COUNT, INFO, DOCS, LIST, GETKEYS), CONFIG GET, CLIENT (INFO, LIST, GETNAME, ID), SLOWLOG (GET, LEN), LATENCY (LATEST, HISTORY, DOCTOR), MEMORY (STATS, USAGE, DOCTOR, MALLOC-STATS), PUBSUB (CHANNELS, NUMSUB, NUMPAT, SHARDCHANNELS, SHARDNUMSUB), SCRIPT EXISTS, FUNCTION (LIST, STATS), CLUSTER (INFO, MYID, SLOTS, SHARDS, NODES, KEYSLOT, COUNTKEYSINSLOT), HELLO with no arguments.
  `POST /explore/ref` (form: `name`, `ex`; CSRF) runs the entry's example on the data session only when every step is `safeReference`, otherwise 400 fragment "Run this from the Console".
- Catalogue: every command of the server's `server`, `connection`, `cluster` and `pubsub` groups gets an entry. Kinds: commands that change server or connection state (FLUSHALL, FLUSHDB, SHUTDOWN, SAVE, BGSAVE, BGREWRITEAOF, DEBUG, CONFIG SET/REWRITE/RESETSTAT, REPLICAOF, SLAVEOF, SWAPDB, MOVE, SELECT, CLIENT KILL/PAUSE/UNPAUSE/SETNAME/NO-EVICT/REPLY, FAILOVER, MONITOR, SYNC, PSYNC, REPLCONF, MODULE, ACL, AUTH, HELLO with arguments, RESET, QUIT, READONLY, READWRITE, WAIT, WAITAOF, LATENCY RESET, SLOWLOG RESET, MEMORY PURGE, SCRIPT FLUSH/LOAD/KILL, FUNCTION LOAD/DELETE/FLUSH/RESTORE/DUMP/KILL) are `kindConsole`; SUBSCRIBE, PSUBSCRIBE, SSUBSCRIBE, UNSUBSCRIBE, PUNSUBSCRIBE, SUNSUBSCRIBE are `kindPubSub`; PUBLISH and SPUBLISH are `kindReference` with a Run (allowed: add PUBLISH/SPUBLISH to the reference Run path, since they change no data); everything else is `kindReference`. MOVE and SELECT live in the `keyspace`/`connection` families per the server table but are `kindConsole`. Each entry has a one-line summary, a syntax line and at least one example.

- [ ] **Step 1: Write failing tests**: `TestSafeReference` (table of allowed and refused lines, including `CONFIG SET`, `CLIENT KILL`, `FUNCTION LOAD`, `DEBUG SLEEP 0` refused); `TestExplore_ReferenceRun` (INFO server runs and shows the reply; a `kindConsole` entry's card shows `href="/console?line=` with the escaped example and no Run button; POST `/explore/ref` for it → 400 message); `TestExplore_PubSubCard` (SUBSCRIBE links to `/pubsub`); `TestCatalog_NonDataCoverage` (every command in the server table whose group is `server`, `connection`, `cluster` or `pubsub` — read via `COMMAND INFO` or `srv` accessors — has an entry, each with a non-empty summary and syntax starting with the command name).
- [ ] **Step 2: Run** `go test ./src/internal/web -run 'TestSafeReference|TestExplore_Reference|TestExplore_PubSubCard|TestCatalog_NonDataCoverage' -v` — expect FAIL.
- [ ] **Step 3: Implement** the cards, routes and catalogue file.
- [ ] **Step 4: Run** the tests — expect PASS; `go test -race ./src/internal/web`.
- [ ] **Step 5: Commit** `feat(web): explorer reference cards for server, connection, cluster and pub/sub commands`.

### Task 6: Demos — strings, bitmaps, HyperLogLog and generic key commands

**Files:**
- Create: `src/internal/web/explore_catalog_strings.go` (families `string`, `bitmap`, `hyperloglog`), `src/internal/web/explore_catalog_keys.go` (family `keyspace`)
- Create (shared by Tasks 6–9): `src/internal/web/explore_demos_test.go` with `func runFamilyDemos(t *testing.T, families ...string)`
- Test: `explore_demos_test.go`

**Interfaces:**
- Consumes: Tasks 1–3.
- Produces: `runFamilyDemos` — for every entry in the families: `kindDemo` entries have 1–3 examples; each example runs through `runExample` on a fresh server-backed session with no refusal and `Failed == ""`; the combined diff is non-empty iff `Changes`; `Syntax` starts with the entry name; `Summary` is non-empty. Non-demo entries in these families are allowed only for MOVE (kindConsole).
- Every command of the server's `string`, `bitmap`, `hyperloglog` and `keyspace` groups gets an entry. Notable options get extra examples: SET (NX, GET, EX), GETEX (PERSIST), INCRBYFLOAT, SETRANGE past the end, LCS (IDX), BITFIELD (INCRBY OVERFLOW SAT), BITOP AND (`View: "bits"`), EXPIRE (NX/GT), COPY (REPLACE), SORT (BY/LIMIT/STORE into a `$` key). KEYS and SCAN examples match only explorer keys: extend `exploreArgs` in this task so a whole argument `$*` expands to `ex:<tag>:*` (with a test), and write them as `KEYS $*` and `SCAN 0 MATCH $* COUNT 100`. Keys commands that only read (EXISTS, TYPE, TTL, OBJECT ENCODING, …) are demos with `Changes: false`. RANDOMKEY is a demo with `Changes: false`.

- [ ] **Step 1: Write failing test** `TestDemos_StringsKeys` calling `runFamilyDemos(t, "string", "bitmap", "hyperloglog", "keyspace")`, plus `TestCatalog_FamilyCoverage_StringsKeys` (every server command in those groups has an entry), plus the `$*` case in `TestExploreArgs`.
- [ ] **Step 2: Run** `go test ./src/internal/web -run 'TestDemos_StringsKeys|TestCatalog_FamilyCoverage_StringsKeys|TestExploreArgs' -v` — expect FAIL.
- [ ] **Step 3: Write** the catalogue entries.
- [ ] **Step 4: Run** — expect PASS.
- [ ] **Step 5: Commit** `feat(web): explorer demos for strings, bitmaps, HyperLogLog and keys`.

### Task 7: Demos — hashes and lists

**Files:**
- Create: `src/internal/web/explore_catalog_hashlist.go` (families `hash`, `list`)
- Test: `src/internal/web/explore_demos_test.go` (add `TestDemos_HashList`, `TestCatalog_FamilyCoverage_HashList`)

**Interfaces:** Consumes `runFamilyDemos` (Task 6). Every command of the `hash` and `list` groups gets a demo; extra examples for HSET multi-field, HGETEX/HSETEX with TTLs, HEXPIRE + HTTL (field TTL changes count as changes; extend `keySnap`/`diffSnap` with per-field TTLs if needed, with a test), HRANDFIELD (WITHVALUES), LPOS (RANK, COUNT), LMOVE, LMPOP, LINSERT BEFORE/AFTER; blocking BLPOP/BRPOP/BLMOVE/BLMPOP/BRPOPLPUSH examples use a 0.1 s timeout with data present.

- [ ] **Step 1: Write failing tests** `TestDemos_HashList` (`runFamilyDemos(t, "hash", "list")`) and `TestCatalog_FamilyCoverage_HashList`.
- [ ] **Step 2: Run** them — expect FAIL.
- [ ] **Step 3: Write** the entries (and the field-TTL snapshot extension if used).
- [ ] **Step 4: Run** — expect PASS; `go test -race ./src/internal/web`.
- [ ] **Step 5: Commit** `feat(web): explorer demos for hashes and lists`.

### Task 8: Demos — sets and sorted sets

**Files:**
- Create: `src/internal/web/explore_catalog_sets.go` (families `set`, `sortedset`)
- Test: `explore_demos_test.go` (add `TestDemos_Sets`, `TestCatalog_FamilyCoverage_Sets`)

**Interfaces:** Consumes `runFamilyDemos`. Every command of the `set` and `sortedset` groups gets a demo; extra examples for ZADD (NX, GT, INCR), ZRANGE (BYSCORE LIMIT, REV, BYLEX), ZRANGESTORE, ZUNIONSTORE with WEIGHTS/AGGREGATE MAX, ZINTERCARD LIMIT, SINTERCARD LIMIT, SMOVE, SPOP with count; BZPOPMIN/BZPOPMAX/BZMPOP use a 0.1 s timeout with data present. The sorted-set examples use a leaderboard story (alice, bob, carol, dave) so the bars read naturally.

- [ ] **Step 1: Write failing tests** `TestDemos_Sets` (`runFamilyDemos(t, "set", "sortedset")`) and `TestCatalog_FamilyCoverage_Sets`.
- [ ] **Step 2: Run** — expect FAIL.
- [ ] **Step 3: Write** the entries.
- [ ] **Step 4: Run** — expect PASS.
- [ ] **Step 5: Commit** `feat(web): explorer demos for sets and sorted sets`.

### Task 9: Demos — streams, geo, transactions and scripting; full coverage

**Files:**
- Create: `src/internal/web/explore_catalog_streams.go` (families `stream`, `geo`), `src/internal/web/explore_catalog_tx.go` (families `transaction`, `scripting` data commands)
- Test: `explore_demos_test.go` (add `TestDemos_StreamsGeoTx`), `src/internal/web/explore_catalog_test.go` (`TestCatalog_Coverage`)

**Interfaces:** Consumes `runFamilyDemos`. Streams: XADD (MAXLEN ~), XRANGE/XREVRANGE COUNT, XGROUP CREATE + XREADGROUP + XACK + XPENDING + XCLAIM/XAUTOCLAIM story (consumer groups visible in the after view), XINFO STREAM/GROUPS, XTRIM, XDEL, XSETID; XREAD/XREADGROUP BLOCK examples use `BLOCK 100`. Geo: GEOADD with Bangladesh cities (Dhaka, Chittagong, Sylhet, Khulna, Rajshahi), GEOSEARCH BYRADIUS/BYBOX, GEOSEARCHSTORE, GEODIST, GEOPOS, GEOHASH, GEORADIUS/GEORADIUSBYMEMBER — `View: "geo"`. Transactions: MULTI/EXEC with two INCRs, DISCARD, WATCH success, WATCH failure via an `Other` step, UNWATCH. Scripting: EVAL/EVAL_RO/EVALSHA/EVALSHA_RO (steps locked; EVALSHA setup loads the script with SCRIPT LOAD) and FCALL/FCALL_RO (setup `FUNCTION LOAD REPLACE` of a one-function library named `explorer`); their key arguments use `$` placeholders.
`TestCatalog_Coverage`: every command in the server's command table (via `COMMAND LIST` on an in-process server) has a catalogue entry; every entry names a real command.

- [ ] **Step 1: Write failing tests** `TestDemos_StreamsGeoTx` (`runFamilyDemos(t, "stream", "geo", "transaction", "scripting")`, scripting allowing the Task 5 SCRIPT/FUNCTION console entries) and `TestCatalog_Coverage`.
- [ ] **Step 2: Run** — expect FAIL.
- [ ] **Step 3: Write** the entries.
- [ ] **Step 4: Run** — expect PASS; full `DISTCACHE_SKIP_REDIS=1 go test -race ./...` and `make test-e2e`.
- [ ] **Step 5: Commit** `feat(web): explorer demos for streams, geo, transactions and scripting`.

### Task 10: Docs, screenshot and demo clip

**Files:**
- Modify: `docs/guides/02-web-console.md` (an "Explore" section: demos vs cards, the `ex:<tag>:` namespace and guard, 15-minute expiry, Reset and session-end cleanup, locked script steps, writes reach the AOF and replicas, read-only replicas), `README.md` (one Explore screenshot in the Web console section and the pages list), `docs/architecture.md` (Explore in the console row), `CLAUDE.md` (one clause: the console includes an operation explorer), `scripts/screenshots.sh` (capture `explore.png`: the ZINCRBY demo after a run — use democapture `-shot` with the run triggered), `src/cmd/democapture/main.go` (storyboard: one explorer step between the keys page and the keyspace page — open Explore, pick ZINCRBY, Run, hold 2.5 s), `docs/assets/screenshots/explore.png`, `docs/assets/screenshots/demo.gif` (regenerated)

- [ ] **Step 1: Write** the docs.
- [ ] **Step 2: Run** `scripts/screenshots.sh` and `scripts/demo-gif.sh`; open `explore.png` and frames of the GIF; expect the before/after bars with the changed bar marked; `explore.png` under 300 KB; GIF under 5 MB.
- [ ] **Step 3: Run** `make test` and `make docs-commands` (no change to `docs/commands.md`).
- [ ] **Step 4: Commit** `docs: operation explorer guide, screenshot and demo step`.
