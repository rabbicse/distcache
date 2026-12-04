# Web console project 3, part 1: editing keys — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A developer can create, edit, re-TTL, rename and delete keys from the web console, every change previewed, confirmed, guarded against a teammate's concurrent write, and audited.

**Architecture:** A new pure package `src/internal/web/edit` turns a form (`edit.Change`) into a `edit.Plan`: the exact commands plus a guard that re-reads what the user edited. The web package stores each plan server-side in the browser session under a single-use id (5-minute expiry), renders a confirm panel, and on Confirm runs `WATCH key` → guard read → compare → `MULTI` → commands → `EXEC` on the session's data session, pinned to the database the plan was made in. htmx forms on the key page post to two endpoints: `/key/edit` (Save → confirm panel) and `/key/confirm` (run).

**Tech Stack:** Go 1.27, standard library only, `html/template`, htmx (already embedded), the existing `server.Session` API.

**Spec:** [docs/superpowers/specs/2026-12-04-web-console-project-3-design.md](../specs/2026-12-04-web-console-project-3-design.md) — this plan covers §4 part 1, §5, §7 and the part-1 share of §8. Part 2 (server pages, §6) gets its own plan.

## Global Constraints

- Root module is **standard library only**; no new dependencies anywhere except the existing e2e module's go-redis.
- Every exported and unexported top-level identifier and every file touched gets an idiomatic Go name and a doc comment; each new file starts with a comment saying what it holds.
- No inline scripts or `onclick=` in templates (existing test `TestConsole_Page` asserts this); behaviour lives in `static/*.js` or htmx attributes.
- Every POST goes through the existing CSRF check (`auth.go` ~582: form field `csrf` or header `X-CSRF-Token`).
- Commands are built as argument slices from form fields, **never parsed from free text**. `quoteLine` (explore_run.go) is used only to *display* them.
- Audit: one line per Confirm, message `web edit`, attributes `user`, `ip`, `kind`, `cmds` (comma-joined upper-case command names), `keys` (count); **never key names, values or arguments**.
- Confirm id: single use, bound to the browser session, expires after **5 minutes**; at most **32** pending plans per session (oldest evicted).
- Whole-value editor limits: **1,000 elements** and **64 KB** (65,536 bytes) total, checked when the editor opens and again on Confirm.
- String values are editable in place only up to `stringCap` (64 KB, keys.go:34); larger strings show "too large to edit here — use Open in console".
- Message for a failed guard, exactly: `changed since you opened it, reload`.
- FLUSHDB needs `db<N>` typed (e.g. `db3`); FLUSHALL needs `all` typed.
- Removing the last element of a collection deletes the key; the confirm panel says `This removes the last element, so the key will be deleted.`
- Commits: author Md Mehedi Hasan; **no `Co-Authored-By` or "Generated with" trailers**. Docs never mention interview preparation.
- Tests: `DISTCACHE_SKIP_REDIS=1 go test -race ./...` and `make test-e2e` stay green after every task.

## Review Focus

1. **Odd names and values** (spaces, quotes, newlines, `\x00`, non-UTF-8 bytes, empty string, a field literally named `--`) must round-trip byte for byte through form → plan → server. Pinned in Task 1 (`TestBuild_ArgsAreVerbatim`) and Task 3 (`TestEdit_OddBytesRoundTrip`).
2. **The key changed type or vanished** between load and Confirm (hash replaced by a string, key deleted). Expected: the guard read's error or nil counts as a conflict and shows the conflict message, never a raw `WRONGTYPE`. Pinned in Task 2 (`TestRunPlan_TypeChangedIsConflict`).
3. **Double Confirm** (double click, browser back and resubmit). Expected: the second is refused as expired, and the commands ran once. Pinned in Task 2 (`TestPending_SingleUse`) and Task 3 (`TestEdit_ConfirmTwiceRunsOnce`).
4. **Another tab switched database** between Save and Confirm. Expected: the plan runs in the database it was made in. Pinned in Task 2 (`TestRunPlan_PinnedToPlanDB`).
5. **The server refuses** (replica `READONLY`, `OOM`, `WRONGTYPE` inside `EXEC`). Expected: the panel shows the server's error, nothing partly applied, no conflict message. Pinned in Task 2 (`TestRunPlan_ServerErrorShown`) and Task 9 (replica e2e).

---

## File structure

| File | Responsibility |
|---|---|
| `src/internal/web/edit/edit.go` | `Kind`, `Change`, `Guard`, `Plan`, `Build` dispatch, shared validation |
| `src/internal/web/edit/kinds_simple.go` | string, hash, list, set kinds |
| `src/internal/web/edit/kinds_more.go` | zset, geo, stream, HLL, TTL, rename, delete, create, flush kinds |
| `src/internal/web/edit/whole.go` | whole-value text format: parse, render, limits, diff, `KindReplace` plan |
| `src/internal/web/edit/*_test.go` | unit tests (no server) |
| `src/internal/web/edit_pending.go` | per-session pending-plan store |
| `src/internal/web/edit_run.go` | `runPlan`: WATCH / guard / MULTI / EXEC on the data session, audit |
| `src/internal/web/edit_handlers.go` | `/key/edit`, `/key/confirm`, `/key/find`, `/key/whole`, `/keys/new`, `/keyspace/flush` |
| `src/internal/web/templates/edit.html` | confirm panel, row forms, key actions, new-key form, whole editor |
| `src/internal/web/static/edit.js` | toggling a row into its form, Cancel (no inline script) |
| `src/test/functional/console_edit_test.go` | functional stories |
| `src/test/e2e/web_edit_test.go` | e2e against the built binary |
| `src/test/load/console_edit_test.go` | load invariant: no lost updates |
| `src/test/smoke/smoke_test.go` | new smoke suite (`//go:build smoke`) |

---

### Task 1: `edit` package — types, guards, string/hash/list/set kinds

**Files:**
- Create: `src/internal/web/edit/edit.go`, `src/internal/web/edit/kinds_simple.go`, `src/internal/web/edit/edit_test.go`

**Interfaces:**
- Produces:
  ```go
  package edit
  type Kind string
  const (
      KindStringSet Kind = "string-set"           // args: value
      KindHashSet Kind = "hash-set"               // field, value
      KindHashAdd Kind = "hash-add"               // field, value
      KindHashRenameField Kind = "hash-rename-field" // field, newfield
      KindHashFieldTTL Kind = "hash-field-ttl"    // field, seconds ("" or "0" = persist)
      KindHashDel Kind = "hash-del"               // field
      KindListSet Kind = "list-set"               // index, value
      KindListPush Kind = "list-push"             // end ("head"|"tail"), value
      KindListDel Kind = "list-del"               // index
      KindSetAdd Kind = "set-add"                 // member
      KindSetRename Kind = "set-rename"           // member, newmember
      KindSetDel Kind = "set-del"                 // member
  )
  type GuardMode int
  const (
      GuardNone GuardMode = iota
      GuardSum      // sha256 hex of the Read reply's bytes must equal Sum
      GuardAbsent   // Read reply must be nil / 0 / empty
      GuardExists   // Read reply must be non-nil, non-zero, non-empty
      GuardTTLState // Read is PTTL; Sum is "persistent" (-1) or "expiring" (>=0)
      GuardType     // Read is TYPE; Sum is the expected type name
  )
  type Guard struct { Mode GuardMode; Read []string; Sum string }
  type Change struct {
      Kind  Kind
      Key   string
      Args  map[string]string // form fields named as in the Kind comments
      Old   string            // sha256 hex of the old element, from the form ("oldsum")
      Nonce string            // random, filled by the web layer (list-del marker)
  }
  type Plan struct {
      Kind     Kind
      Key      string
      Commands [][]string
      Guard    Guard
      RemovesElement bool // a remove that may empty the key
  }
  func Build(c Change) (Plan, error)
  func Sum(b []byte) string // lower-case sha256 hex
  var ErrInvalid = errors.New("edit: invalid change") // wrapped with the reason
  ```

- [ ] **Step 1: Write the failing tests** in `edit_test.go`, table-driven over every kind in this task:

```go
func TestBuild_Commands(t *testing.T) {
    old := Sum([]byte("old"))
    tests := []struct{ name string; c Change; cmds [][]string; g Guard }{
        {"string", Change{Kind: KindStringSet, Key: "k", Args: map[string]string{"value": "v"}, Old: old},
            [][]string{{"SET", "k", "v", "KEEPTTL"}}, Guard{GuardSum, []string{"GET", "k"}, old}},
        {"hash set", Change{Kind: KindHashSet, Key: "h", Args: map[string]string{"field": "f", "value": "v"}, Old: old},
            [][]string{{"HSET", "h", "f", "v"}}, Guard{GuardSum, []string{"HGET", "h", "f"}, old}},
        {"hash add", Change{Kind: KindHashAdd, Key: "h", Args: map[string]string{"field": "f", "value": "v"}},
            [][]string{{"HSET", "h", "f", "v"}}, Guard{GuardAbsent, []string{"HEXISTS", "h", "f"}, ""}},
        {"hash rename field", Change{Kind: KindHashRenameField, Key: "h", Args: map[string]string{"field": "f", "newfield": "g"}, Old: old},
            [][]string{{"HSET", "h", "g", "<value>"}, {"HDEL", "h", "f"}}, Guard{GuardSum, []string{"HGET", "h", "f"}, old}},
        {"hash field ttl", Change{Kind: KindHashFieldTTL, Key: "h", Args: map[string]string{"field": "f", "seconds": "60"}},
            [][]string{{"HEXPIRE", "h", "60", "FIELDS", "1", "f"}}, Guard{GuardExists, []string{"HEXISTS", "h", "f"}, ""}},
        {"hash field persist", Change{Kind: KindHashFieldTTL, Key: "h", Args: map[string]string{"field": "f", "seconds": "0"}},
            [][]string{{"HPERSIST", "h", "FIELDS", "1", "f"}}, Guard{GuardExists, []string{"HEXISTS", "h", "f"}, ""}},
        {"list set", Change{Kind: KindListSet, Key: "l", Args: map[string]string{"index": "3", "value": "v"}, Old: old},
            [][]string{{"LSET", "l", "3", "v"}}, Guard{GuardSum, []string{"LINDEX", "l", "3"}, old}},
        {"list push tail", Change{Kind: KindListPush, Key: "l", Args: map[string]string{"end": "tail", "value": "v"}},
            [][]string{{"RPUSH", "l", "v"}}, Guard{GuardType, []string{"TYPE", "l"}, "list"}},
        {"list del", Change{Kind: KindListDel, Key: "l", Args: map[string]string{"index": "3"}, Old: old, Nonce: "n1"},
            [][]string{{"LSET", "l", "3", "\x00distcache-web-deleted:n1"}, {"LREM", "l", "1", "\x00distcache-web-deleted:n1"}}, Guard{GuardSum, []string{"LINDEX", "l", "3"}, old}},
        {"set add", Change{Kind: KindSetAdd, Key: "s", Args: map[string]string{"member": "m"}},
            [][]string{{"SADD", "s", "m"}}, Guard{GuardAbsent, []string{"SISMEMBER", "s", "m"}, ""}},
        {"set rename", Change{Kind: KindSetRename, Key: "s", Args: map[string]string{"member": "m", "newmember": "n"}},
            [][]string{{"SREM", "s", "m"}, {"SADD", "s", "n"}}, Guard{GuardExists, []string{"SISMEMBER", "s", "m"}, ""}},
        {"set del", Change{Kind: KindSetDel, Key: "s", Args: map[string]string{"member": "m"}},
            [][]string{{"SREM", "s", "m"}}, Guard{GuardExists, []string{"SISMEMBER", "s", "m"}, ""}},
    }
    // for each: p, err := Build(tc.c); no error; p.Commands == tc.cmds; p.Guard == tc.g
}
```

`KindHashRenameField` cannot know the value; Build emits the placeholder `"<value>"` and the web layer (Task 2's `runPlan`) substitutes the `HGET` guard reply for it. Pin this with a doc comment on `Plan` and test the placeholder as above.

Also:
- `TestBuild_Refuses`: an empty key name, a missing required arg, `index` of `"x"` or `"1.5"`, `seconds` of `"-1"` or `"abc"`, `end` of `"middle"`, `newfield` equal to `field`, an unknown kind → `errors.Is(err, ErrInvalid)`.
- `TestBuild_ArgsAreVerbatim`: for the names and values `"a b"`, `"\"q\""`, `"line\nbreak"`, `"\x00\xff"`, `""` (value only), `"--"`, Build places them unchanged in the commands.
- `TestBuild_RemovesElement`: true for hash-del, list-del, set-del and set-rename; false for the rest.

- [ ] **Step 2: Run and see it fail**

Run: `go test ./src/internal/web/edit/`
Expected: FAIL, `undefined: Build`

- [ ] **Step 3: Implement** `Build`, `Sum`, the kinds above. Build checks the required args per kind and returns `fmt.Errorf("%w: <reason>", ErrInvalid)` for bad input. Integer args are parsed with `strconv.ParseInt` and re-formatted, so `"03"` becomes `"3"`. String values set with `SET … KEEPTTL` so an edit keeps the TTL.

- [ ] **Step 4: Run and see it pass**

Run: `go test -race ./src/internal/web/edit/`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add src/internal/web/edit
git commit -m "feat(web/edit): plans for string, hash, list and set edits"
```

---

### Task 2: Pending plans and the guarded run

**Files:**
- Create: `src/internal/web/edit_pending.go`, `src/internal/web/edit_run.go`, `src/internal/web/edit_run_test.go`
- Modify: `src/internal/web/auth.go` (add `pending` to `session`; clear it in `closeSession`)

**Interfaces:**
- Consumes: `edit.Plan`, `edit.Guard`, `edit.Sum` (Task 1); `session.withData` (keys.go:83).
- Produces:
  ```go
  // pendingPlan is a Saved plan waiting for Confirm.
  type pendingPlan struct { plan edit.Plan; db int; made time.Time; summary string }
  func (s *session) putPending(p edit.Plan, db int, now time.Time) string // returns id (randomToken())
  func (s *session) takePending(id string, now time.Time) (pendingPlan, bool) // single use; false when unknown or older than 5 min
  // outcome of a run
  type runResult struct { Conflict bool; ServerErr string; Replies []resp.Value }
  func (s *session) runPlan(pp pendingPlan) (runResult, error)
  var afterGuardHook func() // tests only; runs after the guard compare, before MULTI
  func (c *Console) auditEdit(r *http.Request, s *session, p edit.Plan)
  ```

- [ ] **Step 1: Write the failing tests** in `edit_run_test.go`. Use a real in-process server (`server.New(config.Default(), nil)` with `cfg.Dir = t.TempDir()`) and a `session` with `data: srv.NewSession()`, as `explore_run_test.go` does.
  - `TestPending_SingleUse`: put, take → ok, take again → false.
  - `TestPending_Expires`: take at `made + 5*time.Minute + time.Nanosecond` → false.
  - `TestPending_CapEvictsOldest`: 33 puts; the first id is gone; the 33rd is present.
  - `TestRunPlan_Applies`: `HSET h f old`; a plan for `KindHashSet` with `Old: edit.Sum([]byte("old"))` → `Conflict false`, `HGET h f` = new value.
  - `TestRunPlan_GuardMismatch`: change `f` to `other` before running → `Conflict true`, value is still `other`.
  - `TestRunPlan_WriteBetweenWatchAndExec`: `afterGuardHook` writes `h` from another session → `Conflict true` (EXEC nil), value is the hook's.
  - `TestRunPlan_TypeChangedIsConflict`: `DEL h; SET h x` before running → `Conflict true`, no `WRONGTYPE` in `ServerErr`.
  - `TestRunPlan_PinnedToPlanDB`: plan made with `db: 2`; then `s.selectedDB.Store(0)` → the write lands in DB 2, and `selectedDB` is still 0 afterwards.
  - `TestRunPlan_ServerErrorShown`: `CONFIG SET maxmemory 1` and policy `noeviction` → `ServerErr` contains `OOM`; nothing changed.
  - `TestRunPlan_RenameFieldUsesGuardValue`: `KindHashRenameField` → new field holds the old value, old field gone.
  - `TestRunPlan_SessionClosed`: after `closeSession` → `errSessionClosed`.

- [ ] **Step 2: Run and see it fail**

Run: `go test ./src/internal/web/ -run 'TestPending|TestRunPlan'`
Expected: FAIL, `undefined: putPending`

- [ ] **Step 3: Implement.** `runPlan` runs inside `withData`. It does `SELECT pp.db` when the data session is elsewhere and restores the previous database before returning. It must not let the run change `selectedDB`: call `data.Exec` directly inside the callback and `SELECT` back before returning. Then:
  1. `WATCH key`.
  2. Run `Guard.Read` and compare by mode. An error reply or a wrong type counts as a mismatch.
  3. On a mismatch, `UNWATCH` and return `Conflict`.
  4. Run `afterGuardHook`.
  5. `MULTI`, then the commands. Substitute `"<value>"` with the guard reply, then `EXEC`.
  6. A nil `EXEC` reply means `Conflict`. An error reply, or an error element inside `EXEC`, goes to `ServerErr`. A command refused while queueing (for example `OOM`) gets `DISCARD` and goes to `ServerErr`.

  `auditEdit` logs as in Global Constraints.

- [ ] **Step 4: Run and see it pass**

Run: `go test -race ./src/internal/web/ -run 'TestPending|TestRunPlan'`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add src/internal/web/edit_pending.go src/internal/web/edit_run.go src/internal/web/edit_run_test.go src/internal/web/auth.go
git commit -m "feat(web): pending edit plans and the guarded WATCH/MULTI run"
```

---

### Task 3: Save → confirm → run for string, hash, list and set rows

**Files:**
- Create: `src/internal/web/edit_handlers.go`, `src/internal/web/templates/edit.html`, `src/internal/web/static/edit.js`, `src/internal/web/edit_handlers_test.go`
- Modify: `src/internal/web/server.go` (routes; load `edit.js` in `layout.html`), `src/internal/web/templates/key.html` (edit button per row, key actions bar), `src/internal/web/keys.go` (rows carry `OldSum`), `src/internal/web/static/console.css`

**Interfaces:**
- Consumes: Tasks 1 and 2.
- Produces routes:
  - `POST /key/edit`: form fields `k` (encodeKey), `kind`, the kind's args, `oldsum`, `csrf`. It builds the plan, puts it in pending, and renders fragment `edit-confirm`: the quoted commands, Confirm (`hx-post="/key/confirm"` with `id`), Cancel, and **Open in console** (`/console?line=<url-escaped quoteLine(cmd)>`, shown only when the plan has exactly one command; otherwise the text `Runs as one transaction; open each command in the console separately.`), plus the last-element note when `RemovesElement` and the header count is 1. A bad form gives a 400 fragment with the `ErrInvalid` reason.
  - `POST /key/confirm`: field `id`. It takes the pending plan, `runPlan`, audits, and on success re-renders the whole key view (`HX-Retarget: .key-page`). A conflict renders the row's current value plus `changed since you opened it, reload`. An unknown or expired id gives `This change expired or was already applied. Reload the key.` A `ServerErr` is shown as it is.
- Template data: `hashRow`, `listRow`, `setRow` and `stringView` gain `OldSum string`. `listRow` gains `Index int` (absolute).

- [ ] **Step 1: Write the failing tests** in `edit_handlers_test.go`, using `newConsoleEnv` (console_test.go:33), with `cfg.Dir` already set to a temp dir:
  - `TestEdit_HashFieldFlow`: `HSET h f old`; GET `/key?k=…` contains `name="oldsum" value="<Sum(old)>"`; POST `/key/edit` (`kind=hash-set`) → 200, body contains `HSET h f new` and a Confirm with `name="id"`; POST `/key/confirm` → `HGET` = `new`; the log buffer has `web edit` with `kind=hash-set cmds=HSET keys=1` and no `new`/`old`/`h`.
  - `TestEdit_ConflictMessage`: change the field between edit and confirm → body contains `changed since you opened it, reload` and the current value.
  - `TestEdit_ConfirmTwiceRunsOnce`: `KindListPush`, confirm twice → second body has `already applied`; `LLEN` grew by 1.
  - `TestEdit_OtherSessionCannotConfirm`: an id from session A posted with session B's cookie → refused, nothing ran.
  - `TestEdit_OddBytesRoundTrip`: field `"a b\n\x00"`, value `"\"q\"\xff"` → after confirm, `HGET` returns the same bytes.
  - `TestEdit_CSRFRequired`: `/key/edit` and `/key/confirm` without the token → 403.
  - `TestEdit_StringTooLarge`: a 70,000-byte string → the key page has no string edit form and shows `too large to edit here`.
  - `TestEdit_LastElementNote`: a one-member set, `set-del` → the panel contains the last-element sentence.
  - `TestEdit_OpenInConsoleLink`: a single-command plan has `/console?line=` with the escaped `quoteLine`; a two-command plan shows the transaction sentence and no link.
  - `TestEdit_ReadsOnlyThatElement`: a 100,000-element list, `list-set` at index 50,000 → only the guard and the write commands ran during confirm. Count them through a `server.Session` command counter or through `INFO commandstats` deltas for `lrange` (must be 0).

- [ ] **Step 2: Run and see it fail**

Run: `go test ./src/internal/web/ -run TestEdit_`
Expected: FAIL (404 on `/key/edit`)

- [ ] **Step 3: Implement** the handlers, the templates and `edit.js`. `edit.js` swaps a row into its form on the row's Edit button and back on Cancel, using `data-` attributes and event delegation. Forms post with `hx-post`, and the CSRF header comes from the existing `hx-headers` on `<body>`.

- [ ] **Step 4: Run and see it pass**

Run: `DISTCACHE_SKIP_REDIS=1 go test -race ./src/internal/web/...`
Expected: PASS (whole package, including the existing `TestConsole_Page` inline-script check)

- [ ] **Step 5: Commit**

```bash
git add src/internal/web
git commit -m "feat(web): edit string, hash, list and set rows with a confirm step"
```

---

### Task 4: Sorted sets, geo, streams, HLL, TTL, rename, delete, create

**Files:**
- Create: `src/internal/web/edit/kinds_more.go`, `src/internal/web/edit/kinds_more_test.go`
- Modify: `src/internal/web/edit/edit.go` (kinds), `edit_handlers.go`, `templates/edit.html`, `templates/key.html`, `templates/keys.html` (New key button), `keys_views.go` (rows carry `OldSum`), `edit_handlers_test.go`

**Interfaces:**
- Produces kinds (args in comments) and their plans:

| Kind | Commands | Guard |
|---|---|---|
| `zset-score` (member, score) | `ZADD k XX <score> <member>` | Sum of `ZSCORE k member` |
| `zset-rename` (member, newmember) | `ZREM k m`, `ZADD k <score> n` (score placeholder `"<value>"` = guard reply) | Sum of `ZSCORE k m` |
| `zset-add` (member, score) | `ZADD k NX <score> <member>` | Absent `ZSCORE k member` |
| `zset-del` (member) | `ZREM k m` | Exists `ZSCORE k m` |
| `geo-move` (member, lon, lat) | `GEOADD k XX <lon> <lat> <member>` | Sum of `ZSCORE k member` |
| `geo-add` (member, lon, lat) | `GEOADD k NX <lon> <lat> <member>` | Absent `ZSCORE k member` |
| `stream-add` (field1..fieldN, value1..valueN, N ≤ 32) | `XADD k * f1 v1 …` | Type `stream` |
| `stream-del` (id) | `XDEL k id` | Exists `XRANGE k id id` (non-empty array) |
| `hll-add` (element) | `PFADD k e` | Type `string` |
| `ttl-set` (seconds) or (at: Unix seconds) | `EXPIRE k s` / `EXPIREAT k at` | TTLState from `oldttl` arg (`persistent`/`expiring`) |
| `ttl-remove` | `PERSIST k` | TTLState `expiring` |
| `rename` (newname, replace "on"/"") | `RENAMENX k n` / `RENAME k n` | Exists `EXISTS k` |
| `delete` | `UNLINK k` | Type from `oldtype` arg |
| `create` (type, plus that type's first-element args, optional seconds) | e.g. `HSET k f v` then `EXPIRE k s` | Absent `EXISTS k` |

  Score, lon and lat are validated as floats (lon −180..180, lat −85.05112878..85.05112878). `create` accepts the types string, hash, list, set, zset, stream and hll.
- Routes: `GET /key/find?k=…&name=…` renders one editable row for a hash field, set member or sorted-set member found with `HGET` / `SISMEMBER` / `ZSCORE` at any size, or `Not found: <name>`. `GET /keys/new` renders the new-key form, which posts to `/key/edit`.

- [ ] **Step 1: Write the failing tests.** `kinds_more_test.go` uses the same table shape as Task 1 for every row above, plus refusals: a bad float, lon 181, lat 86, a stream with 0 or 33 pairs, `at` in the past is allowed (Redis deletes the key) but `seconds` ≤ 0 is refused, `rename` to the same name, `create` of an unknown type. `edit_handlers_test.go`:
  - `TestEdit_FindByNameLargeHash`: 20,000-field hash; `/key/find?name=f19999` shows an editable row; editing it works.
  - `TestEdit_RenameNoReplace`: target exists → server error `ERR`-free refusal text `a key with that name already exists`; with `replace=on` the panel contains `RENAME` and the warning `This replaces the existing key.`
  - `TestEdit_CreateExistingIsConflict`.
  - `TestEdit_TTLSetAndRemove`.
  - `TestEdit_StreamAddAndDelete`.

- [ ] **Step 2: Run and see it fail.** Run `go test ./src/internal/web/... -run 'TestBuild|TestEdit_'`. Expected: FAIL, undefined kinds.

- [ ] **Step 3: Implement.** RENAMENX returning `0` is turned into the refusal text above by `edit_handlers.go`.

- [ ] **Step 4: Run and see it pass.** Run `DISTCACHE_SKIP_REDIS=1 go test -race ./src/internal/web/...`. Expected: PASS.

- [ ] **Step 5: Commit** with `feat(web): edit sorted sets, geo, streams and HLLs; TTL, rename, delete, new key, find by name`.

---

### Task 5: Whole-value editor (C)

**Files:**
- Create: `src/internal/web/edit/whole.go`, `src/internal/web/edit/whole_test.go`
- Modify: `edit_handlers.go` (`GET /key/whole`), `templates/edit.html`, `templates/key.html` (an "Edit as text" link when allowed), `edit_handlers_test.go`, `edit_run.go` (GuardWhole)

**Interfaces:**
- Produces:
  ```go
  const MaxWholeElements = 1000
  const MaxWholeBytes = 64 << 10
  type Whole struct { Type string; Str string; Pairs [][2]string; Items []string }
  // Pairs: hash field→value, zset member→score (score as written); Items: list or set
  func ParseWhole(typ, text string) (Whole, error)  // string: raw text; hash, zset: JSON object; list, set: JSON array of strings
  func RenderWhole(w Whole) string                  // canonical: hash fields sorted, set items sorted, zset by score then member, 2-space JSON indent
  func DiffWhole(old, new Whole) []DiffLine         // DiffLine{Op byte ('+','-','~'); Text string}
  const KindReplace Kind = "replace"                // args: type, text, ttlms (the key's PTTL, -1 none)
  const GuardWhole GuardMode = ...                  // Sum is Sum([]byte(RenderWhole(current)))
  ```
  The `KindReplace` plan is `DEL k`, the rebuild (`SET` / `HSET` / `RPUSH` / `SADD` / `ZADD`), then `PEXPIRE k ttlms` when ttlms ≥ 0. `runPlan` handles `GuardWhole` by reading the key in full (only after checking the size with `HLEN`/`LLEN`/`SCARD`/`ZCARD`/`STRLEN` ≤ the limits) and rendering it.
- The editor is offered only for string, hash, list, set and zset keys within the limits, and **not** for a hash with field TTLs (`HTTL` over the fields returns any value ≥ 0). In that case it shows `This hash has field expiries, which rewriting it would drop.`

- [ ] **Step 1: Write failing tests.** In `whole_test.go`:
  - parse/render round trip for each type;
  - 1,001 items → refused;
  - 65,537 bytes → refused;
  - duplicate set items or hash fields → refused with `duplicate`;
  - a non-numeric zset score → refused;
  - a diff of an edited hash gives `~` for a changed field, `+` for a new one and `-` for a removed one.

  In `edit_handlers_test.go`:
  - `TestWhole_ReplaceKeepsTTL`;
  - `TestWhole_ConflictWhenChanged`;
  - `TestWhole_NotOfferedOverLimits`;
  - `TestWhole_NotOfferedWithFieldTTL`;
  - `TestWhole_ConfirmPanelShowsDiff`: the panel shows the diff lines, not 1,000 commands.
- [ ] **Step 2: Run and see it fail.**
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run and see it pass.** Run `DISTCACHE_SKIP_REDIS=1 go test -race ./src/internal/web/...`.
- [ ] **Step 5: Commit** with `feat(web): edit small keys as a whole value`.

---

### Task 6: FLUSHDB and FLUSHALL on the keyspace page

**Files:**
- Modify: `src/internal/web/edit/kinds_more.go` (`KindFlushDB` args db, typed; `KindFlushAll` arg typed), `edit_handlers.go` (`POST /keyspace/flush` → same confirm flow), `templates/keyspace.html`, tests in `kinds_more_test.go` and `keyspace_test.go`

- [ ] **Step 1: Write failing tests:**
  - `TestBuild_Flush`: typed `db3` for db 3 → `FLUSHDB` (plan db 3, `GuardNone`); typed `db2` for db 3 → `ErrInvalid` with `type db3 to confirm`; FLUSHALL with typed `all` → `FLUSHALL`; anything else → refused.
  - `TestKeyspace_FlushFlow`: the confirm panel names the key counts (`Removes 12 keys in db3` / `Removes 40 keys in 3 databases`, from `INFO keyspace`), and confirm empties the database.
- [ ] **Step 2: Run and see it fail.**
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run and see it pass.**
- [ ] **Step 5: Commit** with `feat(web): FLUSHDB and FLUSHALL with the database name typed in`.

---

### Task 7: Test layout, smoke suite, CI

**Files:**
- Modify: `Makefile` (remove `./src/internal/web/...` from `UNIT_PKGS`, add `./src/internal/web/edit/...` to it; add `./src/internal/web` to `test-integration`; new `test-smoke`; `test-all: test test-e2e test-smoke`), `docs/testing.md` (six suites; the web package is integration, `web/edit` is unit; a Smoke row and section), `CLAUDE.md` (Tests section: six suites, `make test-smoke`), `.github/workflows/ci.yml` (container step), `deploy/docker/Dockerfile` (`EXPOSE 6379 7380`)
- Create: `src/test/smoke/smoke_test.go`, `src/test/smoke/doc.go` (package comment)

**Interfaces:**
- `make test-smoke` runs `go test -tags smoke -count=1 -timeout 2m -v ./src/test/smoke/...`.
- Env: `SMOKE_ADDR` (RESP host:port), `SMOKE_WEB_URL` (e.g. `https://127.0.0.1:7380`), `SMOKE_PASSWORD`, `SMOKE_INSECURE_TLS=1`. Without `SMOKE_ADDR` the test runs `go build -o <tmp>/distcache-server ./src/cmd/distcache-server` and starts it with `--port <free> --web-port <free> --dir <tmp> --enable-debug-command no`.

- [ ] **Step 1: Write `smoke_test.go`** (`//go:build smoke`, package `smoke_test`, stdlib only: `net` for RESP via `testutil` is fine since it is under `src/`). It has one `TestSmoke`. Subtests run in order and stop at the first failure:
  1. `resp`: `PING` → `PONG`; `SET smoke:<rand> v`, `GET`, `DEL`.
  2. `console-up`: `GET /login` or `/` returns 200.
  3. `login`: when `SMOKE_PASSWORD` is set, do `GET /login` to get the login cookie, then `POST /login` with `csrf` equal to the cookie value, `username=default`, the password, and an `Origin` header → 303 and a session cookie. The session CSRF token is read from the page's `hx-headers` attribute.
  4. `key-page`: create `smoke:<rand>:h` over RESP; `GET /key?k=…` returns 200 and the field.
  5. `edit`: POST `/key/edit` with `hash-set`, then `/key/confirm` → `HGET` over RESP shows the new value.
  6. `cleanup`: `DEL` every `smoke:<rand>*` key, also from `t.Cleanup`, whatever failed.
  The whole run finishes in under 30 s; it fails with `smoke took <d>, want < 30s` otherwise.
- [ ] **Step 2: Run against a local build:** `make test-smoke`. Expected: PASS, under 30 s.
- [ ] **Step 3: Run against a container:** `make docker && docker run -d --rm --name dc-smoke -p 16379:6379 -p 17380:7380 distcache:dev --web-bind 0.0.0.0 --requirepass smokepw`, then `SMOKE_ADDR=127.0.0.1:16379 SMOKE_WEB_URL=https://127.0.0.1:17380 SMOKE_PASSWORD=smokepw SMOKE_INSECURE_TLS=1 make test-smoke`, then `docker stop dc-smoke`. Expected: PASS. If Docker is not available on the machine, say so in the report; CI covers it.
- [ ] **Step 4: Change CI.** In `.github/workflows/ci.yml`, step "Container image builds and answers": start the container as in Step 3 (ports 6379 and 7380, `requirepass` from a step-local value), keep the wait-for-PING loop, then run `make test-smoke` with the `SMOKE_*` env. Replace the ping-only success exit with the smoke run.
- [ ] **Step 5: Move the web tests.** Make the Makefile and docs changes above; run `make test-unit test-integration`. Expected: both PASS, and `go test -list . ./src/internal/web/edit` is run by `test-unit` only.
- [ ] **Step 6: Commit** with `test: smoke suite; web package tests count as integration`.

---

### Task 8: Functional stories

**Files:**
- Create: `src/test/functional/console_edit_test.go`
- Modify: `src/test/functional/helpers_test.go` (add `startConsole(t) (srv *server.Server, addr string, web *consoleClient)`; `consoleClient` wraps an `httptest.Server` over `web.New(...).Handler()` with a cookie jar and the CSRF token read from the page, passwordless loopback)

- [ ] **Step 1: Write the stories** (each one test; the app side is a `testutil.Client` over RESP):
  - `TestConsoleEdit_DeveloperFixesBadKey`:
    1. The app writes `session:42` as a hash with `email=wrong@x` and no TTL, `stray:1` and `old:name`.
    2. Through the console the developer sets `email=right@x`, sets the TTL to 3600, renames `old:name` to `new:name` and deletes `stray:1`.
    3. The app then reads over RESP: `HGET session:42 email` = `right@x`, `TTL` is between 3590 and 3600, `EXISTS new:name` = 1, and `EXISTS stray:1 old:name` = 0.
  - `TestConsoleEdit_TwoDevelopersOneField`: two console clients load the same field; A saves and confirms; B confirms → B's body has `changed since you opened it, reload`, and the value is A's. After reloading, B's form carries A's value.
  - `TestConsoleEdit_AppWritesDuringEdit`: the app `HINCRBY`s the field between B's Save and Confirm → conflict, the app's value kept.
- [ ] **Step 2: Run** `go test -race ./src/test/functional/ -run TestConsoleEdit`. Expected: PASS.
- [ ] **Step 3: Commit** with `test(functional): console editing stories`.

---

### Task 9: End-to-end against the built binary

**Files:**
- Create: `src/test/e2e/web_edit_test.go` (reuse `startProcConf`, `serverBinary` and the web helpers already in `web_test.go`)

- [ ] **Step 1: Write the tests:**
  - `TestWebEdit_ConcurrentWriterConflicts`: go-redis `HINCRBY`s `h f` in a loop while the test does 20 Save/Confirm rounds of `hash-set` on `h f`. Every confirm is applied or reports the conflict message; after the writer stops, the final value is the last applied write or later increments, never a lost increment. To check, count increments and applied sets.
  - `TestWebEdit_SurvivesRestart`: `--appendonly yes`; edit, `hash-set` and `ttl-set` via the console; stop the process (SIGTERM), start it again on the same dir; go-redis reads the edited value and a TTL > 0.
  - `TestWebEdit_ReplicaRefuses`: start a master and a replica (`--replicaof`); a console edit on the replica shows `READONLY` in the panel; the master is unchanged.
  - `TestWebEdit_RemoteNeedsLogin`: `--requirepass pw --web-bind 127.0.0.1` with `web-trusted-proxy 127.0.0.1/32` and `X-Forwarded-For: 203.0.113.9` → `/key/edit` without a session → 401; after login and with CSRF → works.
- [ ] **Step 2: Run** `make test-e2e`. Expected: PASS.
- [ ] **Step 3: Commit** with `test(e2e): console editing against the built server`.

---

### Task 10: Load — no lost updates

**Files:**
- Create: `src/test/load/console_edit_test.go` (`//go:build load`)

- [ ] **Step 1: Write** `TestLoad_ConsoleEditNoLostUpdates`. It skips with a reason when `LOAD_ADDR` is set, because it needs an in-process console. The setup is `LOAD_CLIENTS` (default from the harness) RESP writers running `HINCRBY load:edit:<run> n 1` for `LOAD_DURATION`. Meanwhile one console client loops Save/Confirm of `hash-set n <current+1000000>`. Every applied set and every increment is counted on the client side.

  Invariants:
  - every Confirm reply is either applied or the conflict message (nothing else);
  - no harness errors;
  - final value = `last applied set` + increments acknowledged after it. The harness records each increment's reply value; increments whose reply is > the set value count after it.

  Report applied versus conflicted confirms in the scenario summary. The test asserts no throughput figure.
- [ ] **Step 2: Run** `make test-load LOAD_DURATION=5s` and expect PASS with the new scenario listed.
- [ ] **Step 3: Commit** with `test(load): console edits under write contention lose no updates`.

---

### Task 11: Guide, screenshots, final check

**Files:**
- Modify: `docs/guides/02-web-console.md` (new section "Editing keys": the confirm step, the conflict message, Open in console, Edit as text with its limits, find by name, new key, flush; the audit line format), `README.md` web section (one sentence that keys can be edited), `CLAUDE.md` web-console sentence (mentions editing), `scripts/screenshots.sh` (an `edit.png` capture of a hash row in edit mode with the confirm panel), `docs/assets/screenshots/` (new image)

- [ ] **Step 1: Write the docs** in the tone of the existing guide. Every number in the guide (limits, expiry) must match the Global Constraints.
- [ ] **Step 2: Capture the screenshot** with `scripts/screenshots.sh` (it starts its own server, as in project 2). Check the image by viewing it. Keep it under 300 KB.
- [ ] **Step 3: Full check:** `go vet ./...`, `gofmt -l src` (empty), `DISTCACHE_SKIP_REDIS=1 go test -race -count=1 ./...`, `make test-e2e` and `make test-smoke`. Expected: all pass.
- [ ] **Step 4: Commit** with `docs: editing keys in the web console`.
