# Encryption at rest and automatic AOF rewrite: design

Date: 2026-12-04. Status: design approved 2026-12-04 (see section 14), implementation not started. Scope:
the root module (stdlib only).

## 1. Summary

DistCache will encrypt every file it writes that holds data: the snapshot (`dump.dcs`), the AOF (with its
DCSNAP preamble), and the temp files written during SAVE/BGSAVE and BGREWRITEAOF. Files use one container
format, "DCENCR", which wraps the existing plaintext streams (DCSNAP and the RESP command log) in AES-256-GCM
records. Each segment of a file gets its own key, derived with HKDF from a 32-byte master key and a random
salt. The master key comes from a key file or an environment variable. It is never logged and never visible
through CONFIG GET. Encryption is off by default and turned on with `encryption-at-rest yes`. When the
setting and the files on disk disagree, the server converts the files at startup, in either direction.

Automatic AOF rewrite ships alongside it. It uses Redis's `auto-aof-rewrite-percentage 100` and
`auto-aof-rewrite-min-size 64mb`. Each rewrite also moves the AOF to the current key, so key rotation finishes
without extra steps.

## 2. What exists today (checked in the code)

- **Snapshot** (`server/persistence.go`): `saveSync` writes `temp-<ns>.dcs` in `dir`, fsyncs it, renames it to
  `dbfilename`, then fsyncs the directory. BGSAVE runs the same code in a goroutine. `SnapshotShard` copies a
  shard's items while holding its lock and serializes them after unlocking, so encoding (and later encryption)
  already runs outside shard locks.
- **DCSNAP** (`storage/codec.go`): `"DCSNAP" version:u8 {record} 0xFF crc64`. It is used for snapshots, the AOF
  preamble, replica full sync (in memory) and DUMP/RESTORE.
- **AOF** (`server/propagate.go`): one file (`appendfilename`). There is no Redis 7 multi-part layout:
  `appenddirname` is ignored. Writes go through the propagator under `p.mu`, which callers take while still
  holding shard locks.
  - `always`: write and fsync inline.
  - `everysec`: the command appends to `aofBuf`. The `aofWriter` goroutine writes within about 1 ms and
    fsyncs once a second.
  - `no`: write with no fsync.
  - `WAITAOF` flushes and fsyncs.

  A rewrite writes `temp-rewriteaof-<ns>.aof`: a DCSNAP preamble, then the `p.rewrite` buffer drained in
  steps, then `swapAOFLocked` renames the file and reopens it for append.
- **AOF load**: it peeks for `DCSNAP`, replays RESP through a fake master client, truncates a torn tail, and
  drops an unterminated MULTI. In effect `aof-load-truncated yes` is hard-wired; the parameter itself is
  ignored. Startup runs `loadData` and then `openAOF`.
- **Replication** (`server/replication.go`): the master writes a full-sync snapshot into a `bytes.Buffer` and
  sends it over the socket. The replica loads it from memory, then rewrites its own AOF
  (`rewriteAOFAfterSync`). Neither side writes the transfer to disk. The link has no TLS.
- **Config**: `auto-aof-rewrite-percentage`, `auto-aof-rewrite-min-size` and `aof-load-truncated` are in
  `ignoredParams`. `dir`, `dbfilename` and `appendfilename` are `protected`. `propagator.cron()` is an empty
  stub that runs once a second. INFO reports `aof_rewrite_scheduled:0` as a fixed value.

## 3. Threat model

The attacker obtains the disk or a copy of the files, but not the running server or the key. Examples: a
stolen disk or decommissioned volume, a leaked backup, a copy uploaded to S3-compatible storage, a snapshot
of a cloud volume, or an operator who can read the backup bucket but not the host.

Not covered: root on the live host, memory dumps, and the network links. TLS for client and replication
traffic is a separate, later feature.

| Threat | Covered |
|---|---|
| Reads a copied `dump.dcs` / AOF / temp file / backup in S3 | Yes: confidentiality |
| Edits, reorders, splices or swaps parts of a file | Yes: detected at load, and the server refuses to start |
| Truncates an AOF at a record boundary, or rolls back to an older complete file | No: it looks like a crash or an old backup. Out of scope, documented |
| Root, or the server's own user, on the live host | No: they can read the key file, `/proc/<pid>/mem`, or just connect |
| Memory dumps, core files, swap, hibernation images | No: plaintext lives in RAM. Advise disabling core dumps and using encrypted swap |
| Network sniffing of client or replication traffic | No: needs TLS, a separate feature (proxy or private network today) |
| Other unprivileged users on the box | Only if the key file is not readable by them. The permission check in section 7 enforces this, except for read-only files under `/run/secrets`, which a container runtime mounts into a single container |
| File metadata (size, mtime, write rate, key id) | No: it is visible and leaks roughly how big the dataset is and how fast it changes |

Disk-level encryption (LUKS, EBS encryption) covers a stolen disk too, but not a file copied off the
machine to S3 or a backup tool. That case is the reason to do this at the application level.

## 4. What gets encrypted

| Artifact | Encrypted | Reason |
|---|---|---|
| `dump.dcs` (SAVE, BGSAVE, save rules, shutdown save) | Yes | Primary at-rest file; will be uploaded to S3 |
| AOF, including its DCSNAP preamble and every append | Yes | Holds the same data |
| `temp-*.dcs`, `temp-rewriteaof-*.aof` | Yes, from the first byte | They hold the full dataset and can be left behind after a crash |
| Replica full sync over the wire | No (out of scope) | It is never written to disk. The wire needs TLS, which is a separate feature |
| The replica's own dump/AOF | Yes, with the replica's own key config | Each node encrypts its own files; nodes do not need to share a key |
| `DUMP` payloads / `RESTORE` input | No | They are values sent to a client that is already allowed to read the key. Encrypting them would tie them to a server key, break moving data between servers with different keys, and change a Redis-visible reply. The client protects them |
| `DEBUG RELOAD` buffer, `p.rewrite` buffer, full-sync buffer | No | They are in memory (see the threat model) |
| Config file, log file | No | They hold no data values. The key itself never appears in either |

## 5. File format "DCENCR" v1

The format wraps a plaintext stream. Encoders and decoders work on `io.Writer`/`io.Reader`, so the DCSNAP
encoder and the RESP loader do not change. The code lives in a new package, `src/internal/atrest` (it
depends only on stdlib crypto).

```
file     := header segment { segment }            (snapshot: exactly one segment)
header   := "DCENCR" ver:u8=1 kind:u8 (1=snapshot, 2=aof) cipher:u8 (1=AES-256-GCM)
            flags:u8 maxRecord:u32be keyID:[16] reserved:[8]          -- 42 bytes, plaintext
segment  := 0x53 'S' segNo:u32be salt:[32]  { record }
record   := type:u8 (0x44 'D' data, 0x46 'F' final data) len:u32be sealed:[len]
```

- **Per-segment key**: `HKDF-SHA256(ikm = master, salt = segment salt, info = "distcache at-rest v1" || header)`,
  giving 32 bytes. Putting the header in `info` binds the kind, cipher and key id. Changing any header byte
  makes every record fail authentication.
- **Nonce**: 12 bytes, `0x00000000 || recordIndex:u64be`, with the index counting from 0 inside the segment.
  The key is fresh for every segment, so a counter nonce never repeats under the same key. A new segment is
  started on every open for append, after a tail repair, and before 2^32 records or 64 GiB in one segment.
- **AAD**: `segNo:u32be || recordIndex:u64be || type:u8`. This stops records from being reordered, dropped or
  duplicated, and segments from being swapped. Segment numbers must run 0, 1, 2… in the file.
- **Record size**: at most `maxRecord` plaintext bytes (64 KiB). A record is the unit that is sealed and
  written. Each record adds 21 bytes (5 bytes of header plus a 16-byte tag).
- **Snapshot**: one segment. The last record has type `F`, and nothing may follow it. A file without an `F`
  record, or with trailing bytes, is refused as truncated or tampered. The inner DCSNAP keeps its CRC64.
  It costs little and catches encoder bugs.
- **Key id**: the first 16 bytes of `HKDF-Expand(master, "distcache key id")`. It identifies the key without
  revealing it. It is shown in INFO and in error messages.
- **Detection**: a reader peeks 6 bytes. `DCENCR` means the encrypted container. `DCSNAP` or `*` means
  plaintext, which keeps today's files loadable.

Rejected alternatives:
- AES-CTR plus HMAC: two primitives where one does the job.
- ChaCha20-Poly1305: it is in `x/crypto` for the stream form; `crypto/cipher` has no stdlib version, which
  breaks the stdlib-only rule. AES-GCM has hardware support on amd64 and arm64.
- Random 96-bit nonces: the collision bound limits records per key, and a counter under a per-segment key is
  simpler to reason about.
- One key per file with a running counter: after a crash, tail repair would re-seal different plaintext under
  an index that was already used, which reuses a nonce under GCM. Per-segment salts avoid that.
- Whole-file seal: cannot append, and needs the whole file in memory.
- age/OpenPGP formats: no stdlib implementation.

## 6. Writing and reading

**Snapshot.** `saveSync` wraps the temp file in `atrest.NewWriter(f, key, kindSnapshot)` before
`writeSnapshot`. `Close` seals the final `F` record, followed by the existing fsync, rename and dir fsync.
Load wraps the file in `atrest.NewReader(f, keyring)` when the magic matches.

**AOF appends.** `openAOF` behaves as follows:
- Empty or new file: write the header and segment 0.
- Existing encrypted file: read the header and last segment number, then start segment `n+1`.
- Existing file whose format does not match the setting: see section 8.

A batch written by `flushAOFLocked`, or one command under `always`, is sealed as one or more records of up
to 64 KiB. Records are always written whole with a single `Write`. Fsync policies stay as they are:
- `always`: seal, write and fsync inline. Fsync dominates the cost.
- `everysec`: the `aofWriter` seals and writes each buffered batch at once and fsyncs every second.
- `no`: seal and write, with no fsync.

**Locks.** Today `flushAOFLocked` writes while holding `p.mu`, and command threads that hold shard locks
wait on `p.mu`. Sealing inside it would add CPU time under `p.mu`. To avoid that, `aofWriter` swaps `aofBuf`
for an empty buffer under `p.mu`, releases it, then seals and writes under a new `aofIOMu` that orders file
writes. `always` mode, `WAITAOF`, `closeAOF` and `swapAOFLocked` take `aofIOMu` after `p.mu`, never in the
other order. The result is that shard locks and `p.mu` are held no longer than today for `everysec` and `no`.

**AOF rewrite.** The temp file starts with a new header (new salt, current key). The preamble and the drained
`p.rewrite` buffer go through the same writer. The swap is as today, then the reopen starts segment 1.

**AOF tail recovery** (the counterpart of `aof-load-truncated yes`):
- EOF inside a segment marker, record header or record body: a torn tail. Cut it.
- A record that fails authentication and ends exactly at EOF: also a torn tail. Some file systems leave
  zero-filled blocks after a crash.
- An authentication failure with any bytes after it, a wrong segment order, or a bad header: refuse to start.
  The error names the byte offset: "AOF is corrupt or was modified at offset N; refusing to load". This is
  stricter than plaintext, which today fails only on bad RESP. That is intended.
- Command boundaries: the RESP loader still finds `lastGood` (and `multiStart`) in plaintext offsets. The
  decrypting reader keeps a map from plaintext offset to record. The file is cut at the start of the record
  that holds `lastGood`. Any plaintext between that record's start and `lastGood` is kept in memory and written
  as the first records of the new segment that `openAOF` starts. The fresh salt means no nonce is reused.
- `aof-load-truncated` becomes a real parameter (default `yes`). With `no`, the server refuses to start on a
  torn tail, as Redis does, for plaintext and encrypted AOFs alike.
- Failed or short writes at runtime: when a write to an encrypted AOF fails or is short, the writer truncates
  the file back to the end of the last whole record it wrote, and starts a new segment before the next write.
  Without this, a later complete record would follow a partial one, and the next startup would see corruption
  in the middle of the file instead of a torn tail. The MISCONF behaviour is unchanged.

**Errors at startup** (the process exits non-zero, with one clear log line and no key bytes):
- `encryption-at-rest yes` with no key configured.
- A key file that is missing, unreadable, malformed, all zero, or has bad permissions.
- An encrypted file whose key id matches no configured key: "dump.dcs is encrypted with key 9f3a…; configured
  keys: 1c07…, 77e2…".
- A tamper or corruption error, as above.

## 7. Keys

**Source**, in priority order:
1. `encryption-key-file <path>`. The file holds 64 hex characters (32 bytes, either case), optionally
   followed by one `\n` or `\r\n`. Anything else is rejected, and so is an all-zero key.
2. The environment variable `DISTCACHE_ENCRYPTION_KEY` in the same hex format. The server reads it once at
   startup and calls `os.Unsetenv`. The docs note that `docker inspect` and `/proc/<pid>/environ` (same user
   or root) can show it, so the file is preferred. When both are set, the file wins and the server logs that
   the variable was ignored.

These are the only key sources in the first release. A KMS or Vault hook is later work (see "Later" below).

**Old keys.** `encryption-old-key-files <path> [<path> ...]` lists keys used only for reading older files.
The paths are separated by spaces, so a path cannot contain one. Each file passes the same checks as the
current key file. A listed file that is missing or invalid stops startup, and makes CONFIG SET fail.

**Permission check** (Linux, macOS). A relative key path is made absolute against the server's working
directory, then symlinks are resolved. Let `mode` be the permission bits of the resolved file and `owner`
its uid. The file is accepted only when:

1. It is a regular file.
2. Either (a) the strict rule holds: `mode & 0o077 == 0` (no group or other bits at all) and `owner` is the
   server's effective uid or 0 (root);
3. or (b) the secrets-mount rule holds: the resolved path lies inside the resolved secrets directory
   (`/run/secrets`), and `mode & 0o222 == 0` (no write bit for anyone). The owner is not checked, because a
   bind-mounted Docker or Compose secret keeps the host file's owner.

Rule (b) exists because Docker and Compose mount secrets under `/run/secrets` with mode 0444, and the
shipped image is distroless (no shell, user 65532), so an entrypoint cannot copy the key to a 0400 file. A
Kubernetes Secret mounted under `/run/secrets/<name>` with `defaultMode: 0444` (or `0440` with `fsGroup`) also
passes rule (b). Kubernetes' default of 0644 does not, because it has a write bit. systemd `LoadCredential=`
gives 0400 owned by the service user, which passes rule (a).

The check is a pure function of the resolved path, mode, owner, effective uid and secrets directory, so tests
call it with any owner and a temporary directory standing in for `/run/secrets`. The refusal names the path,
the mode found and the fix: `chmod 600 <path>` locally, or a read-only mount under `/run/secrets`. On other
platforms (Windows is deferred) only the regular-file and format checks run.

**Never exposed.**
- Key bytes are not a config value. CONFIG GET and CONFIG REWRITE show paths only.
- Logs, INFO and errors show key ids only.
- Key buffers are not kept in `Config`. They live in an `atrest.Keyring`, which the persistence code holds.
- MONITOR already redacts AUTH. Nothing new passes through it, because paths are not secrets.

**Protected configs.** `encryption-at-rest`, `encryption-key-file` and `encryption-old-key-files` are
`protected`, so CONFIG SET refuses them unless `enable-protected-configs` allows it. Changing the key path
can point the server at a file an attacker controls, and turning encryption off downgrades every later write.

**Rotation:**
1. Create a new key: `openssl rand -hex 32 > new.key; chmod 600 new.key`.
2. Set `encryption-key-file new.key` and add the old file to `encryption-old-key-files`. Either restart or
   use CONFIG SET, which is protected. The new key file is read and validated before the set succeeds.
3. New writes use the new key at once. The open AOF switches when its next segment starts, so
   `swapAOF`/reopen happens on the next rewrite.
4. Run `BGSAVE` and `BGREWRITEAOF`. Automatic rewrite gets there by itself in time.
5. Once INFO shows `rdb_key_id` and `aof_key_id` equal to the new id, remove the old key from the server.
   Keep it in a key archive for as long as backups encrypted with it are kept.

**Later.** These are not part of the first release. They can come later without changing the format,
because the header carries a key id:
- `encryption-key-command`: run a program that prints the key, like credential helpers do, so the key can
  come from Vault or a cloud KMS.
- Envelope encryption: a KMS-wrapped data key stored next to the file.

**Rejected:**
- A key as an inline config value or CLI argument (`--encryption-key <hex>`): it leaks through shell history,
  `ps`, CONFIG GET and CONFIG REWRITE.
- A passphrase with a KDF such as scrypt: there is no stdlib scrypt or Argon2, and a passphrase adds a weak
  link.

## 8. Config surface

| Parameter | Default | Mutable | Protected | Meaning |
|---|---|---|---|---|
| `encryption-at-rest` | `no` | yes | yes | `yes`: write new files encrypted. Reading encrypted files only needs a matching key |
| `encryption-key-file` | `""` | yes | yes | Current key (used to write and read) |
| `encryption-old-key-files` | `""` | yes | yes | Keys used only to read |
| `auto-aof-rewrite-percentage` | `100` | yes | no | `0` turns automatic rewrite off |
| `auto-aof-rewrite-min-size` | `64mb` | yes | no | Memory-size syntax, as in Redis |
| `aof-load-truncated` | `yes` | yes | no | Moves out of `ignoredParams`. `no` refuses to start on a torn tail |

Why off by default, with an explicit switch: Redis users expect plaintext files by default. Separating "have a
key" from "write encrypted" also gives a clean way back. Configuring a key without the switch still lets the
server read encrypted files, which is the decrypt-migration path.

**States:**

| `encryption-at-rest` | Key | Reads | Writes |
|---|---|---|---|
| no | none | plaintext only; an encrypted file stops startup | plaintext (as today) |
| no | set | plaintext and encrypted | plaintext |
| yes | set | plaintext and encrypted | encrypted |
| yes | none | (refuses to start) | |

**Migration in both directions** works the same way at startup:
- If the loaded AOF's format differs from the setting, the server runs one rewrite while still `LOADING`,
  before accepting clients. Encrypted and plaintext data are never appended to the same file.
- If the snapshot file's format differs, the server starts a BGSAVE right after startup and logs it. This
  also applies when the AOF is on and the snapshot was not loaded: the server reads only the snapshot's first
  6 bytes to learn its format, so a stale plaintext `dump.dcs` does not stay on disk after encryption is
  turned on.
- The conversion is automatic and needs no operator step. A crash during it leaves the original file in
  place (the new file is written to a temp file and renamed), so the next startup converts again.

At runtime, CONFIG SET `encryption-at-rest` starts a rewrite when the AOF is on, the same way
`appendonly yes` does now. The next save writes the snapshot in the new format.

The docs warn that renaming over a plaintext file does not wipe the old blocks on disk, or in earlier backups.

**INFO persistence**, new fields appended at the end of the section (clients parse INFO by name):
- `encryption_enabled`, `encryption_key_id`
- `rdb_encrypted`, `rdb_key_id`
- `aof_encrypted`, `aof_key_id`
- `aof_base_size`, `aof_rewrites_consecutive_failures`
- `aof_rewrite_scheduled` becomes real

`deploy/distcache.conf` gets a commented section for all of these.

## 9. Automatic AOF rewrite

- **Base size**: `aofBaseSize`.
  - It is set to the file size after every successful `swapAOFLocked`, and after loading the AOF at startup
    (as Redis does).
  - It is reset to 0 when the AOF is turned off.
  - INFO shows it as `aof_base_size`.
- **Trigger**: in `propagator.cron()` (1 Hz, currently empty). All of these must hold:
  - The AOF is on, the server is not loading, and no rewrite is running.
  - `percentage > 0`.
  - `size >= min-size`.
  - `growth = size*100/max(base,1) - 100 >= percentage`.

  If a BGSAVE is running, set `aof_rewrite_scheduled = 1` and start the rewrite on the first cron tick after
  the BGSAVE ends. A manual `BGREWRITEAOF` during a BGSAVE is scheduled the same way. Replicas rewrite
  automatically too, as in Redis.
- **Failures**: increment `aof_rewrites_consecutive_failures`. Retry after 1 minute, doubling up to 1 hour.
  Reset on success. The MISCONF state is unchanged.
- **Encryption**: sizes are ciphertext bytes on both sides of the comparison, so the ratio stays meaningful.
  Every rewrite writes with the current key, so it also completes key rotation. Under `always`, per-record
  overhead (21 bytes on small commands) makes the AOF grow faster, and auto-rewrite absorbs that.
- **Not adopted now: Redis 7 multi-part AOF** (a base file, incr files and a manifest under `appenddirname`).
  DistCache's AOF is not file-compatible with Redis anyway, because of the DCSNAP preamble. The single-file
  swap is proven and does not interact with encryption. The real gain of multi-part is that it does not need
  the in-memory `p.rewrite` buffer during a rewrite. Revisit it if rewrite-buffer memory becomes a problem.
  `appenddirname` stays ignored.

## 10. Performance

Expectation, not yet a result: `crypto/aes` with `crypto/cipher` GCM uses AES-NI/PCLMULQDQ on amd64 and the
ARMv8 crypto extensions on arm64, at several GB/s per core. Snapshot and rewrite throughput should be bound by
encoding and disk, and command throughput with `everysec` should barely move. The design keeps sealing off
shard locks and off `p.mu` (section 6). The one inline case is `always`, where fsync dominates.

Measurement (report as measured in `docs/benchmarks.md`, with machine, Go version and CPU flags):
- `make microbench`: new `BenchmarkSeal` and `BenchmarkOpen` at 64 B, 1 KiB and 64 KiB. Snapshot
  write and load of 1M mixed keys with encryption off and on.
- `distcache-bench` SET/GET/pipelined SET, with `appendonly yes` under each of `everysec` and `always`,
  encryption off and on. Run through `scripts/bench-compare.sh`. If the script cannot pass different server
  flags to the same ref, extend it with `label=ref:--flag value ...`.
- Startup load time and BGSAVE duration on a 1 GB dataset.
- Gate: a regression is flagged if `everysec` throughput drops more than 5%, or snapshot time grows more
  than 15%. These thresholds are to be confirmed after the first measurement.

## 11. Testing plan

**Unit** (`src/internal/atrest`, `config`, `storage`):
- Round trip at sizes 0, 1, 64 KiB ± 1 and multi-MiB, across several segments.
- Flip each bit of a small file: always an error, never a panic.
- Snapshot cut at every offset: an error. Records reordered, duplicated or dropped, and segments swapped:
  an error.
- AOF reader tail classes: cut mid-header, cut mid-body, last record zeroed or garbled at EOF (each a torn
  tail), and a garbled middle record (a hard error).
- Wrong key: an error that names the key ids. Old key from the keyring reads the file.
- Each segment gets a distinct salt and key.
- A golden file in `testdata/` made with a fixed key and salts locks format v1. HKDF and AAD layout are
  checked against it.
- `FuzzReader`.
- Key file parsing: length, non-hex, all zero, upper-case hex, trailing `\n` and `\r\n` (accepted), two
  trailing newlines (rejected).
- Key file permission rule (section 7): 0600 and 0400 owned by the effective uid or root pass; 0640, 0644
  and 0604 fail; another owner fails; under the stand-in secrets directory 0444 and 0440 pass with any
  owner, 0644 fails; a symlink from outside into the secrets directory is judged by its target; a
  directory fails.
- Config: defaults, protected refusal, CONFIG GET shows paths only, CONFIG REWRITE.
- Auto-rewrite growth math.

**Integration** (`src/internal/server` via `testutil.StartServer`):
- SAVE, BGSAVE, BGREWRITEAOF and `appendonly yes`: files start with `DCENCR` and contain no plaintext key
  name or value (grep the bytes). Restart loads them.
- `always`, `everysec` and `no` with encryption, then restart.
- Torn-tail simulation: truncate at random offsets, or append zeros, then restart. The prefix survives,
  writes continue, and a second restart is clean.
- A bit flip in the middle of the AOF makes startup fail with the offset message.
- Wrong key, or a missing key with `encryption-at-rest yes`: startup fails.
- Migration from plaintext to encrypted and back. Rotation with an old key, checked through the INFO key ids.
- CONFIG SET of the key params refused unless protected configs are allowed. INFO fields present.
- Auto-rewrite:
  - triggers with a small min-size;
  - `0` turns it off;
  - it is scheduled during a BGSAVE;
  - backoff after an injected failure;
  - CONFIG GET/SET replies match a real Redis via `StartRedis` (no parallel tests with
    `REDIS_SERVER_ADDR`).
- Replica with a different key from its master: full sync, the replica's AOF and dump are encrypted with its
  own key id, and it restarts cleanly.

**Functional**: the durability scenario runs twice (encryption off and on). The replica scenario runs with an
encrypted master and replica, and with only one side encrypted.

**E2E** (process level, `startProcConf`):
- A key file with mode 0644 makes the process exit non-zero with a clear message.
- `kill -9` during a go-redis write loop under `everysec` and `always`: after restart, every acknowledged
  write under `always` is present.
- Rotation through CONFIG SET with `--enable-protected-configs local`.

**Load** (`//go:build load`): a write-heavy run with encryption and small `auto-aof-rewrite-min-size`, so
several rewrites happen under load. Invariants: no errors, exact counts after restart, and the AOF size
stays bounded.

**Smoke**: when `SMOKE_EXPECT_ENCRYPTED=1`, check that INFO shows `rdb_encrypted:1` after a SAVE. CI runs the
container with a key file of mode 0444 mounted read-only at `/run/secrets/distcache_key`, which exercises
rule (b) of the permission check.

**Performance**: the microbenchmarks in CI as a trend, and `bench-compare.sh` before release (section 10).

## 12. Docs to update

- `docs/redis-compatibility.md`: change the AOF row to say automatic rewrite is implemented, with a
  single-file AOF and no multi-part layout. Add an "Encryption at rest" row: a DistCache extension that Redis
  does not have.
- `docs/features.md`: "Log compaction" becomes "works". Add an encryption-at-rest row.
- `docs/guides/03-deployment.md`: a new section covering:
  - key generation and permissions;
  - systemd `LoadCredential`, Docker and Compose secrets under `/run/secrets`, and a Kubernetes Secret
    mounted under `/run/secrets/<name>` with `defaultMode: 0444`;
  - a rotation runbook and the migration steps;
  - keeping keys apart from backups and S3 uploads;
  - the threat-model table.

  Add items to the production checklist.
- `deploy/distcache.conf`, `deploy/kubernetes/base/configmap.yaml`, and the Docker examples: commented
  parameters and the key mount.
- `docs/architecture.md`: the persistence section (container format, segments, `aofIOMu`, auto-rewrite).
- `docs/testing.md`: the new tests and the golden file. `docs/benchmarks.md`: the measured overhead.
- `CLAUDE.md`: add one line to the Persistence paragraph.

## 13. Implementation order

1. `atrest` package (format, keyring, key file loading) with unit tests and the golden file.
2. Config params, INFO fields and protected flags.
3. Snapshot write and load, then migration at startup.
4. AOF append path with `aofIOMu`, segmented reopen and tail recovery, then rewrite.
5. Automatic AOF rewrite. It is independent of steps 1–4 and can ship first.
6. Integration, functional, e2e, load and smoke tests; measurement; docs.

## 14. Decisions (approved 2026-12-04)

1. **Threat model**: someone obtains the disk or a backup file, including copies uploaded to S3-compatible
   storage, but not the running server or its key. Not covered: root on the live host, memory dumps, and the
   network links. TLS is a separate, later feature.
2. **Key source**: a key file (`encryption-key-file`) or the environment variable `DISTCACHE_ENCRYPTION_KEY`
   for the first release. A KMS or Vault hook (`encryption-key-command`, envelope encryption) is later work.
3. **Default**: off (`encryption-at-rest no`). It is turned on explicitly.
4. **Key-file permissions**: files readable or writable by group or others are refused at startup, except a
   read-only file under `/run/secrets`, the way Docker secrets are mounted. The exact rule is in section 7.
5. **Startup migration**: existing plaintext files are converted to encrypted automatically at startup when
   encryption is on, and back when it is turned off (section 8).
6. **Rollback**: swapping in an older valid file is out of scope.
7. **`aof-load-truncated`**: a real parameter, default `yes`.
