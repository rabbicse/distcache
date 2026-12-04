# Web console project 3, part 2: server pages Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A **Server** section in the web console with five pages (Slow log, Clients, Config, Replication, Monitor), live where the spec says, with SLOWLOG RESET, CLIENT KILL, CONFIG SET and CONFIG REWRITE behind the part 1 confirm step, plus the server-side MONITOR fixes the Monitor page depends on.

**Architecture:**
- **Server changes** (`src/internal/server`):
  - MONITOR redacts `AUTH` and `HELLO … AUTH` the way Redis 8.4.8 does, and skips the CLIENT subcommands Redis treats as admin.
  - `server.Session` can be hidden from MONITOR.
  - Two small read helpers are exported.
- **Pure parsing and masking** go in two new subpackages with unit tests and no server:
  - `src/internal/web/srvview`: CLIENT LIST, SLOWLOG, INFO replication, CONFIG grouping.
  - `src/internal/web/monitor`: line parsing, masking, rate cap, filter.
- **Pages and actions:**
  - Each page is a handler in `src/internal/web/server_*.go`. Live pages share one SSE stream handler that polls every 2 s on its own hidden in-process session.
  - Actions are new keyless `edit.Kind`s, so they reuse the pending store, the confirm panel, `runPlan` and the `web edit` audit line from part 1 unchanged.

**Tech Stack:** Go 1.27 standard library, htmx + its SSE extension (already embedded), html/template.

**Spec:** `docs/superpowers/specs/2026-12-04-web-console-project-3-design.md` (§2 goals for part 2, §6 server pages, §7 security, §8 testing). Part 1's plan is `docs/superpowers/plans/2026-12-04-web-console-project-3-part-1.md`; its code is on master.

## Global Constraints

- Root module is standard library only; no new dependencies anywhere except the existing e2e module's go-redis.
- Every exported and unexported top-level identifier and every file touched gets an idiomatic Go name and a doc comment, test functions included; each new file starts with a comment saying what it holds.
- No inline scripts or `onclick=` in templates (`TestConsole_Page` asserts this); behaviour lives in `static/*.js` or htmx attributes.
- Every POST goes through the existing CSRF check (form field `csrf` or header `X-CSRF-Token`).
- Commands are built as argument slices from form fields, never parsed from free text. `quoteLine` (explore_run.go) is used only to display them.
- Every action (SLOWLOG RESET, CLIENT KILL, CONFIG SET, CONFIG REWRITE) goes through Save → confirm panel → Confirm, using part 1's pending store (single use, bound to the browser session, 5 minutes, at most 32 per session).
- Actions audit through part 1's `auditEdit`. Its line reads `web edit` with user, ip, kind, cmds and keys=0, and never carries arguments or values.
- Monitor audits with `web monitor` and the attributes user, ip and action (`start`, `reveal`, `stop`), plus `reason` on stop. It never logs command arguments.
- The live pages (Slow log, Clients, Replication) refresh every 2 s over SSE. Monitor streams.
- Monitor rules:
  - off until Start;
  - stops after at most 5 minutes, when the page is closed, or when the session ends;
  - values hidden by default (`…`), and Show values writes an audit line;
  - at most 50 lines per second reach the browser, and extra lines are counted and shown as "N lines skipped";
  - a banner says MONITOR costs server throughput while it runs.
- The console's own polling and key-browser reads never appear in MONITOR. Edits, flushes, Pub/Sub publishes and Console-page commands do.
- No new configuration settings.
- Commits: author Md Mehedi Hasan (git config is already set). NO Co-Authored-By or "Generated with" trailers. Docs never mention interview preparation.
- Tests: `DISTCACHE_SKIP_REDIS=1 go test -race ./...` and `make test-e2e` stay green after every task.
- Shell is zsh: use `bash -c` for loops or word-splitting. Never use bare `git stash`.

## Review Focus

1. **A Monitor whose tab closes, crashes or loses its session** must stop and release its in-process MONITOR session (`Server.Monitors()` back to its earlier value). Task 7's tests cover each way it can end.
2. **Odd bytes in what the server reports**: non-UTF-8, quotes, newlines and `<script>` in slow-log arguments, client names and monitor arguments. All of it must render escaped, and none may break a page or an SSE frame. Tests are in Tasks 4, 5 and 7.
3. **CONFIG SET of a value the server rejects** (`maxmemory abc`), of a protected or read-only setting, and **CONFIG REWRITE without a config file**: each must show the server's message in the panel and change nothing. Task 6 covers these.
4. **Two tabs of one browser session starting Monitor**: the second is refused with a clear message. Two browser sessions each get their own stream. Task 7 covers this.
5. **Forged page parameters** on Clients and Config (`sort=../x`, `dir=sideways`, a 10 KB `q`, an unknown `page` on the stream) must fall back to defaults or answer 400, never 500. Tasks 4, 5 and 6 cover these.

## Decisions this plan makes (the spec left them to the builder or did not cover them)

- **Actions are edit Kinds.** `slowlog-reset`, `client-kill`, `config-set` and `config-rewrite` are keyless Kinds in `web/edit`, posted to `POST /server/action`. Confirm goes through the existing `POST /key/confirm`, so no second confirm mechanism exists.
- **One stream handler** serves the live pages: `GET /events/server?page=slowlog|clients|replication` plus the page's own query.
  - It opens one hidden in-process session per stream and sends `event: update` only when the rendered fragment changed.
  - Each browser session may hold at most 4 such streams.
- **Sorting and filtering happen on the server** (Clients `q`, `sort` and `dir`; Config `q`), so they survive each 2 s refresh. The stream URL carries the same query.
- **Monitor stream mechanics:**
  - Start is a POST that returns a single-use stream token, so a cross-site GET cannot start MONITOR.
  - One Monitor per browser session.
  - The filter (command name and key pattern) is set at Start; to change it, stop and start again.
  - Pause is client-side: the page stops appending and counts what it held back.
- **Monitor run limit:** Start takes `limit` in seconds, clamped to 1–300 with a default of 300. The page offers 1, 2 and 5 minutes, and tests pass a few seconds. This is how the load and e2e suites can watch it stop "at the time limit" without waiting 5 minutes. It is not a configuration setting.
- **Which console traffic is hidden from MONITOR:**
  - Hidden: the data session (key browser, keyspace, Explore), the dashboard sampler, Pub/Sub stream sessions, the server-page streams, `loadDocs`, and Explore's cleanup sessions.
  - Visible again around the work: `runPlan` (edits, flushes and server actions) and the Pub/Sub publish.
  - The Console page's session is never hidden.
- **The CLIENT subcommands MONITOR skips** are those Redis 8.4.8 was seen to skip on 2026-12-04: `LIST`, `KILL`, `NO-EVICT`, `PAUSE` and `UNPAUSE`. `ID`, `GETNAME`, `SETNAME`, `INFO`, `REPLY` and `SETINFO` stay visible.
- **How the throughput cost of an open Monitor is measured:** `distcache-bench` against one local `distcache-server`, run without and with one `distcache-cli MONITOR > /dev/null` attached, median of three runs. The guide gets the numbers as measured, with machine and date. The spec named `scripts/bench-compare.sh`, but that script compares builds, not one build with and without a monitor.
- **Clients memory column:** shows `tot-mem` exactly as CLIENT LIST reports it. DistCache reports 0 today, and the page shows 0 rather than inventing a figure.

---

### Task 1: Server: MONITOR redaction, admin CLIENT subcommands, hidden sessions, read helpers

**Files:**
- Modify: `src/internal/server/dispatch.go` (`feedMonitors`, ~577)
- Modify: `src/internal/server/exec.go` (`Session`, add methods; `CommandKeyCount` neighbour)
- Modify: `src/internal/server/client.go` (Client field)
- Test: `src/internal/server/monitor_test.go` (create)

**Interfaces:**
- Produces:
  - `func (ss *Session) SetMonitorHidden(hidden bool)`: while hidden, nothing the session runs is fed to MONITOR. The flag is safe to flip between calls.
  - `func (s *Server) KeyPositions(args []string) []int`: the indexes in args that are keys per the command table, or nil for an unknown command or wrong arity. It shares its arity logic with `CommandKeyCount`, which becomes `len(s.KeyPositions(args))`.
  - `func (s *Server) Monitors() int`: the number of MONITOR clients (`monitorN`).

- [ ] **Step 1: Write the failing tests** in `monitor_test.go`. Use a network MONITOR client on `testutil.StartServer`, and a second client issuing the commands. Read monitor lines with a 2 s deadline, and compare each line after stripping its `<unix.micro> [<db> <addr>] ` prefix.

```go
// TestMonitor_RedactsLikeRedis84 pins MONITOR's argument redaction to what
// Redis 8.4.8 printed on 2026-12-04 for the same commands.
func TestMonitor_RedactsLikeRedis84(t *testing.T) {
	cases := []struct{ send []string; want string }{
		{[]string{"AUTH", "secret"}, `"AUTH" "(redacted)"`},
		{[]string{"AUTH", "default", "secret"}, `"AUTH" "(redacted)" "(redacted)"`},
		{[]string{"HELLO", "3", "AUTH", "default", "secret"}, `"HELLO" "3" "AUTH" "(redacted)" "(redacted)"`},
		{[]string{"HELLO", "2"}, `"HELLO" "2"`},
		{[]string{"HELLO", "3", "SETNAME", "n1", "AUTH", "default", "secret"}, `"HELLO" "3" "SETNAME" "n1" "AUTH" "(redacted)" "(redacted)"`},
		{[]string{"hello", "3", "auth", "default", "secret"}, `"hello" "3" "auth" "(redacted)" "(redacted)"`},
	}
	// each command is followed by a "PING" sentinel; the line before the
	// sentinel's line must equal want exactly.
}

// TestMonitor_SkipsAdminClientSubcommands checks the CLIENT subcommands
// Redis 8.4.8 keeps out of MONITOR, and the ones it shows.
func TestMonitor_SkipsAdminClientSubcommands(t *testing.T) {
	hidden := [][]string{{"CLIENT", "LIST"}, {"CLIENT", "KILL", "ID", "99999"}, {"CLIENT", "NO-EVICT", "on"}, {"CLIENT", "PAUSE", "1"}, {"CLIENT", "UNPAUSE"}}
	shown := []string{`"CLIENT" "ID"`, `"CLIENT" "GETNAME"`, `"CLIENT" "SETNAME" "x"`, `"CLIENT" "INFO"`}
	// send hidden then shown, then PING; the collected lines must be exactly
	// shown followed by `"PING"`.
}

// TestMonitor_HiddenSessionNotFed: a session with SetMonitorHidden(true)
// runs SET a 1, including inside MULTI/EXEC; MONITOR sees neither. After
// SetMonitorHidden(false), SET b 2 appears.
func TestMonitor_HiddenSessionNotFed(t *testing.T) {}

// TestMonitor_DifferentialRedis runs the redaction and CLIENT cases against
// a real Redis when testutil.StartRedis provides one (skips otherwise; not
// parallel) and requires DistCache's stripped lines to equal Redis's.
func TestMonitor_DifferentialRedis(t *testing.T) {}

// TestKeyPositions covers SET k v -> [1], MSET a 1 b 2 -> [1 3], GET (wrong
// arity) -> nil, NOPE x -> nil, and that CommandKeyCount agrees.
func TestKeyPositions(t *testing.T) {}

// TestMonitors counts 0, then 1 after MONITOR on a session, then 0 after
// that session's Close.
func TestMonitors(t *testing.T) {}
```

- [ ] **Step 2: Run them and see them fail.** Run `DISTCACHE_SKIP_REDIS=1 go test ./src/internal/server -run 'TestMonitor|TestKeyPositions' -v`. Expected: FAIL. AUTH is shown with its password, CLIENT LIST appears, and the methods are undefined.

- [ ] **Step 3: Implement.**
  - `feedMonitors` copies `args` before feeding:
    - **AUTH:** every argument after the name becomes `(redacted)`.
    - **HELLO:** the two arguments after the first `AUTH` token (any case) become `(redacted)`.
  - The original argv the command runs with is never modified.
  - Skip feeding when the client's hidden flag is set: an `atomic.Bool` on `Client`, set through `Session.SetMonitorHidden`.
  - Skip `CLIENT` when its subcommand (any case) is one of `list`, `kill`, `no-evict`, `pause`, `unpause`.
  - `KeyPositions` uses `cmd.KeyPositions` with the arity check `CommandKeyCount` has today.

- [ ] **Step 4: Run the tests and see them pass**, the same command as Step 2 and then the whole package with `-race`. If `REDIS_SERVER_ADDR` is available, also run the differential test with it.

- [ ] **Step 5: Commit**: `fix(server): MONITOR redacts AUTH like Redis 8.4 and skips admin CLIENT subcommands`, and the helpers in the same commit.

---

### Task 2: Console: its own traffic stays out of MONITOR

**Files:**
- Modify: `src/internal/web/auth.go` (`newServerSession`, ~415; session creation ~385)
- Modify: `src/internal/web/dashboard.go` (~156), `pubsub.go` (stream session ~323, `handlePublish`), `console.go` (`loadDocs` ~493), `edit_run.go` (`runPlan`)
- Test: `src/internal/web/monitor_hidden_test.go` (create)

**Interfaces:**
- Consumes: `Session.SetMonitorHidden` (Task 1).
- Produces:
  - `func (c *Console) newServerSession(hidden bool) *server.Session`: the data session passes true and the console (Console page) session passes false.
  - `func (c *Console) newHiddenSession() *server.Session`: a plain `NewSession` already hidden, for samplers, streams and short-lived reads.
  - `func showInMonitor(d *server.Session, fn func() error) error`: unhides d for the duration of fn.
  - `session.ip string`: the browser's IP, recorded where the session is created (Task 5 lists it).

- [ ] **Step 1: Write the failing test.**
  - **`TestMonitorHidden_ConsoleTraffic`:**
    1. Build a `consoleEnv`. Open a MONITOR on `e.srv.NewSession()` and set the key `k` to a hash.
    2. Do these, in order:
       - GET `/key?k=…&db=0`, the key page;
       - GET `/keyspace`;
       - one dashboard sample: call the sampler's read once, or GET `/` and use the existing test hook for one tick;
       - POST `/console/exec` with `line=SET typed 1`;
       - a hash-set edit Save + Confirm on `k`;
       - POST `/pubsub/publish` (`channel=c`, `message=m`).
    3. Then drain the monitor lines.
    4. Assertions:
       - there is a `"SET" "typed" "1"` line;
       - there are `"MULTI"`, `"HSET" "k"`, `"EXEC"` lines;
       - there is a `"PUBLISH" "c" "m"` line;
       - no line contains `"TYPE"`, `"SCAN"`, `"INFO"`, `"HGETALL"`, `"HSCAN"` or `"COMMAND"`;
       - no `"SELECT"` line comes from the data session. An edit's own SELECT runs outside `showInMonitor`.
  - **`TestSession_RecordsIP`:** a login from `203.0.113.7` through a trusted proxy header, or from the httptest remote address, gives a session whose `ip` is that address.

- [ ] **Step 2:** Run `go test ./src/internal/web -run 'TestMonitorHidden|TestSession_RecordsIP' -v`. Expected: FAIL, because the key page's reads show up.

- [ ] **Step 3: Implement** using the Interfaces above. Every `c.srv.NewSession()` in the web package except the Console page's session goes through `newHiddenSession` or `newServerSession(true)`. `runPlan`'s guarded work and `handlePublish`'s PUBLISH run inside `showInMonitor`.

- [ ] **Step 4:** Re-run Step 2's command, then `DISTCACHE_SKIP_REDIS=1 go test -race ./src/internal/web`. Expected: PASS.

- [ ] **Step 5: Commit**: `feat(web): keep the console's own reads out of MONITOR`.

---

### Task 3: Server actions as confirmable edit kinds

**Files:**
- Modify: `src/internal/web/edit/edit.go` (Kinds, `keyless`), `src/internal/web/edit/kinds_server.go` (create: builders)
- Modify: `src/internal/web/edit_handlers.go` (`handleEditConfirm` keyless branch), `templates/edit.html` (`edit-confirm`: `Note`, no footer for server actions), `static/edit.js` (`isEditPath` adds `/server/`)
- Create: `src/internal/web/server_action.go` (`POST /server/action`)
- Test: `src/internal/web/edit/kinds_server_test.go`, `src/internal/web/server_action_test.go`

**Interfaces:**
- Produces:
  - **Kinds**, all keyless with `GuardNone`:
    - `KindSlowlogReset Kind = "slowlog-reset"`: no args → `[["SLOWLOG","RESET"]]`.
    - `KindClientKill Kind = "client-kill"`: arg `id`, which must be a canonical positive integer → `[["CLIENT","KILL","ID",id]]`.
    - `KindConfigSet Kind = "config-set"`: args `name` and `value`. `name` must match `^[a-z0-9-]{1,64}$`; `value` is any string, empty included → `[["CONFIG","SET",name,value]]`.
    - `KindConfigRewrite Kind = "config-rewrite"`: no args → `[["CONFIG","REWRITE"]]`.
  - `func serverPageFor(k edit.Kind) string`: `/server/slowlog`, `/server/clients` or `/server/config`, or "" for any other kind.
  - `POST /server/action` takes the form fields `kind` plus that kind's args. It answers with the `edit-confirm` panel:
    - the panel's targets are `#edit-panel`, the same as on the keyspace page;
    - Save pins the plan to the session's selected db, since these commands are not per-database;
    - the panel shows no "in db N".
  - `confirmView.Note string` is an extra line on the panel:
    - for `client-kill`: "The client's connection closes. Most client libraries reconnect.";
    - for `config-set`: "Now: <current value>", read with CONFIG GET at Save;
    - for `config-rewrite`: "Writes the running settings into the config file the server was started with.".

- [ ] **Step 1: Write the failing unit tests** (`kinds_server_test.go`):
  - `TestBuild_ServerKinds`: a table of the four kinds, checking the exact `Commands` listed above, `Key == ""`, `Guard.Mode == GuardNone`.
  - `TestBuild_ServerKindsRefuse`: each of these must return `ErrInvalid`:
    - client-kill with `id` `""`, `"0"`, `"-3"`, `"07"`, `"1 2"` or `"x"`;
    - config-set with `name` `""`, `"Max Memory"`, `"maxmemory\n"` or a 65-character name.

- [ ] **Step 2:** Run `go test ./src/internal/web/edit -run TestBuild_Server -v`. Expected: FAIL (undefined kinds).

- [ ] **Step 3: Implement the builders.** Then write the failing integration tests (`server_action_test.go`):
  - `TestServerAction_SlowlogResetFlow`: set `slowlog-log-slower-than 0`, then run a command so `SLOWLOG LEN > 0`. POST `/server/action` `kind=slowlog-reset` returns 200 with `SLOWLOG RESET` and a Confirm form. Confirm then gives:
    - `HX-Redirect: /server/slowlog`;
    - `SLOWLOG LEN` of 0;
    - an audit line containing `kind=slowlog-reset` and `cmds=SLOWLOG`.
  - `TestServerAction_ConfigSetShowsCurrent`: Save `config-set` `name=maxmemory-policy` `value=allkeys-lru`. The panel contains `Now: noeviction` and `CONFIG SET maxmemory-policy allkeys-lru`. After Confirm, `CONFIG GET maxmemory-policy` is `allkeys-lru`.
  - `TestServerAction_ServerErrorShown`: Confirm `config-set maxmemory abc` answers 422, and the panel holds the server's error text. `maxmemory` is unchanged.
  - `TestServerAction_CSRFAndBadKind`: no CSRF gives 403. `kind=delete` answers 400, because only the four server kinds are accepted here. A bad `id` gives 400 with a message fragment.
  - `TestEditJS_SwapsServerPaths`: a static check that `isEditPath` in `static/edit.js` matches `/server/`.

- [ ] **Step 4: Implement** the handler, the Confirm branch (keyless non-flush → `HX-Redirect` to `serverPageFor`, body "Done."), the template note and edit.js. Run `go test ./src/internal/web ./src/internal/web/edit -race`. Expected: PASS.

- [ ] **Step 5: Commit**: `feat(web): server actions go through the edit confirm step`.

---

### Task 4: Server section, live stream, Slow log page

**Files:**
- Create: `src/internal/web/srvview/srvview.go` (package doc, `SlowEntry`, `ParseSlowlog`), `srvview_test.go`
- Create: `src/internal/web/server_pages.go` (section routes, tabs, the stream handler), `src/internal/web/server_slowlog.go`, `templates/server.html`
- Modify: `server.go` (routes, `page.Server`, `Console.serverEvery`), `templates/layout.html` (nav "Server", Active `server`), `static/app.css`, `Makefile` (`UNIT_PKGS` gains `./src/internal/web/srvview/...` and `./src/internal/web/monitor/...`)
- Test: `src/internal/web/server_pages_test.go`

**Interfaces:**
- Produces:
  - `srvview.SlowEntry{ID, Unix, Micros int64; Args []string; Addr, Name string}` and `func ParseSlowlog(v resp.Value) []SlowEntry`, which skips malformed entries.
  - Routes:
    - `GET /server` → 303 to `/server/slowlog`;
    - `GET /server/slowlog`;
    - `GET /events/server?page=…`.
  - `serverView` (page field `Server`) has `Tab string` plus one pointer per page view. `Tab` is one of `slowlog`, `clients`, `config`, `replication` or `monitor`.
  - The stream handler `handleServerStream`:
    - `page` must be in {slowlog, clients, replication}; anything else answers 400;
    - at most `maxServerStreams = 4` per browser session (counted in `session.serverStreams atomic.Int32`); the next one answers 429;
    - it uses one `newHiddenSession()` per stream, closed on exit;
    - it ticks every `c.serverEvery`, default `2*time.Second`, and tests shorten it;
    - it sends the existing keepalive;
    - each tick renders the template `server-<page>-body` with that page's view, read through the stream's session, and sends `event: update` only when the bytes differ from the last ones sent;
    - it ends on request cancel, `c.done`, `!c.sessionLive(s)` or a failed write.
  - `func (c *Console) serverBody(page string, q url.Values, d *server.Session) (string, error)` renders a page body. Both the page handlers and the stream use it.
  - Slow log view:
    - `SLOWLOG GET 128`, newest first;
    - time as `2006-01-02 15:04:05` local;
    - duration through a `durationText(micros int64) string` helper: under 1 ms → `850 µs`, under 1 s → `12.3 ms`, otherwise `1.24 s`;
    - the command as `quoteLine(args)`;
    - the client address and name;
    - a header with `slowlog-log-slower-than` and `slowlog-max-len` (CONFIG GET), each linking to `/server/config?q=slowlog`;
    - a Reset button (`hx-post="/server/action"`, `kind=slowlog-reset`, `hx-target="#edit-panel"`).

- [ ] **Step 1: Write the failing tests.**
  - `srvview_test.go`:
    - `TestParseSlowlog` uses a hand-built `resp.Value` with two entries. One has a non-UTF-8 argument and an empty client name. A third, malformed entry with 4 elements is skipped.
    - Fields must match exactly.
  - `server_pages_test.go`:
    - **`TestServer_RedirectsToSlowlog`:** GET `/server` → 303 `Location: /server/slowlog`.
    - **`TestServer_SlowlogShowsEntries`:**
      1. With `slowlog-log-slower-than 0`, run `SET "<script>x" "\xff"` on a session.
      2. The page contains the escaped `&lt;script&gt;x`, never `<script>x`.
      3. The page shows the threshold `0` with a link to `/server/config?q=slowlog`.
      4. It has `Reset`, and the nav marks Server current.
    - **`TestServer_StreamUpdatesOnChange`:**
      1. Set `serverEvery = 20ms`, open `/events/server?page=slowlog` with a cancellable context, and read one `event: update`.
      2. Add a slow-log entry and read another `event: update` containing it.
      3. With no change for 5 ticks, nothing but keepalives arrives.
    - **`TestServer_StreamLimits`:** `page=nope` → 400; the 5th concurrent stream on one session → 429.
    - **`TestServer_StreamHiddenFromMonitor`:** with a MONITOR session open, a replication stream's ticks produce no `"INFO"` line.
    - **`TestDurationText`:** 850 → `850 µs`, 12345 → `12.3 ms`, 1240000 → `1.24 s`.

- [ ] **Step 2:** Run `go test ./src/internal/web/srvview ./src/internal/web -run 'TestParseSlowlog|TestServer_|TestDurationText' -v`. Expected: FAIL.

- [ ] **Step 3: Implement** using the Interfaces above.
  - The tabs are links inside a `nav aria-label="Server pages"` with `aria-current` on the active tab.
  - The page wraps the body in an element with `hx-ext="sse"`, `sse-connect="/events/server?page=slowlog"` and `sse-swap="update"`.
  - The page includes `<div id="edit-panel" aria-live="polite"></div>` and loads `static/edit.js`.

- [ ] **Step 4:** Re-run Step 2's command, then `go test -race ./src/internal/web/...`. Expected: PASS.

- [ ] **Step 5: Commit**: `feat(web): Server section with a live slow log`.

---

### Task 5: Clients page

**Files:**
- Modify: `src/internal/web/srvview/srvview.go` (clients)
- Create: `src/internal/web/server_clients.go`; add `server-clients` templates to `templates/server.html`
- Test: `srvview_test.go`, `src/internal/web/server_clients_test.go`

**Interfaces:**
- Produces:
  - `srvview.Client{ID int64; Addr, Name string; DB int; Age, Idle int64; Cmd, Flags string; Mem int64}`.
  - `func ParseClientList(s string) []Client`: one client per line; unknown fields are ignored and missing numbers are 0.
  - `func FilterClients(cs []Client, q string) []Client`: a case-insensitive substring match over id, addr, name, cmd and flags.
  - `func SortClients(cs []Client, by string, desc bool)`: `by` is one of `id`, `addr`, `name`, `db`, `age`, `idle`, `cmd`, `flags`, `mem`; anything else sorts by `id`. The sort is stable.
  - Page `GET /server/clients?q=&sort=&dir=`:
    - `q` is cut to 200 bytes;
    - `dir` is `asc` or `desc`, anything else meaning `asc`;
    - column headers link to the same page with that sort;
    - the filter box uses `hx-get` with `hx-trigger="input changed delay:300ms"` and replaces the page body and its stream URL;
    - each network row has a Kill button (`kind=client-kill`, `id=<id>`);
    - below the table is **Console sessions**, a table of user, ip, age and idle built from `c.sessions` under `authMu`.
  - The stream `page=clients` passes `q`, `sort` and `dir` through.

- [ ] **Step 1: Write the failing tests.**
  - **`TestParseClientList`:** two real lines copied from DistCache's `clientListLine` format (client.go ~414), one with `name=` empty and `flags=b`.
  - **`TestFilterSortClients`:** filtering on `blpop` keeps one; sort by `idle` desc; the unknown sort `../x` falls back to `id` asc.
  - **`server_clients_test.go`:** these use a Console built over `testutil.StartServerOpts` so network clients exist. Add that helper in the test file; if the server's `*config.Config` is not reachable from the returned server, extend `testutil.Options` to hand it back.
    - **`TestServer_ClientsShowsNetworkClients`:**
      1. Connect two raw RESP clients; one runs `CLIENT SETNAME app<b>` and the other `BLPOP q 0` in a goroutine.
      2. The page lists both, the name escaped as `app&lt;b&gt;`.
      3. The blocked row shows `blpop` and flag `b`.
      4. **Console sessions** lists `default`-user rows with the test's IP.
    - **`TestServer_ClientKillFlow`:** Save `client-kill` for the blocked client's id; Confirm leads to `HX-Redirect: /server/clients`. The BLPOP goroutine returns an error (connection closed) within 2 s, and the audit line has `kind=client-kill`.
    - **`TestServer_ClientKillGone`:** Confirm for an id that has since disconnected gives 422 with the server's `No such client` text.
    - **`TestServer_ClientsForgedParams`:**
      - `sort=../x&dir=sideways&q=<10 KB>` answers 200;
      - the `q` echoed into the stream URL is at most 200 bytes.

- [ ] **Step 2:** Run `go test ./src/internal/web/srvview ./src/internal/web -run 'TestParseClientList|TestFilterSortClients|TestServer_Client' -v`. Expected: FAIL.

- [ ] **Step 3: Implement** using the Interfaces above.

- [ ] **Step 4:** Re-run Step 2's command, then `go test -race ./src/internal/web/...`. Expected: PASS.

- [ ] **Step 5: Commit**: `feat(web): live Clients page with CLIENT KILL`.

---

### Task 6: Config and Replication pages

**Files:**
- Modify: `src/internal/config/config.go` (`Mutable`, `Protected`)
- Modify: `src/internal/web/srvview/srvview.go` (config groups, replication)
- Create: `src/internal/web/server_config.go`, `src/internal/web/server_replication.go`; templates in `server.html`
- Test: `src/internal/config/config_test.go` (add), `srvview_test.go`, `src/internal/web/server_config_test.go`

**Interfaces:**
- Produces:
  - `func (c *Config) Mutable(name string) bool` and `func (c *Config) Protected(name string) bool`: both false for an unknown name.
  - `srvview.ConfigRow{Name, Value string; ReadOnly bool; Why string}` and `srvview.ConfigGroup{Prefix string; Rows []ConfigRow}`.
  - `func GroupConfig(pairs [][2]string, q string, mutable, protected func(string) bool) []ConfigGroup`:
    - the prefix is the text before the first `-`, or the whole name;
    - groups and rows are sorted by name;
    - `q` filters by case-insensitive substring of name or value;
    - `Why` is "set at startup only" for immutable settings, and "protected: CONFIG SET from the console is refused unless enable-protected-configs is yes" for protected ones.
  - Page `GET /server/config?q=`:
    - a search box (same `hx-get` pattern as Clients) and the groups;
    - each editable row has an inline form (value input; Save → `POST /server/action` with `kind=config-set`, `name` and `value`);
    - read-only rows show the value and `Why`;
    - at the top, a "Save to the config file" button (`kind=config-rewrite`).
    - The page is not live.
  - `srvview.Replication{Role, MasterHost, MasterPort, LinkStatus string; Offset int64; Replicas []Replica; Backlog Backlog}`, with `Replica{Name, IP string; Port int; State string; Offset, Lag int64}` and `Backlog{Active bool; Size, FirstByte, HistLen int64}`.
  - `func ParseReplication(info string) Replication`. It reads the `role`, `master_host`, `master_port`, `master_link_status`, `master_repl_offset`, `slaveN:ip=…,port=…,state=…,offset=…,lag=…` and `repl_backlog_*` lines.
  - Page `GET /server/replication`: live through `page=replication`.
    - Master: a replicas table with offset and lag.
    - Replica: master host:port and link status.
    - Both: the backlog numbers.
    - No actions.

- [ ] **Step 1: Write the failing tests.**
  - **`TestConfig_MutableProtected`:** `maxmemory` is mutable; `daemonize` (or whichever registered param is immutable, picked from the param table) is not; `dir` is protected; `nope` is false for both.
  - **`TestGroupConfig`:** `slowlog-log-slower-than` and `slowlog-max-len` are grouped under `slowlog`; `q=slower` keeps one row; the immutable and protected rows get their `Why`.
  - **`TestParseReplication`:** a master block with two replicas (copied from DistCache's own `INFO replication` output format, replication.go ~852-870) and a replica block.
  - **`server_config_test.go`:**
    - **`TestServer_ConfigPage`:** `?q=slowlog` shows both slowlog rows with Save forms; `dir` shows read-only with its `Why`.
    - **`TestServer_ConfigSetRejected`:** Confirm `config-set maxmemory abc` gives 422 with the server's text, and `CONFIG GET maxmemory` is unchanged.
    - **`TestServer_ConfigSetProtectedRefused`:** Confirm `config-set dir /tmp` gives 422 with "can't set protected config", and `dir` is unchanged.
    - **`TestServer_ConfigRewriteNoFile`:** Confirm `config-rewrite` on a server started without a config file gives 422 with the server's "no config file" text.
    - **`TestServer_ConfigRewriteWrites`:** with `cfg.LoadFile` of a temp file, Confirm `config-set maxmemory-policy allkeys-lru` then `config-rewrite`; the file now contains `maxmemory-policy allkeys-lru`. Both audit lines are present.
    - **`TestServer_ReplicationPage`:** a standalone server shows `master` and `connected replicas: 0`.

- [ ] **Step 2:** Run `go test ./src/internal/config ./src/internal/web/srvview ./src/internal/web -run 'TestConfig_MutableProtected|TestGroupConfig|TestParseReplication|TestServer_Config|TestServer_Replication' -v`. Expected: FAIL.

- [ ] **Step 3: Implement** using the Interfaces above.

- [ ] **Step 4:** Re-run Step 2's command, then `go test -race ./src/internal/...`. Expected: PASS.

- [ ] **Step 5: Commit**: `feat(web): Config page with CONFIG SET and REWRITE, live Replication page`.

---

### Task 7: Monitor page

**Files:**
- Create: `src/internal/web/monitor/monitor.go` (package doc, `Line`, `ParseLine`, `Mask`, `Limiter`, `Filter`), `monitor_test.go`
- Create: `src/internal/web/server_monitor.go`, `static/monitor.js`; templates in `server.html`
- Modify: `server.go` (routes, `Console.monitorLimit` default `5*time.Minute`), `auth.go` (session field `monitor *monitorRun`)
- Test: `src/internal/web/server_monitor_test.go`

**Interfaces:**
- Consumes: `Server.KeyPositions`, `Server.Monitors` (Task 1), `newHiddenSession` (Task 2).
- Produces, in package `monitor`:
  - `Line{Time string; DB int; Addr string; Args []string}`.
  - `func ParseLine(s string) (Line, error)`: the exact inverse of `quoteMonitor` (dispatch.go ~622), handling `\\ \" \n \r \t \a \b \xHH`. `Addr` is `lua` for script lines.
  - `func Mask(args []string, keyPos []int) []string`: keeps `args[0]` and the key arguments, and puts `…` (U+2026) everywhere else.
  - `Filter{Cmd, KeyPattern string}` with `func (f Filter) Match(args []string, keyPos []int) bool`:
    - `Cmd` is a case-insensitive exact command name;
    - `KeyPattern` is a glob through `ds.Match` that matches when any key argument matches;
    - empty fields match everything.
  - `type Limiter`, `func NewLimiter(perSecond int) *Limiter`, `func (l *Limiter) Allow(now time.Time) bool` (a fixed one-second window), and `func (l *Limiter) Skipped() int64` (cumulative).
- Produces, in package `web`:
  - **`POST /server/monitor/start`** takes the form fields `cmd`, `key` and `limit` (seconds; clamped to 1–300; default 300).
    - If the session already has a running Monitor, it answers 409 with "Monitor is already running in another tab. Stop it there first.".
    - Otherwise it stores a `monitorRun` holding the token, the filter, the limit and `reveal atomic.Bool`.
    - It writes the audit line `web monitor` with `action=start`.
    - It returns the stream fragment: banner, Pause, Stop and Show values buttons, and an element with `sse-connect="/events/monitor?t=<token>"`.
  - **`GET /events/monitor?t=`:**
    - The token must match the session's run and be unused; otherwise it answers 404.
    - It opens `newHiddenSession()`, runs `MONITOR` on it, and pumps `ReadPush` the way `pumpPubSub` does.
    - Each line is parsed with `ParseLine`, filtered with the `Filter` and capped with `NewLimiter(50)`.
    - It sends `event: line` (template `server-monitor-line`), masked unless `reveal` is set.
    - Once a second it sends `event: skipped` with "N lines skipped" when N > 0.
    - It stops on request cancel, `c.done`, `!sessionLive`, the run limit or `ErrSessionOverflow`.
    - On stop it sends `event: stopped` with the reason (`time limit reached`, `session ended`, `too far behind`) where the connection still allows it. It also closes the session, clears `session.monitor` and audits `action=stop reason=<…>`.
  - **`POST /server/monitor/reveal`** takes the form field `t`: it sets `reveal` and audits `action=reveal`. With no running Monitor it answers 404.
  - **`static/monitor.js`:** Pause and Resume hold back appended rows and show "paused, N held". Stop closes the EventSource, and the server sees the request end. It keeps at most 500 rows on screen.

- [ ] **Step 1: Write the failing unit tests** (`monitor_test.go`):
  - **`TestParseLine`** round-trips. Build lines with the server's own format: `1733300000.123456 [0 127.0.0.1:5000] "SET" "a\"b" "\xff\n"`, plus a `[3 lua]` line and an argument containing `\\`. Malformed input (unterminated quote, missing `]`) returns an error.
  - **`TestMask`:**
    - `SET k v` with keys `[1]` gives `SET k …`;
    - `MSET a 1 b 2` with `[1 3]` gives `MSET a … b …`;
    - `PING` gives `PING`.
  - **`TestFilter`:** `Cmd: "set"` matches `SET`; `KeyPattern: "user:*"` matches `MSET x 1 user:1 2` with keys `[1 3]` and not `GET other`.
  - **`TestLimiter`:** in one second, 50 are allowed, 51–80 are refused, and `Skipped()` is 30. A tick past the second allows 50 again, and `Skipped()` is still 30.

- [ ] **Step 2:** Run `go test ./src/internal/web/monitor -v`. Expected: FAIL.

- [ ] **Step 3: Implement the `monitor` package.** Then write the failing integration tests (`server_monitor_test.go`):
  - **`TestMonitor_StartStreamMasked`:** Start → token. Open the stream and, from a network client, run `SET secret:1 hunter2`. An `event: line` arrives containing `SET`, `secret:1` and `…`, and not `hunter2`. The audit has `web monitor` with `action=start`.
  - **`TestMonitor_RevealShowsValues`:** after reveal, the next `SET` line shows its value. The audit has `action=reveal`, and the line never includes `hunter2`.
  - **`TestMonitor_StopsAtLimit`:** with `limit=1`, an `event: stopped` with `time limit reached` arrives within 3 s, `Server.Monitors()` returns to 0, and the audit has `action=stop reason=time limit reached`.
  - **`TestMonitor_StopsWhenRequestEnds`:** cancelling the SSE request context brings `Monitors()` back to 0 within 1 s.
  - **`TestMonitor_StopsWhenSessionEnds`:** logging out (or `closeSession`) ends the stream within one keepalive and brings `Monitors()` back to 0.
  - **`TestMonitor_OnePerSession`:** a second Start while one runs answers 409 with the message above. A different browser session can start its own, and `Monitors()` is 2.
  - **`TestMonitor_RateCap`:** with the stream open and 500 `INCR c` commands from a network client sent within 1 s, at most 50 `event: line` frames arrive in that second, and an `event: skipped` arrives with a positive count.
  - **`TestMonitor_TokenSingleUse`:** reusing a token for a second `/events/monitor` gives 404, as does a GET with no Start.
  - **`TestMonitor_ConsoleTrafficAbsent`:** while the stream is open, loading `/keys` and `/server/clients` produces no `event: line`.
  - **`TestMonitor_OddBytes`:** `SET "<b>" "\x00"` with reveal renders `&lt;b&gt;` and `\x00` escaped, and the frame has no raw newline inside the data line.

- [ ] **Step 4: Implement the handlers and JS.**
  - The page (`GET /server/monitor`) shows these when idle:
    - the banner "MONITOR costs server throughput while it runs.";
    - the Start form with Command filter, Key pattern and Run for (1, 2 or 5 minutes);
    - the current `Server.Monitors()` count.
  - Run `go test -race ./src/internal/web/...`. Expected: PASS.

- [ ] **Step 5: Commit**: `feat(web): Monitor page with masked values, rate cap and time limit`.

---

### Task 8: Dashboard links, docs, screenshots and the measured Monitor cost

**Files:**
- Modify: `templates/tiles.html` (the clients tile links `/server/clients`; the role tile links `/server/replication`)
- Modify: `docs/guides/02-web-console.md` (new "Server pages" section after "Editing keys"), `docs/testing.md` (new unit packages), `CLAUDE.md` (Unit list gains `web/srvview`, `web/monitor`; the web summary mentions the Server section)
- Modify: `scripts/screenshots.sh`, `src/cmd/democapture/main.go` (steps for the server pages); create `docs/assets/screenshots/server-slowlog.png`, `server-clients.png`, `server-monitor.png`
- Test: `src/internal/web/dashboard_test.go` (add)

- [ ] **Step 1: Write the failing test.** `TestDashboard_TilesLinkServerPages`: the tiles fragment contains `href="/server/clients"` and `href="/server/replication"`.

- [ ] **Step 2:** Run it and see it fail. Implement the links, then run it and see it pass.

- [ ] **Step 3: Write the guide's "Server pages" section.** Cover:
  - what each page shows and how often it refreshes;
  - each action and its confirm step;
  - Monitor's hidden values, Show values (audited), the 50-lines-per-second cap, the run limit, one Monitor per browser session, and that the console's own reads are left out;
  - that MONITOR redacts AUTH and HELLO passwords as Redis does.

  Measure the Monitor cost as decided above:
  1. Build with `make build`, then start `./bin/distcache-server --port 6390 --web-port 0 --dir <tmp>`.
  2. Run `./bin/distcache-bench` with its default GET/SET load three times without a monitor, and three times with `./bin/distcache-cli -p 6390 MONITOR > /dev/null` running.
  3. Write both medians, the drop in percent, the machine (`sysctl -n machdep.cpu.brand_string` or `/proc/cpuinfo`) and the date into the guide, exactly as measured.

- [ ] **Step 4: Screenshots.** Extend `democapture` and `screenshots.sh` with the three server pages, using the same data seeding the existing shots use. Regenerate them, check each PNG by viewing it, and clean `.playwright-mcp/` if used.

- [ ] **Step 5: Commit**: `docs: Server pages guide, screenshots and measured Monitor cost`, with the tiles change in the same commit.

---

### Task 9: Functional, end-to-end, load and smoke

**Files:**
- Create: `src/test/functional/console_server_test.go`, `src/test/e2e/web_server_test.go`, `src/test/load/console_server_test.go`
- Modify: `src/test/smoke/smoke_test.go`, `docs/testing.md` (scenarios list)

**Interfaces:**
- Consumes: the routes above. Reuse the part 1 helpers in each suite (`editBrowser` in e2e, `loadConsole` in load, `browser` in smoke, the functional console helpers). Add `startMonitor(cmd, key string, limit int) (token string)` and `readSSE(path string, until func(event, data string) bool, timeout time.Duration)` beside them where missing.

- [ ] **Step 1: Write the tests.**
  - **Functional `TestConsoleServer_OnCallFindsSlowCommand`.** The app is a RESP client; the on-call person is the console over HTTP.
    1. Set `slowlog-log-slower-than 0` through the Config page action (Save + Confirm).
    2. The app runs `SORT` on a 10,000-element list, and a second app client blocks on `BLPOP jobs 0`.
    3. The Slow log page shows `SORT` with the app's address.
    4. The Clients page shows the blocked client with `blpop`.
    5. CLIENT KILL through Save + Confirm makes the BLPOP client get an error.
    6. A Monitor started with `limit=5` shows the app's `SET user:1 …` with the value masked as `…`.
  - **E2E `TestWebServer_MonitorShowsGoRedis`:** the built binary with a password, the console over its self-signed TLS (`web-bind 0.0.0.0`). Log in, Start Monitor, and have go-redis run `Set(ctx, "e2e:mon", "v", 0)`. The stream shows `SET e2e:mon …`, and the stream ends with `time limit reached` for `limit=2`.
  - **E2E `TestWebServer_ClientKillReconnects`:**
    1. A go-redis client names itself `e2e-app` and runs `PING`.
    2. Find its id on the Clients page and kill it through Save + Confirm.
    3. The next go-redis `PING` succeeds, because go-redis reconnected, and `CLIENT LIST` shows a new id for `e2e-app` once it sets its name again.
  - **E2E `TestWebServer_ReplicationBothSides`:** a master and a replica process. Each one's Replication page names the other: the master's page shows the replica's port with `online`, and the replica's page shows `master_link_status` up.
  - **Load `TestLoad_MonitorUnderLoad`:**
    1. Run `LOAD_CLIENTS` clients of SET/GET for `LOAD_DURATION` while a Monitor with `limit` = duration + 2 s is open.
    2. Every whole second carries at most 50 `event: line` frames.
    3. `used_memory_rss` from `INFO memory` grows by less than 64 MiB from start to end.
    4. The stream ends with `time limit reached`.
    5. Afterwards, a new Start on the same browser session succeeds. That proves the run was cleared, since the load suite runs against a separate process and cannot call `Server.Monitors()`.
    6. There are no client errors.
  - **Load `TestLoad_ClientsPageWith1000Connections`:** open 1,000 idle RESP connections. GET `/server/clients` 50 times; the p99 is within `LOAD_P99_MAX` and every response lists at least 1,000 rows. One `page=clients` stream delivers an `update` within 5 s.
  - **Smoke:** add the subtests `server-pages`, where each of `/server/slowlog`, `/server/clients`, `/server/config`, `/server/replication` and `/server/monitor` answers 200, and `monitor`. The `monitor` subtest Starts with `limit=1`, receives the stream's first bytes, then sees `event: stopped` within 3 s. The suite stays under 30 s.

- [ ] **Step 2: Run each suite.**
  - `make test-functional`, `make test-e2e`, `make test-smoke` and `make test-load LOAD_DURATION=5s`.
  - Expected: PASS. In the load run, report the measured p99 and the peak lines per second exactly as printed.

- [ ] **Step 3: Run the full gate.** Run `go vet ./...` (root and e2e module), `gofmt -l src` (empty), `DISTCACHE_SKIP_REDIS=1 go test -race -count=1 ./...` and `make test-e2e`. Expected: all clean.

- [ ] **Step 4: Commit**: `test: server pages in functional, e2e, load and smoke suites`.
