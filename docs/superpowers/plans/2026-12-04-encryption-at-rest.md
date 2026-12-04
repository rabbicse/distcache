# Encryption at Rest and Automatic AOF Rewrite Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Encrypt every data file DistCache writes (snapshot, AOF, their temp files) with AES-256-GCM in a
new "DCENCR" container, and rewrite the AOF automatically when it grows, with Redis's parameters.

**Architecture:** A new stdlib-only package `src/internal/atrest` owns the key handling and the DCENCR
format (snapshot writer/reader, segmented AOF append writer/reader with tail recovery). The server wraps its
existing DCSNAP and RESP streams in it, so the encoders and the RESP loader do not change. The AOF write path
moves sealing and file I/O out of `p.mu` under a new `aofIOMu`. Automatic rewrite runs from the 1 Hz
`propagator.cron()` and ships first, since it does not depend on encryption.

**Tech Stack:** Go 1.27 standard library only in the root module: `crypto/aes`, `crypto/cipher` (GCM),
`crypto/hkdf`, `crypto/sha256`, `crypto/rand`, `encoding/hex`, `syscall` (file owner on unix). The e2e
module keeps go-redis.

**Spec:** `docs/superpowers/specs/2026-12-04-encryption-at-rest-design.md` (approved 2026-12-04; section 14
lists the decisions). Read it before any task; section numbers below refer to it.

## Global Constraints

- Root module: standard library only. No new module dependencies (the e2e module may keep go-redis).
- Every identifier and file you create or touch gets an idiomatic Go name and a doc comment (files: a
  leading comment above `package`; every type, func, method, const and package var you add or change).
- Redis 8.4 compatibility for existing behaviour: `auto-aof-rewrite-percentage` default `100`,
  `auto-aof-rewrite-min-size` default `64mb` (CONFIG GET shows bytes, `67108864`), `aof-load-truncated`
  default `yes`. CONFIG GET/SET replies for these three must match a real Redis 8.4.
- Encryption is off by default: `encryption-at-rest no`. `encryption-at-rest`, `encryption-key-file` and
  `encryption-old-key-files` are protected configs.
- Key bytes never appear in `Config`, CONFIG GET, CONFIG REWRITE, logs, INFO or error messages; only key ids
  (32 lowercase hex characters) and paths do.
- Format constants (spec section 5): magic `DCENCR`, version 1, kinds 1=snapshot 2=aof, cipher 1=AES-256-GCM,
  header 42 bytes, `maxRecord` 64 KiB, record overhead 21 bytes, HKDF info prefix `distcache at-rest v1`,
  key-id info `distcache key id`, env var `DISTCACHE_ENCRYPTION_KEY`, secrets directory `/run/secrets`.
- All six test suites cover the feature: unit, integration, functional, e2e, load, smoke. Tests that use
  `REDIS_SERVER_ADDR` (via `testutil.StartRedis`) or `t.Setenv` must not call `t.Parallel`.
- Benchmarks are reported exactly as measured (machine, Go version, CPU flags, raw numbers; no rounding up,
  no dropped runs). The measurements run on the remote test server; the controller runs them.
- Commits: author Md Mehedi Hasan (the worktree's git config already is). No `Co-Authored-By` and no
  "Generated with" trailers. Never push, merge or `git stash`.
- Run `go vet ./...` and `gofmt -l src` (empty output) before every commit.

## Review Focus

1. A failed or short write to an encrypted AOF (disk full) must not leave a partial record that a later
   complete record follows; the next startup must load cleanly. Pinned in Task 5
   (`TestAppendWriterRecoversFromShortWrite`).
2. CONFIG SET of `encryption-key-file` to a missing, malformed or 0644 file must fail and leave the old key
   in use, with writes continuing. Pinned in Task 6 (`TestEncryptionConfigSetBadKeyKeepsOldKey`).
3. Writes that land while BGREWRITEAOF runs on an encrypted AOF under `appendfsync always` must all survive
   a restart, none duplicated. Pinned in Task 9 (`TestEncryptedAOFWritesDuringRewriteSurviveRestart`).
4. After rotating the key at runtime without a rewrite, a restart with the old key removed must fail with a
   message naming the AOF's key id and the configured ids, not a generic corruption error. Pinned in Task 9
   (`TestEncryptedAOFRotationWithoutRewriteNeedsOldKey`).
5. Leftover `temp-*.dcs` and `temp-rewriteaof-*.aof` files from a crash during startup conversion must be
   ignored, and the original file loaded and converted again. Pinned in Task 7
   (`TestSnapshotConversionIgnoresLeftoverTempFiles`) and Task 9
   (`TestAOFConversionIgnoresLeftoverTempFiles`).

---

## File Structure

New package `src/internal/atrest` (unit-tested, no server dependency):
- `doc.go`: package doc (what is encrypted, the threat model in two sentences, pointer to the spec).
- `key.go`: `Key`, `KeyID`, `ParseKey`, `Keyring`, `KeyError`.
- `keyfile.go`: `FilePolicy`, `LoadKeyFile`, `checkKeyFileMode` (pure).
- `owner_unix.go` / `owner_other.go`: `fileOwner(fs.FileInfo) (uid int, ok bool)`.
- `format.go`: constants, `Kind`, `Header`, header encode/decode, `IsEncrypted`, per-segment AEAD, nonce and AAD.
- `writer.go`: snapshot `Writer` (one segment, final `F` record).
- `reader.go`: `Reader` for both kinds, `CorruptError`, `ErrTornTail`, record index, `CutAt`.
- `append.go`: AOF `AppendWriter` (`CreateAOF`, `ResumeAOF`), failure truncation, segment roll-over.
- `testdata/golden-v1-snapshot.dcenc`, `testdata/golden-v1-aof.dcenc`: format lock files.

Server (`src/internal/server`):
- `aof_auto.go` (new): automatic rewrite trigger, schedule and backoff.
- `encryption.go` (new): keyring loading at startup, CONFIG SET validation, file-format tracking for INFO.
- `aof_sink.go` (new): the AOF output abstraction (`aofSink`) with plain and encrypted implementations.
- `persistence.go`, `propagate.go`, `cmd_server.go`, `server.go`, `replication.go`: modified.

Config: `src/internal/config/config.go` (new params, `SetValidator`). Test helper:
`src/internal/testutil/keyfile.go` (new).

---

### Task 1: AOF rewrite and load-truncated config parameters

**Files:**
- Modify: `src/internal/config/config.go` (Config fields, `Default`, `registerParams`, `ignoredParams`)
- Modify: `src/internal/server/propagate.go` (`loadAOF`)
- Modify: `deploy/distcache.conf` (uncomment/describe the three directives)
- Test: `src/internal/config/config_test.go`, `src/internal/server/aof_truncate_test.go`,
  `src/internal/server/aof_config_compat_test.go` (new)

**Interfaces:**
- Produces: `Config.AutoAOFRewritePercentage atomic.Int64` (default 100, range 0..2147483647),
  `Config.AutoAOFRewriteMinSize atomic.Int64` (default 64<<20, memory syntax via `memParam`),
  `Config.AOFLoadTruncated atomic.Bool` (default true). All mutable, not protected.

- [ ] **Step 1: Write the failing tests**

`config_test.go`:
```go
func TestAOFRewriteParamDefaults(t *testing.T) {
	c := Default()
	// CONFIG GET values, as Redis 8.4 prints them
	want := map[string]string{"auto-aof-rewrite-percentage": "100",
		"auto-aof-rewrite-min-size": "67108864", "aof-load-truncated": "yes"}
	for k, v := range want { /* c.Get(k) == [[k, v]] */ }
}
func TestAOFRewriteParamSet(t *testing.T) {
	// Set("auto-aof-rewrite-min-size", "1mb", false) -> 1048576
	// Set("auto-aof-rewrite-percentage", "-1", false) -> error containing
	//   "argument must be between 0 and 2147483647 inclusive"
	// Set("aof-load-truncated", "maybe", false) -> error
}
```
`aof_config_compat_test.go` (`package server_test`, no `t.Parallel`): for each of the three params run
`CONFIG GET`, `CONFIG SET` with a valid value, `CONFIG GET` again, and one invalid `CONFIG SET`, against
`testutil.StartServer` and `testutil.StartRedis`; compare with `testutil.Render`. Skip when `StartRedis`
returns `ok=false`.

`aof_truncate_test.go`:
```go
func TestAOF_LoadTruncatedNoRefusesTornTail(t *testing.T) {
	// write keys with appendonly yes/always, shut down, cut the file 3 bytes short,
	// start with AOFLoadTruncated=false via server.New + Start directly:
	// Start returns an error containing "aof-load-truncated"; the file size is unchanged.
}
func TestAOF_LoadTruncatedNoRefusesUnterminatedMulti(t *testing.T) // file ends after "MULTI" + one SET
```

- [ ] **Step 2: Run them and confirm they fail**

Run: `go test ./src/internal/config -run 'TestAOFRewriteParam' -v; go test ./src/internal/server -run 'TestAOF_LoadTruncatedNo|TestAOFConfigCompat' -v`
Expected: FAIL (params unknown / ignored; Start succeeds).

- [ ] **Step 3: Implement**

Remove the three names from `ignoredParams`; register them with `intParam(name, &a, 0, math.MaxInt32)`,
`memParam`, `boolParam`. In `loadAOF`, before truncating a torn tail or reverting an unterminated MULTI,
when `!s.cfg.AOFLoadTruncated.Load()` return
`fmt.Errorf("AOF %s is truncated at offset %d; start with aof-load-truncated yes to discard the incomplete tail", path, lastGood)`
without touching the file. In `deploy/distcache.conf`, document the three directives with their defaults.

- [ ] **Step 4: Run the tests and confirm they pass**

Run: `go test -race ./src/internal/config ./src/internal/server -run 'AOF' -v`
Expected: PASS (the compat test may SKIP without a Redis).

- [ ] **Step 5: Commit**

```bash
git add src/internal/config src/internal/server/propagate.go src/internal/server/aof_truncate_test.go \
  src/internal/server/aof_config_compat_test.go deploy/distcache.conf
git commit -m "feat(config): auto-aof-rewrite and aof-load-truncated parameters"
```

---

### Task 2: Automatic AOF rewrite

**Files:**
- Create: `src/internal/server/aof_auto.go`
- Modify: `src/internal/server/propagate.go` (`cron`, `swapAOFLocked`, `closeAOF`, `rewriteAOF`),
  `src/internal/server/persistence.go` (`loadData`), `src/internal/server/cmd_server.go` (`cmdBgRewriteAOF`,
  INFO persistence), `src/internal/server/export_test.go`
- Test: `src/internal/server/aof_auto_test.go` (new; unit tests of the pure functions live here too, in
  `package server`), `src/internal/server/aof_auto_integration_test.go` (new, `package server_test`)

**Interfaces:**
- Consumes: Task 1 config fields.
- Produces:
  - `func shouldAutoRewrite(size, base, minSize, percentage int64) bool`
  - `func rewriteRetryDelay(failures int64) time.Duration` (1m, 2m, 4m … capped at 1h; 0 for failures<=0)
  - `propagator.aofBaseSize atomic.Int64`; `Server.aofRewriteScheduled atomic.Bool`;
    `Server.aofRewriteFailures atomic.Int64`; `Server.aofRewriteRetryAt atomic.Int64` (unix nanos)
  - `func (s *Server) autoRewriteCron(now time.Time)` called from `propagator.cron()`
  - export_test.go: `func (s *Server) SetRewriteFault(f func() error)` (a non-nil fault makes the next
    rewrites fail before creating the temp file) and `func (s *Server) HoldNextSave() (release func())`
    (the next `saveSync` blocks after creating its temp file until `release` is called), both backed by
    unexported package-level hooks that are nil in production
  - INFO persistence: `aof_rewrite_scheduled` real; appended `aof_base_size`,
    `aof_rewrites_consecutive_failures`.

- [ ] **Step 1: Write the failing unit tests**

```go
func TestShouldAutoRewrite(t *testing.T) {
	cases := []struct{ size, base, min, pct int64; want bool }{
		{64 << 20, 0, 64 << 20, 100, true},          // base 0 counts as 1
		{64<<20 - 1, 0, 64 << 20, 100, false},       // below min-size
		{200, 100, 10, 100, true},                   // exactly +100%
		{199, 100, 10, 100, false},
		{1 << 40, 1, 10, 0, false},                  // percentage 0 disables
	}
}
func TestRewriteRetryDelay(t *testing.T) {
	// 0 -> 0, 1 -> 1m, 2 -> 2m, 3 -> 4m, 7 -> 64m capped to 1h, 100 -> 1h (no overflow)
}
```

- [ ] **Step 2: Write the failing integration tests** (`aof_auto_integration_test.go`)

```go
func TestAutoRewriteTriggers(t *testing.T)         // appendonly yes, min-size 4096 via CONFIG SET; write ~16 KiB;
                                                   // within 5s INFO aof_rewrites >= 1 and aof_base_size > 0
func TestAutoRewriteZeroPercentDisables(t *testing.T) // same with percentage 0: aof_rewrites stays 0 for 3s
func TestAutoRewriteScheduledDuringBgsave(t *testing.T)
	// release := s.HoldNextSave(); BGSAVE; BGREWRITEAOF replies "+Background append only file rewriting scheduled";
	// INFO aof_rewrite_scheduled:1 and rdb_bgsave_in_progress:1; release(); within 3s aof_rewrites
	// increments and aof_rewrite_scheduled:0. Repeat with growth past min-size instead of BGREWRITEAOF.
func TestAutoRewriteBackoffAfterFailure(t *testing.T)
	// SetRewriteFault(errors.New("injected")); trigger growth; aof_rewrites_consecutive_failures becomes 1
	// and stays 1 for 3s (no retry inside the 1-minute delay); clear the fault, BGREWRITEAOF,
	// failures back to 0 and aof_last_bgrewrite_status:ok.
func TestAutoRewriteBaseSizeAfterRestart(t *testing.T) // restart on the same dir: aof_base_size == aof_current_size
```

- [ ] **Step 3: Run them and confirm they fail**

Run: `go test -race ./src/internal/server -run 'TestShouldAutoRewrite|TestRewriteRetryDelay|TestAutoRewrite' -v`
Expected: FAIL (undefined functions; INFO fields missing).

- [ ] **Step 4: Implement**

- `shouldAutoRewrite`: spec section 9 trigger: `pct > 0 && size >= minSize && size*100/max(base,1) - 100 >= pct`
  (guard the multiplication against overflow by comparing `size/max(base,1)` first when `size > MaxInt64/100`).
- `autoRewriteCron(now)`: return unless AOF file open, not loading, no rewrite running. If
  `aofRewriteScheduled` and no BGSAVE running: start `rewriteAOF` in a goroutine. Else if
  `now < aofRewriteRetryAt`: return. Else if `shouldAutoRewrite(...)`: if BGSAVE running, set scheduled; else
  start the rewrite and log "Starting automatic rewriting of AOF on N% growth" (Redis's wording).
- `rewriteAOF`: clear `aofRewriteScheduled` at start; on failure increment failures and set
  `aofRewriteRetryAt = now + rewriteRetryDelay(failures)`; on success reset both. The fault hook runs first.
- `swapAOFLocked` stores `aofBaseSize` = new size; `loadData` stores it after loading the AOF (the size after
  any truncation); `closeAOF` stores 0.
- `cmdBgRewriteAOF`: when `s.bgsave.Load()`, set scheduled and reply `+Background append only file rewriting scheduled`.

- [ ] **Step 5: Run the tests and confirm they pass**

Run: `go test -race ./src/internal/server -count=3 -run 'AutoRewrite|RetryDelay' -v && make test-integration`
Expected: PASS, no races.

- [ ] **Step 6: Commit**

```bash
git add src/internal/server
git commit -m "feat(server): rewrite the AOF automatically on growth, like Redis"
```

---

### Task 3: Keys, key files and the permission rule (`atrest`)

**Files:**
- Create: `src/internal/atrest/doc.go`, `key.go`, `keyfile.go`, `owner_unix.go` (`//go:build unix`),
  `owner_other.go` (`//go:build !unix`)
- Modify: `Makefile` (`UNIT_PKGS` gains `./src/internal/atrest/...`)
- Test: `src/internal/atrest/key_test.go`, `src/internal/atrest/keyfile_test.go`

**Interfaces:**
- Produces:
  - `type KeyID [16]byte`; `func (id KeyID) String() string` (32 lowercase hex)
  - `type Key struct` (unexported fields: id, secret [32]byte); `func (k *Key) ID() KeyID`;
    `func (k *Key) String() string` returns `"key " + id` (never the secret, so `%v` is safe)
  - `func ParseKey(text []byte) (*Key, error)`: 64 hex chars, either case, optionally one `\n` or `\r\n`;
    rejects all-zero. KeyID = first 16 bytes of `hkdf.Expand(sha256.New, secret, "distcache key id", 16)`.
  - `type FilePolicy struct { EUID int; SecretsDir string }`; `func DefaultFilePolicy() FilePolicy`
    (`os.Geteuid()`, `"/run/secrets"`)
  - `func LoadKeyFile(path string, pol FilePolicy) (*Key, error)`
  - `func checkKeyFileMode(resolved string, mode fs.FileMode, owner int, pol FilePolicy, secretsResolved string) error`
  - `type Keyring struct { Current *Key; Old []*Key }`; `func (r *Keyring) Lookup(id KeyID) *Key`
    (nil-safe receiver); `func (r *Keyring) IDs() []KeyID`
  - `type KeyError struct { File string; Found KeyID; Configured []KeyID }`; `Error()` =
    `"<File> is encrypted with key <found>; configured keys: <a>, <b>"` or `"...; no key is configured"`.

- [ ] **Step 1: Write the failing tests**

```go
func TestParseKey(t *testing.T) {
	good := strings.Repeat("ab", 32)
	// accept: good, good+"\n", good+"\r\n", strings.ToUpper(good)
	// reject: good[:62], good+"00", "zz"+good[2:], good+"\n\n", good+" ", strings.Repeat("0", 64)
	// errors never contain the input text
}
func TestKeyIDStable(t *testing.T)   // fixed key -> fixed 32-hex id (golden constant in the test); fmt.Sprint(key) has no secret
func TestCheckKeyFileMode(t *testing.T) {
	// pol{EUID: 1000, SecretsDir: d}; outside d:
	//   0600/0400 owner 1000 ok; 0600 owner 0 ok; 0600 owner 1001 fail; 0640, 0644, 0604, 0700|0o010 fail
	// inside d (resolved under secretsResolved):
	//   0444 owner 1001 ok; 0440 ok; 0400 ok; 0644 fail; 0464 fail
	// error text names the path, the mode in octal, and "chmod 600" or "/run/secrets"
}
func TestLoadKeyFile(t *testing.T) {
	// temp file 0600 -> ok; chmod 0644 -> fail; a directory -> fail; missing -> fail;
	// a symlink outside SecretsDir pointing at a 0444 file inside a temp SecretsDir -> ok (judged by target);
	// a symlink inside SecretsDir pointing at a 0444 file outside -> fail
}
func TestKeyringLookupAndKeyError(t *testing.T)
```

- [ ] **Step 2: Run them and confirm they fail**

Run: `go test ./src/internal/atrest -v`
Expected: FAIL (package has no code).

- [ ] **Step 3: Implement** per spec section 7 "Permission check". `LoadKeyFile`: `filepath.Abs`, then
`filepath.EvalSymlinks` for the file and for `pol.SecretsDir` (if the secrets dir does not exist, only rule
(a) applies), `os.Stat`, `fileOwner`, `checkKeyFileMode`, read at most 128 bytes, `ParseKey`. On `!unix`
`fileOwner` returns `ok=false` and only the regular-file and format checks run. Zero the read buffer after
parsing.

- [ ] **Step 4: Run the tests and confirm they pass**

Run: `go test -race ./src/internal/atrest -v && make test-unit`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add src/internal/atrest Makefile
git commit -m "feat(atrest): encryption keys, key files and the key-file permission rule"
```

---

### Task 4: DCENCR snapshot container (`atrest`)

**Files:**
- Create: `src/internal/atrest/format.go`, `writer.go`, `reader.go`,
  `testdata/golden-v1-snapshot.dcenc`
- Test: `src/internal/atrest/format_test.go`, `reader_test.go`, `fuzz_test.go`, `bench_test.go`

**Interfaces:**
- Consumes: Task 3 `Key`, `Keyring`, `KeyError`.
- Produces:
  - `const Magic = "DCENCR"`, `HeaderSize = 42`, `MaxRecord = 64 << 10`, `RecordOverhead = 21`
  - `type Kind uint8`; `const KindSnapshot Kind = 1; KindAOF Kind = 2`
  - `type Header struct { Kind Kind; KeyID KeyID; MaxRecord uint32 }` plus unexported raw bytes
  - `func IsEncrypted(prefix []byte) bool` (true iff prefix starts with `Magic`)
  - `func NewWriter(w io.Writer, k *Key) (*Writer, error)` (snapshot kind; writes header and segment 0);
    `(*Writer).Write([]byte) (int, error)`; `(*Writer).Close() error` (seals the final `F` record, does not
    close `w`)
  - `func NewReader(r io.Reader, ring *Keyring, kind Kind) (*Reader, error)`; `(*Reader).Read`;
    `(*Reader).Header() Header`
  - `type CorruptError struct { Offset int64; Reason string }`; `Error()` =
    `"file is corrupt or was modified at offset <N> (<reason>)"`; callers prefix the file name.
  - `var ErrTornTail error` with `errors.Is(ErrTornTail, io.ErrUnexpectedEOF) == true` (used by Task 5)
  - package var `randReader io.Reader = rand.Reader` (salts; tests replace it)

Layout, HKDF, nonce and AAD are exactly spec section 5. The per-segment key is
`hkdf.Key(sha256.New, master, salt, "distcache at-rest v1" + string(headerBytes), 32)`.

- [ ] **Step 1: Write the failing tests**

```go
func TestSnapshotRoundTrip(t *testing.T)        // sizes 0, 1, MaxRecord-1, MaxRecord, MaxRecord+1, 5 MiB
func TestSnapshotBitFlips(t *testing.T)         // 3 KiB plaintext; flip each bit of the file: NewReader or
                                                // io.ReadAll returns an error, never panics, never succeeds
func TestSnapshotTruncatedAtEveryOffset(t *testing.T) // every cut: an error, never all data with a nil error
func TestSnapshotTrailingBytesRejected(t *testing.T)
func TestSnapshotRecordReorderDuplicateDrop(t *testing.T) // splice records of a 3-record file: error
func TestSnapshotWrongKey(t *testing.T)         // errors.As(err, *KeyError) with both ids
func TestSnapshotOldKeyReads(t *testing.T)      // Keyring{Current: k2, Old: []*Key{k1}} reads a k1 file
func TestSnapshotKindMismatch(t *testing.T)     // NewReader(..., KindAOF) on a snapshot: error
func TestSnapshotGoldenV1(t *testing.T)         // fixed key (bytes 0x01..0x20), randReader = zero reader,
	// plaintext "distcache golden v1\n" x 4000: output equals testdata/golden-v1-snapshot.dcenc byte for byte
	// and decodes; -update flag regenerates it
func TestIsEncrypted(t *testing.T)              // "DCENCR..." true; "DCSNAP", "*2\r\n", "" false
```
`fuzz_test.go`: `FuzzReader(f *testing.F)` seeded with the golden file; any input: no panic, and success
only if the input equals a valid file (re-encode check not required; just no panic and no infinite loop).
`bench_test.go`: `BenchmarkSeal` and `BenchmarkOpen` with sub-benchmarks `64B`, `1KiB`, `64KiB`,
`b.SetBytes(size)`.

- [ ] **Step 2: Run them and confirm they fail**

Run: `go test ./src/internal/atrest -run 'Snapshot|IsEncrypted' -v`
Expected: FAIL (undefined).

- [ ] **Step 3: Implement** `format.go`, `writer.go`, `reader.go`. The reader validates header fields
(version 1, known kind and cipher, `maxRecord` ≤ 1 MiB, reserved zero), looks the key up in the keyring,
enforces segment numbers 0,1,2… and the record index sequence, and rejects record lengths above
`maxRecord + 16`. Generate the golden file with `go test ./src/internal/atrest -run TestSnapshotGoldenV1 -update`.

- [ ] **Step 4: Run the tests and confirm they pass**

Run: `go test -race ./src/internal/atrest -v && go test ./src/internal/atrest -run '^$' -fuzz FuzzReader -fuzztime 60s`
Expected: PASS; fuzzing finds nothing.

- [ ] **Step 5: Commit**

```bash
git add src/internal/atrest
git commit -m "feat(atrest): DCENCR v1 container for snapshots"
```

---

### Task 5: DCENCR AOF container: segments, appends and tail recovery (`atrest`)

**Files:**
- Create: `src/internal/atrest/append.go`, `testdata/golden-v1-aof.dcenc`
- Modify: `src/internal/atrest/reader.go` (AOF kind, tail classes, record index, `CutAt`)
- Test: `src/internal/atrest/append_test.go`, `src/internal/atrest/tail_test.go`

**Interfaces:**
- Consumes: Task 4 format, `Reader`, `CorruptError`, `ErrTornTail`.
- Produces:
  - `type AppendFile interface { io.Writer; Truncate(size int64) error }` (`*os.File` satisfies it)
  - `func CreateAOF(f AppendFile, k *Key) (*AppendWriter, error)`: header + segment 0
  - `func ResumeAOF(f AppendFile, size int64, k *Key, h Header, nextSegment uint32) (*AppendWriter, error)`:
    `k` must match `h.KeyID`; writes the marker of segment `nextSegment`
  - `(*AppendWriter).Write(p []byte) (int, error)`: seals `p` into records of ≤ `MaxRecord` plaintext, each
    written with one `f.Write`; `(*AppendWriter).Size() int64` (ciphertext bytes in the file)
  - `type CutPoint struct { FileOffset int64; Carry []byte; NextSegment uint32 }`
  - `func (r *Reader) CutAt(src io.ReaderAt, plain int64) (CutPoint, error)`: where to truncate so the file
    ends at plaintext offset `plain`, the plaintext between that record's start and `plain` to rewrite
    (`Carry`, at most one record), and the segment number to resume with.

Behaviour (spec section 6 "AOF tail recovery" and "Failed or short writes"):
- Reader, `KindAOF`: EOF inside a segment marker, record header or body → `ErrTornTail`. A record that fails
  authentication and ends exactly at EOF → `ErrTornTail`. Any other failure → `*CorruptError` with the offset.
  Reaching a clean end returns `io.EOF`.
- AppendWriter: on a failed or short `f.Write`, call `f.Truncate(lastGood)`, return the error, and start a new
  segment (fresh salt) before the next record. Start a new segment before 2^32 records or 64 GiB.

- [ ] **Step 1: Write the failing tests**

```go
func TestAOFAppendAcrossSegments(t *testing.T)   // CreateAOF, writes, then 3x (reopen via NewReader+CutAt(end)
	// -> ResumeAOF) with more writes: the reader returns the concatenated plaintext; salts are all distinct
func TestAOFTailClasses(t *testing.T) {
	// cut inside a segment marker, a record header, a record body; zero the last record; garble its last byte:
	//   errors.Is(err, ErrTornTail) and the plaintext before it was returned
	// garble a middle record: errors.As(err, *CorruptError) with Offset == that record's offset
	// swap two segments: *CorruptError
}
func TestAOFCutAt(t *testing.T) {
	// 3 records "aaa..." "bbb..." "ccc...": CutAt(plain inside record 2) -> FileOffset = record 2 start,
	// Carry = record-2 plaintext up to plain; CutAt(total) -> FileOffset = file size, Carry empty;
	// truncate + ResumeAOF(NextSegment) + write Carry + more: reads back exactly prefix+more
}
func TestAppendWriterRecoversFromShortWrite(t *testing.T) {
	// AppendFile fake that writes half of the 3rd record then returns an error:
	// Write returns the error; the fake was truncated to the end of record 2;
	// the next Write succeeds; the whole file decodes with io.EOF (no CorruptError),
	// and contains records 1, 2 and the new ones, not the failed one
}
func TestAOFGoldenV1(t *testing.T)               // like the snapshot golden, two segments
```

- [ ] **Step 2: Run them and confirm they fail**

Run: `go test ./src/internal/atrest -run 'AOF|AppendWriter' -v`
Expected: FAIL.

- [ ] **Step 3: Implement** `append.go` and the reader changes. The reader keeps an index of
`(fileOffset, plainOffset, segment, segment salt)` per record so `CutAt` can re-read one record through `src`.

- [ ] **Step 4: Run the tests and confirm they pass**

Run: `go test -race ./src/internal/atrest -v && go test ./src/internal/atrest -run '^$' -fuzz FuzzReader -fuzztime 60s`
Expected: PASS. Extend `FuzzReader` to also read each input as `KindAOF` (seed with the AOF golden).

- [ ] **Step 5: Commit**

```bash
git add src/internal/atrest
git commit -m "feat(atrest): segmented AOF container with tail recovery"
```

---

### Task 6: Encryption config, keyring at startup, CONFIG SET validation

**Files:**
- Modify: `src/internal/config/config.go` (fields, params, protected list, `SetValidator`, `SetFromClient`)
- Create: `src/internal/server/encryption.go`, `src/internal/testutil/keyfile.go`
- Modify: `src/internal/server/server.go` (`Start`), `src/internal/server/cmd_server.go` (`applyConfigChange`,
  INFO), `deploy/distcache.conf`
- Test: `src/internal/config/config_test.go`, `src/internal/server/encryption_test.go` (new)

**Interfaces:**
- Consumes: Task 3 `LoadKeyFile`, `ParseKey`, `Keyring`, `DefaultFilePolicy`.
- Produces:
  - `Config.EncryptionAtRest atomic.Bool`; `Config.EncryptionKeyFile string`;
    `Config.EncryptionOldKeyFiles []string` (space-separated on input; CONFIG GET joins with one space; one
    directive in CONFIG REWRITE). All three mutable and protected.
  - `func (c *Config) SetValidator(fn func(name, value string) error)`: `SetFromClient` calls it after the
    protected check and before storing; an error aborts with
    `CONFIG SET failed (possibly related to argument '<name>') - <err>`.
  - server: `Server.keys atomic.Pointer[atrest.Keyring]` (nil = no key); `Server.envKey *atrest.Key`;
    `func (s *Server) loadKeyring() error` (in `Start`, before `loadData`);
    `func (s *Server) buildKeyring(keyFile string, oldFiles []string) (*atrest.Keyring, error)`;
    `func (s *Server) validateEncryptionChange(name, value string) error`;
    `func (s *Server) writeKey() *atrest.Key` (current key when `encryption-at-rest yes`, else nil)
  - INFO persistence appends `encryption_enabled:<0|1>`, `encryption_key_id:<id or empty>`.
  - `func WriteKeyFile(t testing.TB, dir string) (path string)` in testutil: random key, mode 0600.

- [ ] **Step 1: Write the failing tests**

`config_test.go`: defaults (`no`, `""`, `""`); `encryption-old-key-files "a b"` → GET `a b`; the three
params are protected (`SetFromClient(..., local=false)` fails with "can't set protected config"); a validator
error aborts the set and leaves the old value; CONFIG REWRITE writes the three directives with paths
(follow `config_rewrite_test.go`).

`encryption_test.go` (`package server_test`):
```go
func TestEncryptionStartupNeedsKey(t *testing.T)          // encryption-at-rest yes, no key: Start error mentions
                                                           // "encryption-key-file" and "DISTCACHE_ENCRYPTION_KEY"
func TestEncryptionStartupBadKeyFile(t *testing.T)        // missing, malformed, 0644, missing old key file: Start errors
func TestEncryptionEnvKeyIsUnset(t *testing.T)            // t.Setenv key; after Start os.Getenv == "" and
                                                           // INFO encryption_key_id == id of that key
func TestEncryptionKeyFileWinsOverEnv(t *testing.T)
func TestEncryptionConfigGetShowsPathsOnly(t *testing.T)  // CONFIG GET encryption* has paths, no hex key
func TestEncryptionConfigSetProtected(t *testing.T)       // refused by default; allowed with enable-protected-configs yes
func TestEncryptionConfigSetBadKeyKeepsOldKey(t *testing.T) // protected configs on; SET to missing / 0644 / bad hex
	// file fails; INFO encryption_key_id unchanged; SET k still works
func TestEncryptionConfigSetRotates(t *testing.T)         // SET to a new valid file: INFO encryption_key_id changes
func TestEncryptionConfigSetOnWithoutKeyRefused(t *testing.T)
```

- [ ] **Step 2: Run them and confirm they fail**

Run: `go test ./src/internal/config -run Encryption -v; go test ./src/internal/server -run TestEncryption -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

`loadKeyring` reads `DISTCACHE_ENCRYPTION_KEY` once (then `os.Unsetenv`), loads the files with
`DefaultFilePolicy()`, and refuses `encryption-at-rest yes` without a current key. Key file beats env var
(log "DISTCACHE_ENCRYPTION_KEY ignored: encryption-key-file is set"). `validateEncryptionChange` builds the
candidate keyring from the candidate value plus the other current settings; `applyConfigChange` for the three
names rebuilds and swaps `s.keys` (on a failure there, log a warning and keep the old keyring). Startup errors
name files and key ids, never key bytes. Comment the three directives in `deploy/distcache.conf`.

- [ ] **Step 4: Run the tests and confirm they pass**

Run: `go test -race ./src/internal/config ./src/internal/server -run 'Encryption|Protected' -v && make test-integration`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add src/internal/config src/internal/server src/internal/testutil deploy/distcache.conf
git commit -m "feat(server): encryption-at-rest config and key loading"
```

---

### Task 7: Encrypted snapshots and startup snapshot conversion

**Files:**
- Modify: `src/internal/server/persistence.go` (`saveSync`, `loadData`, new helpers),
  `src/internal/server/server.go` (`Start`: conversion BGSAVE), `src/internal/server/cmd_server.go` (INFO)
- Modify: `src/internal/server/bench_test.go` (snapshot benchmarks)
- Test: `src/internal/server/snapshot_encryption_test.go` (new)

**Interfaces:**
- Consumes: Task 4 `NewWriter`, `NewReader`, `IsEncrypted`, `KeyError`; Task 6 `writeKey`, `s.keys`.
- Produces:
  - `type fileFormat struct { encrypted bool; keyID string }`; `Server.rdbFormat atomic.Pointer[fileFormat]`
  - `func peekFormat(path string) (fileFormat, bool, error)` (reads the first 6 bytes, plus the header's key id
    when encrypted; `false` when the file does not exist)
  - INFO persistence appends `rdb_encrypted:<0|1>`, `rdb_key_id:<id or empty>` (state of `dump.dcs` on disk).
  - `BenchmarkSnapshotWrite` and `BenchmarkSnapshotLoad`, sub-benchmarks `plain` and `encrypted`, 1M mixed keys.

- [ ] **Step 1: Write the failing tests**

```go
func TestEncryptedSaveHasNoPlaintext(t *testing.T)   // SAVE and BGSAVE: dump.dcs starts with "DCENCR";
	// bytes.Contains(file, []byte("secret-key-name")) and the value are false; restart loads all keys
func TestEncryptedSnapshotWrongKey(t *testing.T)     // restart with another key: Start error contains
	// "dump.dcs is encrypted with key <id>" and the configured id
func TestEncryptedSnapshotNoKeyConfigured(t *testing.T) // restart with encryption off and no key: Start error
func TestSnapshotConvertsToEncrypted(t *testing.T)   // plaintext dump; restart with encryption on: within 5s
	// file starts with DCENCR, INFO rdb_encrypted:1, data intact
func TestSnapshotConvertsToPlaintext(t *testing.T)   // reverse, key still configured
func TestSnapshotConversionWithAOFOn(t *testing.T)   // appendonly yes, stale plaintext dump.dcs: converted
func TestSnapshotConversionIgnoresLeftoverTempFiles(t *testing.T) // plaintext dump + garbage temp-123.dcs:
	// start with encryption on succeeds, loads dump.dcs, converts it; the temp file is not loaded
func TestDebugReloadWithEncryption(t *testing.T)     // DEBUG RELOAD keeps data; dump.dcs stays encrypted
```

- [ ] **Step 2: Run them and confirm they fail**

Run: `go test ./src/internal/server -run 'EncryptedSave|EncryptedSnapshot|SnapshotConver|DebugReloadWith' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

`saveSync` wraps the temp file in `atrest.NewWriter` when `writeKey() != nil` and calls `Close` before
`f.Sync`. `loadData` peeks the snapshot and wraps it in `atrest.NewReader(..., KindSnapshot)` when encrypted;
errors are `fmt.Errorf("loading %s: %w", path, err)` so `KeyError` and `CorruptError` reach the log intact.
After `loadData`, `Start` calls `peekFormat(snapshotPath())` and, when the file exists and its format differs
from the setting, logs "converting dump.dcs to <encrypted|plaintext>" and starts `bgSave` once listeners are
up. `saveSync` updates `rdbFormat`. DEBUG RELOAD keeps its in-memory buffer unencrypted (spec section 4).

- [ ] **Step 4: Run the tests and confirm they pass**

Run: `go test -race ./src/internal/server -run 'Encrypt|Conver|DebugReload' -v && make test-integration`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add src/internal/server
git commit -m "feat(server): encrypted snapshots and automatic conversion at startup"
```

---

### Task 8: AOF write path: sealing and I/O outside `p.mu`

Behaviour-preserving refactor for plaintext AOFs; Task 9 plugs encryption into it.

**Files:**
- Create: `src/internal/server/aof_sink.go`
- Modify: `src/internal/server/propagate.go` (`openAOF`, `writeAOF`, `flushAOFLocked`, `aofWriter`,
  `closeAOF`, `swapAOFLocked`, `rewriteAOF`, `aofStats`), WAITAOF's flush call site
- Test: `src/internal/server/aof_concurrency_test.go` (new)

**Interfaces:**
- Produces:
  - `type aofSink interface { Write(p []byte) (int, error); Sync() error; Close() error; Size() int64 }`
  - `func newPlainSink(f *os.File) (aofSink, error)` (size from `Stat`)
  - `propagator.aofIOMu sync.Mutex`; `propagator.aof aofSink` replaces `aofFile`; `aofSize` becomes the sink's
    `Size()` read under `aofIOMu` (or an `atomic.Int64` the sink updates).

Lock protocol (the algorithm the signatures do not fix):
```text
order:            shard locks -> p.mu -> p.aofIOMu   (never the reverse)
aofWriter batch:  lock p.mu; buf := p.aofBuf; p.aofBuf = spare; lock p.aofIOMu; unlock p.mu;
                  sink.Write(buf); unlock p.aofIOMu; recycle buf as spare
always:           under p.mu: lock p.aofIOMu; write pending aofBuf, then this command; Sync; unlock
close/swap/WAITAOF: under p.mu: lock p.aofIOMu; write pending aofBuf; act; unlock
```
Taking `aofIOMu` before releasing `p.mu` keeps a batch from being overtaken by a swap or close, which would
duplicate it in the rewritten file or lose it.

- [ ] **Step 1: Write the failing test**

```go
func TestAOFConcurrentWritesAndRewrites(t *testing.T) {
	// appendonly yes, for each fsync policy (always, everysec, no): 16 clients INCR c:<i> and SET k:<i>:<n>
	// for 3s while another client loops BGREWRITEAOF (waiting for aof_rewrite_in_progress:0 between);
	// shut down, restart on the dir: every counter equals the acknowledged count, every acknowledged SET exists
}
```
It may already pass on today's code; it is the regression net for this refactor. Run it with `-race -count=5`.

- [ ] **Step 2: Run it against the current code**

Run: `go test -race -count=5 ./src/internal/server -run TestAOFConcurrentWritesAndRewrites -v`
Expected: PASS before the refactor (record the result in the task report).

- [ ] **Step 3: Implement** `aof_sink.go` and the protocol above. Keep `setAOFErrLocked` semantics
(MISCONF) unchanged; it is still called under `p.mu`, so the writer goroutine re-takes `p.mu` to record an
error, as the fsync path does today.

- [ ] **Step 4: Run the tests and confirm they pass**

Run: `go test -race -count=5 ./src/internal/server -run 'AOF|Persistence|WaitAOF|Replica' -v && make test-integration && make test-functional`
Expected: PASS, no races.

- [ ] **Step 5: Commit**

```bash
git add src/internal/server
git commit -m "refactor(server): write the AOF outside the propagation lock"
```

---

### Task 9: Encrypted AOF: append, load, tail recovery, rewrite and conversion

**Files:**
- Modify: `src/internal/server/aof_sink.go` (encrypted sink), `propagate.go` (`openAOF`, `loadAOF`,
  `rewriteAOF`), `persistence.go` (`loadData`), `server.go` (`Start`), `cmd_server.go` (`applyConfigChange`
  for `encryption-at-rest`, INFO)
- Test: `src/internal/server/aof_encrypted_test.go` (new)

**Interfaces:**
- Consumes: Task 5 `CreateAOF`, `ResumeAOF`, `AppendWriter`, `Reader.CutAt`, `ErrTornTail`, `CorruptError`;
  Task 7 `fileFormat`, `peekFormat`; Task 8 `aofSink`.
- Produces:
  - `func newEncryptedSink(f *os.File, w *atrest.AppendWriter) aofSink`
  - `type aofLoadResult struct { format fileFormat; header atrest.Header; cut atrest.CutPoint }`;
    `loadAOF(path string) (aofLoadResult, error)`; `openAOF(prev *aofLoadResult) error` resumes an
    encrypted file at `prev.cut` (truncate to `FileOffset`, `ResumeAOF` with the file's key and
    `NextSegment`, write `Carry` first)
  - `Server.aofFormat atomic.Pointer[fileFormat]`; INFO appends `aof_encrypted`, `aof_key_id`.

Rules (spec sections 6 and 8):
- `openAOF`: new or empty file → `CreateAOF` when `writeKey() != nil`, else plaintext. An existing encrypted
  file keeps the key of its header until the next rewrite.
- `loadAOF`: for an encrypted file, `posReader` wraps the `atrest.Reader`, so `lastGood`/`multiStart` stay
  plaintext offsets; a torn tail or unterminated MULTI is cut through `CutAt` (honouring
  `aof-load-truncated no` from Task 1); a `CorruptError` stops startup with
  `"AOF <path> is corrupt or was modified at offset N; refusing to load"`.
- Startup: when the AOF's format differs from the setting, run `rewriteAOF` while still LOADING, before
  listeners open. The rewrite temp file uses `CreateAOF` with the current key; the DCSNAP preamble goes
  through a `bufio.Writer` of `atrest.MaxRecord` bytes over the `AppendWriter`.
- CONFIG SET `encryption-at-rest` with the AOF on starts a rewrite, like `appendonly yes`.

- [ ] **Step 1: Write the failing tests**

```go
func TestEncryptedAOFHasNoPlaintext(t *testing.T)    // appendonly yes for always/everysec/no: file starts with
	// DCENCR, no key or value bytes in it; restart restores every key; INFO aof_encrypted:1
func TestEncryptedAOFRewriteAndRestart(t *testing.T) // BGREWRITEAOF then more writes then restart
func TestEncryptedAOFTornTailRecovery(t *testing.T)  // 20 random cut offsets past the header, and appending
	// 4 KiB of zeros: restart succeeds with a prefix of the writes, new writes succeed, a second restart is clean
func TestEncryptedAOFBitFlipRefusesStart(t *testing.T) // flip a byte in the middle: Start error contains
	// "corrupt or was modified at offset"
func TestEncryptedAOFUnterminatedMultiReverted(t *testing.T)
func TestEncryptedAOFLoadTruncatedNo(t *testing.T)
func TestEncryptedAOFWritesDuringRewriteSurviveRestart(t *testing.T) // always; 8 clients INCR during 5
	// back-to-back BGREWRITEAOFs; restart: counters equal acknowledged counts exactly
func TestEncryptedAOFRotationWithoutRewriteNeedsOldKey(t *testing.T) // rotate via CONFIG SET, no rewrite,
	// restart with only the new key: Start error names the AOF's old id and the configured new id;
	// restart with the old key in encryption-old-key-files: succeeds, INFO aof_key_id is still the old id;
	// BGREWRITEAOF: aof_key_id becomes the new id
func TestAOFConvertsToEncryptedAtStartup(t *testing.T)   // plaintext AOF, restart with encryption on:
	// the file starts with DCENCR before the first client connects (check right after Start returns)
func TestAOFConvertsToPlaintextAtStartup(t *testing.T)
func TestAOFConversionIgnoresLeftoverTempFiles(t *testing.T) // garbage temp-rewriteaof-1.aof present
func TestConfigSetEncryptionAtRestRewritesAOF(t *testing.T)  // protected configs on: SET yes -> file DCENCR
func TestAutoRewriteWithEncryption(t *testing.T)     // Task 2 trigger with encryption; aof_base_size counts ciphertext
```

- [ ] **Step 2: Run them and confirm they fail**

Run: `go test ./src/internal/server -run 'EncryptedAOF|AOFConverts|AOFConversion|ConfigSetEncryption|AutoRewriteWithEncryption' -v`
Expected: FAIL.

- [ ] **Step 3: Implement** per the rules above.

- [ ] **Step 4: Run the tests and confirm they pass**

Run: `go test -race -count=3 ./src/internal/server -run 'AOF|Encrypt|Rewrite' -v && make test-integration && make test-functional`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add src/internal/server
git commit -m "feat(server): encrypted AOF with segmented appends and tail recovery"
```

---

### Task 10: Replication with per-node keys and functional scenarios

**Files:**
- Modify: `src/internal/server/replication.go` only if a test shows the replica's post-sync rewrite or save
  does not use its own key (expected: no change).
- Test: `src/internal/server/replica_encryption_test.go` (new), `src/test/functional/durability_test.go`,
  `src/test/functional/replication_test.go`

**Interfaces:**
- Consumes: Task 6 `testutil.WriteKeyFile`; Tasks 7 and 9 INFO fields.

- [ ] **Step 1: Write the tests**

`replica_encryption_test.go`:
```go
func TestReplicaUsesItsOwnKey(t *testing.T) // master key A, replica key B, both appendonly: after full sync
	// the replica's AOF and (after SAVE) dump.dcs have key id B; the replica restarts cleanly with only key B
```
Functional: turn `startOn(t, dir, aof bool)` into `startOn(t, dir string, o storeOpts)` with
`storeOpts{aof, encrypted bool; keyFile string}`, and run every `TestDurability_*` case twice as subtests
`plain` and `encrypted` (the encrypted run also asserts `rdb_encrypted:1` or `aof_encrypted:1`). Add
`TestReplication_EncryptedNodes` with subtests `both`, `master-only`, `replica-only`: populate, sync, restart
the replica, verify the data and its `aof_encrypted` matches its own setting.

- [ ] **Step 2: Run them**

Run: `go test -race ./src/internal/server -run TestReplicaUsesItsOwnKey -v && make test-functional`
Expected: PASS (fix `replication.go` if not, with a test-first commit).

- [ ] **Step 3: Commit**

```bash
git add src/internal/server src/test/functional
git commit -m "test: encrypted durability and replication scenarios"
```

---

### Task 11: E2E process tests

**Files:**
- Create: `src/test/e2e/encryption_test.go`

**Interfaces:**
- Consumes: `startProc`, `startProcConf` (resilience_test.go), `infoField` (helpers_test.go).

- [ ] **Step 1: Write the tests**

```go
func TestEncryptionKeyFileModeRefused(t *testing.T)  // key file 0644: the process exits non-zero within 5s;
	// stderr/log contains the path, "0644" and "chmod 600"
func TestEncryptionKillNineAlways(t *testing.T)      // --appendonly yes --appendfsync always --encryption-at-rest yes:
	// go-redis INCR loop, record acknowledged values, kill -9, restart: every acknowledged INCR is present
func TestEncryptionKillNineEverysec(t *testing.T)    // same with everysec: restart succeeds and the counter
	// is > 0 and <= the last acknowledged value (up to ~1s of writes may be lost, as without encryption)
func TestEncryptionRotationViaConfigSet(t *testing.T) // --enable-protected-configs local: CONFIG SET
	// encryption-old-key-files old, encryption-key-file new; BGSAVE; BGREWRITEAOF; INFO rdb_key_id and
	// aof_key_id equal the new id; restart with only the new key succeeds
func TestEncryptionEnvKey(t *testing.T)              // DISTCACHE_ENCRYPTION_KEY in the process env; SAVE;
	// restart with it: data present
```

- [ ] **Step 2: Run them**

Run: `make test-e2e`
Expected: PASS.

- [ ] **Step 3: Commit**

```bash
git add src/test/e2e
git commit -m "test(e2e): encryption at rest across process restarts"
```

---

### Task 12: Load scenario

**Files:**
- Create: `src/test/load/encryption_test.go` (`//go:build load`)

**Interfaces:**
- Consumes: `newScenario`, `scenario.run`, `runOpts` (harness_test.go), `testutil.StartServer`,
  `testutil.WriteKeyFile`.

- [ ] **Step 1: Write the scenario**

```go
func TestLoad_EncryptedAOFAutoRewrite(t *testing.T) {
	// skip when LOAD_ADDR is set (needs its own in-process server and restart)
	// server: appendonly yes, everysec, encryption on, auto-aof-rewrite-min-size 1mb, percentage 100
	// workers: INCR on 1000 counters + SET with 256-byte values, for LOAD_DURATION
	// a sampler reads INFO every second: aof_current_size <= 3 * max(aof_base_size, 1mb)
	// assert: no errors; aof_rewrites >= 2; aof_last_bgrewrite_status:ok
	// shut down, restart on the dir: counters equal the acknowledged totals exactly
}
```

- [ ] **Step 2: Run it**

Run: `LOAD_DURATION=30s go test -tags load -count=1 -run TestLoad_EncryptedAOFAutoRewrite -v ./src/test/load/...`
Expected: PASS.

- [ ] **Step 3: Commit**

```bash
git add src/test/load
git commit -m "test(load): encrypted AOF under automatic rewrites"
```

---

### Task 13: Smoke test, CI, packaging and the deployment guide

**Files:**
- Modify: `src/test/smoke/smoke_test.go` (`startLocal` and a new test), `.github/workflows/ci.yml` (container
  smoke step), `deploy/docker/docker-compose.yml`, `deploy/kubernetes/base/configmap.yaml` (commented
  parameters), `docs/guides/03-deployment.md`

**Interfaces:**
- Consumes: INFO `encryption_enabled`, `rdb_encrypted` (Tasks 6, 7).

- [ ] **Step 1: Write the smoke test**

```go
func TestSmokeEncryption(t *testing.T) // runs only when SMOKE_EXPECT_ENCRYPTED=1: SAVE (AUTH first when a
	// password is set), then INFO persistence has encryption_enabled:1 and rdb_encrypted:1
```
`startLocal`: when `SMOKE_EXPECT_ENCRYPTED=1`, write a 0600 key in the temp dir and pass
`--encryption-at-rest yes --encryption-key-file <path>`.

- [ ] **Step 2: Run it locally**

Run: `SMOKE_EXPECT_ENCRYPTED=1 make test-smoke && make test-smoke`
Expected: PASS both (the second run skips the encryption test).

- [ ] **Step 3: CI and packaging**

CI container step: `openssl rand -hex 32 > "$RUNNER_TEMP/dc.key"; chmod 444 "$RUNNER_TEMP/dc.key"`, add
`-v "$RUNNER_TEMP/dc.key:/run/secrets/distcache_key:ro"` and
`--encryption-at-rest yes --encryption-key-file /run/secrets/distcache_key` to `docker run`, and
`SMOKE_EXPECT_ENCRYPTED=1` to the smoke command. This exercises permission rule (b) as user 65532.
Compose: a `secrets:` example mounting `distcache_key` (commented, with the generate command). Kubernetes base
configmap: the three directives commented out, plus a commented Secret volume at `/run/secrets/distcache`
with `defaultMode: 0444`; `kubectl kustomize deploy/kubernetes/base` must still render.

- [ ] **Step 4: Deployment guide**

New section in `docs/guides/03-deployment.md` with the content listed in spec section 12 (key generation,
the exact permission rule, systemd/Docker/Compose/Kubernetes mounts, rotation runbook, migration in both
directions, the note that renaming does not wipe old blocks, keeping keys apart from backups and S3, the
threat-model table), plus production-checklist items.

- [ ] **Step 5: Verify and commit**

Run: `make build && kubectl kustomize deploy/kubernetes/base >/dev/null` (skip kubectl if absent and say so)
```bash
git add src/test/smoke .github/workflows/ci.yml deploy docs/guides/03-deployment.md
git commit -m "test(smoke): encrypted container run; deployment guide for encryption at rest"
```

---

### Task 14: Benchmarks and measurement

**Files:**
- Modify: `Makefile` (`microbench` adds `./src/internal/atrest`), `scripts/bench-compare.sh`,
  `docs/benchmarks.md`

**Interfaces:**
- Consumes: `BenchmarkSeal`, `BenchmarkOpen` (Task 4), `BenchmarkSnapshotWrite`, `BenchmarkSnapshotLoad`
  (Task 7).

- [ ] **Step 1: Extend `bench-compare.sh`**

Accept `label=ref:<server flags>` (everything after the first `:` is appended to that variant's server
command line, after the defaults, so it overrides `--appendonly no`). Generate one key in the work dir and
have `inner.sh` install it as `/tmp/bench.key` with mode 0600 before starting variants, so flags can say
`--encryption-key-file /tmp/bench.key`. Document both in the header comment. Check with
`bash -n scripts/bench-compare.sh` and one local run with `REPS=1` if Docker is available.
Spec section 11 wants the microbenchmarks in CI as a trend: add a step to the existing unit job in
`.github/workflows/ci.yml` that runs
`go test -run '^$' -bench 'Seal|Open' -benchtime 200ms ./src/internal/atrest` and leaves the numbers in the
log (no threshold).

- [ ] **Step 2: Commit the tooling**

```bash
git add Makefile scripts/bench-compare.sh .github/workflows/ci.yml
git commit -m "bench: per-variant server flags in bench-compare; atrest microbenchmarks"
```

- [ ] **Step 3: Measurement (the controller runs this on the remote test server)**

On the remote server, from a checkout of this branch:
```bash
go version; lscpu | grep -E 'Model name|Flags' | grep -oE 'Model name.*|aes|pclmulqdq|avx2|sha_ni' | sort -u
go test -run '^$' -bench 'Seal|Open' -benchmem -count 5 ./src/internal/atrest
go test -run '^$' -bench 'SnapshotWrite|SnapshotLoad' -benchmem -count 5 ./src/internal/server
```
From the workstation, against the same machine:
```bash
BENCH_SSH="ssh <user>@<host>" BENCH_GOARCH=<arch> REPS=5 scripts/bench-compare.sh \
  'es-plain=WORKTREE:--appendonly yes --appendfsync everysec' \
  'es-enc=WORKTREE:--appendonly yes --appendfsync everysec --encryption-at-rest yes --encryption-key-file /tmp/bench.key' \
  'al-plain=WORKTREE:--appendonly yes --appendfsync always' \
  'al-enc=WORKTREE:--appendonly yes --appendfsync always --encryption-at-rest yes --encryption-key-file /tmp/bench.key'
```
1 GB dataset (encryption off, then on, same flags otherwise):
`distcache-bench -p <port> -t set -n 1000000 -r 1000000 -d 1000`, then `BGSAVE`, read the
"DB saved on disk" log line's `seconds`; restart and read "DB loaded from disk" `seconds`.

- [ ] **Step 4: Record and commit**

Add a section to `docs/benchmarks.md` with the machine, Go version, CPU flags, the commands above and the raw
tables exactly as printed. State whether the gates from spec section 10 (everysec throughput drop ≤ 5%,
snapshot time growth ≤ 15%) held, as measured.
```bash
git add docs/benchmarks.md
git commit -m "docs: measured cost of encryption at rest"
```

---

### Task 15: Documentation

**Files:**
- Modify: `docs/redis-compatibility.md`, `docs/features.md`, `docs/architecture.md`, `docs/testing.md`,
  `CLAUDE.md`

- [ ] **Step 1: Write the changes** listed in spec section 12 for these files: the AOF row (automatic rewrite
implemented, single-file AOF, no multi-part, `appenddirname` ignored), an "Encryption at rest" row (DistCache
extension), "Log compaction" works, the persistence section in architecture (DCENCR container, segments,
`aofIOMu` lock order, auto-rewrite), the new tests and golden files in testing.md (and `atrest` in the unit
row), and one line in CLAUDE.md's Persistence paragraph plus `atrest` in its Unit list.

- [ ] **Step 2: Verify**

Run: `make docs-commands && git diff --exit-code docs/commands.md && go test ./...`
Expected: no diff in `docs/commands.md`; tests PASS.

- [ ] **Step 3: Commit**

```bash
git add docs CLAUDE.md
git commit -m "docs: encryption at rest and automatic AOF rewrite"
```
